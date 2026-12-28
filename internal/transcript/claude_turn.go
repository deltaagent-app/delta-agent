package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

var (
	ErrClaudeStream = errors.New("incomplete or unsupported Claude chat stream")
	// ErrClaudeNoInit is a stream that ended before its init frame: Claude
	// Code, or what launches it, exited before a session began.
	ErrClaudeNoInit = errors.New("Claude chat stream ended before it began")
	// ErrClaudeSurface is an init frame that advertises more, less or other
	// than the step was given. It is an ErrClaudeStream too.
	ErrClaudeSurface = fmt.Errorf("%w: unexpected tools", ErrClaudeStream)
)

// ClaudeTools is everything a chat stream may advertise and call: the tools
// of one MCP server. The zero value is none.
type ClaudeTools struct {
	Server string
	Tools  []string
}

// Names are the tools as Claude Code names them.
func (t ClaudeTools) Names() []string {
	out := make([]string, len(t.Tools))
	for i, name := range t.Tools {
		out[i] = "mcp__" + t.Server + "__" + name
	}
	return out
}

// claudeSurface is what an init frame says the session has.
type claudeSurface struct {
	Tools   []string
	Servers []struct{ Name, Status string } `json:"mcp_servers"`
	Skills  []json.RawMessage
	Slash   []json.RawMessage `json:"slash_commands"`
	Plugins []struct{ Path string }
}

// only reports whether the session has exactly t: no other tool or server,
// and, for a step with tools, no skill, command or plugin from outside
// Claude Code either (a step without tools runs in safe mode, which turns
// those off).
func (s claudeSurface) only(t ClaudeTools) bool {
	if s.Tools == nil || s.Servers == nil {
		return false
	}
	if t.Server == "" {
		return len(s.Tools) == 0 && len(s.Servers) == 0
	}
	want, got := t.Names(), slices.Clone(s.Tools)
	slices.Sort(want)
	slices.Sort(got)
	return slices.Equal(want, got) && len(s.Servers) == 1 &&
		s.Servers[0].Name == t.Server && s.Servers[0].Status == "connected" &&
		len(s.Skills) == 0 && len(s.Slash) == 0 &&
		!slices.ContainsFunc(s.Plugins, func(p struct{ Path string }) bool { return p.Path != "builtin" })
}

// toolBlock is a content block as far as tools go.
type toolBlock struct{ Type, Name string }

// allowed reports whether a block is no tool use, or that of a named tool.
func (b toolBlock) allowed(names []string) bool {
	return !strings.Contains(b.Type, "tool") || b.Type == "tool_use" && slices.Contains(names, b.Name)
}

// ReadClaudeTurn handles a single --print stream, not a Work transcript.
// The launcher disables capabilities before exec. Verify the advertised
// surface too, before accepting any text: exactly tools, and no use of
// another. Never relay raw records or errors. began, unless nil, is told the
// exact model once the session begins, so a reply cut short has it too. The
// usage of a reply cut short is that of its calls so far, at prices.
func ReadClaudeTurn(r io.Reader, prices *pricing.Catalog, limit int, tools ClaudeTools, began, emit func(string)) (string, *model.Usage, error) {
	names := tools.Names()
	var draft strings.Builder
	var reply, name string
	calls := claudeStreamCalls{prices: prices}
	s := bufio.NewScanner(io.LimitReader(r, 8<<20))
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		var f struct {
			Type, Subtype, Model, Result string
			Error                        bool    `json:"is_error"`
			Stop                         string  `json:"stop_reason"`
			Cost                         float64 `json:"total_cost_usd"`
			Usage                        *claudeMessageUsage
			Event                        json.RawMessage
			Message                      struct{ Content json.RawMessage }
		}
		if json.Unmarshal(s.Bytes(), &f) != nil || reply != "" {
			return "", calls.usage(), ErrClaudeStream
		}
		switch f.Type {
		case "system":
			if f.Subtype == "init" {
				var has claudeSurface
				if name != "" || f.Model == "" {
					return "", nil, ErrClaudeStream
				}
				if json.Unmarshal(s.Bytes(), &has) != nil || !has.only(tools) {
					return "", nil, ErrClaudeSurface
				}
				name = f.Model
				if began != nil {
					began(name)
				}
			}
		case "stream_event":
			var e struct {
				Type  string
				Block toolBlock `json:"content_block"`
				Delta struct{ Type, Text string }
			}
			if json.Unmarshal(f.Event, &e) != nil || name == "" || !e.Block.allowed(names) {
				return "", calls.usage(), ErrClaudeStream
			}
			calls.event(f.Event)
			if e.Type == "message_start" {
				// Text before a tool call is not the reply: the result holds
				// the last message alone, and so does the draft.
				draft.Reset()
			}
			if e.Type == "content_block_delta" && e.Delta.Type == "text_delta" {
				draft.WriteString(e.Delta.Text)
				if draft.Len() > limit {
					return "", calls.usage(), ErrClaudeStream
				}
				emit(draft.String())
			}
		case "assistant":
			var blocks []toolBlock
			_ = json.Unmarshal(f.Message.Content, &blocks)
			if slices.ContainsFunc(blocks, func(b toolBlock) bool { return !b.allowed(names) }) {
				return "", calls.usage(), ErrClaudeStream
			}
			calls.assistant(s.Bytes())
		case "result":
			if u := f.Usage; u != nil {
				calls.final = claudeResultUsage(name, u, f.Cost)
			}
			if name == "" || f.Error || f.Subtype != "success" || f.Stop != "end_turn" || strings.TrimSpace(f.Result) == "" || len(f.Result) > limit {
				return "", calls.usage(), ErrClaudeStream
			}
			reply = f.Result
		}
	}
	if s.Err() == nil && name == "" {
		return "", calls.usage(), ErrClaudeNoInit
	}
	if s.Err() != nil || reply == "" {
		return "", calls.usage(), ErrClaudeStream
	}
	return reply, calls.usage(), nil
}
