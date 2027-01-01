package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

type opencodeAdapter struct {
	home   string
	prices *pricing.Catalog
}

func (a *opencodeAdapter) Kind() string { return AgentOpenCode }

func (a *opencodeAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(ref.AgentSessionID) == "" {
		return nil, fmt.Errorf("%w: opencode session id is empty", ErrNoTranscript)
	}

	path, err := DetectOpenCodeDB(a.home, ref.RepoPath, ref.AgentSessionID)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve opencode database path: %v", ErrNoTranscript, err)
	}

	db, err := openOpenCodeDB(ctx, abs)
	if err != nil {
		return nil, err
	}

	v2, err := opencodeHasV2(ctx, db, ref.AgentSessionID)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	tally := opencodeUsageTally{prices: a.prices, contextUntil: ref.ContextUntil}
	tally.context.since = ref.Since
	if v2 {
		return &opencodeV2Source{path: abs, sessionID: ref.AgentSessionID, db: db, tally: tally}, nil
	}

	src := &opencodeSource{path: abs, sessionID: ref.AgentSessionID, db: db, tally: tally}
	if err := src.probe(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return src, nil
}

// openOpenCodeDB opens OpenCode's store read-only over one connection.
func openOpenCodeDB(ctx context.Context, path string) (*sql.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: opencode database path is empty", ErrNoTranscript)
	}
	if !isRegularFile(path) {
		return nil, fmt.Errorf("%w: no opencode database at %s", ErrNoTranscript, path)
	}
	db, err := openLogDB(path)
	if err != nil {
		return nil, fmt.Errorf("%w: open opencode database: %v", ErrNoTranscript, err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

// openLogDB opens an agent's database read-only. In a task's own home the
// agent can put a link where its database was, which SQLite would follow
// (homefs.CheckDB).
func openLogDB(path string) (*sql.DB, error) {
	if err := homefs.CheckDB(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", opencodeDSN(path))
	if err != nil {
		return nil, err
	}
	if err := homefs.SameDB(db, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := noViews(db, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// maxLogQuery bounds a search in an agent's database that no run's end stops.
const maxLogQuery = 10 * time.Second

// noViews refuses a database in a task's own home with a view in the place of
// a table that is read: the agent can write one whose query never ends.
func noViews(db *sql.DB, path string) error {
	if !homefs.Confined(path) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), maxLogQuery)
	defer cancel()
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'view' AND lower(name) IN
		('session', 'message', 'part', 'session_v2', 'session_message', 'session_part', 'conversation_summaries')`).Scan(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%s has a view in the place of a table", path)
	}
	return nil
}

// opencodeDSN opens the store read-only. mode=ro is enforced by SQLite, so a
// bug or malicious fixture cannot mutate the agent's own database.
func opencodeDSN(path string) string {
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: "mode=ro&_pragma=busy_timeout(2000)",
	}
	return u.String()
}

type opencodeSource struct {
	path      string
	sessionID string
	db        *sql.DB

	// mu serialises reads and guards the dedupe set and the usage tally. The
	// orchestrator has one tailer per source, but usage and reads may be
	// requested separately.
	mu    sync.Mutex
	seen  map[string]struct{}
	tally opencodeUsageTally
}

func (s *opencodeSource) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *opencodeSource) probe(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('session', 'message', 'part')`)
	if err != nil {
		return fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
	}
	defer rows.Close()

	found := make(map[string]bool, 3)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
		}
		found[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: opencode schema probe: %v", ErrNoTranscript, err)
	}
	for _, table := range []string{"session", "message", "part"} {
		if !found[table] {
			return fmt.Errorf("%w: opencode database has no %s table", ErrNoTranscript, table)
		}
	}
	return nil
}

// Read queries messages and parts after the cursor. Cursor.Offset is the
// time_created (unix millis) of the last message seen. The boundary timestamp
// is re-read so parts appended to the newest message are not lost; duplicate
// source keys are dropped here and by the store's unique(run_id, source_key).
func (s *opencodeSource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	if s == nil || s.db == nil {
		return nil, c, fmt.Errorf("%w: opencode source is not open", ErrNoTranscript)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	since := c.Offset
	if since < 0 {
		since = 0
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.time_created, m.data, p.id, p.time_created, p.data
		FROM message m
		JOIN part p ON p.message_id = m.id
		WHERE m.session_id = ? AND m.time_created >= ?
		ORDER BY m.time_created, m.id, p.time_created, p.id`,
		s.sessionID, since)
	if err != nil {
		return nil, c, fmt.Errorf("transcript: query opencode messages: %w", err)
	}
	defer rows.Close()

	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}

	lastTime := since
	var out []model.Message
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, c, err
		}

		var (
			messageID   string
			messageTime int64
			messageData string
			partID      string
			partTime    int64
			partData    string
		)
		if err := rows.Scan(&messageID, &messageTime, &messageData, &partID, &partTime, &partData); err != nil {
			return nil, c, fmt.Errorf("transcript: scan opencode row: %w", err)
		}
		if messageTime > lastTime {
			lastTime = messageTime
		}

		role := opencodeMessageRole(messageData)
		at := time.UnixMilli(messageTime).UTC()
		if partTime > 0 {
			at = time.UnixMilli(partTime).UTC()
		}
		for _, msg := range opencodeMessages(partID, partData, role, at) {
			if msg.SourceKey == "" {
				continue
			}
			if _, ok := s.seen[msg.SourceKey]; ok {
				continue
			}
			s.seen[msg.SourceKey] = struct{}{}
			out = append(out, msg)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, c, fmt.Errorf("transcript: read opencode rows: %w", err)
	}

	return out, Cursor{Path: s.path, Offset: lastTime}, nil
}

// Usage reads the session row's cumulative accounting and prices the
// messages OpenCode recorded no cost for. A missing session row is not an
// error: the caller may have opened the database before OpenCode persisted
// its first turn.
func (s *opencodeSource) Usage(ctx context.Context) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if s == nil || s.db == nil {
		return Usage{}, fmt.Errorf("%w: opencode source is not open", ErrNoTranscript)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return opencodeSessionUsage(ctx, s.db, "session", s.sessionID, &s.tally, s.tally.foldLegacy)
}

// opencodeSessionUsage reads a session row of table (session or session_v2)
// and returns its totals with their cost: what OpenCode reported plus the
// tally's price of what it reported at zero. fold brings the tally up to
// date first.
func opencodeSessionUsage(ctx context.Context, db *sql.DB, table, sessionID string, tally *opencodeUsageTally,
	fold func(context.Context, *sql.DB, string) error) (Usage, error) {
	var (
		cost       float64
		input      int64
		output     int64
		reasoning  int64
		cacheRead  int64
		cacheWrite int64
		model      sql.NullString
	)
	err := db.QueryRowContext(ctx, `
		SELECT cost, tokens_input, tokens_output, tokens_reasoning,
		       tokens_cache_read, tokens_cache_write, model
		FROM `+table+` WHERE id = ?`, sessionID).
		Scan(&cost, &input, &output, &reasoning, &cacheRead, &cacheWrite, &model)
	if errors.Is(err, sql.ErrNoRows) {
		return Usage{}, nil
	}
	if err != nil {
		return Usage{}, fmt.Errorf("transcript: read opencode usage: %w", err)
	}
	if err := fold(ctx, db, sessionID); err != nil {
		return Usage{}, err
	}
	provider, id := opencodeModelRef(model.String)
	total := pricing.Tokens{Input: input, Output: output, Reasoning: reasoning, CacheRead: cacheRead, CacheWrite: cacheWrite}
	return Usage{
		Input:      input,
		Output:     output,
		Reasoning:  reasoning,
		CacheRead:  cacheRead,
		CacheWrite: cacheWrite,
		CostUSD:    tally.cost(cost, total, provider, id),
		Model:      opencodeModelName(model.String),
		Context:    tally.context.result(),
	}, nil
}

// DetectOpenCodeDB finds OpenCode's read-only SQLite database. OpenCode keeps
// one global store rather than a per-checkout file, so repoPath and sessionID
// are accepted for symmetry with the other detectors but do not select a path.
func DetectOpenCodeDB(homeDir, repoPath, sessionID string) (string, error) {
	_ = repoPath
	_ = sessionID

	home, err := resolveHome(homeDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve home directory: %v", ErrNoTranscript, err)
	}

	var candidates []string
	// Respect XDG only when the caller did not provide an explicit home, so a
	// fake home in tests is never mixed with the process environment.
	if strings.TrimSpace(homeDir) == "" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			candidates = append(candidates, filepath.Join(xdg, "opencode", "opencode.db"))
		}
	}
	candidates = append(candidates,
		filepath.Join(home, ".local", "share", "opencode", "opencode.db"),
		filepath.Join(home, ".opencode", "opencode.db"),
	)

	for _, candidate := range candidates {
		if isRegularFile(candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: no opencode database under %s", ErrNoTranscript, home)
}

type opencodeMessageData struct {
	Role string `json:"role"`
}

type opencodePartData struct {
	Type   string             `json:"type"`
	Text   string             `json:"text"`
	Tool   string             `json:"tool"`
	Name   string             `json:"name"`
	CallID string             `json:"callID"`
	Input  json.RawMessage    `json:"input"`
	Output json.RawMessage    `json:"output"`
	Diff   string             `json:"diff"`
	Patch  string             `json:"patch"`
	State  *opencodeToolState `json:"state"`
}

type opencodeToolState struct {
	Status      string            `json:"status"`
	Input       json.RawMessage   `json:"input"`
	Output      json.RawMessage   `json:"output"`
	Error       json.RawMessage   `json:"error"`
	Attachments []json.RawMessage `json:"attachments"`
}

func opencodeMessageRole(data string) model.MessageRole {
	var msg opencodeMessageData
	if err := json.Unmarshal([]byte(data), &msg); err != nil {
		return model.RoleAssistant
	}
	switch msg.Role {
	case "user":
		return model.RoleUser
	case "assistant":
		return model.RoleAssistant
	case "tool":
		return model.RoleTool
	case "system":
		return model.RoleSystem
	default:
		return model.RoleAssistant
	}
}

func opencodeMessages(partID, data string, role model.MessageRole, at time.Time) []model.Message {
	var part opencodePartData
	if err := json.Unmarshal([]byte(data), &part); err != nil {
		return nil
	}
	keyBase := strings.TrimSpace(partID)
	if keyBase == "" {
		keyBase = "h-" + shortHash([]byte(data))
	}

	switch part.Type {
	case "text":
		if part.Text == "" {
			return nil
		}
		return []model.Message{newOpenCodeMessage(role, model.KindText, part.Text, "", opencodeKey(keyBase, model.KindText), at)}

	case "reasoning":
		if part.Text == "" {
			return nil
		}
		return []model.Message{newOpenCodeMessage(model.RoleAssistant, model.KindThinking, part.Text, "", opencodeKey(keyBase, model.KindThinking), at)}

	case "tool":
		return opencodeToolMessages(keyBase, part, at)

	case "file", "image":
		placeholder, ok := imageBlockPlaceholder([]byte(data))
		if !ok {
			return nil
		}
		return []model.Message{newOpenCodeMessage(role, model.KindText, placeholder, "", opencodeKey(keyBase, model.KindText), at)}

	case "patch":
		diff := part.Diff
		if diff == "" {
			diff = part.Patch
		}
		if diff == "" {
			return nil
		}
		return []model.Message{newOpenCodeMessage(model.RoleAssistant, model.KindDiff, diff, "", opencodeKey(keyBase, model.KindDiff), at)}

	default:
		// step-start, step-finish, snapshot, file and unknown part types carry
		// no conversation content.
		return nil
	}
}

func opencodeToolMessages(keyBase string, part opencodePartData, at time.Time) []model.Message {
	name := strings.TrimSpace(part.Tool)
	if name == "" {
		name = strings.TrimSpace(part.Name)
	}

	out := make([]model.Message, 0, 2)
	if name != "" {
		input := part.Input
		if part.State != nil && len(part.State.Input) > 0 && !isJSONNull(part.State.Input) {
			input = part.State.Input
		}
		if replaced, changed := replaceImageBlocksJSON(input); changed {
			input = replaced
		}
		content := compactJSON(input)
		if content == "" {
			content = "{}"
		}
		out = append(out, newOpenCodeMessage(model.RoleAssistant, model.KindToolUse, content, name, opencodeKey(keyBase, model.KindToolUse), at))
	}

	if part.State != nil && part.State.Status == "error" {
		text := jsonText(part.State.Error)
		if text == "" {
			text = opencodeResultText(part.State, part.Output)
		}
		if text == "" {
			text = "tool failed"
		}
		out = append(out, newOpenCodeMessage(model.RoleTool, model.KindError, text, name, opencodeKey(keyBase, model.KindError), at))
		return out
	}

	if text := opencodeWithAttachments(opencodeResultText(part.State, part.Output), part.State); text != "" {
		out = append(out, newOpenCodeMessage(model.RoleTool, model.KindToolResult, text, name, opencodeKey(keyBase, model.KindToolResult), at))
	}
	return out
}

// opencodeWithAttachments appends the placeholders of image attachments to a
// tool result's text.
func opencodeWithAttachments(text string, state *opencodeToolState) string {
	if state == nil || len(state.Attachments) == 0 {
		return text
	}
	var placeholders []string
	for _, raw := range state.Attachments {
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
	return text + "\n" + joined
}

func opencodeResultText(state *opencodeToolState, fallback json.RawMessage) string {
	if state != nil {
		if text := jsonText(state.Output); text != "" {
			return text
		}
	}
	return jsonText(fallback)
}

func jsonText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}

	var text string
	if strings.HasPrefix(trimmed, `"`) {
		if json.Unmarshal(raw, &text) == nil {
			return text
		}
		return ""
	}
	if strings.HasPrefix(trimmed, "[") {
		var parts []json.RawMessage
		if err := json.Unmarshal(raw, &parts); err == nil {
			var b strings.Builder
			for _, part := range parts {
				text, ok := contentBlockText(part)
				if !ok || text == "" {
					continue
				}
				if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
					b.WriteByte('\n')
				}
				b.WriteString(text)
			}
			return b.String()
		}
	}
	if placeholder, ok := imageBlockPlaceholder(raw); ok {
		return placeholder
	}
	if replaced, changed := replaceImageBlocksJSON(raw); changed {
		return compactJSON(replaced)
	}
	return compactJSON(raw)
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || strings.EqualFold(strings.TrimSpace(string(raw)), "null")
}

func opencodeKey(partID string, kind model.MessageKind) string {
	if partID == "" {
		return ""
	}
	return "opencode:" + partID + ":" + string(kind)
}

func newOpenCodeMessage(role model.MessageRole, kind model.MessageKind, content, toolName, sourceKey string, at time.Time) model.Message {
	return model.Message{
		Role:      role,
		Kind:      kind,
		Content:   content,
		ToolName:  toolName,
		SourceKey: sourceKey,
		CreatedAt: at,
	}
}

// opencodeModelName turns the session.model JSON into a display string,
// "<provider>/<model>".
func opencodeModelName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if provider, id := opencodeModelRef(raw); id != "" {
		if provider != "" {
			return provider + "/" + id
		}
		return id
	}

	var plain string
	if err := json.Unmarshal([]byte(raw), &plain); err == nil {
		return plain
	}
	return raw
}
