package store

import (
	"context"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// defaultSearchLimit is used when the caller does not supply a positive
	// limit; maxSearchLimit is the defensive upper bound for one query.
	defaultSearchLimit = 20
	maxSearchLimit     = 100
	// maxSearchQuery caps the raw user input before tokenizing. A longer query
	// is truncated rather than rejected: search is a convenience surface.
	maxSearchQuery = 200
	// maxSearchTokens caps the token count of a built FTS expression.
	maxSearchTokens = 8
)

// TaskHit is one matching task.
type TaskHit struct {
	Task model.Task
}

// MessageHit is one matching message with its owning task and run.
type MessageHit struct {
	MessageID string
	RunID     string
	TaskID    string
	Seq       int64
	Role      model.MessageRole
	Kind      model.MessageKind
	Snippet   string
	CreatedAt time.Time
}

// SearchHits is the result of a full-text search.
type SearchHits struct {
	Tasks    []TaskHit
	Messages []MessageHit
}

// SearchTasks is the task half of Search, for a reader that never gets
// messages.
func (s *Store) SearchTasks(ctx context.Context, projectID, query string, limit int) ([]TaskHit, error) {
	match := ftsQuery(query)
	if match == "" {
		return []TaskHit{}, nil
	}
	return s.searchTasks(ctx, projectID, match, min(max(limit, 1), maxSearchLimit))
}

func (s *Store) searchTasks(ctx context.Context, projectID, match string, limit int) ([]TaskHit, error) {
	out := []TaskHit{}
	taskQuery := `
		SELECT ` + taskColumnsQualified + `
		FROM task_fts
		JOIN task ON task.id = task_fts.id
		WHERE task_fts MATCH ?`
	taskArgs := []any{match}
	if projectID != "" {
		taskQuery += ` AND task.project_id = ?`
		taskArgs = append(taskArgs, projectID)
	}
	taskQuery += ` ORDER BY bm25(task_fts), task.updated_at DESC LIMIT ?`
	taskArgs = append(taskArgs, limit)
	taskRows, err := s.db.QueryContext(ctx, taskQuery, taskArgs...)
	if err != nil {
		return nil, wrap("search tasks", err)
	}
	for taskRows.Next() {
		t, err := scanTask(taskRows)
		if err != nil {
			_ = taskRows.Close()
			return nil, wrap("search tasks", err)
		}
		out = append(out, TaskHit{Task: *t})
	}
	if err := taskRows.Err(); err != nil {
		_ = taskRows.Close()
		return nil, wrap("search tasks", err)
	}
	if err := taskRows.Close(); err != nil {
		return nil, wrap("search tasks", err)
	}
	return out, nil
}

// Search matches tasks (title/prompt) and messages (content) with FTS5, scoped
// to one project when projectID is non-empty. A blank query returns empty
// slices. The caller's limit is clamped and the query is tokenized and quoted
// before it reaches MATCH, so user text can never inject FTS syntax.
func (s *Store) Search(ctx context.Context, projectID, query string, limit int) (SearchHits, error) {
	hits := SearchHits{Tasks: []TaskHit{}, Messages: []MessageHit{}}
	match := ftsQuery(query)
	if match == "" {
		return hits, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	tasks, err := s.searchTasks(ctx, projectID, match, limit)
	if err != nil {
		return hits, err
	}
	hits.Tasks = tasks

	msgQuery := `
		SELECT m.id, m.run_id, r.task_id, m.seq, m.role, m.kind, m.created_at,
		       snippet(message_fts, 0, '', '', '…', 24)
		FROM message_fts
		JOIN message m ON m.rowid = message_fts.rowid
		JOIN run r ON r.id = m.run_id
		JOIN task t ON t.id = r.task_id
		WHERE message_fts MATCH ?
		  AND r.id = (
			SELECT r2.id FROM run r2
			WHERE r2.task_id = r.task_id
			ORDER BY r2.attempt DESC, r2.started_at DESC, r2.id DESC
			LIMIT 1
		  )`
	msgArgs := []any{match}
	if projectID != "" {
		msgQuery += ` AND t.project_id = ?`
		msgArgs = append(msgArgs, projectID)
	}
	msgQuery += ` ORDER BY bm25(message_fts), m.created_at DESC LIMIT ?`
	msgArgs = append(msgArgs, limit)
	msgRows, err := s.db.QueryContext(ctx, msgQuery, msgArgs...)
	if err != nil {
		return hits, wrap("search messages", err)
	}
	defer msgRows.Close()

	for msgRows.Next() {
		var (
			h       MessageHit
			role    string
			kind    string
			created int64
		)
		if err := msgRows.Scan(&h.MessageID, &h.RunID, &h.TaskID, &h.Seq,
			&role, &kind, &created, &h.Snippet); err != nil {
			return hits, wrap("search messages", err)
		}
		h.Role = model.MessageRole(role)
		h.Kind = model.MessageKind(kind)
		h.CreatedAt = fromMillis(created)
		hits.Messages = append(hits.Messages, h)
	}
	if err := msgRows.Err(); err != nil {
		return hits, wrap("search messages", err)
	}
	return hits, nil
}

// ftsQuery turns free text into a safe FTS5 MATCH expression: every token is
// quoted, and the last token gets a `*` so a partial word matches as a prefix.
// It returns "" when there is nothing searchable.
func ftsQuery(query string) string {
	query = strings.TrimSpace(query)
	if query == "" {
		return ""
	}
	if len(query) > maxSearchQuery {
		query = query[:maxSearchQuery]
	}
	tokens := make([]string, 0, maxSearchTokens)
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 || len(tokens) >= maxSearchTokens {
			b.Reset()
			return
		}
		tokens = append(tokens, b.String())
		b.Reset()
	}
	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(r)
			continue
		}
		flush()
		if len(tokens) >= maxSearchTokens {
			break
		}
	}
	flush()
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, len(tokens))
	for i, tok := range tokens {
		parts[i] = `"` + tok + `"`
	}
	parts[len(parts)-1] += "*"
	return strings.Join(parts, " ")
}
