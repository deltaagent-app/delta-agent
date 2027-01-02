package transcript

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
)

// acpAdapter reads the log the bridge keeps of an Agent Client Protocol
// session (acp.EventLog). RunRef.ACPLogDir says where it is.
type acpAdapter struct{ kind string }

var (
	_ Adapter            = (*acpAdapter)(nil)
	_ SessionFinder      = (*acpAdapter)(nil)
	_ CapabilityProvider = (*acpAdapter)(nil)
)

func (a *acpAdapter) Kind() string { return a.kind }

func (a *acpAdapter) Capabilities() []string {
	return []string{"structured_tools", "thinking", "usage"}
}

func (a *acpAdapter) DetectLog(ref RunRef) (string, error) {
	if ref.ACPLogDir == "" || ref.AgentSessionID == "" {
		return "", fmt.Errorf("%w: %s has no ACP session yet", ErrNoTranscript, a.kind)
	}
	path := acp.LogPath(ref.ACPLogDir, ref.AgentSessionID)
	if !isRegularFile(path) {
		return "", fmt.Errorf("%w: no ACP log of %s at %s", ErrNoTranscript, a.kind, path)
	}
	return path, nil
}

// FindSessionByPrompt only knows a session that has its id: the log is named
// after it.
func (a *acpAdapter) FindSessionByPrompt(ref RunRef, _ string, _, _ time.Time) (string, string, error) {
	path, err := a.DetectLog(ref)
	return ref.AgentSessionID, path, err
}

func (a *acpAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := a.DetectLog(ref)
	if err != nil {
		return nil, err
	}
	return &acpSource{path: path}, nil
}

// acpSource turns the log into messages. The agent sends a message in pieces
// and a tool call in steps, so what is not complete yet waits: the cursor
// stays at the line where the first of that began.
type acpSource struct {
	path string

	mu sync.Mutex
	// pos is how far the log was read, and next the cursor the last Read
	// returned.
	pos, next int64
	behind    bool
	items     []*acpItem // not returned yet, in the order they began
	tools     map[string]*acpTool
	plan      string
	usage     Usage
	// cost is the last the session reported, and costBefore what it had
	// reached when it began to count anew.
	cost, costBefore float64
}

// acpItem is a message that is being put together.
type acpItem struct {
	msg   model.Message
	at    int64 // where its first line begins
	id    string
	ready bool
}

type acpTool struct {
	acp.ToolCall
	content json.RawMessage
	use     *acpItem
}

var (
	_ UsageReader   = (*acpSource)(nil)
	_ BacklogReader = (*acpSource)(nil)
)

func (s *acpSource) Close() error { return nil }

func (s *acpSource) Usage(context.Context) (Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, nil
}

func (s *acpSource) Behind() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.behind
}

// Read returns what became complete since c. A cursor another source of the
// same log returned is fine: usage and open tool calls need the log from its
// start, so it is read again and what lies before c is left out.
func (s *acpSource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := homefs.Open(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, c, nil
		}
		return nil, c, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, c, err
	}
	if c.Path != s.path || info.Size() < c.Offset {
		c = Cursor{Path: s.path}
	}
	if c.Offset != s.next || info.Size() < s.pos {
		s.pos, s.items, s.tools, s.plan, s.usage, s.cost, s.costBefore = 0, nil, nil, "", Usage{}, 0, 0
	}
	if _, err := f.Seek(s.pos, io.SeekStart); err != nil {
		return nil, c, err
	}

	r := bufio.NewReaderSize(f, 64<<10)
	read := int64(0)
	s.behind = false
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A line without its end is still being written.
			if !errors.Is(err, io.EOF) {
				return nil, c, err
			}
			break
		}
		if read >= maxDeclarativeReadBytes {
			s.behind = true
			break
		}
		at := s.pos
		s.pos += int64(len(line))
		read += int64(len(line))
		var e acp.LogEntry
		if json.Unmarshal(bytes.TrimSpace(line), &e) == nil {
			s.entry(e, at)
		}
	}

	var out []model.Message
	for len(s.items) > 0 && s.items[0].ready {
		if it := s.items[0]; it.at >= c.Offset && it.msg.Content != "" {
			out = append(out, it.msg)
		}
		s.items = s.items[1:]
	}
	// Re-reading stops short of c while the log before it takes several Reads.
	s.next = s.pos
	if len(s.items) > 0 {
		s.next = s.items[0].at
	}
	if s.next < c.Offset {
		s.next = c.Offset
	}
	return out, Cursor{Path: s.path, Offset: s.next}, nil
}

// add begins a message with the line at.
func (s *acpSource) add(e acp.LogEntry, at int64, m model.Message) *acpItem {
	m.CreatedAt = e.Time
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	if m.SourceKey == "" {
		m.SourceKey = fmt.Sprintf("acp-%d", at)
	}
	it := &acpItem{msg: m, at: at}
	s.items = append(s.items, it)
	return it
}

// settle completes the messages, and with tools also the tool calls whose
// input may still have come.
func (s *acpSource) settle(tools bool) {
	for _, it := range s.items {
		if tools || it.msg.Kind != model.KindToolUse {
			it.ready = true
		}
	}
}

func (s *acpSource) entry(e acp.LogEntry, at int64) {
	switch e.Type {
	case acp.LogOpen:
		s.settle(true)
		s.tools = nil
		if e.Model != "" {
			s.usage.Model = e.Model
		}
	case acp.LogUser:
		s.settle(true)
		s.add(e, at, model.Message{Role: model.RoleUser, Kind: model.KindText, Content: strings.TrimSpace(e.Text)}).ready = true
	case acp.LogUpdate:
		if e.Update != nil {
			s.update(e, *e.Update, at)
		}
	case acp.LogPermission:
		if e.Call != nil {
			s.settle(false)
			s.tool(e, *e.Call, nil, at).use.ready = true
		}
	case acp.LogTurn, acp.LogEnd:
		s.settle(true)
		s.tools = nil
		if e.Usage != nil {
			s.addTurn(*e.Usage)
		}
	}
}

func (s *acpSource) update(e acp.LogEntry, u acp.SessionUpdate, at int64) {
	switch u.Type {
	case acp.UpdateAgentMessage:
		s.chunk(e, u, model.KindText, at)
	case acp.UpdateAgentThought:
		s.chunk(e, u, model.KindThinking, at)
	case acp.UpdateToolCall, acp.UpdateToolUpdate:
		s.settle(false)
		t := s.tool(e, u.ToolCall, u.Content, at)
		if t.Status != "" && t.Status != acp.ToolPending {
			t.use.ready = true
		}
		if t.Status != acp.ToolCompleted && t.Status != acp.ToolFailed {
			return
		}
		delete(s.tools, t.ToolCallID)
		result := model.Message{
			Role: model.RoleTool, Kind: model.KindToolResult, ToolName: t.use.msg.ToolName,
			Content: toolOutput(t), SourceKey: fmt.Sprintf("acp-%d-result", at),
		}
		if t.Status == acp.ToolFailed {
			result.Kind = model.KindError
		}
		s.add(e, at, result).ready = true
	case acp.UpdatePlan:
		var lines []string
		for _, p := range u.Entries {
			lines = append(lines, fmt.Sprintf("- [%s] %s", p.Status, p.Content))
		}
		if plan := strings.Join(lines, "\n"); plan != s.plan {
			s.plan = plan
			s.settle(true)
			s.add(e, at, model.Message{Role: model.RoleAssistant, Kind: model.KindStatus, Content: plan}).ready = true
		}
	case acp.UpdateUsage:
		s.usage.Last = LastCall{Prompt: u.Used, At: e.Time}
		if u.Size > 0 {
			s.usage.ContextWindow = u.Size
		}
		if u.Cost != nil && strings.EqualFold(u.Cost.Currency, "USD") {
			// The cost is the session's so far. An agent that lost count
			// starts again at nothing.
			if u.Cost.Amount < s.cost {
				s.costBefore += s.cost
			}
			s.cost = u.Cost.Amount
			s.usage.CostUSD = s.costBefore + s.cost
		}
	case acp.UpdateConfig:
		if m := acp.ModelOf(u.ConfigOptions); m != "" {
			s.usage.Model = m
		}
	}
}

// chunk adds to the message the agent is writing, or begins the next one.
func (s *acpSource) chunk(e acp.LogEntry, u acp.SessionUpdate, kind model.MessageKind, at int64) {
	text := u.Text()
	if text == "" {
		return
	}
	if n := len(s.items); n > 0 {
		last := s.items[n-1]
		if !last.ready && last.msg.Kind == kind && (last.id == u.MessageID || last.id == "" || u.MessageID == "") {
			last.msg.Content += text
			return
		}
	}
	s.settle(true)
	s.add(e, at, model.Message{Role: model.RoleAssistant, Kind: kind, Content: text}).id = u.MessageID
}

// tool takes in what the agent tells of a tool call. Its message is only
// changed until Read returned it.
func (s *acpSource) tool(e acp.LogEntry, call acp.ToolCall, content json.RawMessage, at int64) *acpTool {
	t := s.tools[call.ToolCallID]
	if t == nil {
		t = &acpTool{use: s.add(e, at, model.Message{Role: model.RoleAssistant, Kind: model.KindToolUse})}
		if s.tools == nil {
			s.tools = map[string]*acpTool{}
		}
		s.tools[call.ToolCallID] = t
	}
	t.Merge(call)
	if acp.Given(content) {
		t.content = content
	}
	kind := t.Kind
	if kind == "other" {
		kind = ""
	}
	t.use.msg.ToolName = firstNonEmpty(t.Name, kind, t.Title, "tool")
	input := ""
	if acp.Given(t.RawInput) {
		input = string(t.RawInput)
	}
	t.use.msg.Content = firstNonEmpty(input, t.Title, t.use.msg.ToolName)
	return t
}

// toolOutput is what a tool call that ended gave back.
func toolOutput(t *acpTool) string {
	var parts []string
	for _, c := range acp.ToolContents(t.content) {
		switch {
		case c.Type == "diff" && c.Path != "":
			parts = append(parts, c.Path)
		case c.Content.Text != "":
			parts = append(parts, c.Content.Text)
		case c.Content.URI != "":
			parts = append(parts, c.Content.URI)
		}
	}
	if text := strings.Join(parts, "\n"); strings.TrimSpace(text) != "" {
		return text
	}
	if acp.Given(t.RawOutput) {
		var text string
		if json.Unmarshal(t.RawOutput, &text) == nil {
			return text
		}
		return string(t.RawOutput)
	}
	return t.Status
}

// addTurn adds the tokens of a turn. Agents differ in whether the cached
// tokens are part of the input, and the thinking of the output, as the
// protocol's draft has it; the total tells.
func (s *acpSource) addTurn(u acp.Usage) {
	cached := u.CachedReadTokens + u.CachedWriteTokens
	in, out := u.InputTokens, u.OutputTokens
	apart := u.TotalTokens > 0 && u.TotalTokens != in+out
	if !apart && in >= cached {
		in -= cached
	}
	thoughtApart := apart && u.TotalTokens != in+out+cached
	if !thoughtApart && out >= u.ThoughtTokens {
		out -= u.ThoughtTokens
	}
	s.usage.Input += in
	s.usage.Output += out
	s.usage.Reasoning += u.ThoughtTokens
	s.usage.CacheRead += u.CachedReadTokens
	s.usage.CacheWrite += u.CachedWriteTokens
}
