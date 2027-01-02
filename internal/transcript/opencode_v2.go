package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// OpenCode 2.3 moved sessions from session/message/part to session_v2 and
// session_message. A session_message row is one whole message: a user text, an
// assistant turn whose content array holds reasoning, text and tool items, or
// bookkeeping (system, synthetic, idle, compaction, agent/model switches).
// Assistant rows are updated in place while they stream, so a row is only read
// once its time.completed is set (or it ended in an error).
//
// OpenCode 2.4 keeps an assistant row's content array empty and stores its
// items in session_part instead, one row per item (keyed by message_id and
// ordinal) with the same JSON as the array element. Read puts them back into
// the row's content, so the rest of this file sees one shape.

// opencodeHasV2 reports whether the database has the 2.3 tables and, when the
// legacy tables also exist, whether sessionID lives in the new ones.
func opencodeHasV2(ctx context.Context, db *sql.DB, sessionID string) (bool, error) {
	tables, err := opencodeTables(ctx, db)
	if err != nil {
		return false, err
	}
	if !tables["session_v2"] || !tables["session_message"] {
		return false, nil
	}
	if !tables["session"] {
		return true, nil
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session WHERE id = ?`, sessionID).Scan(&n); err != nil {
		return false, fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
	}
	// A session the legacy tables know stays on them; anything else is new.
	return n == 0, nil
}

func opencodeTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
		}
		found[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
	}
	return found, nil
}

type opencodeV2Source struct {
	path      string
	sessionID string
	db        *sql.DB
	// mu serialises reads and guards parts and the usage tally.
	mu sync.Mutex
	// parts is set once the database has OpenCode 2.4's session_part table.
	parts bool
	tally opencodeUsageTally

	// bg follows background shells as Read consumes rows.
	bg opencodeBackground
}

// Background returns the shells the agent has running as of the rows Read has
// consumed.
func (s *opencodeV2Source) Background() []model.BackgroundJob {
	return s.bg.jobs(time.Now())
}

func (s *opencodeV2Source) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Read returns the messages of rows after the cursor. Cursor.Offset is the seq
// of the last row consumed; reading stops before an assistant row that is still
// streaming, so it is read whole once it completes.
func (s *opencodeV2Source) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	if s == nil || s.db == nil {
		return nil, c, fmt.Errorf("%w: opencode source is not open", ErrNoTranscript)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.readRows(ctx, c.Offset)
	if err != nil {
		return nil, c, err
	}
	next := Cursor{Path: s.path, Offset: c.Offset}
	var out []model.Message
	for _, r := range rows {
		at := time.UnixMilli(r.created).UTC()
		msgs, done := opencodeV2Messages(r.id, r.typ, r.data, at)
		if !done {
			break
		}
		if r.typ == "idle" && len(msgs) > 0 {
			said, err := s.errorSaid(ctx, r.seq, msgs[0].Content)
			if err != nil {
				return nil, c, err
			}
			if said {
				msgs = nil
			}
		}
		s.bg.observe(r.typ, r.data, at)
		out = append(out, msgs...)
		next.Offset = r.seq
	}
	return out, next, nil
}

// errorSaid reports whether the error text of the idle row at seq was already
// read from the assistant row before it: OpenCode writes the error of a reply
// that broke off in both. A request refused before any reply has only the idle
// row.
func (s *opencodeV2Source) errorSaid(ctx context.Context, seq int64, text string) (bool, error) {
	var typ, data string
	err := s.db.QueryRowContext(ctx, `
		SELECT type, data FROM session_message
		WHERE session_id = ? AND seq < ? AND type IN ('user', 'assistant', 'idle')
		ORDER BY seq DESC LIMIT 1`, s.sessionID, seq).Scan(&typ, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("transcript: query opencode messages: %w", err)
	}
	var d opencodeV2Data
	if typ != "assistant" || json.Unmarshal([]byte(data), &d) != nil {
		return false, nil
	}
	return opencodeTurnError(d.Error) == text, nil
}

type opencodeV2Row struct {
	id, typ, data string
	seq, created  int64
}

// readRows returns the session's rows after seq, with each assistant row's
// session_part items (OpenCode 2.4) in its content. Both queries run in one
// read transaction, so the parts belong to the same snapshot as the rows.
func (s *opencodeV2Source) readRows(ctx context.Context, after int64) ([]opencodeV2Row, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("transcript: read opencode messages: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, seq, type, time_created, data FROM session_message
		WHERE session_id = ? AND seq > ?
		ORDER BY seq`, s.sessionID, after)
	if err != nil {
		return nil, fmt.Errorf("transcript: query opencode messages: %w", err)
	}
	var out []opencodeV2Row
	for rows.Next() {
		var r opencodeV2Row
		if err := rows.Scan(&r.id, &r.seq, &r.typ, &r.created, &r.data); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("transcript: scan opencode row: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("transcript: read opencode rows: %w", err)
	}
	_ = rows.Close()

	if !s.parts {
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'session_part'`).Scan(&n); err != nil {
			return nil, fmt.Errorf("transcript: opencode schema probe: %w", err)
		}
		s.parts = n > 0
	}
	if !s.parts {
		return out, nil
	}
	parts, err := tx.QueryContext(ctx, `
		SELECT p.message_id, p.data FROM session_part p
		JOIN session_message m ON m.id = p.message_id
		WHERE p.session_id = ? AND m.session_id = ? AND m.seq > ? AND m.type = 'assistant'
		ORDER BY p.message_id, p.ordinal`, s.sessionID, s.sessionID, after)
	if err != nil {
		return nil, fmt.Errorf("transcript: query opencode parts: %w", err)
	}
	defer parts.Close()
	byMessage := map[string][]json.RawMessage{}
	for parts.Next() {
		var id, data string
		if err := parts.Scan(&id, &data); err != nil {
			return nil, fmt.Errorf("transcript: scan opencode part: %w", err)
		}
		byMessage[id] = append(byMessage[id], json.RawMessage(data))
	}
	if err := parts.Err(); err != nil {
		return nil, fmt.Errorf("transcript: read opencode parts: %w", err)
	}
	for i, r := range out {
		if items := byMessage[r.id]; len(items) > 0 {
			out[i].data = opencodeWithContent(r.data, items)
		}
	}
	return out, nil
}

// opencodeWithContent returns the row data with items as its content array.
// Items written inline (OpenCode 2.3) are kept as they are.
func opencodeWithContent(data string, items []json.RawMessage) string {
	var row map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &row); err != nil {
		return data
	}
	var inline []json.RawMessage
	if json.Unmarshal(row["content"], &inline) == nil && len(inline) > 0 {
		return data
	}
	valid := items[:0:0]
	for _, item := range items {
		if json.Valid(item) {
			valid = append(valid, item)
		}
	}
	content, err := json.Marshal(valid)
	if err != nil {
		return data
	}
	row["content"] = content
	merged, err := json.Marshal(row)
	if err != nil {
		return data
	}
	return string(merged)
}

// Usage reads session_v2's cumulative accounting and prices the messages
// OpenCode recorded no cost for.
func (s *opencodeV2Source) Usage(ctx context.Context) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if s == nil || s.db == nil {
		return Usage{}, fmt.Errorf("%w: opencode source is not open", ErrNoTranscript)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return opencodeSessionUsage(ctx, s.db, "session_v2", s.sessionID, &s.tally, s.tally.foldV2)
}

type opencodeV2Data struct {
	Text string `json:"text"`
	Time struct {
		Completed int64 `json:"completed"`
	} `json:"time"`
	// Outcome is how the turn of an idle row ended.
	Outcome string            `json:"outcome"`
	Error   json.RawMessage   `json:"error"`
	Content []json.RawMessage `json:"content"`
	Files   []json.RawMessage `json:"files"`
}

type opencodeV2Content struct {
	Type  string             `json:"type"`
	Text  string             `json:"text"`
	Name  string             `json:"name"`
	State *opencodeV2ToolRun `json:"state"`
}

type opencodeV2ToolRun struct {
	Status  string          `json:"status"`
	Input   json.RawMessage `json:"input"`
	Content json.RawMessage `json:"content"`
	Output  json.RawMessage `json:"output"`
	Error   json.RawMessage `json:"error"`
}

// opencodeV2Messages normalizes one session_message row. done is false for an
// assistant row that is still streaming.
func opencodeV2Messages(id, typ, data string, at time.Time) (msgs []model.Message, done bool) {
	var d opencodeV2Data
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return nil, true
	}
	key := func(i int, kind model.MessageKind) string {
		return fmt.Sprintf("opencode:%s:%d:%s", id, i, kind)
	}
	switch typ {
	case "user":
		text := opencodeV2UserText(d.Text, d.Files)
		if strings.TrimSpace(text) == "" {
			return nil, true
		}
		return []model.Message{newOpenCodeMessage(model.RoleUser, model.KindText, text, "", key(0, model.KindText), at)}, true
	case "compaction":
		return []model.Message{statusMessage(model.RoleSystem, msgContextCompacted, key(0, model.KindStatus), at)}, true
	case "assistant":
		failed := !isJSONNull(d.Error)
		if d.Time.Completed == 0 && !failed {
			return nil, false
		}
		for i, raw := range d.Content {
			var c opencodeV2Content
			if err := json.Unmarshal(raw, &c); err != nil {
				continue
			}
			switch c.Type {
			case "text":
				if strings.TrimSpace(c.Text) != "" {
					msgs = append(msgs, newOpenCodeMessage(model.RoleAssistant, model.KindText, c.Text, "", key(i, model.KindText), at))
				}
			case "reasoning":
				if strings.TrimSpace(c.Text) != "" {
					msgs = append(msgs, newOpenCodeMessage(model.RoleAssistant, model.KindThinking, c.Text, "", key(i, model.KindThinking), at))
				}
			case "tool":
				msgs = append(msgs, opencodeV2ToolMessages(c, func(kind model.MessageKind) string { return key(i, kind) }, at)...)
			case "file", "image":
				if placeholder, ok := imageBlockPlaceholder(raw); ok {
					msgs = append(msgs, newOpenCodeMessage(model.RoleAssistant, model.KindText, placeholder, "", key(i, model.KindText), at))
				}
			}
		}
		return append(msgs, opencodeErrorMessages(d.Error, key(len(d.Content), model.KindError), at)...), true
	case "idle":
		// The end of a turn. One the provider refused before any reply
		// (an expired sign-in, a model the account does not offer) has its
		// error here and nowhere else.
		if d.Outcome != opencodeFailed {
			return nil, true
		}
		return opencodeErrorMessages(d.Error, key(0, model.KindError), at), true
	default:
		// system and synthetic rows are instructions OpenCode injects, and
		// agent-switched/model-switched are bookkeeping.
		return nil, true
	}
}

// opencodeFailed is the outcome of an idle row whose turn ended in an error;
// the others are "succeeded" and "interrupted".
const opencodeFailed = "failed"

// opencodeErrorMessages is the error of a turn as a conversation message, none
// for a turn that was aborted.
func opencodeErrorMessages(raw json.RawMessage, key string, at time.Time) []model.Message {
	text := opencodeTurnError(raw)
	if text == "" {
		return nil
	}
	reason := ""
	if opencodeUsageLimit(raw) {
		reason = model.ErrorUsageLimit
	}
	return []model.Message{newOpenCodeMessage(model.RoleSystem, model.KindError, text, reason, key, at)}
}

// opencodeTurnError is the text of a turn's error, "" when there is none or
// the turn was aborted.
func opencodeTurnError(raw json.RawMessage) string {
	if opencodeErrorType(raw) == "aborted" {
		return ""
	}
	return opencodeErrorText(raw)
}

// opencodeV2UserText appends the placeholders of a user message's inline image
// files to its text.
func opencodeV2UserText(text string, files []json.RawMessage) string {
	var placeholders []string
	for _, raw := range files {
		if placeholder, ok := imageBlockPlaceholder(raw); ok {
			placeholders = append(placeholders, placeholder)
		}
	}
	if len(placeholders) == 0 {
		return text
	}
	joined := strings.Join(placeholders, "\n")
	if strings.TrimSpace(text) == "" {
		return joined
	}
	if strings.HasSuffix(text, "\n") {
		return text + joined
	}
	return text + "\n\n" + joined
}

func opencodeV2ToolMessages(c opencodeV2Content, key func(model.MessageKind) string, at time.Time) []model.Message {
	name := strings.TrimSpace(c.Name)
	if name == "" || c.State == nil {
		return nil
	}
	inputRaw := c.State.Input
	if replaced, changed := replaceImageBlocksJSON(inputRaw); changed {
		inputRaw = replaced
	}
	input := compactJSON(inputRaw)
	if input == "" {
		input = "{}"
	}
	out := []model.Message{newOpenCodeMessage(model.RoleAssistant, model.KindToolUse, input, name, key(model.KindToolUse), at)}
	switch c.State.Status {
	case "error":
		text := opencodeErrorText(c.State.Error)
		if text == "" {
			text = "tool failed"
		}
		out = append(out, newOpenCodeMessage(model.RoleTool, model.KindError, text, name, key(model.KindError), at))
	case "completed":
		text := jsonText(c.State.Content)
		if text == "" {
			text = jsonText(c.State.Output)
		}
		if text != "" {
			out = append(out, newOpenCodeMessage(model.RoleTool, model.KindToolResult, text, name, key(model.KindToolResult), at))
		}
	}
	return out
}

func opencodeErrorType(raw json.RawMessage) string {
	var e struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Type
}

// opencodeUsageLimit reports an error about a used-up plan: OpenCode Go's, the
// ChatGPT plan's or the free models'. A provider's rate limit
// ("provider.rate-limit"), which OpenCode waits out, and a balance that ran
// out ("provider.quota") are not.
func opencodeUsageLimit(raw json.RawMessage) bool {
	switch opencodeErrorType(raw) {
	case "provider.go-limit", "provider.chatgpt-limit", "provider.free-limit":
		return true
	case "provider.rate-limit":
		return false
	}
	return strings.Contains(strings.ToLower(opencodeErrorText(raw)), "usage limit reached")
}

func opencodeErrorText(raw json.RawMessage) string {
	if isJSONNull(raw) {
		return ""
	}
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Message != "" {
		return e.Message
	}
	return jsonText(raw)
}

// FindOpenCodeSessionByPrompt finds the OpenCode session a run started when
// its id was never recorded (herdr does not report OpenCode session ids). It
// looks in session_v2 for top-level sessions in dir created within
// [from, until] (until zero means open-ended) whose first user message
// contains prompt, and returns the earliest.
func FindOpenCodeSessionByPrompt(homeDir, dir, prompt string, from, until time.Time) (string, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("%w: not enough to find an opencode session", ErrNoTranscript)
	}
	path, err := DetectOpenCodeDB(homeDir, dir, "")
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("%w: resolve opencode database path: %v", ErrNoTranscript, err)
	}
	db, err := openLogDB(abs)
	if err != nil {
		return "", fmt.Errorf("%w: open opencode database: %v", ErrNoTranscript, err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), maxLogQuery)
	defer cancel()
	if v2, err := opencodeHasV2(ctx, db, ""); err != nil || !v2 {
		return "", fmt.Errorf("%w: opencode database has no session_v2 table", ErrNoTranscript)
	}
	hi := int64(1<<62 - 1)
	if !until.IsZero() {
		hi = until.UnixMilli()
	}
	rows, err := db.QueryContext(ctx, `
		SELECT s.id, (SELECT m.data FROM session_message m
		              WHERE m.session_id = s.id AND m.type = 'user'
		              ORDER BY m.seq LIMIT 1)
		FROM session_v2 s
		WHERE s.directory = ? AND s.parent_id IS NULL
		  AND s.time_created BETWEEN ? AND ?
		ORDER BY s.time_created`, filepath.Clean(dir), from.Add(-30*time.Second).UnixMilli(), hi)
	if err != nil {
		return "", fmt.Errorf("transcript: query opencode sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var data sql.NullString
		if err := rows.Scan(&id, &data); err != nil {
			return "", fmt.Errorf("transcript: scan opencode session: %w", err)
		}
		var first opencodeV2Data
		if data.Valid && json.Unmarshal([]byte(data.String), &first) == nil && strings.Contains(first.Text, prompt) {
			return id, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("transcript: read opencode sessions: %w", err)
	}
	return "", fmt.Errorf("%w: no opencode session in %s starts with this brief", ErrNoTranscript, dir)
}
