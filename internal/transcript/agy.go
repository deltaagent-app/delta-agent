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
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

const (
	// maxAgyReadBytes caps one transcript read, like the other JSONL sources.
	maxAgyReadBytes = 8 << 20

	// maxAgyHeadLines bounds how far agy discovery and session matching read
	// into a conversation looking for its first typed user message.
	maxAgyHeadLines = 400

	// maxAgyHeadLineBytes bounds one record in that scan.
	maxAgyHeadLineBytes = 4 << 20
)

type agyAdapter struct {
	home   string
	prices *pricing.Catalog
}

func (a *agyAdapter) Kind() string { return AgentAgy }

func (a *agyAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := DetectAgyLog(a.home, ref.RepoPath, ref.AgentSessionID)
	if err != nil {
		return nil, err
	}
	tally := agyUsageTally{
		prices:       a.prices,
		context:      contextTally{since: ref.Since},
		contextUntil: ref.ContextUntil,
	}
	return &agySource{path: path, tally: tally}, nil
}

// AgyDir is the folder Antigravity CLI keeps its state in for an agent whose
// home is homeDir: <home>/.gemini/antigravity-cli.
func AgyDir(homeDir string) (string, error) {
	home, err := resolveHome(homeDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "antigravity-cli"), nil
}

// DetectAgyLog finds the Antigravity CLI transcript of conversation
// sessionID under <home>/.gemini/antigravity-cli/brain/<sessionID>. The full
// transcript is preferred: transcript.jsonl truncates long content and
// stringifies tool arguments.
func DetectAgyLog(homeDir, repoPath, sessionID string) (string, error) {
	_ = repoPath // Conversations are global; their workspace is recorded in metadata.

	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("%w: agy session id is empty", ErrNoTranscript)
	}
	if sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\`) {
		return "", fmt.Errorf("%w: invalid agy session id %q", ErrNoTranscript, sessionID)
	}

	base, err := AgyDir(homeDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve home directory: %v", ErrNoTranscript, err)
	}
	logs := filepath.Join(base, "brain", sessionID, ".system_generated", "logs")
	for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		path := filepath.Join(logs, name)
		if isRegularFile(path) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w: no agy log for session %q", ErrNoTranscript, sessionID)
}

// FindAgySessionByPrompt finds the Antigravity CLI conversation a run started
// when its id was never recorded (the built-in terminal host has no hook
// reporting it). It scans the conversation folders under
// <home>/.gemini/antigravity-cli/brain for one whose first typed user message
// contains prompt and was recorded within [from, until] (until zero means
// open-ended), in the checkout repoPath when the conversation's workspace is
// known. It returns the earliest match, since a retry of the same brief starts
// a later conversation.
func FindAgySessionByPrompt(homeDir, repoPath, prompt string, from, until time.Time) (sessionID, path string, err error) {
	prompt = strings.TrimSpace(prompt)
	repoPath = filepath.Clean(strings.TrimSpace(repoPath))
	if prompt == "" || repoPath == "" || repoPath == "." {
		return "", "", fmt.Errorf("%w: not enough to find an agy session", ErrNoTranscript)
	}
	base, err := AgyDir(homeDir)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve home directory: %v", ErrNoTranscript, err)
	}
	brain := filepath.Join(base, "brain")
	entries, err := homefs.ReadDir(brain)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("%w: no agy conversations directory", ErrNoTranscript)
		}
		return "", "", fmt.Errorf("transcript: scan agy conversations: %w", err)
	}

	// The platform's clock may differ slightly from the log's timestamps; the
	// prompt is always typed after the run row exists.
	if !from.IsZero() {
		from = from.Add(-30 * time.Second)
	}
	var best time.Time
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
			continue
		}
		logs := filepath.Join(brain, id, ".system_generated", "logs")
		candidate := filepath.Join(logs, "transcript_full.jsonl")
		if !isRegularFile(candidate) {
			candidate = filepath.Join(logs, "transcript.jsonl")
			if !isRegularFile(candidate) {
				continue
			}
		}
		info, err := homefs.Stat(candidate)
		if err != nil {
			continue
		}
		if !from.IsZero() && info.ModTime().Before(from) {
			continue
		}
		text, at, ok := agyConversationHead(candidate)
		if !ok {
			continue
		}
		if at.IsZero() {
			at = info.ModTime()
		}
		if !from.IsZero() && at.Before(from) {
			continue
		}
		if !until.IsZero() && at.After(until) {
			continue
		}
		if !strings.Contains(text, prompt) {
			continue
		}
		if ws := agyConversationWorkspace(base, id); ws != "" && ws != repoPath {
			continue
		}
		if path == "" || at.Before(best) {
			sessionID, path, best = id, candidate, at
		}
	}
	if path == "" {
		return "", "", fmt.Errorf("%w: no agy conversation in %s starts with this brief", ErrNoTranscript, repoPath)
	}
	return sessionID, path, nil
}

// agyConversationHead returns the first typed user message of a conversation
// and when it was recorded.
func agyConversationHead(path string) (string, time.Time, bool) {
	f, err := homefs.Open(path)
	if err != nil {
		return "", time.Time{}, false
	}
	defer f.Close()

	r := bufio.NewReaderSize(io.LimitReader(f, maxHeadBytes), 64<<10)
	for i := 0; i < maxAgyHeadLines; i++ {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && len(line) <= maxAgyHeadLineBytes {
			var rec agyRecord
			if json.Unmarshal(line, &rec) == nil && rec.Type == "USER_INPUT" &&
				(rec.Status == "" || rec.Status == "DONE") {
				if text := agyUserText(rec.Content); text != "" {
					return text, parseAgyTime(rec.CreatedAt), true
				}
			}
		}
		if err != nil {
			break
		}
	}
	return "", time.Time{}, false
}

// agyConversationWorkspace returns the checkout path a conversation belongs
// to, from history, cached metadata, the summaries database or last-used
// conversations. Empty means the workspace is unknown.
func agyConversationWorkspace(base, sessionID string) string {
	if ws := agyHistoryWorkspace(filepath.Join(base, "history.jsonl"), sessionID); ws != "" {
		return ws
	}
	if ws := agyMetadataWorkspace(filepath.Join(base, "cache", "conversation_metadata.json"), sessionID); ws != "" {
		return ws
	}
	if ws := agyDBWorkspace(filepath.Join(base, "conversation_summaries.db"), sessionID); ws != "" {
		return ws
	}
	return agyLastConversationWorkspace(filepath.Join(base, "cache", "last_conversations.json"), sessionID)
}

func agyHistoryWorkspace(path, sessionID string) string {
	f, err := homefs.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	scanner.Split(bufio.ScanLines)
	for scanner.Scan() {
		var entry struct {
			Workspace      string `json:"workspace"`
			ConversationID string `json:"conversationId"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) != nil {
			continue
		}
		if strings.TrimSpace(entry.ConversationID) != sessionID {
			continue
		}
		if ws := agyWorkspacePath(entry.Workspace); ws != "" {
			return ws
		}
	}
	return ""
}

func agyMetadataWorkspace(path, sessionID string) string {
	raw, err := homefs.ReadFile(path)
	if err != nil {
		return ""
	}
	var meta struct {
		Conversations map[string]struct {
			Summary struct {
				WorkspaceURIs []string `json:"WorkspaceURIs"`
			} `json:"summary"`
		} `json:"conversations"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	conv, ok := meta.Conversations[sessionID]
	if !ok {
		return ""
	}
	for _, uri := range conv.Summary.WorkspaceURIs {
		if ws := agyWorkspacePath(uri); ws != "" {
			return ws
		}
	}
	return ""
}

func agyDBWorkspace(path, sessionID string) string {
	if !isRegularFile(path) {
		return ""
	}
	db, err := openLogDB(path)
	if err != nil {
		return ""
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), maxLogQuery)
	defer cancel()
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT workspace_uris FROM conversation_summaries WHERE conversation_id = ? LIMIT 1`, sessionID).Scan(&raw); err != nil {
		return ""
	}
	var uris []string
	if json.Unmarshal([]byte(raw), &uris) != nil {
		return ""
	}
	for _, uri := range uris {
		if ws := agyWorkspacePath(uri); ws != "" {
			return ws
		}
	}
	return ""
}

func agyLastConversationWorkspace(path, sessionID string) string {
	raw, err := homefs.ReadFile(path)
	if err != nil {
		return ""
	}
	var last map[string]string
	if json.Unmarshal(raw, &last) != nil {
		return ""
	}
	keys := make([]string, 0, len(last))
	for workspace, id := range last {
		if strings.TrimSpace(id) == sessionID {
			keys = append(keys, workspace)
		}
	}
	sort.Strings(keys)
	for _, workspace := range keys {
		if ws := agyWorkspacePath(workspace); ws != "" {
			return ws
		}
	}
	return ""
}

// agyWorkspacePath turns a workspace entry (a plain path or file:// URI) into
// a clean local path.
func agyWorkspacePath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "file://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		p := u.Path
		if p == "" {
			p = u.Opaque
		}
		if unescaped, err := url.PathUnescape(p); err == nil {
			p = unescaped
		}
		if p == "" {
			return ""
		}
		return filepath.Clean(p)
	}
	if strings.Contains(raw, "://") {
		return ""
	}
	return filepath.Clean(raw)
}

type agySource struct {
	path string

	// mu guards the dedupe set, tool-call pairing state and usage tally.
	mu          sync.Mutex
	seen        map[string]struct{}
	pending     []string
	hasLastStep bool
	lastStep    int
	tally       agyUsageTally

	// bg follows background tasks, schedules and subagents as Read consumes
	// records.
	bg agyBackground

	// behind is set when the last Read stopped at maxAgyReadBytes with
	// complete records still unread.
	behind atomic.Bool

	// denied caches, per subagent, whether its log ends at a denied request
	// (agy_denied.go).
	deniedMu sync.Mutex
	denied   map[string]agyDeniedLog
}

func (s *agySource) Close() error { return nil }

// Background returns the jobs the agent has running as of the records Read
// has consumed, without the subagents that stopped at a denied request.
func (s *agySource) Background() []model.BackgroundJob {
	return s.withoutDenied(s.bg.jobs(time.Now()))
}

// Behind reports whether the last Read left records for the next one.
func (s *agySource) Behind() bool { return s.behind.Load() }

// Read tails the Antigravity CLI transcript from c.Offset. Only complete lines
// are consumed, so a partially flushed trailing record is retried next time.
// Malformed, unfinished and unknown records are ignored.
func (s *agySource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	if s == nil || s.path == "" {
		return nil, c, fmt.Errorf("%w: agy transcript path is empty", ErrNoTranscript)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := homefs.Open(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, c, fmt.Errorf("%w: agy transcript %s does not exist", ErrNoTranscript, s.path)
		}
		return nil, c, fmt.Errorf("transcript: open agy transcript: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, c, fmt.Errorf("transcript: stat agy transcript: %w", err)
	}

	next := Cursor{Path: s.path, Offset: c.Offset}
	if next.Offset < 0 {
		next.Offset = 0
	}

	// A shrinking file means the transcript was truncated or replaced. Start
	// over and tell the reader why messages may repeat.
	if info.Size() < next.Offset {
		key := fmt.Sprintf("agy-rotation:%d-%d", next.Offset, info.Size())
		s.seen = nil
		s.pending = nil
		s.hasLastStep = false
		s.lastStep = 0
		s.bg.resetAll()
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
		return nil, c, fmt.Errorf("transcript: seek agy transcript: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAgyReadBytes))
	if err != nil {
		return nil, c, fmt.Errorf("transcript: read agy transcript: %w", err)
	}
	// The cap cut this read short: the rest waits for the next one.
	s.behind.Store(next.Offset+int64(len(data)) < info.Size())

	lastNewline := bytes.LastIndexByte(data, '\n')
	if lastNewline < 0 {
		if next.Offset+int64(len(data)) >= info.Size() {
			// Only a partial trailing line is present; leave it for next time.
			return nil, next, nil
		}
		return nil, c, fmt.Errorf("transcript: record at offset %d exceeds the %d-byte read limit", next.Offset, maxAgyReadBytes)
	}

	complete := data[:lastNewline+1]
	fallback := info.ModTime()
	if fallback.IsZero() {
		fallback = time.Now()
	}
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}

	var out []model.Message
	lineOffset := next.Offset
	for _, line := range bytes.Split(complete[:len(complete)-1], []byte{'\n'}) {
		lineLen := int64(len(line)) + 1
		if len(bytes.TrimSpace(line)) > 0 {
			msgs := s.parseLine(line, fallback, lineOffset)
			for _, msg := range msgs {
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
		lineOffset += lineLen
	}
	next.Offset += int64(len(complete))
	return out, next, nil
}

// parseLine normalizes one transcript record and advances the tool-call
// pairing state. The source lock is held by Read.
func (s *agySource) parseLine(line []byte, fallback time.Time, offset int64) []model.Message {
	var rec agyRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return nil
	}
	at := fallback
	if ts := parseAgyTime(rec.CreatedAt); !ts.IsZero() {
		at = ts
	}
	s.bg.observe(rec, at)
	if rec.Status == "" || rec.Status == "DONE" {
		if rec.Type == "USER_INPUT" || rec.Type == "PLANNER_RESPONSE" {
			s.hasLastStep = false
		}
	}
	if rec.Type == "GENERIC" {
		dupStep := s.hasLastStep && rec.StepIndex != nil && *rec.StepIndex == s.lastStep
		if rec.StepIndex != nil {
			s.hasLastStep = true
			s.lastStep = *rec.StepIndex
		}
		if rec.Status != "" && rec.Status != "DONE" {
			if !dupStep && len(s.pending) > 0 {
				s.pending = s.pending[1:]
			}
			return nil
		}
		if dupStep {
			return nil
		}
	} else if rec.Status != "" && rec.Status != "DONE" {
		return nil
	}
	keyBase := fmt.Sprintf("agy:offset-%d", offset)
	if rec.StepIndex != nil {
		keyBase = fmt.Sprintf("agy:%d", *rec.StepIndex)
	}
	return agyMessages(rec, at, keyBase, &s.pending)
}

// Usage returns the conversation's cumulative token accounting and the run's
// context figures.
func (s *agySource) Usage(ctx context.Context) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if s == nil || s.path == "" {
		return Usage{}, fmt.Errorf("%w: agy transcript path is empty", ErrNoTranscript)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tally.update(ctx, s.path)
}

type agyRecord struct {
	StepIndex       *int          `json:"step_index"`
	Source          string        `json:"source"`
	Type            string        `json:"type"`
	Status          string        `json:"status"`
	CreatedAt       string        `json:"created_at"`
	Content         string        `json:"content"`
	Thinking        string        `json:"thinking"`
	Model           string        `json:"model"`
	InputTokens     int64         `json:"input_tokens"`
	CacheReadTokens int64         `json:"cache_read_tokens"`
	OutputTokens    int64         `json:"output_tokens"`
	ToolCalls       []agyToolCall `json:"tool_calls"`
}

type agyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

func parseAgyTime(raw string) time.Time {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}
	}
	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return ts
}

// agyMessages normalizes one transcript record. pending tracks the tool calls
// of the preceding planner response so each GENERIC result is labelled with
// the call it answered.
func agyMessages(rec agyRecord, at time.Time, keyBase string, pending *[]string) []model.Message {
	switch rec.Type {
	case "USER_INPUT":
		*pending = nil
		text := agyUserText(rec.Content)
		if text == "" {
			return nil
		}
		return []model.Message{newAgyMessage(model.RoleUser, model.KindText, text, "", keyBase+":user", at)}

	case "PLANNER_RESPONSE":
		names := make([]string, len(rec.ToolCalls))
		for i, tc := range rec.ToolCalls {
			names[i] = strings.TrimSpace(tc.Name)
		}
		*pending = names

		var out []model.Message
		if strings.TrimSpace(rec.Thinking) != "" {
			out = append(out, newAgyMessage(model.RoleAssistant, model.KindThinking, rec.Thinking, "", keyBase+":thinking", at))
		}
		if strings.TrimSpace(rec.Content) != "" {
			out = append(out, newAgyMessage(model.RoleAssistant, model.KindText, rec.Content, "", keyBase+":text", at))
		}
		for i, tc := range rec.ToolCalls {
			name := strings.TrimSpace(tc.Name)
			if name == "" {
				continue
			}
			args := tc.Args
			if replaced, changed := replaceImageBlocksJSON(args); changed {
				args = replaced
			}
			content := compactJSON(args)
			if content == "" {
				content = "{}"
			}
			out = append(out, newAgyMessage(model.RoleAssistant, model.KindToolUse, content, name,
				fmt.Sprintf("%s:tool_use:%d", keyBase, i), at))
		}
		return out

	case "GENERIC":
		var toolName string
		if len(*pending) > 0 {
			toolName = (*pending)[0]
			*pending = (*pending)[1:]
		}
		if strings.TrimSpace(rec.Content) == "" {
			return nil
		}
		return []model.Message{newAgyMessage(model.RoleTool, model.KindToolResult, rec.Content, toolName, keyBase+":tool_result", at)}
	}
	return nil
}

// agyUserText unwraps Antigravity CLI's user input envelope: the typed request
// inside <USER_REQUEST> plus trailing metadata blocks the CLI appends.
func agyUserText(content string) string {
	s := strings.TrimSpace(content)
	if strings.HasPrefix(s, "<USER_REQUEST>") {
		rest := strings.TrimPrefix(s, "<USER_REQUEST>")
		if i := strings.Index(rest, "</USER_REQUEST>"); i >= 0 {
			rest = rest[:i]
		}
		s = strings.TrimSpace(rest)
	}
	for {
		trimmed := strings.TrimSpace(s)
		cut := false
		for _, tag := range []string{"ADDITIONAL_METADATA", "USER_SETTINGS_CHANGE"} {
			closeTag := "</" + tag + ">"
			if !strings.HasSuffix(trimmed, closeTag) {
				continue
			}
			if start := strings.LastIndex(trimmed, "<"+tag+">"); start >= 0 {
				s = strings.TrimSpace(trimmed[:start])
				cut = true
				break
			}
		}
		if !cut {
			return trimmed
		}
	}
}

func newAgyMessage(role model.MessageRole, kind model.MessageKind, content, toolName, sourceKey string, at time.Time) model.Message {
	return model.Message{
		Role:      role,
		Kind:      kind,
		Content:   content,
		ToolName:  toolName,
		SourceKey: sourceKey,
		CreatedAt: at,
	}
}

// agyUsageTally sums the token usage and cost of Antigravity CLI's
// PLANNER_RESPONSE records. Each response reports its own call's tokens;
// input_tokens excludes the cached prompt, so a call's whole prompt is input
// plus cache_read. Antigravity CLI reports no cost of its own, so each call is
// priced at its model's models.dev list price.
type agyUsageTally struct {
	prices *pricing.Catalog
	// until, when set, leaves out records written after it.
	until   time.Time
	stopped bool
	// contextUntil limits context figures to the ended run's own calls while
	// a recovered source still reports the conversation's session totals.
	contextUntil *time.Time

	offset  int64
	usage   Usage
	has     bool
	model   string
	cost    float64
	last    LastCall
	context contextTally
}

// agyEffortSuffixes are the reasoning-effort suffixes `agy` appends to
// variant model ids (matching agyEfforts in the orchestrator).
var agyEffortSuffixes = []string{"-none", "-low", "-medium", "-high", "-xhigh", "-max"}

// agyPricingProvider picks the models.dev provider for a bare Antigravity CLI
// model id: Claude models live under anthropic, GPT models under openai, and
// Gemini models under google.
func agyPricingProvider(modelID string) string {
	m := strings.ToLower(strings.TrimSpace(modelID))
	switch {
	case strings.HasPrefix(m, "claude-"):
		return claudeProvider
	case strings.HasPrefix(m, "gpt-"):
		return codexDefaultProvider
	default:
		return "google"
	}
}

// AgyPrice returns the models.dev list price of an Antigravity CLI model id.
// Antigravity CLI logs variant ids with an effort suffix such as
// "gemini-helium-high" or "claude-opus-5-5-max"; when the exact id is not
// listed, the effort suffix is stripped to look up the base model.
func AgyPrice(prices *pricing.Catalog, modelID string) (pricing.Price, bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return pricing.Price{}, false
	}
	provider := agyPricingProvider(modelID)
	if p, ok := prices.Lookup(provider, modelID); ok {
		return p, true
	}
	lower := strings.ToLower(modelID)
	for _, suffix := range agyEffortSuffixes {
		if strings.HasSuffix(lower, suffix) {
			base := modelID[:len(modelID)-len(suffix)]
			if base != "" {
				if p, ok := prices.Lookup(provider, base); ok {
					return p, true
				}
			}
		}
	}
	return pricing.Price{}, false
}

// AgyLogUsage counts and prices an Antigravity CLI transcript in one pass, as
// a live source does. A non-zero until leaves out records written after it,
// and a non-zero since counts the context of calls from then on only. A
// missing transcript returns ErrNoTranscript.
func AgyLogUsage(ctx context.Context, path string, since, until time.Time, prices *pricing.Catalog) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if strings.TrimSpace(path) == "" {
		return Usage{}, fmt.Errorf("%w: agy transcript path is empty", ErrNoTranscript)
	}
	t := agyUsageTally{prices: prices, until: until, context: contextTally{since: since}}
	return t.update(ctx, path)
}

// update scans what was appended since the last update and returns the
// conversation's usage. A transcript that shrank is counted again from the
// start.
func (t *agyUsageTally) update(ctx context.Context, path string) (Usage, error) {
	f, err := homefs.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Usage{}, fmt.Errorf("%w: agy transcript %s does not exist", ErrNoTranscript, path)
		}
		return Usage{}, fmt.Errorf("transcript: open agy transcript: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Usage{}, fmt.Errorf("transcript: stat agy transcript: %w", err)
	}
	if info.Size() < t.offset {
		*t = agyUsageTally{prices: t.prices, until: t.until, contextUntil: t.contextUntil, context: contextTally{since: t.context.since}}
	}
	if info.Size() > t.offset && !t.stopped {
		if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
			return Usage{}, fmt.Errorf("transcript: seek agy transcript: %w", err)
		}
		consumed, err := scanCompleteLines(ctx, f, maxUsageLineBytes, t.observe)
		t.offset += consumed
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Usage{}, ctxErr
			}
			return Usage{}, fmt.Errorf("transcript: scan agy usage: %w", err)
		}
	}
	return t.result(), nil
}

func (t *agyUsageTally) result() Usage {
	if !t.has {
		return Usage{}
	}
	u := t.usage
	u.Model = t.model
	u.CostUSD = t.cost
	u.Last = t.last
	u.Context = t.context.result()
	return u
}

func (t *agyUsageTally) observe(line []byte) {
	if t.stopped {
		return
	}
	var rec agyRecord
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	if rec.Status != "" && rec.Status != "DONE" {
		return
	}
	at := parseAgyTime(rec.CreatedAt)
	if !t.until.IsZero() && at.After(t.until) {
		t.stopped = true
		return
	}
	if rec.Type != "PLANNER_RESPONSE" {
		return
	}

	input := max(rec.InputTokens, 0)
	cacheRead := max(rec.CacheReadTokens, 0)
	output := max(rec.OutputTokens, 0)
	t.usage.Input += input
	t.usage.CacheRead += cacheRead
	t.usage.Output += output
	modelID := strings.TrimSpace(rec.Model)
	if modelID != "" {
		t.model = modelID
	} else {
		modelID = t.model
	}
	prompt := input + cacheRead
	if modelID != "" && (input > 0 || cacheRead > 0 || output > 0) {
		if p, ok := AgyPrice(t.prices, modelID); ok {
			t.cost += p.Cost(pricing.Tokens{
				Input:     input,
				CacheRead: cacheRead,
				Output:    output,
			}, prompt)
		}
	}
	t.last = LastCall{Prompt: prompt, At: at}
	t.has = true
	if t.contextUntil == nil || at.IsZero() || !at.After(*t.contextUntil) {
		t.context.call(at, prompt, cacheRead)
	}
}
