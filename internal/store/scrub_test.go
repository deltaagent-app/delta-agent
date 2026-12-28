package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestScrubRewritesRevisionsAndSkipsDeletedRows(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p, err := s.CreateProject(ctx, model.Project{Name: "p", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateArtifact(ctx, model.Artifact{
		ProjectID: p.ID, Type: model.ArtifactTypeHTML, Title: "t",
		HTML: "<p>a long secret value here</p>", Version: 1, CreatedBy: model.ArtifactByUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	a.HTML, a.Version = "<p>v2</p>", 2
	if _, err := s.UpdateArtifact(ctx, *a); err != nil {
		t.Fatal(err)
	}

	batch, err := s.ScrubPage(ctx, ScrubArtifactRevisions, ScrubQuery{Limit: 10})
	page := batch.Rows
	if err != nil || len(page) != 1 || !batch.Done {
		t.Fatalf("revision page = %+v, %v", batch, err)
	}
	cols := ScrubColumns(ScrubArtifactRevisions)
	for i, c := range cols {
		if c.Name == "html" {
			page[0].Fields[i] = strings.Replace(page[0].Fields[i], "a long secret value here", "[x]", 1)
		}
	}
	// A row that went away since the read is skipped, not an error.
	ghost := page[0]
	ghost.RowID += 100
	done, err := s.ScrubRewrite(ctx, ScrubArtifactRevisions, []ScrubRow{page[0], ghost})
	if err != nil || len(done) != 1 || done[0] != page[0].RowID {
		t.Fatalf("ScrubRewrite = %v, %v", done, err)
	}
	rev, err := s.GetArtifactRevision(ctx, a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if rev.HTML != "<p>[x]</p>" {
		t.Fatalf("revision html = %q", rev.HTML)
	}
	versions, err := s.ListArtifactVersions(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range versions {
		if v.Version == 1 && v.SizeBytes != len("<p>[x]</p>") {
			t.Fatalf("v1 size = %d, want the rewritten body's %d", v.SizeBytes, len("<p>[x]</p>"))
		}
	}
	if _, err := s.ScrubPage(ctx, ScrubTable("nope"), ScrubQuery{Limit: 1}); err == nil {
		t.Fatal("an unknown table was accepted")
	}
	if _, err := s.ScrubRewrite(ctx, ScrubArtifactRevisions, []ScrubRow{{RowID: page[0].RowID, Fields: page[0].Fields}}); err == nil {
		t.Fatal("a row ScrubPage did not read was rewritten")
	}

	// A row written between the read and the rewrite keeps the newer text.
	batch, err = s.ScrubPage(ctx, ScrubArtifacts, ScrubQuery{Projects: []string{p.ID}})
	if err != nil || len(batch.Rows) != 1 {
		t.Fatalf("artifact page = %+v, %v", batch, err)
	}
	row := batch.Rows[0]
	for i, c := range ScrubColumns(ScrubArtifacts) {
		if c.Name == "html" {
			row.Fields[i] = "<p>masked</p>"
		}
	}
	a.HTML, a.Version = "<p>v3 written meanwhile</p>", 3
	if _, err := s.UpdateArtifact(ctx, *a); err != nil {
		t.Fatal(err)
	}
	if done, err := s.ScrubRewrite(ctx, ScrubArtifacts, []ScrubRow{row}); err != nil || len(done) != 0 {
		t.Fatalf("rewrite over a newer write = %v, %v", done, err)
	}
	if got, err := s.GetArtifact(ctx, a.ID); err != nil || got.HTML != "<p>v3 written meanwhile</p>" {
		t.Fatalf("artifact after a stale rewrite = %q, %v", got.HTML, err)
	}
}

// seedScrubMessages files one task with a run under projectID ("" for none)
// and appends contents to it.
func seedScrubMessages(t *testing.T, s *Store, taskID, projectID string, contents ...string) {
	t.Helper()
	ctx := context.Background()
	if err := s.CreateTask(ctx, model.Task{
		ID: taskID, ProjectID: projectID, Title: taskID, Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	runID := "run_" + taskID
	if err := s.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s", AgentKind: "claude", Status: model.RunEnded,
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range contents {
		if _, err := s.AppendMessage(ctx, model.Message{
			RunID: runID, Role: model.RoleAssistant, Kind: model.KindText, Content: c,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// A page filtered by project reads a bounded window of rowids: it can come
// back empty before the table ends, and the pages together hold exactly the
// project's rows.
func TestScrubPageFiltersByProjectInWindows(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	a, err := s.CreateProject(ctx, model.Project{Name: "a", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateProject(ctx, model.Project{Name: "b", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	seedScrubMessages(t, s, "tsk_a1", a.ID, "a1", "a2")
	seedScrubMessages(t, s, "tsk_b", b.ID, "b1", "b2", "b3", "b4", "b5", "b6", "b7")
	seedScrubMessages(t, s, "tsk_a2", a.ID, "a3")
	seedScrubMessages(t, s, "tsk_none", "", "n1")

	old := scrubWindow
	scrubWindow = 3
	t.Cleanup(func() { scrubWindow = old })

	collect := func(projects []string) ([]string, int) {
		t.Helper()
		var got []string
		q := ScrubQuery{Limit: 2, Projects: projects}
		pages := 0
		for {
			pages++
			batch, err := s.ScrubPage(ctx, ScrubMessages, q)
			if err != nil {
				t.Fatal(err)
			}
			if len(batch.Rows) > 2 {
				t.Fatalf("page of %d rows, limit 2", len(batch.Rows))
			}
			for _, r := range batch.Rows {
				got = append(got, r.Fields[0]+"@"+r.TaskID)
			}
			if batch.Done {
				return got, pages
			}
			if batch.Next <= q.After {
				t.Fatalf("page after %d did not move on: next %d", q.After, batch.Next)
			}
			q.After = batch.Next
			if pages > 50 {
				t.Fatal("pages never end")
			}
		}
	}
	got, pages := collect([]string{a.ID})
	if strings.Join(got, ",") != "a1@tsk_a1,a2@tsk_a1,a3@tsk_a2" {
		t.Errorf("project a's rows = %v", got)
	}
	if pages < 4 {
		t.Errorf("11 rows in windows of 3 took %d pages", pages)
	}
	got, _ = collect([]string{""})
	if strings.Join(got, ",") != "n1@tsk_none" {
		t.Errorf("unfiled rows = %v", got)
	}
	got, _ = collect(nil)
	if len(got) != 11 {
		t.Errorf("unfiltered pass read %d rows, want 11: %v", len(got), got)
	}
	got, pages = collect([]string{})
	if len(got) != 0 || pages != 1 {
		t.Errorf("no projects read %v in %d pages", got, pages)
	}
}

// scrubBackup returns the bytes of a fresh backup of s.
func scrubBackup(t *testing.T, s *Store) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "copy.db")
	if err := s.Backup(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// scrubAll masks value in every message, a page at a time, as the scrub
// pass does.
func scrubAll(t *testing.T, s *Store, value string, limit int) {
	t.Helper()
	ctx := context.Background()
	q := ScrubQuery{Limit: limit}
	for {
		batch, err := s.ScrubPage(ctx, ScrubMessages, q)
		if err != nil {
			t.Fatal(err)
		}
		var changed []ScrubRow
		for _, r := range batch.Rows {
			if strings.Contains(r.Fields[0], value) {
				r.Fields[0] = strings.ReplaceAll(r.Fields[0], value, "[secret V]")
				changed = append(changed, r)
			}
		}
		if _, err := s.ScrubRewrite(ctx, ScrubMessages, changed); err != nil {
			t.Fatal(err)
		}
		if batch.Done {
			return
		}
		q.After = batch.Next
	}
}

// ftsConfig returns an FTS5 option of message_fts ("" when unset).
func ftsConfig(t *testing.T, s *Store, key string) string {
	t.Helper()
	var v sql.NullString
	err := s.db.QueryRow(`SELECT v FROM message_fts_config WHERE k = ?`, key).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return v.String
}

// Rewritten text leaves no copy behind, in the tables or in the search
// index, without merging the index: the scrub deletes its search rows with
// FTS5's secure-delete on, and sets the option and the connection's
// secure_delete back as they were, so other deletes keep the cheap default.
func TestScrubRewriteLeavesNoCopy(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p, err := s.CreateProject(ctx, model.Project{Name: "p", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	const value = "quokkavalue7731"
	// Many rows and segments, so the rewritten rows lie in older segments.
	for i := range 40 {
		seedScrubMessages(t, s, fmt.Sprintf("tsk_%02d", i), p.ID,
			fmt.Sprintf("row %d holds %s and filler text %d", i, value, i),
			strings.Repeat(fmt.Sprintf("word%d ", i), 200))
	}
	seedScrubMessages(t, s, "tsk_control", p.ID, "control wombatbefore5520", "control wombatafter6631")
	exec := func(q string) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// No merge from here on, so none can be what took the terms out.
	exec(`INSERT INTO message_fts(message_fts, rank) VALUES ('automerge', 0)`)
	exec(`INSERT INTO message_fts(message_fts, rank) VALUES ('crisismerge', 64)`)
	// plainReindex rewrites a message as the server's own writes do: its
	// cells zeroed, its search row deleted by the update trigger with the
	// default delete marker.
	plainReindex := func(word string) {
		t.Helper()
		exec(`PRAGMA secure_delete = ON`)
		defer exec(`PRAGMA secure_delete = OFF`)
		if _, err := s.db.ExecContext(ctx,
			`UPDATE message SET content = 'control' WHERE content LIKE '%' || ?1 || '%'`, word); err != nil {
			t.Fatal(err)
		}
		s.ScrubCheckpoint(ctx)
	}
	segments := func() int {
		t.Helper()
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT segid) FROM message_fts_idx`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if !bytes.Contains(scrubBackup(t, s), []byte(value)) {
		t.Fatal("the seeded database holds no value: the check below would prove nothing")
	}
	// A plain reindex leaves the old term in the index, so the check below
	// proves the scrub took it out.
	plainReindex("wombatbefore5520")
	if !bytes.Contains(scrubBackup(t, s), []byte("wombatbefore5520")) {
		t.Fatal("a plain reindex left no copy: the check below would prove nothing")
	}
	before := segments()
	if before < 2 {
		t.Fatalf("the seeded index has %d segment(s)", before)
	}

	scrubAll(t, s, value, 7)
	s.ScrubCheckpoint(ctx)
	if bytes.Contains(scrubBackup(t, s), []byte(value)) {
		t.Error("a backup after the scrub still holds the value")
	}
	if after := segments(); after < before {
		t.Errorf("the scrub merged the index: %d segments, %d before", after, before)
	}
	hits, err := s.Search(ctx, "", value, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits.Messages) != 0 {
		t.Errorf("search still finds the value in %d messages", len(hits.Messages))
	}
	hits, err = s.Search(ctx, "", "secret", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits.Messages) != 40 {
		t.Errorf("search finds the label in %d messages, want 40", len(hits.Messages))
	}
	// The option is off again: a later plain delete leaves its marker.
	if got := ftsConfig(t, s, "secure-delete"); got != "0" {
		t.Errorf("message_fts secure-delete = %q after the scrub, want 0", got)
	}
	if got := ftsConfig(t, s, "version"); got != "5" {
		t.Errorf("message_fts version = %q, want 5 (the secure-delete format)", got)
	}
	plainReindex("wombatafter6631")
	if !bytes.Contains(scrubBackup(t, s), []byte("wombatafter6631")) {
		t.Error("a plain reindex after the scrub left no copy: secure-delete stayed on")
	}
	var secure int
	if err := s.db.QueryRowContext(ctx, `PRAGMA secure_delete`).Scan(&secure); err != nil {
		t.Fatal(err)
	}
	if secure != 0 {
		t.Errorf("secure_delete = %d after the scrub, want the connection's 0 back", secure)
	}
}

// ScrubRewriteOrdinary drops a message's search row with FTS5's ordinary
// delete (through the message_fts update trigger): the replaced terms stay
// in the index until a merge removes them, and secure-delete stays off.
func TestScrubRewriteOrdinaryLeavesTermsForMerge(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const oldTerm, newTerm = "quokkaordinary7781", "wombatplaceholder9932"
	seedScrubMessages(t, s, "tsk_a", "", "holds "+oldTerm)
	batch, err := s.ScrubPage(ctx, ScrubMessages, ScrubQuery{})
	if err != nil || len(batch.Rows) != 1 {
		t.Fatalf("page = %+v, %v", batch, err)
	}
	row := batch.Rows[0]
	row.Fields[0] = "holds " + newTerm
	if done, err := s.ScrubRewriteOrdinary(ctx, ScrubMessages, []ScrubRow{row}); err != nil || len(done) != 1 {
		t.Fatalf("ScrubRewriteOrdinary = %v, %v", done, err)
	}
	if got := ftsConfig(t, s, "secure-delete"); got != "0" && got != "" {
		t.Fatalf("message_fts secure-delete = %q after an ordinary rewrite", got)
	}
	if !bytes.Contains(scrubBackup(t, s), []byte(oldTerm)) {
		t.Fatal("the ordinary delete left no copy for the merge to remove: the check below would prove nothing")
	}
	if n := ftsMatches(t, s, oldTerm); n != 0 {
		t.Errorf("%d search rows match the replaced term before the merge", n)
	}
	if n := ftsMatches(t, s, newTerm); n != 1 {
		t.Errorf("%d search rows match the new term, want 1", n)
	}
	for steps := 0; ; steps++ {
		worked, err := s.MergeMessageSearch(ctx, 4, steps == 0)
		if err != nil {
			t.Fatalf("MergeMessageSearch step %d: %v", steps, err)
		}
		if !worked {
			break
		}
	}
	s.ScrubCheckpoint(ctx)
	if bytes.Contains(scrubBackup(t, s), []byte(oldTerm)) {
		t.Error("a backup after the merge still holds the replaced term")
	}
}

// The scrub's rewrite reaches the search index through the message_fts
// update trigger: the rewritten messages are found by their new text only,
// and one deleted since the page was read is skipped.
func TestScrubRewriteKeepsSearchInStep(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const value = "numbatvalue8842"
	seedScrubMessages(t, s, "tsk_a", "",
		"first "+value,
		"second "+value,
		"third "+value, // deleted before the rewrite
		"fourth")

	batch, err := s.ScrubPage(ctx, ScrubMessages, ScrubQuery{})
	if err != nil || len(batch.Rows) != 4 {
		t.Fatalf("page = %+v, %v", batch, err)
	}
	var changed []ScrubRow
	for _, r := range batch.Rows {
		if strings.Contains(r.Fields[0], value) {
			r.Fields[0] = strings.ReplaceAll(r.Fields[0], value, "[secret V]")
			changed = append(changed, r)
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM message WHERE content = ?`, "third "+value); err != nil {
		t.Fatal(err)
	}
	done, err := s.ScrubRewrite(ctx, ScrubMessages, changed)
	if err != nil || len(done) != 2 {
		t.Fatalf("ScrubRewrite = %v, %v; want the two messages still there", done, err)
	}
	assertMessageSearchInStep(t, s)
	for q, want := range map[string]int{value: 0, "secret": 2, "first": 1, "fourth": 1, "third": 0} {
		if n := ftsMatches(t, s, q); n != want {
			t.Errorf("%d search rows match %q, want %d", n, q, want)
		}
	}
}

// A secure-delete set on the index by hand stays on after a scrub.
func TestScrubRewriteKeepsSecureDeleteSetByHand(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedScrubMessages(t, s, "tsk_a", "", "holds echidna3301")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO message_fts(message_fts, rank) VALUES ('secure-delete', 1)`); err != nil {
		t.Fatal(err)
	}
	scrubAll(t, s, "echidna3301", 10)
	if got := ftsConfig(t, s, "secure-delete"); got != "1" {
		t.Errorf("secure-delete = %q after the scrub, want the 1 set by hand", got)
	}
}
