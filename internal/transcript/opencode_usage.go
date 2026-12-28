package transcript

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf16"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

// opencodeUsageRow is the accounting of one OpenCode message: the legacy
// message.data and the 2.3 session_message.data share these fields, except
// that the legacy row names its model in providerID/modelID and the 2.3 row
// in a model object.
type opencodeUsageRow struct {
	Role string `json:"role"`
	// Legacy summary is a boolean on an assistant, v2 a string on a
	// compaction row. Never retain the summary text.
	Summary    json.RawMessage `json:"summary"`
	Status     string          `json:"status"`
	Reason     string          `json:"reason"`
	ProviderID string          `json:"providerID"`
	ModelID    string          `json:"modelID"`
	Model      json.RawMessage `json:"model"`
	Cost       float64         `json:"cost"`
	Tokens     struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Time struct {
		Completed int64 `json:"completed"`
	} `json:"time"`
	Error json.RawMessage `json:"error"`
}

// done reports whether OpenCode has finished writing the message: an
// assistant row is updated in place while it streams.
func (r opencodeUsageRow) done() bool {
	return r.Time.Completed > 0 || (len(r.Error) > 0 && !bytes.Equal(bytes.TrimSpace(r.Error), []byte("null")))
}

// tokens are already disjoint: OpenCode records input without the cache and
// output without the reasoning.
func (r opencodeUsageRow) tokens() pricing.Tokens {
	return pricing.Tokens{
		Input:      r.Tokens.Input,
		Output:     r.Tokens.Output,
		Reasoning:  r.Tokens.Reasoning,
		CacheRead:  r.Tokens.Cache.Read,
		CacheWrite: r.Tokens.Cache.Write,
	}
}

func (r opencodeUsageRow) modelRef() (provider, model string) {
	if r.ModelID != "" {
		return r.ProviderID, r.ModelID
	}
	return opencodeModelRef(string(r.Model))
}

// opencodeUsageTally counts the main session's context and prices the
// assistant messages OpenCode recorded no cost for.
//
// OpenCode prices each assistant message from models.dev itself and sums
// the costs on the session row, but records zero for a model it reaches
// through a subscription (OpenCode Go, a ChatGPT or Claude login). The
// session's cost is therefore what OpenCode reported plus each zero-cost
// message priced at its own model and prompt size. Messages are folded once,
// in order, as they complete; the tally stops at a message still streaming.
type opencodeUsageTally struct {
	prices *pricing.Catalog
	// until, when set, leaves out the messages created after it.
	until   time.Time
	context contextTally
	// Recovery reads the session totals in full, but only the ended
	// run's context. A later attempt may already have resumed it.
	contextUntil *time.Time

	// seq is the last 2.3 session_message folded; at and id are the last
	// legacy message folded.
	seq int64
	at  int64
	id  string

	tokens pricing.Tokens
	// reported sums the cost OpenCode recorded on the folded messages, and
	// estimated the list price of those it recorded none for.
	reported  float64
	estimated float64

	// claudeAgent maps Claude Agent's model ids to the Anthropic models they
	// resolved to, read once from OpenCode's catalog (claudeAgentRead).
	claudeAgent     map[string]string
	claudeAgentRead bool
}

// OpenCodeClaudeAgentProvider is the provider id of OpenCode's Claude Agent,
// which runs the installed Claude Code (claude-agent/<model>).
const OpenCodeClaudeAgentProvider = "claude-agent"

// opencodeClaudeAgentPlugin is the id of the OpenCode plugin that provides
// Claude Agent: its stored catalog is keyed by it.
const opencodeClaudeAgentPlugin = "opencode.provider.claude-agent"

// opencodeClaudeAgentCatalogKey is the kv key OpenCode 2.3 stores Claude
// Agent's model catalog under: "plugin:", the plugin id as hex UTF-16 code
// units, ":models".
func opencodeClaudeAgentCatalogKey() string {
	var b strings.Builder
	b.WriteString("plugin:")
	for _, u := range utf16.Encode([]rune(opencodeClaudeAgentPlugin)) {
		fmt.Fprintf(&b, "%04x", u)
	}
	b.WriteString(":models")
	return b.String()
}

// OpenCodeClaudeAgentModels reads, from OpenCode's database db, the Anthropic
// model each Claude Agent model id resolved to ("opus" → "claude-opus-5-5").
// Claude Agent's ids are Claude Code's aliases, which name no model a price
// list knows; OpenCode stores what Claude Code resolved them to with the
// catalog it lists. It is forgiving: a store without the catalog (another
// OpenCode, or Claude Agent never connected) answers none.
func OpenCodeClaudeAgentModels(ctx context.Context, db *sql.DB) map[string]string {
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, opencodeClaudeAgentCatalogKey()).Scan(&raw); err != nil {
		return nil
	}
	var catalog struct {
		Models []struct {
			ID            string `json:"id"`
			ResolvedModel string `json:"resolvedModel"`
		} `json:"models"`
	}
	if json.Unmarshal([]byte(raw), &catalog) != nil {
		return nil
	}
	out := map[string]string{}
	for _, m := range catalog.Models {
		// Claude Code's 1M-context suffix names no model a price list knows.
		resolved := strings.TrimSuffix(strings.TrimSpace(m.ResolvedModel), "[1m]")
		if m.ID != "" && resolved != "" {
			out[m.ID] = resolved
		}
	}
	return out
}

// readClaudeAgent loads the Claude Agent catalog once. It must run before a
// fold's query: the store has one connection.
func (t *opencodeUsageTally) readClaudeAgent(ctx context.Context, db *sql.DB) {
	if t.claudeAgentRead {
		return
	}
	t.claudeAgentRead = true
	t.claudeAgent = OpenCodeClaudeAgentModels(ctx, db)
}

// lookup prices provider's model. A Claude Agent model is priced as the
// Anthropic model it resolved to, at list price: Claude Code reports no cost
// on a Claude plan, and OpenCode records none.
func (t *opencodeUsageTally) lookup(provider, model string) (pricing.Price, bool) {
	if strings.EqualFold(strings.TrimSpace(provider), OpenCodeClaudeAgentProvider) {
		resolved, ok := t.claudeAgent[strings.TrimSpace(model)]
		if !ok {
			return pricing.Price{}, false
		}
		provider, model = "anthropic", resolved
	}
	return t.prices.Lookup(provider, model)
}

func (t *opencodeUsageTally) untilMillis() int64 {
	if t.until.IsZero() {
		return math.MaxInt64
	}
	return t.until.UnixMilli()
}

// A summary's prompt sizes the compaction when recorded. Older rows
// omit it, so contextTally uses the previous prompt. The next ordinary
// call supplies the size after, including any history OpenCode retained.
func (t *opencodeUsageTally) foldContext(at time.Time, r opencodeUsageRow, summary bool) {
	if t.contextUntil != nil && at.After(*t.contextUntil) {
		return
	}
	tokens := r.tokens()
	if !summary {
		t.context.call(at, tokens.Prompt(), tokens.CacheRead)
		return
	}
	if !isJSONNull(r.Error) {
		return
	}
	trigger := r.Reason
	if trigger != "auto" && trigger != "manual" {
		trigger = ""
	}
	t.context.compact(at, tokens.Prompt(), 0, trigger)
}

// fold adds a finished assistant message. Legacy summaries are billed
// assistant messages even though they start a new context.
func (t *opencodeUsageTally) fold(at time.Time, r opencodeUsageRow) {
	t.foldContext(at, r, string(r.Summary) == "true")
	tokens := r.tokens()
	t.tokens = t.tokens.Add(tokens)
	if r.Cost > 0 {
		t.reported += r.Cost
		return
	}
	if tokens == (pricing.Tokens{}) {
		return
	}
	provider, model := r.modelRef()
	if p, ok := t.lookup(provider, model); ok {
		t.estimated += p.Cost(tokens, tokens.Prompt())
	}
}

// cost is the session's cost given its totals. Beside its messages a session
// counts calls no message records (compaction summaries). When OpenCode
// reported no cost at all those tokens, the totals beyond the folded
// messages, are priced at the session's model; a session it reported a cost
// for keeps what it reported for them.
func (t *opencodeUsageTally) cost(reported float64, total pricing.Tokens, provider, model string) float64 {
	cost := reported + t.estimated
	if reported > 0 {
		return cost
	}
	if rest := total.Rest(t.tokens); rest != (pricing.Tokens{}) {
		if p, ok := t.lookup(provider, model); ok {
			cost += p.Cost(rest, 0)
		}
	}
	return cost
}

// foldV2 folds the 2.3 assistant and compaction rows written since the last fold.
func (t *opencodeUsageTally) foldV2(ctx context.Context, db *sql.DB, sessionID string) error {
	t.readClaudeAgent(ctx, db)
	rows, err := db.QueryContext(ctx, `
		SELECT seq, type, time_created, data FROM session_message
		WHERE session_id = ? AND type IN ('assistant', 'compaction') AND seq > ? AND time_created <= ?
		ORDER BY seq`, sessionID, t.seq, t.untilMillis())
	if err != nil {
		return fmt.Errorf("transcript: query opencode usage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			seq, created int64
			typ, data    string
		)
		if err := rows.Scan(&seq, &typ, &created, &data); err != nil {
			return fmt.Errorf("transcript: scan opencode usage: %w", err)
		}
		var row opencodeUsageRow
		if json.Unmarshal([]byte(data), &row) == nil {
			at := time.UnixMilli(created)
			if typ == "compaction" {
				// Updated in place. Its tokens, when present, belong to
				// the summary, already covered by the session totals.
				if row.Status == "running" {
					break
				}
				if row.Status == "completed" {
					t.foldContext(at, row, true)
				}
			} else {
				if !row.done() {
					break
				}
				t.fold(at, row)
			}
		}
		t.seq = seq
	}
	return rows.Err()
}

// foldLegacy folds the legacy assistant messages written since the last fold.
func (t *opencodeUsageTally) foldLegacy(ctx context.Context, db *sql.DB, sessionID string) error {
	t.readClaudeAgent(ctx, db)
	rows, err := db.QueryContext(ctx, `
		SELECT id, time_created, data FROM message
		WHERE session_id = ? AND (time_created > ? OR (time_created = ? AND id > ?)) AND time_created <= ?
		ORDER BY time_created, id`, sessionID, t.at, t.at, t.id, t.untilMillis())
	if err != nil {
		return fmt.Errorf("transcript: query opencode usage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id   string
			at   int64
			data string
		)
		if err := rows.Scan(&id, &at, &data); err != nil {
			return fmt.Errorf("transcript: scan opencode usage: %w", err)
		}
		var row opencodeUsageRow
		if json.Unmarshal([]byte(data), &row) == nil && row.Role == "assistant" {
			if !row.done() {
				break
			}
			t.fold(time.UnixMilli(at), row)
		}
		t.at, t.id = at, id
	}
	return rows.Err()
}

// OpenCodeLogContext counts just this run's main-session context, using
// the same message timestamps and ordering as live usage and cost backfill.
func OpenCodeLogContext(ctx context.Context, dbPath, sessionID string, since, until time.Time) (*model.RunContext, error) {
	t := opencodeUsageTally{until: until}
	t.context.since = since
	if err := t.read(ctx, dbPath, sessionID); err != nil {
		return nil, err
	}
	return t.context.result(), nil
}

func (t *opencodeUsageTally) read(ctx context.Context, dbPath, sessionID string) error {
	db, err := openOpenCodeDB(ctx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	v2, err := opencodeHasV2(ctx, db, sessionID)
	if err != nil {
		return err
	}
	if v2 {
		return t.foldV2(ctx, db, sessionID)
	}
	return t.foldLegacy(ctx, db, sessionID)
}

// OpenCodeLogCost prices an OpenCode session as of until (zero for all of
// it): what OpenCode reported for its messages plus the zero-cost ones
// priced at list price, with total as the session's token totals and model
// as its "<provider>/<model>" for the calls no message records. It is the
// cost a live source reports, for runs stored before OpenCode usage was
// priced.
func OpenCodeLogCost(ctx context.Context, dbPath, sessionID string, until time.Time, total Usage, prices *pricing.Catalog) (float64, error) {
	t := opencodeUsageTally{prices: prices, until: until}
	if err := t.read(ctx, dbPath, sessionID); err != nil {
		return 0, err
	}
	provider, model, _ := strings.Cut(total.Model, "/")
	if model == "" {
		provider, model = "", provider
	}
	return t.cost(t.reported, pricing.Tokens{
		Input: total.Input, Output: total.Output, Reasoning: total.Reasoning,
		CacheRead: total.CacheRead, CacheWrite: total.CacheWrite,
	}, provider, model), nil
}

// opencodeModelRef splits a session or message model JSON into provider and
// model id. The column has used both {"providerID","modelID"} and
// {"providerID","id"}.
func opencodeModelRef(raw string) (provider, model string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	var ref struct {
		ProviderID string `json:"providerID"`
		ModelID    string `json:"modelID"`
		ID         string `json:"id"`
		Name       string `json:"name"`
	}
	if json.Unmarshal([]byte(raw), &ref) != nil {
		return "", ""
	}
	model = ref.ModelID
	if model == "" {
		model = ref.ID
	}
	if model == "" {
		model = ref.Name
	}
	return ref.ProviderID, model
}
