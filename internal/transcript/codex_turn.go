package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

var (
	// ErrCodexStream is a turn that did not come to a usable reply. Its text
	// names Codex's own code for it at most, never what Codex wrote.
	ErrCodexStream = errors.New("incomplete or unsupported Codex chat stream")
	// ErrCodexNoThread is a stream that ended before a thread began: Codex,
	// or what launches it, exited.
	ErrCodexNoThread = errors.New("Codex chat stream ended before it began")
	// ErrCodexSurface is a thread that is not isolated, or one that did
	// something no tool of the turn can do. It is an ErrCodexStream too.
	ErrCodexSurface = fmt.Errorf("%w: not isolated", ErrCodexStream)
	// ErrCodexSignIn is a sign-in OpenAI refused, ErrCodexLimit a plan with
	// no usage left.
	ErrCodexSignIn = errors.New("Codex's sign-in was refused")
	ErrCodexLimit  = errors.New("the Codex plan has no usage left")
)

const (
	// maxCodexLine bounds one message. Codex repeats the input it was given
	// in some, escaped once more.
	maxCodexLine = 8 << 20
	// maxCodexArguments bounds what the model may pass to a tool.
	maxCodexArguments = 256 << 10
	// maxCodexStream bounds all of a turn's messages.
	maxCodexStream = 64 << 20
)

// CodexChat is one reply to write with `codex app-server`.
//
// The app server speaks JSON-RPC, a message a line, over its standard input
// and output. The thread is started isolated: it has the tools given here and
// no other, and reads none of Codex's files. A build that does not know the
// flag ignores it, so the thread is used only when its answer repeats it, and
// a turn that does anything else after all is ended.
type CodexChat struct {
	// Model and Effort are empty for Codex's own default.
	Model, Effort string
	// Base and Developer are the instructions. Both are always sent: left
	// out, Codex takes its own.
	Base, Developer string
	Input           string
	Tools           []CodexTool
	// Call runs one of Tools and returns the text for the model; failed marks
	// a refusal, which the text explains.
	Call func(name string, input json.RawMessage) (text string, failed bool)

	Prices *pricing.Catalog
	// Limit is the largest reply, in bytes.
	Limit int
	// Began is told the exact model once the thread is known to be isolated,
	// and again when OpenAI answers with another. Emit gets the reply so far.
	Began, Emit func(string)
}

// CodexTool is a tool of the client. Its JSON is what thread/start takes.
type CodexTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (t CodexTool) MarshalJSON() ([]byte, error) {
	type plain CodexTool
	return json.Marshal(struct {
		Type string `json:"type"`
		plain
	}{"function", plain(t)})
}

// codexMessage is any message of the app server: an answer (ID), a
// notification (Method) or a request of its own (both).
type codexMessage struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
}

type codexSession struct {
	CodexChat
	in    *bufio.Scanner
	out   io.Writer
	sent  int // requests so far, the id of the newest
	calls codexTurnCalls

	thread string // empty until it is known to be isolated
	draft  strings.Builder
	reply  string // the last whole message
	status string // how the turn ended, once it did
	failed string // Codex's code for why
}

// Write runs the turn over the app server's output r and input w. The usage
// it returns, also with an error, is that of the turn's calls so far, at
// prices: Codex reports no cost.
func (c CodexChat) Write(r io.Reader, w io.Writer) (string, *model.Usage, error) {
	s := &codexSession{CodexChat: c, in: bufio.NewScanner(io.LimitReader(r, maxCodexStream)), out: w, calls: codexTurnCalls{prices: c.Prices}}
	s.in.Buffer(nil, maxCodexLine)
	err := s.run()
	if err != nil {
		return "", s.calls.usage(), err
	}
	return s.reply, s.calls.usage(), nil
}

func (s *codexSession) run() error {
	if err := s.request("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "platform", "title": "Delta Agent", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true}, // for isolatedDynamicTools
	}, nil); err != nil {
		return err
	}
	if err := s.send(map[string]string{"method": "initialized"}); err != nil {
		return err
	}
	if err := s.start(); err != nil {
		return err
	}
	turn := map[string]any{"threadId": s.thread, "input": []any{map[string]string{"type": "text", "text": s.Input}}}
	if s.Effort != "" {
		turn["effort"] = s.Effort
	}
	s.calls.begin(s.Base, s.Developer, s.Input, s.Tools)
	if err := s.request("turn/start", turn, nil); err != nil {
		return err
	}
	for s.status == "" {
		if _, err := s.read(); err != nil {
			return err
		}
	}
	switch {
	case s.status != "completed":
		s.calls.refused()
		return s.failure()
	case strings.TrimSpace(s.reply) == "" || len(s.reply) > s.Limit:
		return ErrCodexStream
	}
	s.calls.done()
	return nil
}

// start opens the thread and refuses one that is not isolated.
func (s *codexSession) start() error {
	tools := s.Tools
	if tools == nil {
		tools = []CodexTool{}
	}
	thread := map[string]any{
		"isolatedDynamicTools": true, "dynamicTools": tools, "ephemeral": true, "environments": []any{},
		"cwd": "/chat", "approvalPolicy": "never", "sandbox": "read-only",
		"baseInstructions": s.Base, "developerInstructions": s.Developer,
	}
	if s.Model != "" {
		thread["model"] = s.Model
	}
	var got struct {
		Isolated     bool     `json:"isolatedDynamicTools"`
		Instructions []string `json:"instructionSources"`
		Model        string
		Thread       struct{ ID string }
	}
	if err := s.request("thread/start", thread, &got); err != nil {
		return err
	}
	switch {
	case !got.Isolated:
		return fmt.Errorf("%w: this Codex does not confirm isolatedDynamicTools", ErrCodexSurface)
	case len(got.Instructions) > 0:
		return fmt.Errorf("%w: it loaded instructions of its own", ErrCodexSurface)
	case got.Thread.ID == "" || got.Model == "":
		return ErrCodexStream
	}
	s.thread = got.Thread.ID
	s.model(got.Model)
	return nil
}

func (s *codexSession) model(name string) {
	if s.calls.model = name; s.calls.asked == "" {
		s.calls.asked = name
	}
	if s.Began != nil {
		s.Began(name)
	}
}

func (s *codexSession) send(v any) error {
	b, err := json.Marshal(v)
	if err == nil {
		_, err = s.out.Write(append(b, '\n'))
	}
	if err != nil {
		return s.ended()
	}
	return nil
}

// request asks for method and reads up to its answer.
func (s *codexSession) request(method string, params, result any) error {
	s.sent++
	id := s.sent
	if err := s.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		m, err := s.read()
		if err != nil {
			return err
		}
		if m.Method != "" || string(m.ID) != fmt.Sprint(id) {
			continue
		}
		if len(m.Error) > 0 && string(m.Error) != "null" {
			return fmt.Errorf("%w: it refused %s", ErrCodexStream, method)
		}
		if result != nil && json.Unmarshal(m.Result, result) != nil {
			return ErrCodexStream
		}
		return nil
	}
}

// ended is the error of a stream that stopped.
func (s *codexSession) ended() error {
	if s.thread == "" {
		return ErrCodexNoThread
	}
	return ErrCodexStream
}

// read takes the next message and handles it, unless it is an answer.
func (s *codexSession) read() (codexMessage, error) {
	var m codexMessage
	if !s.in.Scan() {
		if s.in.Err() != nil {
			return m, ErrCodexStream
		}
		return m, s.ended()
	}
	if json.Unmarshal(s.in.Bytes(), &m) != nil {
		return m, ErrCodexStream
	}
	switch {
	case m.Method == "":
		return m, nil
	case len(m.ID) > 0:
		return m, s.asked(m)
	}
	return m, s.told(m)
}

// asked answers a request of Codex. The only one an isolated thread has a
// reason to make is a call of a tool it was given: a request to approve a
// command, for one, means that it has more.
func (s *codexSession) asked(m codexMessage) error {
	var call struct {
		Tool      string
		Namespace *string
		Arguments json.RawMessage
	}
	if m.Method != "item/tool/call" || s.thread == "" || json.Unmarshal(m.Params, &call) != nil ||
		call.Namespace != nil && *call.Namespace != "" ||
		!slices.ContainsFunc(s.Tools, func(t CodexTool) bool { return t.Name == call.Tool }) {
		_ = s.send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "not available"}})
		return fmt.Errorf("%w: it asked for %s", ErrCodexSurface, codexName(m.Method))
	}
	text, failed := "the input is too large", true
	if len(call.Arguments) <= maxCodexArguments {
		text, failed = s.Call(call.Tool, call.Arguments)
	}
	s.calls.sent += int64(len(text))
	return s.send(map[string]any{"id": m.ID, "result": map[string]any{
		"success": !failed, "contentItems": []any{map[string]string{"type": "inputText", "text": text}},
	}})
}

// codexItems are what a turn of an isolated thread is made of. Any other item
// (a command, a file change, a web search, another agent) comes from a tool
// that nobody gave it.
var codexItems = []string{"userMessage", "agentMessage", "reasoning", "dynamicToolCall", "contextCompaction"}

// told follows a notification. Those that say nothing about the reply are
// passed over.
func (s *codexSession) told(m codexMessage) error {
	switch m.Method {
	case "item/started", "item/completed":
		var p struct{ Item struct{ Type, Text string } }
		if json.Unmarshal(m.Params, &p) != nil {
			return ErrCodexStream
		}
		if !slices.Contains(codexItems, p.Item.Type) {
			return fmt.Errorf("%w: it has an item %s", ErrCodexSurface, codexName(p.Item.Type))
		}
		if p.Item.Type == "agentMessage" || p.Item.Type == "reasoning" {
			s.calls.open = true
		}
		if p.Item.Type != "agentMessage" {
			return nil
		}
		// Text before a tool call is not the reply: the last message is, and
		// so is the draft.
		if s.draft.Reset(); m.Method == "item/completed" {
			s.reply = p.Item.Text
		}
	case "item/agentMessage/delta":
		var p struct{ Delta string }
		if json.Unmarshal(m.Params, &p) != nil || s.draft.Len()+len(p.Delta) > s.Limit {
			return ErrCodexStream
		}
		s.draft.WriteString(p.Delta)
		s.calls.streamed += int64(len(p.Delta))
		if s.Emit != nil {
			s.Emit(s.draft.String())
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var p struct{ Delta string }
		_ = json.Unmarshal(m.Params, &p)
		s.calls.streamed += int64(len(p.Delta))
	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage struct{ Total, Last codexChatTotals }
		}
		if json.Unmarshal(m.Params, &p) == nil {
			s.calls.count(codexTotals(p.TokenUsage.Total), codexTotals(p.TokenUsage.Last))
		}
	case "model/rerouted":
		var p struct{ ToModel string }
		if json.Unmarshal(m.Params, &p) == nil && p.ToModel != "" {
			s.model(p.ToModel)
		}
	case "error":
		var p struct {
			Error     codexTurnError
			WillRetry bool
		}
		if json.Unmarshal(m.Params, &p) == nil && !p.WillRetry {
			s.failed = p.Error.code()
		}
	case "turn/completed":
		var p struct {
			Turn struct {
				Status string
				Error  *codexTurnError
			}
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Turn.Status == "" {
			return ErrCodexStream
		}
		if s.status = p.Turn.Status; p.Turn.Error != nil {
			s.failed = p.Turn.Error.code()
		}
	}
	return nil
}

// codexTurnError is why a turn failed. Its message is not read: it can quote
// the conversation.
type codexTurnError struct{ CodexErrorInfo json.RawMessage }

// code is Codex's name for the error: a string, or the one key of an object.
func (e codexTurnError) code() string {
	var name string
	if json.Unmarshal(e.CodexErrorInfo, &name) == nil {
		return name
	}
	var detail map[string]json.RawMessage
	_ = json.Unmarshal(e.CodexErrorInfo, &detail)
	for name = range detail {
		return name
	}
	return ""
}

func (s *codexSession) failure() error {
	switch s.failed {
	case "unauthorized":
		return ErrCodexSignIn
	case "usageLimitExceeded":
		return ErrCodexLimit
	}
	return fmt.Errorf("%w: the turn ended %s (%s)", ErrCodexStream, codexName(s.status), codexName(s.failed))
}

var codexNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z/_]{0,63}$`)

// codexName is a name of the protocol as an error may carry it: anything of
// another shape is not repeated.
func codexName(s string) string {
	if !codexNameRE.MatchString(s) {
		return "without a known name"
	}
	return s
}

// codexChatTotals is codexTotals as the app server writes it.
type codexChatTotals struct {
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
	TotalTokens           int64 `json:"totalTokens"`
}

// codexTurnCalls adds up the model calls of a turn and prices each by its own
// prompt, as codexUsageTally does for a task. The totals are the thread's, so
// what a report adds to the one before is one call. A turn that was stopped
// reports the call before it once more, which adds nothing.
//
// The call that was being answered then is never reported, though it is
// billed: it is estimated from what was sent and streamed, so that stopping
// replies does not get around a spend limit. Only the cost is: the counters
// stay what Codex reported.
type codexTurnCalls struct {
	prices *pricing.Catalog
	// model answers now. asked is the one the thread began with, whose price
	// stands in for one that has none: a reply is never free for that.
	model, asked string
	total        codexTotals
	cost         float64
	calls        int
	// sent is the size of all the thread holds that the model did not write.
	sent int64
	// open is set while a call is being answered, and streamed is the size of
	// its answer so far.
	open     bool
	streamed int64
	prompt   int64 // of the last whole call
}

func (c *codexTurnCalls) begin(base, developer, input string, tools []CodexTool) {
	b, _ := json.Marshal(tools)
	c.sent, c.open = int64(len(base)+len(developer)+len(input)+len(b)), true
}

func (c *codexTurnCalls) count(total, last codexTotals) {
	added, ok := total.since(c.total)
	if !ok {
		added = last // the count started over
	}
	c.total = total
	if added == (codexTotals{}) {
		return
	}
	c.calls++
	if c.prompt = last.InputTokens; c.prompt == 0 {
		c.prompt = added.InputTokens
	}
	c.price(added.tokens(), c.prompt)
	c.open, c.streamed = false, 0
}

func (c *codexTurnCalls) price(t pricing.Tokens, prompt int64) {
	p, ok := CodexPrice(c.prices, "", c.model)
	if !ok {
		p, ok = CodexPrice(c.prices, "", c.asked)
	}
	if ok {
		c.cost += p.Cost(t, prompt)
	}
}

// done: the turn completed, so every call was reported.
func (c *codexTurnCalls) done() { c.open = false }

// refused: the turn failed. A call nothing came back from was not answered.
func (c *codexTurnCalls) refused() { c.open = c.open && c.streamed > 0 }

// usage is what the calls add up to; nil when the turn made none.
func (c *codexTurnCalls) usage() *model.Usage {
	if c.open {
		c.open = false
		c.calls++
		prompt := max(c.sent/streamedBytesPerToken, c.prompt)
		c.price(pricing.Tokens{Input: prompt, Output: c.streamed / streamedBytesPerToken}, prompt)
	}
	if c.calls == 0 {
		return nil
	}
	t := c.total
	return &model.Usage{Input: t.InputTokens, Output: t.OutputTokens, Reasoning: t.ReasoningOutputTokens,
		CacheRead: t.CachedInputTokens, CacheWrite: t.CacheWriteInputTokens, CostUSD: c.cost, Model: c.model}
}
