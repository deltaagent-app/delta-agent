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
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/pricing"
)

// claudeSyntheticModel names the assistant records Claude Code writes itself
// (API errors, interruptions). They carry no real usage or model.
const claudeSyntheticModel = "<synthetic>"

// claudeProvider is the models.dev provider whose list prices a Claude call is
// priced at.
const claudeProvider = "anthropic"

// errClaudeLogShrank reports that a scanned log is now shorter than the
// offset the tally reached, so the file was truncated or replaced.
var errClaudeLogShrank = errors.New("transcript: claude log shrank")

// claudeTokens is the token accounting of one API call.
type claudeTokens struct {
	input, output, reasoning, cacheRead, cacheWrite int64
}

func (a claudeTokens) max(b claudeTokens) claudeTokens {
	return claudeTokens{
		input:      max(a.input, b.input),
		output:     max(a.output, b.output),
		reasoning:  max(a.reasoning, b.reasoning),
		cacheRead:  max(a.cacheRead, b.cacheRead),
		cacheWrite: max(a.cacheWrite, b.cacheWrite),
	}
}

func (a claudeTokens) add(b claudeTokens) claudeTokens {
	return claudeTokens{
		input:      a.input + b.input,
		output:     a.output + b.output,
		reasoning:  a.reasoning + b.reasoning,
		cacheRead:  a.cacheRead + b.cacheRead,
		cacheWrite: a.cacheWrite + b.cacheWrite,
	}
}

func (a claudeTokens) sub(b claudeTokens) claudeTokens {
	return claudeTokens{
		input:      a.input - b.input,
		output:     a.output - b.output,
		reasoning:  a.reasoning - b.reasoning,
		cacheRead:  a.cacheRead - b.cacheRead,
		cacheWrite: a.cacheWrite - b.cacheWrite,
	}
}

// claudeCall is one API call the tally has counted.
type claudeCall struct {
	tokens claudeTokens
	// write1h is the part of tokens.cacheWrite written to the one-hour cache.
	write1h int64
	// write5m is the part written to the five-minute cache, when the record
	// breaks the writes down.
	write5m int64
	// model is the model that answered the call, empty when no record of it
	// named one.
	model string
	// cost is the call's list price as of tokens.
	cost float64
	// at is when the call's first record was written, in Unix milliseconds;
	// zero when the record had no readable timestamp.
	at   int64
	main bool
	// after marks a call made after the newest cost-state record.
	after bool
	// counted marks a main-log call the context tally has counted.
	counted bool
}

// claudeExit is a cost-state record: the totals Claude Code appends to the
// main log as its process exits.
type claudeExit struct {
	tokens claudeTokens
	cost   float64
	// models is the per-model token usage of the record. Delta Agent prices it
	// itself when the run's provider is not Anthropic (Claude Code would have
	// priced it at Anthropic's list).
	models []claudeExitModel
}

// claudeExitModel is one model's token totals in a cost-state record.
type claudeExitModel struct {
	model  string
	tokens claudeTokens
}

// claudeUsageTally sums the token usage of a Claude session.
//
// Claude Code writes the usage of each API call on the assistant record of
// that response, not a running total, and repeats it on every record of the
// response (one record per content block) while output_tokens may still grow.
// The tally therefore keys calls by message id, keeps each counter's largest
// value and sums over the calls. Subagents log their calls to
// <session>/subagents/*.jsonl next to the main log; those count as well, as
// they do in Claude Code's own cost record. Every file is scanned on from the
// offset the previous scan reached, so a live session costs one stat per file
// and a read of what was appended.
//
// The per-call sum misses the calls Claude Code makes beside the conversation
// (the session title, summaries) and has no cost. Its cost-state record has
// both, but only as of the last time a process exited; a resumed session
// restores it and keeps counting. The session total is therefore that record
// plus the calls made after it, taken per counter as no less than the call
// sum: a process that was killed wrote no record, so the next one restored an
// older total that lacks the killed process's calls.
//
// The cost is the record's plus the list price of each call made after it,
// or, before any record, the list price of every call. A running session's
// cost therefore rises with its calls, and settles on Claude Code's own figure
// once its record covers every call. A killed process leaves the estimate.
// Unlike the tokens, the cost is not raised to the call sum: the record is
// Claude Code's own price, which list prices only approximate.
type claudeUsageTally struct {
	// prices prices each call; nil prices from the snapshot built into the
	// binary.
	prices *pricing.Catalog
	// provider is the models.dev provider whose prices apply to the calls;
	// empty is anthropic (Claude Code's own provider).
	provider string

	offsets map[string]int64
	calls   map[string]*claudeCall
	anon    int
	total   claudeTokens
	model   string
	// listed sums the list price of every call.
	listed float64
	// lastMain is the newest main-log call with a prompt, nil before one.
	lastMain *claudeCall
	// cacheTTL is the lifetime of the main log's newest cache write: an hour
	// or five minutes, zero before a write that says which.
	cacheTTL time.Duration

	// exit is the newest cost-state record of the main log, nil before one.
	exit *claudeExit
	// resumedAt is when the first main-log call after exit was written, in
	// Unix milliseconds, and zero until one is seen. The process that exited
	// had stopped by then, so a subagent call made from it on belongs to the
	// resumed process, and one made before it is in the record.
	resumedAt int64
	// after sums the calls made after exit, afterCalls counts them and
	// afterCost sums their list price.
	after      claudeTokens
	afterCalls int
	afterCost  float64

	// until, when set, leaves out records written after it, so a log that a
	// later attempt resumed can be counted as of an earlier attempt's end.
	until time.Time
	// cutOff is set once a new main-log call written after until has been
	// seen. A cost-state record has no time of its own, so one that follows
	// such a call is left out by its position: a later process wrote it.
	cutOff bool

	// context follows the main log's context from its since on: each
	// call's prompt and the compact_boundary records.
	context contextTally
}

// newClaudeUsageTally returns a tally that prices with prices at provider
// (empty is anthropic), counts the context of the calls from since on and
// leaves out what was written after until; a zero time sets no bound.
func newClaudeUsageTally(prices *pricing.Catalog, provider string, since, until time.Time) claudeUsageTally {
	return claudeUsageTally{prices: prices, provider: provider, until: until, context: contextTally{since: since}}
}

// ClaudeLogUsage counts and prices the usage of a Claude session log and its
// subagent logs in one pass, the same way a live source does, cost-state
// records included. It prices Anthropic's Claude models. A non-zero until
// leaves out records whose timestamp is after it, and cost-state records that
// follow a new main-log call after it; records without a readable timestamp
// always count. A non-zero since counts the context (Usage.Context) of the
// calls from then on only, as RunRef.Since does; the totals are the session's.
// recorded is the cost of the newest cost-state record counted, zero without
// one: Claude Code's own figure, all a run stored before Delta Agent priced
// Claude calls itself. A missing log returns ErrNoTranscript.
func ClaudeLogUsage(ctx context.Context, mainPath string, since, until time.Time, prices *pricing.Catalog) (u Usage, recorded float64, err error) {
	return ClaudeLogUsageWithProvider(ctx, mainPath, claudeProvider, since, until, prices)
}

// ClaudeLogUsageWithProvider is ClaudeLogUsage with the models.dev provider
// whose prices apply: opencode-go for a Claude Code run on opencode-go/<model>,
// else empty or anthropic. With another provider, cost-state records are
// priced from their per-model tokens at that provider's list rather than
// trusted for their Anthropic cost.
func ClaudeLogUsageWithProvider(ctx context.Context, mainPath, provider string, since, until time.Time, prices *pricing.Catalog) (u Usage, recorded float64, err error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, 0, err
	}
	if strings.TrimSpace(mainPath) == "" {
		return Usage{}, 0, fmt.Errorf("%w: claude log path is empty", ErrNoTranscript)
	}
	t := newClaudeUsageTally(prices, provider, since, until)
	if u, _, err = t.update(ctx, mainPath); err != nil {
		return Usage{}, 0, err
	}
	if t.exit != nil {
		recorded = t.exit.cost
	}
	return u, recorded, nil
}

// update scans what was appended since the last update and returns the
// session totals, and whether the newest record is a cost-state written after
// the last API call. A log that shrank restarts the count from zero.
func (t *claudeUsageTally) update(ctx context.Context, mainPath string) (Usage, bool, error) {
	err := t.scan(ctx, mainPath)
	if errors.Is(err, errClaudeLogShrank) {
		*t = newClaudeUsageTally(t.prices, t.provider, t.context.since, t.until)
		err = t.scan(ctx, mainPath)
	}
	if err != nil {
		return Usage{}, false, err
	}
	tokens := t.total
	cost := t.listed
	closed := false
	if t.exit != nil {
		tokens = tokens.max(t.exit.tokens.add(t.after))
		closed = t.afterCalls == 0
		if claudePricingProvider(t.provider) == claudeProvider {
			cost = t.exit.cost
			if !closed {
				cost += t.afterCost
			}
		} else {
			// Claude Code's own cost is Anthropic's list; price the record's
			// per-model tokens at the provider that pays instead, plus the
			// calls made after it.
			exitCost := 0.0
			for _, m := range t.exit.models {
				if p, ok := claudePrice(t.prices, t.provider, m.model); ok {
					exitCost += claudeCallCost(p, m.tokens, 0)
				}
			}
			cost = max(t.listed, exitCost+t.afterCost)
		}
	}
	return Usage{
		Input:      tokens.input,
		Output:     tokens.output,
		Reasoning:  tokens.reasoning,
		CacheRead:  tokens.cacheRead,
		CacheWrite: tokens.cacheWrite,
		CostUSD:    cost,
		Model:      t.model,
		Last:       t.lastCall(),
		Context:    t.context.result(),
	}, closed, nil
}

// lastCall describes the newest main-log call, zero before one.
func (t *claudeUsageTally) lastCall() LastCall {
	c := t.lastMain
	if c == nil {
		return LastCall{}
	}
	last := LastCall{
		Prompt:   c.tokens.input + c.tokens.cacheRead + c.tokens.cacheWrite,
		CacheTTL: t.cacheTTL,
	}
	if c.at > 0 {
		last.At = time.UnixMilli(c.at).UTC()
	}
	return last
}

func (t *claudeUsageTally) scan(ctx context.Context, mainPath string) error {
	if t.offsets == nil {
		t.offsets = map[string]int64{}
		t.calls = map[string]*claudeCall{}
	}
	if err := t.scanFile(ctx, mainPath, true); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: claude log %s does not exist", ErrNoTranscript, mainPath)
		}
		if errors.Is(err, errClaudeLogShrank) || ctx.Err() != nil {
			return err
		}
		return fmt.Errorf("transcript: scan claude usage: %w", err)
	}
	for _, path := range claudeSubagentLogs(mainPath) {
		// A subagent log that cannot be read now is retried on the next
		// update; it must not hide the rest of the session's usage.
		if err := t.scanFile(ctx, path, false); err != nil {
			if errors.Is(err, errClaudeLogShrank) || ctx.Err() != nil {
				return err
			}
		}
	}
	return nil
}

func (t *claudeUsageTally) scanFile(ctx context.Context, path string, main bool) error {
	f, err := homefs.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	offset := t.offsets[path]
	if info.Size() < offset {
		return errClaudeLogShrank
	}
	if info.Size() == offset {
		return nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	consumed, err := scanCompleteLines(ctx, f, maxUsageLineBytes, func(line []byte) {
		t.observe(line, main)
	})
	t.offsets[path] = offset + consumed
	return err
}

func (t *claudeUsageTally) observe(line []byte, main bool) {
	// Only the main log carries cost-state records, and the compactions of
	// the conversation whose context the run reports.
	if main {
		if exit, ok := parseClaudeCostState(line); ok {
			if !t.cutOff {
				t.recordExit(exit)
			}
			return
		}
		if cp, ok := parseClaudeCompaction(line); ok {
			if !t.cutOff && (t.until.IsZero() || !cp.at.After(t.until)) {
				t.context.compact(cp.at, cp.before, cp.after, cp.trigger)
			}
			return
		}
	}
	call, ok := parseClaudeUsageLine(line)
	if !ok {
		return
	}
	id := call.id
	if id == "" {
		// Without an id every record counts as a call of its own.
		t.anon++
		id = fmt.Sprintf("\x00anon-%d", t.anon)
	}
	c, seen := t.calls[id]
	if t.pastCutoff(call) {
		// A late record of a call already counted came from the process
		// that was ending; a new call means a later process had started.
		t.cutOff = t.cutOff || (main && !seen)
		return
	}
	// The run's model is the main agent's; subagents may run another one.
	if main && call.model != "" && call.model != claudeSyntheticModel {
		t.model = call.model
	}
	if !seen {
		c = &claudeCall{main: main}
		if !call.at.IsZero() {
			c.at = call.at.UnixMilli()
		}
		if t.exit != nil {
			if main && t.resumedAt == 0 && c.at > 0 {
				t.resume(c.at)
			}
			// A main-log call is after the record by its position; a subagent
			// call by its time, as its log has no position in the main one.
			c.after = main || (t.resumedAt > 0 && c.at >= t.resumedAt)
		}
		if c.after {
			t.afterCalls++
		}
		t.calls[id] = c
	}
	if call.model != "" && call.model != claudeSyntheticModel {
		c.model = call.model
	}
	next := c.tokens.max(call.tokens)
	delta := next.sub(c.tokens)
	c.tokens = next
	c.write1h = max(c.write1h, call.write1h)
	c.write5m = max(c.write5m, call.write5m)
	if main && call.model != claudeSyntheticModel {
		t.noteMain(c, seen)
		t.countContext(c, call.at)
	}
	t.total = t.total.add(delta)
	cost := t.callCost(c)
	added := cost - c.cost
	c.cost = cost
	t.listed += added
	if c.after {
		t.after = t.after.add(delta)
		t.afterCost += added
	}
}

// countContext gives the context tally a main-log call once its records
// report a prompt, and raises the peak should a later record of it report a
// larger one.
func (t *claudeUsageTally) countContext(c *claudeCall, at time.Time) {
	prompt := c.tokens.input + c.tokens.cacheRead + c.tokens.cacheWrite
	if prompt <= 0 {
		return
	}
	if c.counted {
		t.context.grow(prompt)
		return
	}
	c.counted = true
	t.context.call(at, prompt, c.tokens.cacheRead)
}

// noteMain keeps the newest main-log call with a prompt, and the cache
// lifetime its writes show. A late record of an older call does not displace
// a newer one.
func (t *claudeUsageTally) noteMain(c *claudeCall, seen bool) {
	if c.tokens.input+c.tokens.cacheRead+c.tokens.cacheWrite > 0 && (!seen || t.lastMain == nil || t.lastMain == c) {
		t.lastMain = c
	}
	if t.lastMain != c {
		return
	}
	switch {
	case c.write1h > 0:
		t.cacheTTL = time.Hour
	case c.write5m > 0:
		t.cacheTTL = 5 * time.Minute
	}
}

// callCost is a call's list price at its model, or at the run's model when no
// record of the call named one. A model without a list price costs nothing.
func (t *claudeUsageTally) callCost(c *claudeCall) float64 {
	m := c.model
	if m == "" {
		m = t.model
	}
	p, ok := claudePrice(t.prices, t.provider, m)
	if !ok {
		return 0
	}
	return claudeCallCost(p, c.tokens, c.write1h)
}

// recordExit makes a cost-state record the newest: every call counted so far
// happened before it.
func (t *claudeUsageTally) recordExit(e claudeExit) {
	t.exit = &e
	t.resumedAt = 0
	if t.afterCalls > 0 {
		for _, c := range t.calls {
			c.after = false
		}
	}
	t.after, t.afterCalls, t.afterCost = claudeTokens{}, 0, 0
}

// resume marks the start of the process after the newest cost-state record.
// Subagent calls already counted at or after that time belong to it. The main
// log is scanned first, so in practice there are none.
func (t *claudeUsageTally) resume(at int64) {
	t.resumedAt = at
	for _, c := range t.calls {
		if !c.main && !c.after && c.at >= at {
			c.after = true
			t.afterCalls++
			t.after = t.after.add(c.tokens)
			t.afterCost += c.cost
		}
	}
}

// claudePricingProvider is the models.dev provider a Claude run's calls are
// priced from: provider when given, else Anthropic.
func claudePricingProvider(provider string) string {
	if p := strings.TrimSpace(provider); p != "" {
		return p
	}
	return claudeProvider
}

// claudePrice returns the list price of a model at provider (empty is
// anthropic). A dated model id (claude-sonnet-4-5-20250929) that models.dev
// lists only by its alias takes the alias's price.
func claudePrice(prices *pricing.Catalog, provider, modelID string) (pricing.Price, bool) {
	provider = claudePricingProvider(provider)
	if p, ok := prices.Lookup(provider, modelID); ok {
		return p, true
	}
	if alias, date, ok := cutLast(modelID, "-"); ok && len(date) == 8 && strings.Trim(date, "0123456789") == "" {
		return prices.Lookup(provider, alias)
	}
	return pricing.Price{}, false
}

// cutLast is strings.Cut at the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// claudeCallCost prices one API call. Anthropic's input_tokens leaves out the
// cached input and output_tokens includes the thinking, so the counters are
// split into the disjoint ones prices apply to, and the tier is chosen by the
// whole prompt. models.dev lists one cache-write rate, the five-minute
// cache's; a write to the one-hour cache is billed at twice the input rate,
// which is what Claude Code charges for it.
func claudeCallCost(p pricing.Price, tok claudeTokens, write1h int64) float64 {
	write1h = min(max(write1h, 0), tok.cacheWrite)
	reasoning := min(tok.reasoning, tok.output)
	prompt := tok.input + tok.cacheRead + tok.cacheWrite
	cost := p.Cost(pricing.Tokens{
		Input:      tok.input,
		Output:     tok.output - reasoning,
		Reasoning:  reasoning,
		CacheRead:  tok.cacheRead,
		CacheWrite: tok.cacheWrite - write1h,
	}, prompt)
	return cost + float64(write1h)*2*p.RatesFor(prompt).Input/1e6
}

// pastCutoff reports whether a call was recorded after the tally's cutoff.
func (t *claudeUsageTally) pastCutoff(call claudeCallUsage) bool {
	return !t.until.IsZero() && call.at.After(t.until)
}

// claudeSubagentLogs lists the subagent transcripts Claude Code keeps beside
// a session log, <dir>/<session>/subagents/*.jsonl, in name order.
func claudeSubagentLogs(mainPath string) []string {
	dir := filepath.Join(strings.TrimSuffix(mainPath, ".jsonl"), "subagents")
	entries, err := homefs.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// claudeCallUsage is the usage one assistant record reports for its API call.
type claudeCallUsage struct {
	id     string
	model  string
	tokens claudeTokens
	// write1h is the part of tokens.cacheWrite written to the one-hour cache.
	write1h int64
	// write5m is the part written to the five-minute cache.
	write5m int64
	// at is the record's timestamp; zero when it had no readable one.
	at time.Time
}

// usageMarker prefilters records: only lines containing it can carry usage,
// which spares a JSON decode of every tool result.
var usageMarker = []byte(`"usage"`)

// costStateMarker prefilters cost-state records the same way. Text quoted in a
// tool result is escaped, so it does not match.
var costStateMarker = []byte(`"cost-state"`)

// compactBoundaryMarker prefilters the records Claude Code writes where it
// compacted the conversation.
var compactBoundaryMarker = []byte(`"compact_boundary"`)

// claudeCompaction is a compact_boundary record: the context before and
// after the compaction (zero when the record does not say) and what
// triggered it.
type claudeCompaction struct {
	at            time.Time
	before, after int64
	trigger       string
}

// parseClaudeCompaction reads a compact_boundary system record. Claude Code
// writes preTokens, and postTokens in newer versions.
func parseClaudeCompaction(line []byte) (claudeCompaction, bool) {
	if !bytes.Contains(line, compactBoundaryMarker) {
		return claudeCompaction{}, false
	}
	var rec struct {
		Type            string `json:"type"`
		Subtype         string `json:"subtype"`
		Timestamp       string `json:"timestamp"`
		CompactMetadata *struct {
			Trigger    string `json:"trigger"`
			PreTokens  int64  `json:"preTokens"`
			PostTokens int64  `json:"postTokens"`
		} `json:"compactMetadata"`
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Type != "system" || rec.Subtype != "compact_boundary" {
		return claudeCompaction{}, false
	}
	var cp claudeCompaction
	if m := rec.CompactMetadata; m != nil {
		cp.before, cp.after, cp.trigger = m.PreTokens, m.PostTokens, strings.TrimSpace(m.Trigger)
	}
	if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
		cp.at = ts
	}
	return cp, true
}

// parseClaudeCostState reads a cost-state record: per-model token totals and
// the session cost in USD. Output tokens include thinking tokens, as they do
// in each call's usage.
func parseClaudeCostState(line []byte) (claudeExit, bool) {
	if !bytes.Contains(line, costStateMarker) {
		return claudeExit{}, false
	}
	var rec struct {
		Type         string   `json:"type"`
		TotalCostUSD *float64 `json:"totalCostUSD"`
		ModelUsage   map[string]struct {
			InputTokens              int64   `json:"inputTokens"`
			OutputTokens             int64   `json:"outputTokens"`
			ThinkingTokens           int64   `json:"thinkingTokens"`
			CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
			CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
			CostUSD                  float64 `json:"costUSD"`
		} `json:"modelUsage"`
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Type != "cost-state" {
		return claudeExit{}, false
	}
	var e claudeExit
	for model, m := range rec.ModelUsage {
		tokens := claudeTokens{
			input:      m.InputTokens,
			output:     m.OutputTokens,
			reasoning:  m.ThinkingTokens,
			cacheRead:  m.CacheReadInputTokens,
			cacheWrite: m.CacheCreationInputTokens,
		}
		e.tokens = e.tokens.add(tokens)
		e.models = append(e.models, claudeExitModel{model: model, tokens: tokens})
		e.cost += m.CostUSD
	}
	if rec.TotalCostUSD != nil {
		e.cost = *rec.TotalCostUSD
	}
	return e, true
}

type claudeMessageUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	OutputTokensDetails      *struct {
		ThinkingTokens int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	CacheCreation *struct {
		Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
		Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
	} `json:"cache_creation"`
}

// parseClaudeUsageLine extracts message.usage from an assistant record. It is
// separate from parseClaudeLine so callers can account for records whose
// content is empty (for example a turn that produced only tool calls). The
// call is identified by message.id, or requestId on records without one.
func parseClaudeUsageLine(line []byte) (claudeCallUsage, bool) {
	if !bytes.Contains(line, usageMarker) {
		return claudeCallUsage{}, false
	}
	var rec struct {
		Type      string          `json:"type"`
		RequestID string          `json:"requestId"`
		Timestamp string          `json:"timestamp"`
		Message   json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Type != "assistant" {
		return claudeCallUsage{}, false
	}
	if len(bytes.TrimSpace(rec.Message)) == 0 || bytes.Equal(bytes.TrimSpace(rec.Message), []byte("null")) {
		return claudeCallUsage{}, false
	}

	var msg struct {
		ID    string              `json:"id"`
		Model string              `json:"model"`
		Usage *claudeMessageUsage `json:"usage"`
	}
	if err := json.Unmarshal(rec.Message, &msg); err != nil || msg.Usage == nil {
		return claudeCallUsage{}, false
	}
	id := strings.TrimSpace(msg.ID)
	if id == "" {
		id = strings.TrimSpace(rec.RequestID)
	}
	call := claudeCallUsage{
		id:    id,
		model: msg.Model,
		tokens: claudeTokens{
			input:      msg.Usage.InputTokens,
			output:     msg.Usage.OutputTokens,
			cacheRead:  msg.Usage.CacheReadInputTokens,
			cacheWrite: msg.Usage.CacheCreationInputTokens,
		},
	}
	if d := msg.Usage.OutputTokensDetails; d != nil {
		call.tokens.reasoning = d.ThinkingTokens
	}
	if c := msg.Usage.CacheCreation; c != nil {
		call.write1h = c.Ephemeral1hInputTokens
		call.write5m = c.Ephemeral5mInputTokens
	}
	if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
		call.at = ts
	}
	return call, true
}

// scanCompleteLines calls fn for each newline-terminated line of r and
// returns the bytes consumed through the last newline. A trailing line with
// no newline is still being written and is left for the next scan. A line
// longer than limit is skipped whole. The slice passed to fn is only valid
// during the call.
func scanCompleteLines(ctx context.Context, r io.Reader, limit int, fn func([]byte)) (int64, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var (
		consumed, pending int64
		line              []byte
		oversize          bool
	)
	for {
		frag, err := br.ReadSlice('\n')
		pending += int64(len(frag))
		switch {
		case err == nil:
			body := frag[:len(frag)-1]
			if !oversize && len(line)+len(body) <= limit {
				if len(line) == 0 {
					fn(body)
				} else {
					line = append(line, body...)
					fn(line)
				}
			}
			consumed += pending
			pending, line, oversize = 0, line[:0], false
			if err := ctx.Err(); err != nil {
				return consumed, err
			}
		case errors.Is(err, bufio.ErrBufferFull):
			if !oversize && len(line)+len(frag) > limit {
				oversize, line = true, line[:0]
			}
			if !oversize {
				line = append(line, frag...)
			}
		case errors.Is(err, io.EOF):
			return consumed, nil
		default:
			return consumed, err
		}
	}
}
