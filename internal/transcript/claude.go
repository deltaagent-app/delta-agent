package transcript

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

const (
	// maxClaudeReadBytes caps one Read so a large transcript cannot stall the
	// orchestrator or allocate without bound.
	maxClaudeReadBytes = 8 << 20
)

type claudeAdapter struct {
	home   string
	prices *pricing.Catalog
}

func (a *claudeAdapter) Kind() string { return AgentClaude }

func (a *claudeAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var (
		path string
		err  error
	)
	if dir := strings.TrimSpace(ref.ConfigDir); dir != "" {
		path, err = DetectClaudeLogIn(dir, ref.RepoPath, ref.AgentSessionID)
	} else {
		path, err = DetectClaudeLog(a.home, ref.RepoPath, ref.AgentSessionID)
	}
	if err != nil {
		return nil, err
	}
	return &claudeSource{path: path, usage: newClaudeUsageTally(a.prices, ref.PricingProvider, ref.Since, time.Time{})}, nil
}

type claudeSource struct {
	path string

	// mu guards usage. Usage scans the logs on its own offsets, independent
	// of the Read cursor, which may start mid-file after a restart.
	mu    sync.Mutex
	usage claudeUsageTally

	// bg follows background shells, monitors and async subagents as Read
	// consumes records. Read is only called from one goroutine at a time.
	bg claudeBackground
	// behind is set when the last Read stopped at maxClaudeReadBytes with
	// complete records still unread.
	behind atomic.Bool
}

// Background returns the jobs the agent has running as of the records Read
// has consumed.
func (s *claudeSource) Background() []model.BackgroundJob {
	return s.bg.jobs(time.Now())
}

// Behind reports whether the last Read left records for the next one.
func (s *claudeSource) Behind() bool { return s.behind.Load() }

func (s *claudeSource) Close() error { return nil }

// Read tails the JSONL file from c.Offset. It only consumes complete lines, so
// a partially flushed record is re-read once the writer finishes it.
func (s *claudeSource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	if s == nil || s.path == "" {
		return nil, c, fmt.Errorf("%w: claude log path is empty", ErrNoTranscript)
	}

	f, err := homefs.Open(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, c, fmt.Errorf("%w: claude log %s does not exist", ErrNoTranscript, s.path)
		}
		return nil, c, fmt.Errorf("transcript: open claude log: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, c, fmt.Errorf("transcript: stat claude log: %w", err)
	}

	next := Cursor{Path: s.path, Offset: c.Offset}
	if next.Offset < 0 {
		next.Offset = 0
	}

	// A shrinking file means the log was truncated or replaced. Start over and
	// tell the reader why messages may repeat.
	if info.Size() < next.Offset {
		key := fmt.Sprintf("status:rotation:%d-%d", next.Offset, info.Size())
		s.bg.resetAll()
		// The tracker starts over too: it knows nothing until the new log
		// has been read.
		s.behind.Store(info.Size() > 0)
		return []model.Message{
			statusMessage(model.RoleSystem, msgTranscriptRotated, key, time.Now()),
		}, Cursor{Path: s.path, Offset: 0}, nil
	}
	if next.Offset == info.Size() {
		s.behind.Store(false)
		return nil, next, nil
	}

	if _, err := f.Seek(next.Offset, io.SeekStart); err != nil {
		return nil, c, fmt.Errorf("transcript: seek claude log: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeReadBytes))
	if err != nil {
		return nil, c, fmt.Errorf("transcript: read claude log: %w", err)
	}
	// The cap cut this read short: the rest waits for the next one.
	s.behind.Store(next.Offset+int64(len(data)) < info.Size())

	lastNewline := bytes.LastIndexByte(data, '\n')
	if lastNewline < 0 {
		if next.Offset+int64(len(data)) >= info.Size() {
			// Only a partial trailing line is present; leave it for next time.
			return nil, next, nil
		}
		return nil, c, fmt.Errorf("transcript: record at offset %d exceeds the %d-byte read limit", next.Offset, maxClaudeReadBytes)
	}

	complete := data[:lastNewline+1]
	fallback := info.ModTime()
	if fallback.IsZero() {
		fallback = time.Now()
	}

	var out []model.Message
	for _, line := range bytes.Split(complete[:len(complete)-1], []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		out = append(out, parseClaudeLine(line, fallback)...)
		s.bg.observe(line, fallback)
	}

	next.Offset += int64(len(complete))
	return out, next, nil
}

// Usage returns the session's token totals: every API call of the main log
// and its subagent logs, counted once, raised to Claude Code's own cost-state
// totals where it has written them. The cost is the newest cost-state
// record's plus the list price of the calls made after it, or the list price
// of every call before Claude Code has written one. Each call scans only what
// was appended since the previous one. A session without usage records
// returns the zero value.
func (s *claudeSource) Usage(ctx context.Context) (Usage, error) {
	u, _, err := s.ExitUsage(ctx)
	return u, err
}

// ExitUsage returns Usage and whether Claude Code has appended its cost-state
// record, which it writes as it exits, after the session's last API call.
func (s *claudeSource) ExitUsage(ctx context.Context) (Usage, bool, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, false, err
	}
	if s == nil || s.path == "" {
		return Usage{}, false, fmt.Errorf("%w: claude log path is empty", ErrNoTranscript)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage.update(ctx, s.path)
}

// DetectClaudeLog resolves the JSONL file for a Claude session in the default
// ~/.claude directory below homeDir.
func DetectClaudeLog(homeDir, repoPath, sessionID string) (string, error) {
	home, err := resolveHome(homeDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve home directory: %v", ErrNoTranscript, err)
	}
	return DetectClaudeLogIn(filepath.Join(home, ".claude"), repoPath, sessionID)
}

// DetectClaudeLogIn resolves the JSONL file for a Claude session inside an
// explicit config directory (CLAUDE_CONFIG_DIR). It first tries the
// deterministic project slug derived from repoPath, then scans the project
// directories for a unique <session-id>.jsonl match.
func DetectClaudeLogIn(configDir, repoPath, sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("%w: claude session id is empty", ErrNoTranscript)
	}
	if sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\`) {
		return "", fmt.Errorf("%w: invalid claude session id %q", ErrNoTranscript, sessionID)
	}

	configDir = strings.TrimSpace(configDir)
	if configDir == "" {
		return "", fmt.Errorf("%w: claude config directory is empty", ErrNoTranscript)
	}
	projects := filepath.Join(configDir, "projects")

	if slug := claudeProjectSlug(repoPath); slug != "" {
		direct := filepath.Join(projects, slug, sessionID+".jsonl")
		if isRegularFile(direct) {
			return direct, nil
		}
	}

	// Glob for <projects>/*/<session-id>.jsonl without interpreting glob
	// metacharacters in the session id. IDs are normally UUIDs, but treat them
	// as opaque strings.
	entries, err := homefs.ReadDir(projects)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: no claude project directory for session %q", ErrNoTranscript, sessionID)
		}
		return "", fmt.Errorf("transcript: scan claude projects: %w", err)
	}
	var matches []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(projects, entry.Name(), sessionID+".jsonl")
		if isRegularFile(candidate) {
			matches = append(matches, candidate)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("%w: no claude log for session %q", ErrNoTranscript, sessionID)
	default:
		return "", fmt.Errorf("%w: %d claude logs match session %q", ErrNoTranscript, len(matches), sessionID)
	}
}

// claudeProjectSlug mirrors Claude Code's project directory naming: the
// absolute checkout path with every slash replaced by a dash.
func claudeProjectSlug(repoPath string) string {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
	}
	p = filepath.ToSlash(filepath.Clean(p))
	p = strings.TrimRight(p, "/")
	if p == "" {
		p = "/"
	}
	return strings.ReplaceAll(p, "/", "-")
}

type claudeRecord struct {
	Type      string `json:"type"`
	UUID      string `json:"uuid"`
	Timestamp string `json:"timestamp"`
	IsMeta    bool   `json:"isMeta"`
	// IsCompactSummary marks the summary Claude Code writes as a user record
	// when it compacts the context.
	IsCompactSummary bool            `json:"isCompactSummary"`
	Message          json.RawMessage `json:"message"`

	// Claude Code writes an API error as an assistant record of its own with
	// these fields beside the message.
	IsAPIError     bool   `json:"isApiErrorMessage"`
	Error          string `json:"error"`
	APIError       string `json:"apiError"`
	APIErrorParams struct {
		RateLimit struct {
			Status string `json:"status"`
		} `json:"rate_limit_info"`
	} `json:"apiErrorParams"`
}

// claudeLimitText is how Claude Code words a plan limit in an error record of
// a version that names no reason: "You've hit your 5-hour limit · resets 4:30pm".
var claudeLimitText = regexp.MustCompile(`(?i)^you['’]ve hit your .{0,40}\blimit\b`)

// hitsUsageLimit reports an error record about a used-up plan, given its text.
// A rate limit of the API, which passes by itself, is a "rate_limit" too.
func (r claudeRecord) hitsUsageLimit(text string) bool {
	if r.Type != "assistant" || !r.IsAPIError || r.Error != "rate_limit" {
		return false
	}
	return r.APIError == "usage_limit_reached" || r.APIErrorParams.RateLimit.Status == "rejected" ||
		claudeLimitText.MatchString(strings.TrimSpace(text))
}

type claudeMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func parseClaudeLine(line []byte, fallback time.Time) []model.Message {
	var rec claudeRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return nil
	}
	// Whitelist only real conversation records. Everything else (attachments,
	// API bookkeeping, mode changes, titles, system notes) is noise.
	if rec.Type != "user" && rec.Type != "assistant" {
		return nil
	}
	// Meta user records are text Claude Code injects itself (an expanded
	// skill, a local-command caveat), not something the human typed.
	if rec.IsMeta && rec.Type == "user" {
		return nil
	}
	if len(bytes.TrimSpace(rec.Message)) == 0 || bytes.Equal(bytes.TrimSpace(rec.Message), []byte("null")) {
		return nil
	}

	var msg claudeMessage
	if err := json.Unmarshal(rec.Message, &msg); err != nil {
		return nil
	}

	at := fallback
	if rec.Timestamp != "" {
		if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
			at = ts
		}
	}
	if rec.IsCompactSummary {
		key := rec.UUID
		if key == "" {
			key = shortHash(line)
		}
		return []model.Message{statusMessage(model.RoleSystem, msgContextCompacted, key+":compact", at)}
	}

	keyBase := rec.UUID
	if keyBase == "" {
		keyBase = shortHash(line)
	}

	content := bytes.TrimSpace(msg.Content)
	if len(content) == 0 || bytes.Equal(content, []byte("null")) {
		return nil
	}

	// Some records store a plain string instead of an array of blocks.
	if content[0] == '"' {
		var text string
		if err := json.Unmarshal(content, &text); err != nil || text == "" {
			return nil
		}
		role := model.RoleAssistant
		if rec.Type == "user" {
			role = model.RoleUser
		}
		if rec.hitsUsageLimit(text) {
			return []model.Message{newClaudeMessage(model.RoleSystem, model.KindError, text, model.ErrorUsageLimit, keyBase+":0", at)}
		}
		return []model.Message{newClaudeMessage(role, model.KindText, text, "", keyBase+":0", at)}
	}

	if content[0] != '[' {
		return nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(content, &blocks); err != nil {
		return nil
	}

	out := make([]model.Message, 0, len(blocks))
	for i, raw := range blocks {
		if m, ok := parseClaudeBlock(rec.Type, raw, keyBase, i, at); ok {
			if m.Kind == model.KindText && rec.hitsUsageLimit(m.Content) {
				m.Role, m.Kind, m.ToolName = model.RoleSystem, model.KindError, model.ErrorUsageLimit
			}
			out = append(out, m)
		}
	}
	return out
}

func parseClaudeBlock(recordType string, raw json.RawMessage, keyBase string, index int, at time.Time) (model.Message, bool) {
	var block claudeBlock
	if err := json.Unmarshal(raw, &block); err != nil {
		return model.Message{}, false
	}
	// The block index is taken from the original array so SourceKey stays
	// stable even when empty blocks are skipped.
	key := fmt.Sprintf("%s:%d", keyBase, index)

	switch block.Type {
	case "text":
		if block.Text == "" {
			return model.Message{}, false
		}
		role := model.RoleAssistant
		if recordType == "user" {
			role = model.RoleUser
		}
		return newClaudeMessage(role, model.KindText, block.Text, "", key, at), true

	case "thinking":
		if block.Thinking == "" {
			return model.Message{}, false
		}
		return newClaudeMessage(model.RoleAssistant, model.KindThinking, block.Thinking, "", key, at), true

	case "tool_use":
		inputRaw := block.Input
		if replaced, changed := replaceImageBlocksJSON(inputRaw); changed {
			inputRaw = replaced
		}
		input := compactJSON(inputRaw)
		if input == "" {
			input = "{}"
		}
		return newClaudeMessage(model.RoleAssistant, model.KindToolUse, input, block.Name, key, at), true

	case "tool_result":
		content, ok := toolResultContent(block.Content, block.IsError)
		if !ok {
			return model.Message{}, false
		}
		return newClaudeMessage(model.RoleTool, model.KindToolResult, content, "", key, at), true

	case "image":
		placeholder, ok := imageBlockPlaceholder(raw)
		if !ok {
			return model.Message{}, false
		}
		role := model.RoleAssistant
		if recordType == "user" {
			role = model.RoleUser
		}
		return newClaudeMessage(role, model.KindText, placeholder, "", key, at), true
	}
	return model.Message{}, false
}

func newClaudeMessage(role model.MessageRole, kind model.MessageKind, content, toolName, sourceKey string, at time.Time) model.Message {
	// ID, RunID and Seq are assigned by the orchestrator/store; the adapter
	// only supplies content and the stable dedupe key.
	return model.Message{
		Role:      role,
		Kind:      kind,
		Content:   content,
		ToolName:  toolName,
		SourceKey: sourceKey,
		CreatedAt: at,
	}
}

func compactJSON(raw []byte) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return ""
	}
	return buf.String()
}

func toolResultContent(raw json.RawMessage, isError bool) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}

	// Tool results are usually strings, but can be structured content arrays.
	var text string
	if trimmed[0] == '"' && json.Unmarshal(trimmed, &text) == nil {
		if !isError {
			if text == "" {
				return "", false
			}
			return text, true
		}
		encoded, _ := json.Marshal(text)
		return `{"error":true,"content":` + string(encoded) + `}`, true
	}

	payloadRaw := trimmed
	if replaced, changed := replaceImageBlocksJSON(trimmed); changed {
		payloadRaw = replaced
	}
	payload := compactJSON(payloadRaw)
	if payload == "" {
		encoded, _ := json.Marshal(string(trimmed))
		payload = string(encoded)
	}
	if !isError {
		return payload, true
	}
	return `{"error":true,"content":` + payload + `}`, true
}

// maxClaudeHeadLines bounds how far FindClaudeSessionByPrompt reads into a log
// looking for its first typed message.
const maxClaudeHeadLines = 400

// maxHeadBytes bounds what a search for a brief reads of one log: an agent
// can write a line without an end.
const maxHeadBytes = 64 << 20

// FindClaudeSessionByPrompt finds the Claude session a run started when its id
// was never recorded (herdr reports it only through a hook in ~/.claude). It
// scans configDir/projects/<repo slug>/*.jsonl for logs whose first typed user
// message contains prompt and was sent within [from, until] (until zero means
// open-ended), and returns the earliest one. A retry of the same brief starts a
// later session, so "earliest after the run started" picks this run's own.
func FindClaudeSessionByPrompt(configDir, repoPath, prompt string, from, until time.Time) (sessionID, path string, err error) {
	prompt = strings.TrimSpace(prompt)
	slug := claudeProjectSlug(repoPath)
	if prompt == "" || slug == "" || strings.TrimSpace(configDir) == "" {
		return "", "", fmt.Errorf("%w: not enough to find a claude session", ErrNoTranscript)
	}
	dir := filepath.Join(configDir, "projects", slug)
	entries, err := homefs.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("%w: no claude project directory %s", ErrNoTranscript, dir)
		}
		return "", "", fmt.Errorf("transcript: scan %s: %w", dir, err)
	}
	// Clock skew between the platform and the log's timestamps is small; the
	// prompt is always typed after the run row exists.
	from = from.Add(-30 * time.Second)
	var best time.Time
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(from) {
			continue
		}
		candidate := filepath.Join(dir, name)
		text, at, ok := firstClaudeUserText(candidate)
		if !ok || at.Before(from) || (!until.IsZero() && at.After(until)) {
			continue
		}
		if !strings.Contains(text, prompt) {
			continue
		}
		if path == "" || at.Before(best) {
			sessionID, path, best = strings.TrimSuffix(name, ".jsonl"), candidate, at
		}
	}
	if path == "" {
		return "", "", fmt.Errorf("%w: no claude log in %s starts with this brief", ErrNoTranscript, dir)
	}
	return sessionID, path, nil
}

// firstClaudeUserText returns the first typed user message in a Claude log and
// when it was sent.
func firstClaudeUserText(path string) (string, time.Time, bool) {
	f, err := homefs.Open(path)
	if err != nil {
		return "", time.Time{}, false
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxHeadBytes))
	for i := 0; i < maxClaudeHeadLines; i++ {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			for _, m := range parseClaudeLine(line, time.Time{}) {
				if m.Role == model.RoleUser && m.Kind == model.KindText &&
					!strings.HasPrefix(m.Content, "[image: ") {
					return m.Content, m.CreatedAt, !m.CreatedAt.IsZero()
				}
			}
		}
		if err != nil {
			return "", time.Time{}, false
		}
	}
	return "", time.Time{}, false
}
