package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/pricing"
)

// codexDefaultProvider is the provider of a rollout whose session_meta names
// none: Codex's own default.
const codexDefaultProvider = "openai"

// codexOpenCodeGoProvider is models.dev's provider id for OpenCode Go, which
// prices Claude Code and Codex calls on its models. Codex's own provider id
// for Platform-held Go models is platform-opencode-go (agent_providers.go).
const codexOpenCodeGoProvider = "opencode-go"

// codexTotals is a Codex token usage object. input_tokens includes the cached
// and cache-write input, and output_tokens includes the reasoning.
type codexTotals struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

// since returns what t added to an earlier total, and false when any counter
// went down.
func (t codexTotals) since(prev codexTotals) (codexTotals, bool) {
	d := codexTotals{
		InputTokens:           t.InputTokens - prev.InputTokens,
		CachedInputTokens:     t.CachedInputTokens - prev.CachedInputTokens,
		CacheWriteInputTokens: t.CacheWriteInputTokens - prev.CacheWriteInputTokens,
		OutputTokens:          t.OutputTokens - prev.OutputTokens,
		ReasoningOutputTokens: t.ReasoningOutputTokens - prev.ReasoningOutputTokens,
		TotalTokens:           t.TotalTokens - prev.TotalTokens,
	}
	ok := d.InputTokens >= 0 && d.CachedInputTokens >= 0 && d.CacheWriteInputTokens >= 0 &&
		d.OutputTokens >= 0 && d.ReasoningOutputTokens >= 0
	return d, ok
}

// tokens splits Codex's overlapping counters into the disjoint ones prices
// apply to.
func (t codexTotals) tokens() pricing.Tokens {
	return pricing.Tokens{
		Input:      max(t.InputTokens-t.CachedInputTokens-t.CacheWriteInputTokens, 0),
		CacheRead:  t.CachedInputTokens,
		CacheWrite: t.CacheWriteInputTokens,
		Output:     max(t.OutputTokens-t.ReasoningOutputTokens, 0),
		Reasoning:  t.ReasoningOutputTokens,
	}
}

// codexCall is the usage one token_count event added.
type codexCall struct {
	tokens pricing.Tokens
	prompt int64
}

// codexUsageTally reads a rollout's usage and prices it.
//
// Codex writes a token_count event after each model call with the session's
// running totals, and names the model in each turn's turn_context record.
// The totals are the session's tokens; the cost is the sum of each call's
// increase priced at the model of its turn, tiered by that call's prompt
// (last_token_usage), so a mid-session model switch or a long-context call
// is priced as it was billed. Codex reports no cost of its own.
//
// The rollout is scanned from its start on from the offset the previous
// update reached, whatever position a transcript Read started at.
type codexUsageTally struct {
	prices *pricing.Catalog
	// pricingProvider is the task's models.dev provider when it differs from
	// the rollout's own (opencode-go for Codex on opencode-go/<model>); it
	// overrides the rollout's session_meta provider.
	pricingProvider string
	// until, when set, leaves out the records written after it, so a rollout
	// that a later attempt resumed can be counted as of an earlier attempt's
	// end.
	until   time.Time
	stopped bool

	offset   int64
	usage    Usage
	has      bool
	provider string
	model    string
	last     codexTotals
	cost     float64
	// lastCall is the newest call's prompt and time.
	lastCall LastCall
	// pending holds calls reported before any turn named its model; the
	// first model named prices them.
	pending []codexCall

	// context follows each call's prompt and the rollout's compactions
	// from its since on.
	context contextTally
}

// CodexLogUsage counts and prices the usage of a Codex rollout in one pass,
// the way a live source does. A non-zero until leaves out records whose
// timestamp is after it; a non-zero since counts the context of the calls
// from then on only, as RunRef.Since does. A missing rollout returns
// ErrNoTranscript.
func CodexLogUsage(ctx context.Context, path string, since, until time.Time, prices *pricing.Catalog) (Usage, error) {
	return CodexLogUsageWithProvider(ctx, path, "", since, until, prices)
}

// CodexLogUsageWithProvider is CodexLogUsage with the models.dev provider
// whose prices apply when the task's model names one (opencode-go for Codex on
// opencode-go/<model>); empty prices from the rollout's own provider.
func CodexLogUsageWithProvider(ctx context.Context, path, provider string, since, until time.Time, prices *pricing.Catalog) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if strings.TrimSpace(path) == "" {
		return Usage{}, fmt.Errorf("%w: codex rollout path is empty", ErrNoTranscript)
	}
	t := codexUsageTally{prices: prices, pricingProvider: provider, until: until, context: contextTally{since: since}}
	return t.update(ctx, path)
}

// update scans what was appended since the last update and returns the
// session's usage. A rollout that shrank is counted again from the start.
func (t *codexUsageTally) update(ctx context.Context, path string) (Usage, error) {
	f, err := homefs.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Usage{}, fmt.Errorf("%w: codex rollout %s does not exist", ErrNoTranscript, path)
		}
		return Usage{}, fmt.Errorf("transcript: open codex rollout: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Usage{}, fmt.Errorf("transcript: stat codex rollout: %w", err)
	}
	if info.Size() < t.offset {
		*t = codexUsageTally{prices: t.prices, pricingProvider: t.pricingProvider, until: t.until, context: contextTally{since: t.context.since}}
	}
	if info.Size() > t.offset && !t.stopped {
		if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
			return Usage{}, fmt.Errorf("transcript: seek codex rollout: %w", err)
		}
		consumed, err := scanCompleteLines(ctx, f, maxUsageLineBytes, t.observe)
		t.offset += consumed
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Usage{}, ctxErr
			}
			return Usage{}, fmt.Errorf("transcript: scan codex usage: %w", err)
		}
	}
	return t.result(), nil
}

func (t *codexUsageTally) result() Usage {
	if !t.has {
		return Usage{}
	}
	u := t.usage
	u.Model = t.model
	u.Last = t.lastCall
	u.CostUSD = t.cost
	u.Context = t.context.result()
	return u
}

func (t *codexUsageTally) observe(line []byte) {
	if t.stopped {
		return
	}
	var rec codexRecord
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	var at time.Time
	if rec.Timestamp != "" {
		if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
			at = ts.UTC()
		}
	}
	if !t.until.IsZero() && at.After(t.until) {
		t.stopped = true
		return
	}
	switch rec.Type {
	case "compacted":
		// Codex replaced the history with a summary. It also writes a
		// context_compacted event for the same compaction.
		t.context.compactOnce(at, 0, 0, "")
	case "session_meta":
		var meta struct {
			ModelProvider string `json:"model_provider"`
		}
		if json.Unmarshal(rec.Payload, &meta) == nil && t.provider == "" {
			t.provider = strings.TrimSpace(meta.ModelProvider)
		}
	case "turn_context":
		var turn struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(rec.Payload, &turn) == nil {
			if m := strings.TrimSpace(turn.Model); m != "" {
				t.setModel(m)
			}
		}
	case "event_msg":
		var payload struct {
			Type string          `json:"type"`
			Info *codexTokenInfo `json:"info"`
		}
		if json.Unmarshal(rec.Payload, &payload) != nil {
			return
		}
		switch {
		case payload.Type == "token_count" && payload.Info != nil:
			t.count(*payload.Info, at)
		case payload.Type == "context_compacted":
			t.context.compactOnce(at, 0, 0, "")
		}
	}
}

// count takes one token_count event: the session totals as of a call made at
// at (zero when its record had no time).
func (t *codexUsageTally) count(info codexTokenInfo, at time.Time) {
	if last := info.LastTokenUsage; last != nil && last.InputTokens == 0 && last.TotalTokens > 0 {
		// The event after a compaction reports no call, only the size of
		// the history the compaction left.
		t.context.sized(last.TotalTokens)
	}
	total := info.TotalTokenUsage
	t.usage = Usage{
		Input:         total.InputTokens,
		Output:        total.OutputTokens,
		Reasoning:     total.ReasoningOutputTokens,
		CacheRead:     total.CachedInputTokens,
		CacheWrite:    total.CacheWriteInputTokens,
		ContextWindow: info.ModelContextWindow,
	}
	t.has = true

	added, ok := total.since(t.last)
	t.last = total
	if !ok {
		// The totals went down, so the count started over: only the call
		// itself is known to be new.
		if info.LastTokenUsage == nil {
			return
		}
		added = *info.LastTokenUsage
	}
	if added == (codexTotals{}) {
		// Codex repeats the totals on events that follow no new call.
		return
	}
	prompt, cached := added.InputTokens, added.CachedInputTokens
	if info.LastTokenUsage != nil && info.LastTokenUsage.InputTokens > 0 {
		prompt, cached = info.LastTokenUsage.InputTokens, info.LastTokenUsage.CachedInputTokens
	}
	// input_tokens includes the cached input: it is the whole prompt.
	t.lastCall = LastCall{Prompt: prompt, At: at}
	t.context.call(at, prompt, cached)
	call := codexCall{tokens: added.tokens(), prompt: prompt}
	if t.model == "" {
		t.pending = append(t.pending, call)
		return
	}
	t.price(call)
}

func (t *codexUsageTally) setModel(m string) {
	t.model = m
	for _, call := range t.pending {
		t.price(call)
	}
	t.pending = nil
}

// price adds a call's cost at the current model. A model without a list
// price adds nothing.
func (t *codexUsageTally) price(call codexCall) {
	provider := t.pricingProvider
	if provider == "" {
		provider = t.provider
	}
	if p, ok := CodexPrice(t.prices, provider, t.model); ok {
		t.cost += p.Cost(call.tokens, call.prompt)
	}
}

// CodexPrice returns the list price of a Codex call's model from provider:
// the task's pricing provider when one applies, else the rollout's
// model_provider. Delta Agent's Codex provider id for OpenCode Go
// (platform-opencode-go) and OpenCode Go's own id price from models.dev's
// opencode-go entries, without falling back to OpenAI, whose list has some of
// the same model ids at different prices. Any other non-empty provider falls
// back to OpenAI's list, as Codex's own providers do.
func CodexPrice(prices *pricing.Catalog, provider, modelID string) (pricing.Price, bool) {
	provider = strings.TrimSpace(provider)
	switch provider {
	case "":
		provider = codexDefaultProvider
	case "platform-opencode-go", codexOpenCodeGoProvider:
		provider = codexOpenCodeGoProvider
	}
	if p, ok := prices.Lookup(provider, modelID); ok {
		return p, true
	}
	if provider == codexDefaultProvider || provider == codexOpenCodeGoProvider {
		return pricing.Price{}, false
	}
	return prices.Lookup(codexDefaultProvider, modelID)
}
