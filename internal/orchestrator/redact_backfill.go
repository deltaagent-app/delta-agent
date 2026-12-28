package orchestrator

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Text stored before Delta Agent masked it (older messages and other text), or
// before a secret was added, can still hold a value.
// ScrubStoredText runs each row's project masker over every table that keeps
// text from a task or for another service (store.ScrubTables), rewrites the
// rows it changes in place together with their search rows, leaving no copy
// of the replaced text in the search indexes, and records the counts (never
// a value) on the timeline. The server runs the same pass, limited to the
// projects a saved value reaches, after a secret or connection value is
// added or changed (scrub_auto.go). Backups and exports taken before the
// pass, and copies already sent to a tracker or a webhook, still hold the
// values.

// maskPageSize bounds how many rows are read, and rewritten in one
// transaction, at a time (fewer for a searched table: scrubChunk).
const maskPageSize = 500

// ScrubTableResult is the outcome of the scrub for one table.
type ScrubTableResult struct {
	Table   store.ScrubTable
	Scanned int
	Masked  int
}

// ScrubReport is the outcome of a scrub pass.
type ScrubReport struct {
	DryRun  bool
	Tables  []ScrubTableResult
	Scanned int
	Masked  int
	// Projects maps a project id ("" for unfiled tasks, and rows whose task
	// is gone) to how many of its rows were masked.
	Projects map[string]int
	// Tasks maps a task id to how many of its rows were masked, per table.
	Tasks map[string]map[store.ScrubTable]int
}

// ScrubStoredTextOffline runs the scrub against st without a running server:
// it builds only what the masker needs (the store, configuration and sealing
// key), so no queue, schedule or herdr loop starts. key opens a locked
// secrets key: the operator's token, or an admin's username and password,
// whose refusal is returned before anything is read.
func ScrubStoredTextOffline(ctx context.Context, cfg config.Config, st *store.Store, log *slog.Logger, dryRun bool, key OfflineKey) (ScrubReport, error) {
	if log == nil {
		log = slog.Default()
	}
	o := &Orchestrator{st: st, log: log}
	o.cfg.Store(&cfg)
	if key.Username == "" {
		o.UnlockSecrets(key.Token)
		return o.ScrubStoredText(ctx, dryRun)
	}
	path, err := o.keyPath()
	if err != nil {
		return ScrubReport{}, err
	}
	box, err := OpenKeyAsAdmin(ctx, st, path, key.Username, key.Password)
	if err != nil {
		return ScrubReport{}, err
	}
	o.vault.box = box
	o.vault.settled.Store(true)
	return o.ScrubStoredText(ctx, dryRun)
}

// ScrubStoredText masks the stored text of every scrubbed table with the
// masker of each row's project. With dryRun it only counts. On error the
// report holds what was already rewritten. A locked secrets key is an error:
// the masker would find no value to mask.
func (o *Orchestrator) ScrubStoredText(ctx context.Context, dryRun bool) (ScrubReport, error) {
	return o.scrubStoredText(ctx, scrubPass{dryRun: dryRun})
}

// scrubPass says what one scrub covers and how it shares the store.
type scrubPass struct {
	dryRun bool
	// projects, when not nil, limits the pass to the rows of these projects
	// ("" for unfiled tasks and rows whose task is gone).
	projects []string
	// pause, when set, is the minimum wait after each page read and rewrite,
	// so the server's other work gets the store's one connection in between.
	// Each wait is at least as long as the read or rewrite it follows. The
	// server's own pass sets it; the offline CLI leaves it zero: it has the
	// database to itself.
	pause time.Duration
	// audit, when set, is added to the pass's timeline row.
	audit map[string]any
}

func (o *Orchestrator) scrubStoredText(ctx context.Context, pass scrubPass) (ScrubReport, error) {
	rep := ScrubReport{DryRun: pass.dryRun, Projects: map[string]int{}, Tasks: map[string]map[store.ScrubTable]int{}}
	if o.keyLocked() {
		_, err := o.sealer()
		return rep, err
	}
	// One masker per project for the whole pass.
	maskers := map[string]*secretMasker{}
	maskerOf := func(projectID string) *secretMasker {
		m, ok := maskers[projectID]
		if !ok {
			m = o.maskerFor(ctx, projectID)
			maskers[projectID] = m
		}
		return m
	}
	for _, table := range store.ScrubTables() {
		res := ScrubTableResult{Table: table}
		err := o.scrubTable(ctx, table, maskerOf, &res, &rep, pass)
		rep.Tables = append(rep.Tables, res)
		rep.Scanned += res.Scanned
		rep.Masked += res.Masked
		if err != nil {
			o.recordScrub(ctx, rep, pass.audit)
			return rep, err
		}
	}
	o.recordScrub(ctx, rep, pass.audit)
	if pass.dryRun || rep.Masked == 0 {
		return rep, nil
	}
	for _, result := range rep.Tables {
		if result.Masked > 0 && (result.Table == store.ScrubArtifacts || result.Table == store.ScrubMemories) {
			if err := o.st.ScrubLibraryIndex(ctx); err != nil {
				return rep, err
			}
			break
		}
	}
	o.st.ScrubCheckpoint(ctx)
	return rep, nil
}

// scrubSearchedRows and scrubSearchedBytes bound the rows one rewrite of a
// searched table (store.ScrubSearched) takes. Taking a row's terms out of the
// index writes about one index page per distinct term: on a database with a
// 480 MB message index that took 16 ms for a message under a kilobyte, 60 ms
// for a few kilobytes and half a second past 64 KB. The bounds keep one
// rewrite near half a second on the store's one connection, where a page of
// long messages would hold it for minutes. Vars so tests can shrink them.
var (
	scrubSearchedRows  = 32
	scrubSearchedBytes = 32 << 10
)

// scrubChunk returns how many of rows, from the first, one rewrite takes:
// all of them, or for a searched table as many as the bounds allow, and at
// least one.
func scrubChunk(table store.ScrubTable, rows []store.ScrubRow) int {
	if !store.ScrubSearched(table) {
		return len(rows)
	}
	size := 0
	for i, r := range rows {
		if i == scrubSearchedRows {
			return i
		}
		for _, f := range r.Fields {
			size += len(f)
		}
		if size > scrubSearchedBytes && i > 0 {
			return i
		}
	}
	return len(rows)
}

// scrubPause sleeps d, or returns ctx's error when it ends first.
func scrubPause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// pacePause sleeps after a store call that held the store's one connection for
// held. When min > 0 it waits at least min and at least held, so a background
// pass gives the API and transcript tailers at least as long as it just held
// the connection; min 0 disables pacing for the offline pass and tests.
func pacePause(ctx context.Context, min, held time.Duration) error {
	if min <= 0 {
		return ctx.Err()
	}
	return scrubPause(ctx, max(min, held))
}

func (o *Orchestrator) scrubTable(ctx context.Context, table store.ScrubTable, maskerOf func(string) *secretMasker, res *ScrubTableResult, rep *ScrubReport, pass scrubPass) error {
	cols := store.ScrubColumns(table)
	q := store.ScrubQuery{Limit: maskPageSize, Projects: pass.projects}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		readStart := time.Now()
		batch, err := o.st.ScrubPage(ctx, table, q)
		readTook := time.Since(readStart)
		if err != nil {
			return err
		}
		if err := pacePause(ctx, pass.pause, readTook); err != nil {
			return err
		}
		page := batch.Rows
		q.After = batch.Next
		res.Scanned += len(page)
		var changed []store.ScrubRow
		for _, r := range page {
			if scrubRow(maskerOf(r.ProjectID), table, cols, &r) {
				changed = append(changed, r)
			}
		}
		for len(changed) > 0 {
			n := len(changed)
			if !pass.dryRun {
				n = scrubChunk(table, changed)
			}
			writeStart := time.Now()
			if err := o.scrubRewrite(ctx, table, changed[:n], res, rep, pass.dryRun); err != nil {
				return err
			}
			writeTook := time.Since(writeStart)
			changed = changed[n:]
			if !pass.dryRun {
				if err := pacePause(ctx, pass.pause, writeTook); err != nil {
					return err
				}
			}
		}
		if batch.Done {
			return nil
		}
	}
}

// scrubRewrite writes back the rows of one page that masking changed and
// counts them.
func (o *Orchestrator) scrubRewrite(ctx context.Context, table store.ScrubTable, changed []store.ScrubRow, res *ScrubTableResult, rep *ScrubReport, dryRun bool) error {
	done := changed
	if !dryRun {
		ids, err := o.st.ScrubRewrite(ctx, table, changed)
		if err != nil {
			return err
		}
		// A row deleted since the read (task deletion, retention) is
		// skipped.
		kept := make(map[int64]bool, len(ids))
		for _, id := range ids {
			kept[id] = true
		}
		done = done[:0:0]
		for _, r := range changed {
			if kept[r.RowID] {
				done = append(done, r)
			}
		}
	}
	for _, r := range done {
		res.Masked++
		rep.Projects[r.ProjectID]++
		if r.TaskID != "" {
			if rep.Tasks[r.TaskID] == nil {
				rep.Tasks[r.TaskID] = map[store.ScrubTable]int{}
			}
			rep.Tasks[r.TaskID][table]++
		}
	}
	return nil
}

// scrubRow masks r's fields in place and reports whether any changed.
func scrubRow(m *secretMasker, table store.ScrubTable, cols []store.ScrubColumn, r *store.ScrubRow) bool {
	before := append([]string(nil), r.Fields...)
	for i, c := range cols {
		switch {
		case table == store.ScrubIssues && c.Name == "tracker_held":
			// Not text: rehashed below.
		case c.JSON:
			r.Fields[i] = m.MaskJSON(r.Fields[i])
		default:
			r.Fields[i] = m.Mask(r.Fields[i])
		}
	}
	if table == store.ScrubIssues {
		rehashHeldFields(cols, before, r.Fields)
	}
	for i := range before {
		if before[i] != r.Fields[i] {
			return true
		}
	}
	return false
}

// rehashHeldFields keeps an agent's held title or description held after the
// scrub masks it: the hold is the hash of the value the agent set, and a hash
// that no longer matches would free the field for an automatic push.
func rehashHeldFields(cols []store.ScrubColumn, before, after []string) {
	idx := map[string]int{}
	for i, c := range cols {
		idx[c.Name] = i
	}
	h, ok := idx["tracker_held"]
	if !ok || after[h] == "" {
		return
	}
	var held map[string]string
	if err := json.Unmarshal([]byte(after[h]), &held); err != nil || len(held) == 0 {
		return
	}
	issue := func(fields []string) *model.Issue {
		return &model.Issue{Title: fields[idx["title"]], Description: fields[idx["description"]]}
	}
	old, cur := issue(before), issue(after)
	moved := false
	for _, f := range []string{"title", "description"} {
		if v, ok := held[f]; ok && v == model.IssueFieldHash(old, f) {
			if n := model.IssueFieldHash(cur, f); n != v {
				held[f] = n
				moved = true
			}
		}
	}
	if !moved {
		return
	}
	if b, err := json.Marshal(held); err == nil {
		after[h] = string(b)
	}
}

// recordScrub writes one timeline row per task whose rows changed and one
// global row with the totals, and audit when given. It writes nothing on a
// dry run, or when no row changed.
func (o *Orchestrator) recordScrub(ctx context.Context, rep ScrubReport, audit map[string]any) {
	if rep.DryRun || rep.Masked == 0 {
		return
	}
	ids := make([]string, 0, len(rep.Tasks))
	for id := range rep.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		payload := map[string]any{}
		for table, n := range rep.Tasks[id] {
			payload[string(table)] = n
		}
		o.timeline(ctx, id, "", "secrets.scrubbed", payload)
	}
	tables := map[string]any{}
	for _, t := range rep.Tables {
		if t.Masked > 0 {
			tables[string(t.Table)] = t.Masked
		}
	}
	projects := 0
	for _, n := range rep.Projects {
		if n > 0 {
			projects++
		}
	}
	payload := map[string]any{
		"projects": projects, "rows": rep.Masked, "scanned": rep.Scanned, "tables": tables,
	}
	for k, v := range audit {
		payload[k] = v
	}
	o.timeline(ctx, "", "", "secrets.scrub_pass", payload)
}
