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
	"os"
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
	// maxCodexReadBytes caps one rollout read. Codex tool output can be large,
	// but one oversized record should not allocate without bound.
	maxCodexReadBytes = 8 << 20

	// maxCodexMetaBytes bounds the session_meta probe used during discovery.
	maxCodexMetaBytes = 1 << 20

	// maxCodexHeadLines bounds how far FindCodexSessionByPrompt reads into a
	// rollout looking for the run's brief. Codex writes its instructions and
	// the checkout's AGENTS.md before the first typed user message.
	maxCodexHeadLines = 400

	// maxCodexHeadLineBytes bounds one record in that scan.
	maxCodexHeadLineBytes = 4 << 20
)

type codexAdapter struct {
	home   string
	prices *pricing.Catalog
}

func (a *codexAdapter) Kind() string { return AgentCodex }

func (a *codexAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := DetectCodexLog(a.home, ref.RepoPath, ref.AgentSessionID)
	if err != nil {
		return nil, err
	}
	return &codexSource{path: path, prices: a.prices, pricingProvider: ref.PricingProvider, since: ref.Since}, nil
}

type codexSource struct {
	path   string
	prices *pricing.Catalog
	// pricingProvider is RunRef.PricingProvider: the task's pricing provider
	// when it differs from the rollout's own.
	pricingProvider string
	// since is RunRef.Since: the context counts the calls from then on.
	since time.Time

	// mu guards the dedupe set and the usage tally. Read and Usage may be
	// called from the same tailer; the mutex keeps that safe without a second
	// source.
	mu    sync.Mutex
	seen  map[string]struct{}
	tally codexUsageTally

	// bg follows unified-exec processes that outlive their call.
	bg codexBackground
	// behind is set when the last Read stopped at maxCodexReadBytes with
	// complete records still unread.
	behind atomic.Bool
}

func (s *codexSource) Close() error { return nil }

// Background returns the processes the agent left running as of the records
// Read has consumed.
func (s *codexSource) Background() []model.BackgroundJob {
	return s.bg.jobs(time.Now())
}

// Behind reports whether the last Read left records for the next one.
func (s *codexSource) Behind() bool { return s.behind.Load() }

// Read tails the rollout JSONL from c.Offset. Only complete lines are
// consumed, so a partially flushed trailing record is retried on the next
// call. Malformed and unknown records are ignored.
func (s *codexSource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	if s == nil || s.path == "" {
		return nil, c, fmt.Errorf("%w: codex rollout path is empty", ErrNoTranscript)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := homefs.Open(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, c, fmt.Errorf("%w: codex rollout %s does not exist", ErrNoTranscript, s.path)
		}
		return nil, c, fmt.Errorf("transcript: open codex rollout: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, c, fmt.Errorf("transcript: stat codex rollout: %w", err)
	}

	next := Cursor{Path: s.path, Offset: c.Offset}
	if next.Offset < 0 {
		next.Offset = 0
	}

	// A shrinking file means the rollout was truncated or replaced. Start over
	// and tell the reader why messages may repeat.
	if info.Size() < next.Offset {
		key := fmt.Sprintf("codex-rotation:%d-%d", next.Offset, info.Size())
		s.seen = nil
		s.bg.resetAll()
		// The tracker starts over too: it knows nothing until the new
		// rollout has been read.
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
		return nil, c, fmt.Errorf("transcript: seek codex rollout: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCodexReadBytes))
	if err != nil {
		return nil, c, fmt.Errorf("transcript: read codex rollout: %w", err)
	}
	// The cap cut this read short: the rest waits for the next one.
	s.behind.Store(next.Offset+int64(len(data)) < info.Size())

	lastNewline := bytes.LastIndexByte(data, '\n')
	if lastNewline < 0 {
		if next.Offset+int64(len(data)) >= info.Size() {
			// Only a partial trailing line is present; leave it for next time.
			return nil, next, nil
		}
		return nil, c, fmt.Errorf("transcript: record at offset %d exceeds the %d-byte read limit", next.Offset, maxCodexReadBytes)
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
			msgs := parseCodexLine(line, fallback, lineOffset)
			s.bg.observe(line, fallback)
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

// Usage returns the session's token accounting from the newest token_count
// event, and its cost: each call priced at the model of its turn. The rollout
// is scanned from its start, on from where the last call left off, so Usage
// works before the first Read and whatever cursor Read started at.
func (s *codexSource) Usage(ctx context.Context) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if s == nil || s.path == "" {
		return Usage{}, fmt.Errorf("%w: codex rollout path is empty", ErrNoTranscript)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.tally.prices = s.prices
	s.tally.pricingProvider = s.pricingProvider
	s.tally.context.since = s.since
	return s.tally.update(ctx, s.path)
}

// CodexDir is the folder Codex keeps its state in for an agent whose home is
// homeDir: $CODEX_HOME when homeDir is this process's own home (empty, or the
// same folder) and the variable names an absolute folder, as Codex itself
// reads it; else homeDir/.codex. A home Delta Agent names for another account
// (an agent user's view, a container home) never takes this process's
// CODEX_HOME: that agent runs with its own environment.
func CodexDir(homeDir string) (string, error) {
	home, err := resolveHome(homeDir)
	if err != nil {
		return "", err
	}
	if d := strings.TrimSpace(os.Getenv("CODEX_HOME")); d != "" && filepath.IsAbs(d) && ownHome(home) {
		return filepath.Clean(d), nil
	}
	return filepath.Join(home, ".codex"), nil
}

// ownHome reports whether home is this process's own home directory.
func ownHome(home string) bool {
	own, err := os.UserHomeDir()
	return err == nil && own != "" && filepath.Clean(own) == filepath.Clean(home)
}

// DetectCodexLog finds a Codex rollout JSONL for sessionID. Codex stores
// sessions as <codex dir>/sessions/YYYY/MM/DD/rollout-<timestamp>-<id>.jsonl,
// the codex dir being CodexDir (~/.codex, or $CODEX_HOME); a direct
// <codex dir>/sessions/<id>.jsonl is also accepted. The date tree is
// searched newest-first and a file whose name does not end with the id is
// matched through its leading session_meta record.
func DetectCodexLog(homeDir, repoPath, sessionID string) (string, error) {
	_ = repoPath // Codex rollout files are global, not keyed by checkout path.

	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("%w: codex session id is empty", ErrNoTranscript)
	}
	if sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\`) {
		return "", fmt.Errorf("%w: invalid codex session id %q", ErrNoTranscript, sessionID)
	}

	dir, err := CodexDir(homeDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve home directory: %v", ErrNoTranscript, err)
	}
	base := filepath.Join(dir, "sessions")

	direct := filepath.Join(base, sessionID+".jsonl")
	if isRegularFile(direct) {
		return direct, nil
	}

	if _, err := homefs.Stat(base); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: no codex sessions directory for session %q", ErrNoTranscript, sessionID)
		}
		return "", fmt.Errorf("transcript: stat codex sessions: %w", err)
	}

	if path, ok := findCodexRollout(base, sessionID); ok {
		return path, nil
	}
	return "", fmt.Errorf("%w: no codex log for session %q", ErrNoTranscript, sessionID)
}

// FindCodexSessionByPrompt finds the Codex session a run started when its id
// was never recorded. Herdr learns it from a SessionStart hook; the built-in
// terminal host has no such hook, and a fresh codex process chooses its own
// session id. It scans the sessions under CodexDir(homeDir) for rollouts
// whose session_meta names repoPath and whose first user messages contain
// prompt, started within [from, until] (until zero means open-ended), and
// returns the earliest one. A retry of the same brief starts a later session,
// so "earliest after the run started" picks this run's own.
func FindCodexSessionByPrompt(homeDir, repoPath, prompt string, from, until time.Time) (sessionID, path string, err error) {
	prompt = strings.TrimSpace(prompt)
	repoPath = filepath.Clean(strings.TrimSpace(repoPath))
	if prompt == "" || repoPath == "" || repoPath == "." {
		return "", "", fmt.Errorf("%w: not enough to find a codex session", ErrNoTranscript)
	}
	dir, err := CodexDir(homeDir)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve home directory: %v", ErrNoTranscript, err)
	}
	base := filepath.Join(dir, "sessions")
	if _, err := homefs.Stat(base); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("%w: no codex sessions directory", ErrNoTranscript)
		}
		return "", "", fmt.Errorf("transcript: stat codex sessions: %w", err)
	}

	// The run row exists before codex starts, so its rollout can never begin
	// earlier. No skew margin: a previous attempt's session with the same
	// brief must not be taken for this run's own.
	var (
		best time.Time
		walk func(string) error
	)
	walk = func(dir string) error {
		entries, err := homefs.ReadDir(dir)
		if err != nil {
			return nil
		}
		for _, entry := range entries {
			candidate := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				if err := walk(candidate); err != nil {
					return err
				}
				continue
			}
			if !strings.HasSuffix(entry.Name(), ".jsonl") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			// A session started in the window writes its rollout then, so an
			// older file cannot hold this run's brief.
			if !from.IsZero() && info.ModTime().Before(from) {
				continue
			}
			session, cwd, started, userText, ok := codexRolloutHead(candidate)
			if !ok || cwd != repoPath || !strings.Contains(userText, prompt) {
				continue
			}
			if started.IsZero() {
				started = info.ModTime()
			}
			if !from.IsZero() && started.Before(from) {
				continue
			}
			if !until.IsZero() && started.After(until) {
				continue
			}
			if path == "" || started.Before(best) {
				sessionID, path, best = session, candidate, started
			}
		}
		return nil
	}
	if err := walk(base); err != nil {
		return "", "", fmt.Errorf("transcript: scan codex sessions: %w", err)
	}
	if path == "" {
		return "", "", fmt.Errorf("%w: no codex rollout in %s starts with this brief", ErrNoTranscript, repoPath)
	}
	return sessionID, path, nil
}

// codexRolloutHead reads the session identity and the user messages near the
// start of a rollout. It stops at the first read error: a file still being
// written is retried on the next discovery poll.
func codexRolloutHead(path string) (sessionID, cwd string, started time.Time, userText string, ok bool) {
	f, err := homefs.Open(path)
	if err != nil {
		return "", "", time.Time{}, "", false
	}
	defer f.Close()

	r := bufio.NewReaderSize(io.LimitReader(f, maxHeadBytes), 64<<10)
	var texts []string
	for i := 0; i < maxCodexHeadLines; i++ {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && len(line) <= maxCodexHeadLineBytes {
			var rec codexRecord
			if json.Unmarshal(line, &rec) == nil {
				switch rec.Type {
				case "session_meta":
					var meta struct {
						ID             string `json:"id"`
						SessionID      string `json:"session_id"`
						ParentThreadID string `json:"parent_thread_id"`
						Cwd            string `json:"cwd"`
						Timestamp      string `json:"timestamp"`
						ThreadSource   string `json:"thread_source"`
					}
					if json.Unmarshal(rec.Payload, &meta) == nil {
						sessionID = meta.ID
						if sessionID == "" {
							sessionID = meta.SessionID
						}
						if meta.ParentThreadID != "" || meta.ThreadSource == "guardian_review" {
							// A guardian or spawned agent writes its own
							// rollout under the parent's session; it never
							// carries the run's brief.
							sessionID = ""
						}
						cwd = filepath.Clean(meta.Cwd)
						if ts, err := time.Parse(time.RFC3339Nano, meta.Timestamp); err == nil {
							started = ts
						}
					}
				case "response_item":
					var payload struct {
						Type    string         `json:"type"`
						Role    string         `json:"role"`
						Content []codexContent `json:"content"`
					}
					if json.Unmarshal(rec.Payload, &payload) == nil && payload.Type == "message" && payload.Role == "user" {
						for _, block := range payload.Content {
							if block.Type == "input_text" || block.Type == "text" {
								texts = append(texts, block.Text)
							}
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	if sessionID == "" {
		return "", "", time.Time{}, "", false
	}
	return sessionID, cwd, started, strings.Join(texts, "\n\n"), true
}

// findCodexRollout walks the date tree newest-first. Directory names sort
// chronologically (YYYY, MM, DD) and rollout names start with their timestamp,
// so reverse lexical order visits the newest session first.
func findCodexRollout(dir, sessionID string) (string, bool) {
	entries, err := homefs.ReadDir(dir)
	if err != nil {
		return "", false
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() > entries[j].Name()
	})

	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			if match, ok := findCodexRollout(path, sessionID); ok {
				return match, true
			}
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		if codexFilenameMatches(name, sessionID) || codexSessionMetaMatches(path, sessionID) {
			return path, true
		}
	}
	return "", false
}

// codexFilenameMatches checks the trailing UUID in
// rollout-<timestamp>-<id>.jsonl without letting a short id match the
// timestamp portion of every rollout name.
func codexFilenameMatches(name, sessionID string) bool {
	base := strings.TrimSuffix(name, ".jsonl")
	return base == sessionID || strings.HasSuffix(base, "-"+sessionID)
}

func codexSessionMetaMatches(path, sessionID string) bool {
	f, err := homefs.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(io.LimitReader(f, maxCodexMetaBytes))
	scanner.Buffer(make([]byte, 0, 64<<10), maxCodexMetaBytes)
	for scanner.Scan() {
		var rec codexRecord
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			continue
		}
		if rec.Type != "session_meta" {
			continue
		}
		var meta struct {
			ID             string `json:"id"`
			SessionID      string `json:"session_id"`
			ParentThreadID string `json:"parent_thread_id"`
		}
		if err := json.Unmarshal(rec.Payload, &meta); err != nil {
			return false
		}
		// id names this rollout's own thread; session_id names the session's
		// root thread. A subagent (the guardian that reviews approvals, a
		// spawned agent) writes its own rollout under its own id but carries
		// its parent's session_id, and it sorts after the parent, so matching
		// session_id tailed the guardian's verdicts instead of the
		// conversation. session_id is only a fallback for a record with no id
		// and no parent.
		if meta.ID != "" {
			return meta.ID == sessionID
		}
		return meta.ParentThreadID == "" && meta.SessionID == sessionID
	}
	return false
}

type codexRecord struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	Summary   json.RawMessage `json:"summary"`
	Name      string          `json:"name"`
	CallID    string          `json:"call_id"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Output    json.RawMessage `json:"output"`
}

type codexContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// codexTokenInfo is a token_count event's info: the session's running totals
// and the usage of the call that prompted it.
type codexTokenInfo struct {
	TotalTokenUsage    codexTotals  `json:"total_token_usage"`
	LastTokenUsage     *codexTotals `json:"last_token_usage"`
	ModelContextWindow int64        `json:"model_context_window"`
}

// parseCodexLine normalizes one rollout record into conversation messages.
// Usage records are read by codexUsageTally.
func parseCodexLine(line []byte, fallback time.Time, offset int64) []model.Message {
	var rec codexRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return nil
	}

	at := fallback
	if rec.Timestamp != "" {
		if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
			at = ts
		}
	}

	// Only response items are conversation: agent_message and user_message
	// events duplicate them, and the other records carry no content. A turn
	// that ended on a usage limit says so in its closing event alone.
	if rec.Type == "event_msg" {
		return codexLimitError(rec.Payload, at, offset)
	}
	if rec.Type != "response_item" {
		return nil
	}

	var payload codexPayload
	if err := json.Unmarshal(rec.Payload, &payload); err != nil {
		return nil
	}
	var key string
	switch payload.Type {
	case "message":
		if payload.Role != "user" && payload.Role != "assistant" {
			return nil
		}
		content := codexTextContent(payload.Content)
		if content == "" {
			return nil
		}
		role := model.RoleAssistant
		if payload.Role == "user" {
			role = model.RoleUser
		}
		key = codexKey(payload.ID, payload.CallID, string(role), model.KindText, content, offset)
		return []model.Message{newCodexMessage(role, model.KindText, content, "", key, at)}

	case "reasoning":
		content := codexReasoningSummary(payload.Summary)
		if content == "" {
			return nil
		}
		key = codexKey(payload.ID, payload.CallID, string(model.RoleAssistant), model.KindThinking, content, offset)
		return []model.Message{newCodexMessage(model.RoleAssistant, model.KindThinking, content, "", key, at)}

	case "function_call":
		if text := codexUserMessage(payload); text != "" {
			key = codexKey(payload.ID, payload.CallID, string(model.RoleAssistant), model.KindText, text, offset)
			return []model.Message{newCodexMessage(model.RoleAssistant, model.KindText, text, "", key, at)}
		}
		content := codexFunctionCallContent(payload.Name, payload.CallID, payload.Arguments)
		key = codexKey(payload.ID, payload.CallID, string(model.RoleTool), model.KindToolUse, content, offset)
		return []model.Message{newCodexMessage(model.RoleTool, model.KindToolUse, content, payload.Name, key, at)}

	case "custom_tool_call":
		content := codexCustomCallContent(payload.Name, payload.CallID, payload.Input)
		key = codexKey(payload.ID, payload.CallID, string(model.RoleTool), model.KindToolUse, content, offset)
		return []model.Message{newCodexMessage(model.RoleTool, model.KindToolUse, content, payload.Name, key, at)}

	case "function_call_output", "custom_tool_call_output":
		content := codexOutputText(payload.Output)
		if content == "" || content == codexAccepted {
			return nil
		}
		key = codexKey(payload.ID, payload.CallID, string(model.RoleTool), model.KindToolResult, content, offset)
		return []model.Message{newCodexMessage(model.RoleTool, model.KindToolResult, content, "", key, at)}
	}
	return nil
}

// codexLimitError is the error of a task_complete event that a usage limit
// ended (recorded with codex-cli 0.180.0); nil for every other event.
func codexLimitError(payload json.RawMessage, at time.Time, offset int64) []model.Message {
	var end struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"`
		Error  *struct {
			Message string          `json:"message"`
			Info    json.RawMessage `json:"codex_error_info"`
		} `json:"error"`
	}
	if json.Unmarshal(payload, &end) != nil || end.Type != "task_complete" || end.Error == nil {
		return nil
	}
	// The info is a word, or an object for the errors that carry more.
	if string(end.Error.Info) != `"usage_limit_exceeded"` {
		return nil
	}
	text := end.Error.Message
	if strings.TrimSpace(text) == "" {
		text = "Codex reached its usage limit."
	}
	key := codexKey(end.TurnID, "", string(model.RoleSystem), model.KindError, text, offset)
	return []model.Message{newCodexMessage(model.RoleSystem, model.KindError, text, model.ErrorUsageLimit, key, at)}
}

// Codex speaks to the person in the middle of a turn through two tools that
// return at once with codexAccepted (captured with codex-cli 0.180.0).
// send_message_to_user_async carries a message, which is part of its reply.
// request_user_input_async asks questions Codex goes on without: it stays a
// tool call, which the conversation shows as questions to answer
// (web/src/lib/openQuestions.ts).
const (
	codexSendMessage = "send_message_to_user_async"
	codexAccepted    = `{"accepted":true}`
)

// codexUserMessage returns the message a send_message_to_user_async call
// carries, "" for any other call.
func codexUserMessage(p codexPayload) string {
	if p.Name != codexSendMessage {
		return ""
	}
	args, _ := decodeJSONValue(p.Arguments).(map[string]any)
	text, _ := args["message"].(string)
	return strings.TrimSpace(text)
}

func codexKey(id, callID, role string, kind model.MessageKind, content string, offset int64) string {
	base := strings.TrimSpace(id)
	if base == "" {
		base = strings.TrimSpace(callID)
	}
	if base != "" {
		return "codex:" + base + ":" + string(kind)
	}
	return "codex:" + shortHash([]byte(fmt.Sprintf("%s|%s|%s|%d", role, kind, content, offset)))
}

func newCodexMessage(role model.MessageRole, kind model.MessageKind, content, toolName, sourceKey string, at time.Time) model.Message {
	return model.Message{
		Role:      role,
		Kind:      kind,
		Content:   content,
		ToolName:  toolName,
		SourceKey: sourceKey,
		CreatedAt: at,
	}
}

// codexTextContent joins message content blocks with blank lines. The three
// text block types are conversation and image blocks become their short
// placeholder; other payloads are not rendered by the conversation view.
func codexTextContent(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}

	var text string
	if trimmed[0] == '"' {
		if json.Unmarshal(trimmed, &text) == nil {
			return text
		}
		return ""
	}

	var blocks []json.RawMessage
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, rawBlock := range blocks {
		var block codexContent
		if err := json.Unmarshal(rawBlock, &block); err != nil {
			continue
		}
		switch block.Type {
		case "input_text", "output_text", "text":
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		default:
			if placeholder, ok := imageBlockPlaceholder(rawBlock); ok {
				parts = append(parts, placeholder)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func codexReasoningSummary(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var summary []codexContent
	if err := json.Unmarshal(trimmed, &summary); err != nil {
		return ""
	}
	var parts []string
	for _, item := range summary {
		if item.Text != "" {
			parts = append(parts, item.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func codexFunctionCallContent(name, callID string, arguments json.RawMessage) string {
	if replaced, changed := replaceImageBlocksJSON(arguments); changed {
		arguments = replaced
	}
	payload := map[string]any{
		"name":      name,
		"call_id":   callID,
		"arguments": decodeJSONValue(arguments),
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return ""
	}
	return string(encoded)
}

func codexCustomCallContent(name, callID string, input json.RawMessage) string {
	if replaced, changed := replaceImageBlocksJSON(input); changed {
		input = replaced
	}
	payload := map[string]any{
		"name":    name,
		"call_id": callID,
		"input":   decodeJSONValue(input),
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return ""
	}
	return string(encoded)
}

// decodeJSONValue returns raw as a JSON value. Arguments and custom tool input
// are often JSON encoded inside a string, so a string that parses as JSON is
// unwrapped once.
func decodeJSONValue(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var value any
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return string(trimmed)
	}
	if text, ok := value.(string); ok {
		var nested any
		if err := json.Unmarshal([]byte(text), &nested); err == nil {
			return nested
		}
	}
	return value
}

func codexOutputText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}

	var text string
	if trimmed[0] == '"' {
		if json.Unmarshal(trimmed, &text) == nil {
			return text
		}
		return ""
	}

	var parts []json.RawMessage
	if err := json.Unmarshal(trimmed, &parts); err == nil {
		var b strings.Builder
		for _, rawPart := range parts {
			var part codexContent
			if err := json.Unmarshal(rawPart, &part); err != nil {
				continue
			}
			text := part.Text
			if text == "" {
				if placeholder, ok := imageBlockPlaceholder(rawPart); ok {
					text = placeholder
				}
			}
			if text == "" {
				continue
			}
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			b.WriteString(text)
		}
		return b.String()
	}

	if replaced, changed := replaceImageBlocksJSON(trimmed); changed {
		trimmed = replaced
	}
	return compactJSON(trimmed)
}
