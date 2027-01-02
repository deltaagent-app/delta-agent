package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// The secret scrub (`delta-agent secrets scrub`, and the server's own pass after
// a secret or connection value is saved) rewrites text stored before Delta Agent
// masked it, in place: no new artifact version, no edit stamp, no tracker
// push. The orchestrator owns the masking; the store pages through each
// table's text columns by rowid, of every project or only some, and writes
// changed rows back with their search rows.

// ScrubTable names a table whose text the secret scrub rewrites.
type ScrubTable string

const (
	ScrubMessages          ScrubTable = "messages"
	ScrubArtifacts         ScrubTable = "artifacts"
	ScrubArtifactRevisions ScrubTable = "artifact_revisions"
	ScrubIssues            ScrubTable = "issues"
	ScrubIssueComments     ScrubTable = "issue_comments"
	ScrubMemories          ScrubTable = "memories"
	ScrubLearnings         ScrubTable = "learnings"
	ScrubCheckRuns         ScrubTable = "check_runs"
	ScrubWebhookDeliveries ScrubTable = "webhook_deliveries"
	ScrubEvents            ScrubTable = "events"
)

// ScrubRow is one row's text. Fields follow ScrubColumns of its table.
type ScrubRow struct {
	RowID int64
	// ProjectID is the owning project; "" for an unfiled task, or a row whose
	// task is gone.
	ProjectID string
	// TaskID is the task the row belongs to; "" when it belongs to none.
	TaskID string
	Fields []string
	// read is what ScrubPage read, which ScrubRewrite expects to find.
	read []string
}

// ScrubColumn is one text column the scrub rewrites.
type ScrubColumn struct {
	Name string
	// JSON marks a column that holds a JSON document: the scrub masks the
	// strings inside it.
	JSON bool
}

type scrubSpec struct {
	columns []ScrubColumn
	// table is the scrubbed table. from is the FROM clause, the scrubbed
	// table aliased x, joined to what names a row's project and task.
	table, from string
	// project and task are the expressions for a row's project and task
	// ("" for none); selects lists the columns, in order.
	project, task, selects string
	// set assigns the columns from ?1 to ?n, in order. guard has, for each
	// column, the expression its value was read from (without the alias):
	// a row is rewritten only while they still hold what was read, so a
	// write that landed meanwhile is never undone.
	set   string
	guard []string
	// reindex, when set, refreshes the search rows of the rewritten rowids
	// after the rewrite. A table whose index follows it by triggers needs
	// none.
	reindex func(ctx context.Context, tx *sql.Tx, rowids []any) error
	// search names the full-text tables that index the table's text, by
	// reindex or by a trigger: ScrubRewrite deletes their rows with FTS5's
	// secure-delete on.
	search []string
}

var scrubSpecs = map[ScrubTable]scrubSpec{
	ScrubMessages: {
		// content_msg is a status line's code and values, which
		// may quote what content does.
		columns: []ScrubColumn{{Name: "content"}, {Name: "content_msg", JSON: true}},
		table:   "message",
		from: `message x
			LEFT JOIN run r ON r.id = x.run_id
			LEFT JOIN task t ON t.id = r.task_id`,
		project: `COALESCE(t.project_id, '')`, task: `COALESCE(r.task_id, '')`,
		selects: `x.content, COALESCE(x.content_msg, '')`,
		set:     `content = ?1, content_msg = NULLIF(?2, '')`,
		guard:   []string{`content`, `COALESCE(content_msg, '')`},
		// The message_fts triggers follow the update.
		search: []string{"message_fts"},
	},
	ScrubArtifacts: {
		columns: []ScrubColumn{{Name: "title"}, {Name: "description"}, {Name: "html"}},
		table:   "artifact", from: `artifact x`,
		project: `COALESCE(x.project_id, '')`, task: `COALESCE(x.task_id, '')`,
		selects: `x.title, x.description, x.html`,
		set:     `title = ?1, description = ?2, html = ?3`, guard: []string{`title`, `description`, `html`},
		reindex: reindexArtifacts,
		search:  []string{"library_fts"},
	},
	ScrubArtifactRevisions: {
		columns: []ScrubColumn{{Name: "title"}, {Name: "description"}, {Name: "html"}},
		table:   "artifact_revision",
		from: `artifact_revision x
			LEFT JOIN artifact a ON a.id = x.artifact_id`,
		project: `COALESCE(a.project_id, '')`, task: `COALESCE(x.task_id, '')`,
		selects: `x.title, x.description, x.html`,
		// size_bytes is the body's size: the image bytes, else the HTML.
		set: `title = ?1, description = ?2, html = ?3,
			size_bytes = CASE WHEN length(data) > 0 THEN length(data) ELSE length(CAST(?3 AS BLOB)) END`,
		guard: []string{`title`, `description`, `html`},
	},
	ScrubIssues: {
		// tracker_held holds hashes of title and description an agent set;
		// the orchestrator rehashes the fields it masks.
		columns: []ScrubColumn{{Name: "title"}, {Name: "description"}, {Name: "external_snapshot", JSON: true}, {Name: "tracker_held"}},
		table:   "issue", from: `issue x`,
		project: `COALESCE(x.project_id, '')`, task: `''`,
		selects: `x.title, x.description, COALESCE(x.external_snapshot, ''), COALESCE(x.tracker_held, '')`,
		set:     `title = ?1, description = ?2, external_snapshot = NULLIF(?3, ''), tracker_held = NULLIF(?4, '')`,
		guard:   []string{`title`, `description`, `COALESCE(external_snapshot, '')`, `COALESCE(tracker_held, '')`},
	},
	ScrubIssueComments: {
		columns: []ScrubColumn{{Name: "body"}},
		table:   "issue_comment",
		from: `issue_comment x
			LEFT JOIN issue i ON i.id = x.issue_id`,
		project: `COALESCE(i.project_id, '')`, task: `COALESCE(x.task_id, '')`,
		selects: `x.body`,
		set:     `body = ?1`, guard: []string{`body`},
	},
	ScrubMemories: {
		// The library_fts triggers follow the update.
		columns: []ScrubColumn{{Name: "content"}, {Name: "when_to_use"}},
		table:   "memory", from: `memory x`,
		project: `COALESCE(x.project_id, '')`, task: `''`,
		selects: `x.content, x.when_to_use`,
		set:     `content = ?1, when_to_use = ?2`, guard: []string{`content`, `when_to_use`},
		search: []string{"library_fts"},
	},
	ScrubLearnings: {
		columns: []ScrubColumn{{Name: "title"}, {Name: "summary"}, {Name: "content"}, {Name: "when_to_use"}},
		table:   "learning", from: `learning x`,
		project: `COALESCE(x.project_id, '')`, task: `x.task_id`,
		selects: `x.title, x.summary, x.content, x.when_to_use`,
		set:     `title = ?1, summary = ?2, content = ?3, when_to_use = ?4`,
		guard:   []string{`title`, `summary`, `content`, `when_to_use`},
	},
	ScrubCheckRuns: {
		columns: []ScrubColumn{{Name: "output"}},
		table:   "check_run",
		from: `check_run x
			LEFT JOIN task t ON t.id = x.task_id`,
		project: `COALESCE(t.project_id, '')`, task: `x.task_id`,
		selects: `x.output`,
		set:     `output = ?1`, guard: []string{`output`},
	},
	ScrubWebhookDeliveries: {
		columns: []ScrubColumn{{Name: "task_title"}, {Name: "payload", JSON: true}},
		table:   "webhook_delivery", from: `webhook_delivery x`,
		project: `COALESCE(x.project_id, '')`, task: `x.task_id`,
		selects: `x.task_title, x.payload`,
		set:     `task_title = ?1, payload = ?2`, guard: []string{`task_title`, `payload`},
	},
	ScrubEvents: {
		columns: []ScrubColumn{{Name: "payload", JSON: true}},
		table:   "event",
		from: `event x
			LEFT JOIN task t ON t.id = x.task_id
			LEFT JOIN issue i ON i.id = x.issue_id`,
		project: `COALESCE(t.project_id, i.project_id, '')`, task: `COALESCE(x.task_id, '')`,
		selects: `x.payload`,
		set:     `payload = ?1`, guard: []string{`payload`},
	},
}

// pageQuery selects rowid, project, task and the columns of the rows after
// a rowid, in rowid order, at most a limit of them. With projects > 0 it
// also bounds the rowid from above and keeps the rows of that many
// projects: its arguments are after, the upper bound, the projects and the
// limit; otherwise after and the limit.
func (sp scrubSpec) pageQuery(projects int) string {
	q := `SELECT x.rowid, ` + sp.project + `, ` + sp.task + `, ` + sp.selects +
		` FROM ` + sp.from + ` WHERE x.rowid > ?`
	if projects > 0 {
		q += ` AND x.rowid <= ? AND ` + sp.project + ` IN (` + placeholders(projects) + `)`
	}
	return q + ` ORDER BY x.rowid LIMIT ?`
}

// updateQuery rewrites one row: ?1 to ?n are the new values, ?n+1 the
// rowid, and the rest the values that were read.
func (sp scrubSpec) updateQuery() string {
	n := len(sp.columns)
	q := `UPDATE ` + sp.table + ` SET ` + sp.set + ` WHERE rowid = ?` + strconv.Itoa(n+1)
	for i, g := range sp.guard {
		// A JSON column can hold a blob; the scan read it as text.
		q += ` AND CAST(` + g + ` AS TEXT) IS ?` + strconv.Itoa(n+2+i)
	}
	return q
}

// ScrubTables lists the tables the scrub visits, in order.
func ScrubTables() []ScrubTable {
	return []ScrubTable{
		ScrubMessages, ScrubArtifacts, ScrubArtifactRevisions, ScrubIssues,
		ScrubIssueComments, ScrubMemories, ScrubLearnings, ScrubCheckRuns,
		ScrubWebhookDeliveries, ScrubEvents,
	}
}

// ScrubSearched reports whether t's text is in a full-text index. Rewriting
// such rows costs much more than other rows: ScrubRewrite removes each
// replaced row's terms from the index pages that hold them.
func ScrubSearched(t ScrubTable) bool {
	return len(scrubSpecs[t].search) > 0
}

// ScrubColumns returns the text columns of t in ScrubRow.Fields order.
func ScrubColumns(t ScrubTable) []ScrubColumn {
	return append([]ScrubColumn(nil), scrubSpecs[t].columns...)
}

func scrubSpecOf(t ScrubTable) (scrubSpec, error) {
	spec, ok := scrubSpecs[t]
	if !ok {
		return spec, fmt.Errorf("store: scrub: unknown table %q", t)
	}
	return spec, nil
}

// scrubWindow bounds how many rowids a page filtered by project reads. The
// rows of a project can be few and far apart in a large table: without the
// bound one page would scan the whole table on the store's one connection.
// 2000 message rows take about 70 ms to read from a cold disk. A var so
// tests can shrink it.
var scrubWindow int64 = 2000

// ScrubQuery selects one page of a table's rows.
type ScrubQuery struct {
	// After is the rowid the page starts after; 0 starts at the beginning.
	After int64
	// Limit caps the rows returned; 0 means 500.
	Limit int
	// Projects, when not nil, keeps the rows of these projects only (""
	// for unfiled tasks and rows whose task is gone). Such a page reads at
	// most a window of rowids, so it may hold no row and still not be the
	// last.
	Projects []string
}

// ScrubBatch is one page of a table's rows.
type ScrubBatch struct {
	Rows []ScrubRow
	// Next is the rowid the following page starts after.
	Next int64
	// Done reports that no row after this page was there when it was read.
	Done bool
}

// ScrubPage returns the page of t that q selects, in rowid order. The rows
// are read fully before it returns, so the caller may write between pages.
func (s *Store) ScrubPage(ctx context.Context, t ScrubTable, q ScrubQuery) (ScrubBatch, error) {
	spec, err := scrubSpecOf(t)
	if err != nil {
		return ScrubBatch{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 500
	}
	if q.Projects != nil && len(q.Projects) == 0 {
		return ScrubBatch{Next: q.After, Done: true}, nil
	}
	args := []any{q.After}
	upper := q.After + scrubWindow
	if q.Projects != nil {
		args = append(args, upper)
		for _, p := range q.Projects {
			args = append(args, p)
		}
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, spec.pageQuery(len(q.Projects)), args...)
	if err != nil {
		return ScrubBatch{}, fmt.Errorf("store: scrub %s: %w", t, err)
	}
	defer rows.Close()
	out := ScrubBatch{Rows: make([]ScrubRow, 0, min(limit, 64)), Next: q.After}
	for rows.Next() {
		r := ScrubRow{Fields: make([]string, len(spec.columns))}
		dest := []any{&r.RowID, &r.ProjectID, &r.TaskID}
		for i := range r.Fields {
			dest = append(dest, &r.Fields[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return ScrubBatch{}, fmt.Errorf("store: scrub %s: %w", t, err)
		}
		r.read = append([]string(nil), r.Fields...)
		out.Rows = append(out.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return ScrubBatch{}, fmt.Errorf("store: scrub %s: %w", t, err)
	}
	if err := rows.Close(); err != nil {
		return ScrubBatch{}, fmt.Errorf("store: scrub %s: %w", t, err)
	}
	if n := len(out.Rows); n > 0 {
		out.Next = out.Rows[n-1].RowID
	}
	if len(out.Rows) == limit {
		return out, nil
	}
	if q.Projects == nil {
		out.Done = true
		return out, nil
	}
	// The window ran out before the limit: the next page starts past it,
	// and there is none once the window reached the table's last row.
	out.Next = upper
	var last int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(rowid), 0) FROM `+spec.table).Scan(&last); err != nil {
		return ScrubBatch{}, fmt.Errorf("store: scrub %s: %w", t, err)
	}
	out.Done = upper >= last
	return out, nil
}

// ScrubRewrite writes the fields of each row back, with the search rows that
// index them, in one transaction. A row deleted or written since ScrubPage
// read it is skipped: the scrub runs beside the server's own writes, which
// mask what they store. It returns the rowids it rewrote.
//
// The replaced text leaves no copy in the database file once the write-ahead
// log is checkpointed (ScrubCheckpoint): secure_delete zeroes the cells and
// pages the rewrite frees, and the search rows are deleted with FTS5's
// secure-delete on (secureSearchDeletes). The cost is about one index page
// written per distinct term of a reindexed row, a few hundred kilobytes for a
// long message, so a caller bounds how many such rows one call takes
// (ScrubSearched).
func (s *Store) ScrubRewrite(ctx context.Context, t ScrubTable, rows []ScrubRow) ([]int64, error) {
	return s.scrubRewrite(ctx, t, rows, true)
}

// ScrubRewriteOrdinary is ScrubRewrite with FTS5's ordinary delete for the
// search rows, as a message insert or task deletion uses. The replaced terms
// stay in the index segments until MergeMessageSearch merges them away, so a
// caller that stops part way must merge before it marks the pass done. It is
// for passes that reclaim space rather than remove secrets: deleting a long
// row's terms securely costs about one index page written per distinct term.
func (s *Store) ScrubRewriteOrdinary(ctx context.Context, t ScrubTable, rows []ScrubRow) ([]int64, error) {
	return s.scrubRewrite(ctx, t, rows, false)
}

func (s *Store) scrubRewrite(ctx context.Context, t ScrubTable, rows []ScrubRow, secureSearch bool) ([]int64, error) {
	spec, err := scrubSpecOf(t)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]any, len(rows))
	for i, r := range rows {
		if len(r.Fields) != len(spec.columns) || len(r.read) != len(spec.columns) {
			return nil, fmt.Errorf("store: scrub %s: row %d does not come from ScrubPage", t, r.RowID)
		}
		ids[i] = r.RowID
	}
	update := spec.updateQuery()
	var done []int64
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		done = make([]int64, 0, len(rows))
		var restore func() error
		if secureSearch {
			var err error
			restore, err = secureSearchDeletes(ctx, tx, spec.search)
			if err != nil {
				return fmt.Errorf("search rows: %w", err)
			}
		}
		for _, r := range rows {
			args := make([]any, 0, 2*len(spec.columns)+1)
			for _, f := range r.Fields {
				args = append(args, f)
			}
			args = append(args, r.RowID)
			for _, f := range r.read {
				args = append(args, f)
			}
			res, err := tx.ExecContext(ctx, update, args...)
			if err != nil {
				return fmt.Errorf("row %d: %w", r.RowID, err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				done = append(done, r.RowID)
			}
		}
		if spec.reindex != nil {
			if err := spec.reindex(ctx, tx, ids); err != nil {
				return fmt.Errorf("search rows: %w", err)
			}
		}
		if restore != nil {
			if err := restore(); err != nil {
				return fmt.Errorf("search rows: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("store: scrub %s: %w", t, err)
	}
	return done, nil
}

// reindexArtifacts indexes the rewritten artifacts' visible text again.
func reindexArtifacts(ctx context.Context, tx *sql.Tx, rowids []any) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, title, description, html FROM artifact WHERE rowid IN (`+placeholders(len(rowids))+`)`, rowids...)
	if err != nil {
		return err
	}
	type doc struct{ id, title, description, html string }
	var docs []doc
	for rows.Next() {
		var d doc
		if err := rows.Scan(&d.id, &d.title, &d.description, &d.html); err != nil {
			_ = rows.Close()
			return err
		}
		docs = append(docs, d)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, d := range docs {
		if err := indexArtifact(ctx, tx, d.id, d.title, d.description, d.html); err != nil {
			return err
		}
	}
	return nil
}

// secureSearchDeletes turns FTS5's secure-delete option on, within tx, for
// each full-text table in tables, and returns the function that sets each
// back to what it was; call it before tx commits.
//
// By default FTS5 deletes a row by writing a delete marker: the row's terms
// stay in the index segments that hold them until those segments merge,
// which for an old row means rewriting most of the index. With secure-delete
// on, the row's entries are removed from the pages that hold them. Setting
// an FTS5 option first writes the table's pending changes out, so the
// deletes are made while the option is still on even though it is off again
// before the commit, and no other connection ever sees it on: retention and
// task deletion keep the cheap default, as a secure delete costs ten to
// twenty times as much. The first secure delete marks the table as FTS5 file
// format 5, which SQLite before 3.42 cannot read; every Delta Agent build
// bundles a later one.
func secureSearchDeletes(ctx context.Context, tx *sql.Tx, tables []string) (restore func() error, err error) {
	var set []string
	for _, t := range tables {
		var on sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT v FROM `+t+`_config WHERE k = 'secure-delete'`).Scan(&on)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if on.Int64 == 1 {
			continue // set by hand: leave it as it is
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+t+`(`+t+`, rank) VALUES ('secure-delete', 1)`); err != nil {
			return nil, err
		}
		set = append(set, t)
	}
	return func() error {
		for _, t := range set {
			if _, err := tx.ExecContext(ctx, `INSERT INTO `+t+`(`+t+`, rank) VALUES ('secure-delete', 0)`); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// ScrubLibraryIndex drops stale FTS5 page separators. Secure deletion
// removes postings but can retain a deleted term as the first key on an
// index page. Rebuild once from the scrubbed library's own content, without
// touching the much larger message history.
func (s *Store) ScrubLibraryIndex(ctx context.Context) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO library_fts(library_fts) VALUES('rebuild')`)
		return err
	})
}

// ScrubCheckpoint copies the write-ahead log, which still holds the old page
// images, into the database and truncates it (wipeLog). A reader can hold
// it back; the end of a backup's read or the next erasure then completes it.
func (s *Store) ScrubCheckpoint(ctx context.Context) {
	s.wipeLog(ctx)
}
