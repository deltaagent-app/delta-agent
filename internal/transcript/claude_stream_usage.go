package transcript

import (
	"encoding/json"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

// streamedBytesPerToken estimates the output of a call that was cut off
// before it reported any.
const streamedBytesPerToken = 4

// claudeStreamCalls follows the API calls of a --print stream. Its result
// record has the usage and Claude Code's own cost (final). A stream that ends
// before it, because the person stopped the reply or it ran out of time, was
// billed all the same: its calls so far are added up and priced at list
// rates.
type claudeStreamCalls struct {
	prices *pricing.Catalog
	final  *model.Usage
	calls  []*claudeStreamCall
}

type claudeStreamCall struct {
	id, model string
	tokens    claudeTokens
	write1h   int64
	// streamed is the size of the text, thinking and tool input so far.
	streamed int64
}

// call is the call named id, a new one when it was not seen yet. A record
// without an id is about the newest.
func (c *claudeStreamCalls) call(id string) *claudeStreamCall {
	for _, call := range c.calls {
		if call.id == id {
			return call
		}
	}
	if n := len(c.calls); id == "" && n > 0 {
		return c.calls[n-1]
	}
	call := &claudeStreamCall{id: id}
	c.calls = append(c.calls, call)
	return call
}

func (c *claudeStreamCall) add(name string, u *claudeMessageUsage) {
	if name != "" && name != claudeSyntheticModel {
		c.model = name
	}
	if u == nil {
		return
	}
	t := claudeTokens{input: u.InputTokens, output: u.OutputTokens, cacheRead: u.CacheReadInputTokens, cacheWrite: u.CacheCreationInputTokens}
	if d := u.OutputTokensDetails; d != nil {
		t.reasoning = d.ThinkingTokens
	}
	c.tokens = c.tokens.max(t)
	if w := u.CacheCreation; w != nil {
		c.write1h = max(c.write1h, w.Ephemeral1hInputTokens)
	}
}

// event reads the event of a stream_event record.
func (c *claudeStreamCalls) event(raw json.RawMessage) {
	var e struct {
		Type    string
		Message struct {
			ID, Model string
			Usage     *claudeMessageUsage
		}
		Usage *claudeMessageUsage
		Delta struct {
			Text, Thinking string
			PartialJSON    string `json:"partial_json"`
		}
	}
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	switch e.Type {
	case "message_start":
		c.call(e.Message.ID).add(e.Message.Model, e.Message.Usage)
	case "message_delta":
		if len(c.calls) > 0 {
			c.call("").add("", e.Usage)
		}
	case "content_block_delta":
		if len(c.calls) > 0 {
			c.call("").streamed += int64(len(e.Delta.Text) + len(e.Delta.Thinking) + len(e.Delta.PartialJSON))
		}
	}
}

// assistant reads an assistant record.
func (c *claudeStreamCalls) assistant(line []byte) {
	var rec struct {
		Message struct {
			ID, Model string
			Usage     *claudeMessageUsage
		}
	}
	if json.Unmarshal(line, &rec) != nil || rec.Message.Usage == nil || rec.Message.Model == claudeSyntheticModel {
		return
	}
	c.call(rec.Message.ID).add(rec.Message.Model, rec.Message.Usage)
}

// usage is what the stream reported, or what its calls add up to; nil when it
// made none.
func (c *claudeStreamCalls) usage() *model.Usage {
	if c.final != nil || len(c.calls) == 0 {
		return c.final
	}
	var sum model.Usage
	for _, call := range c.calls {
		t := call.tokens
		sum.Input += t.input
		sum.Output += t.output
		sum.Reasoning += t.reasoning
		sum.CacheRead += t.cacheRead
		sum.CacheWrite += t.cacheWrite
		if call.model != "" {
			sum.Model = call.model
		}
		// Only the cost is estimated: the counters stay what was reported.
		t.output = max(t.output, call.streamed/streamedBytesPerToken)
		if p, ok := claudePrice(c.prices, "", call.model); ok {
			sum.CostUSD += claudeCallCost(p, t, call.write1h)
		}
	}
	return &sum
}
