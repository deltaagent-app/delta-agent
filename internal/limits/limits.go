// Package limits reports the plan usage limits of the coding agents the
// platform runs.
//
// There is no common quota API: Codex exposes limits through its app server,
// OpenCode's background service reports Go plan limits, and Antigravity CLI
// prints its limits through `agy usage --json`. The collector reads and caches
// each of these and can redeem earned Codex resets on explicit request.
// Claude's plan usage is not read here at all: Claude Code reports it during
// its runs, and the caller supplies the rows (claude.go).
package limits

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Provider kinds and the order the dashboard renders them in.
const (
	KindClaude   = "claude"
	KindCodex    = "codex"
	KindOpenCode = "opencode"
	KindAgy      = "agy"
)

// Status is a provider's availability. "unavailable" always carries a Reason
// the UI can show verbatim.
const (
	StatusOK          = "ok"
	StatusUnavailable = "unavailable"
)

const (
	// defaultCacheTTL bounds how often the dashboard can trigger new reads of
	// the local providers (Codex, OpenCode).
	defaultCacheTTL = time.Minute
	// failureCacheTTL retries an unavailable provider sooner than a healthy
	// one, so signing in or starting a service shows up without a full minute
	// of staleness.
	failureCacheTTL = 20 * time.Second
	// requestTimeout bounds each provider's own collection.
	requestTimeout = 5 * time.Second
)

// Window is one usage allowance, expressed as a percentage consumed.
type Window struct {
	// Key is stable across refreshes ("session", "weekly", "monthly", or a
	// provider-specific id) so the UI can keep a consistent row order.
	Key   string `json:"key"`
	Label string `json:"label"`
	// Percent is the consumed share of the allowance. Values above 100 are
	// preserved; the UI clamps the meter width.
	Percent float64 `json:"percent"`
	// Limited is true when the provider reports the allowance exhausted.
	Limited bool `json:"limited,omitempty"`
	// ResetsAt is nil when no window is active or the provider omits it.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
}

// Provider is one agent's usage-limit report.
type Provider struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	// Account distinguishes providers of one kind: for Claude, "default" for
	// ~/.claude or the account id of an additional account; for OpenCode, the
	// provider account (a held Mistral or Google key) with empty being
	// OpenCode Go. Codex's ChatGPT plan has no account. It keeps otherwise
	// identical kinds distinguishable in clients.
	Account string `json:"account,omitempty"`
	// Plan is the subscription name when the provider reports one.
	Plan string `json:"plan,omitempty"`
	// DefaultModel is the CLI's configured default model when the provider
	// reports one (Antigravity CLI's settings.json "model"). The queue uses
	// it to pick the model group when a task leaves agent_model unset.
	DefaultModel string `json:"default_model,omitempty"`
	Status       string `json:"status"`
	// Reason explains an unavailable report. It is safe to show to the user.
	Reason string `json:"reason,omitempty"`
	// Windows is never nil, so clients can iterate without a guard.
	Windows []Window `json:"windows"`
	// Resets is absent when the provider did not report reset availability.
	Resets *ResetSummary `json:"resets,omitempty"`
	// UpdatedAt is when the data was produced: the fetch time for live
	// sources, and the event timestamp for the Codex transcript fallback.
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Snapshot is the dashboard payload.
type Snapshot struct {
	Offline     bool       `json:"offline,omitempty"`
	Providers   []Provider `json:"providers"`
	GeneratedAt time.Time  `json:"generated_at"`
}

// Options configures a Collector. Every field has a usable default; tests
// override the directories, clock and HTTP client.
type Options struct {
	// Offline suppresses all providers, including CLI subprocesses.
	Offline func() bool
	// Home is the user home used to resolve the default agent directories.
	Home string
	// CodexHome and OpenCodeStateDir override the conventional locations.
	// Environment overrides (CODEX_HOME, XDG_STATE_HOME) apply when these are
	// empty.
	CodexHome        string
	OpenCodeStateDir string
	Client           *http.Client
	Now              func() time.Time
	// CacheTTL is the healthy cache window of the local providers.
	CacheTTL time.Duration
	// Claude returns the Claude rows (ClaudeRows), the default account's first.
	// It is called on every snapshot while Claude is reported and its answer
	// is not cached; nil reports no Claude account.
	Claude func(context.Context) []Provider
	// Kinds returns the agent kinds whose limits are reported: claude (every
	// account), codex, opencode and agy. Other
	// kinds have no provider and are ignored. It is called once per snapshot,
	// so adding or removing an agent platform takes effect without a restart.
	// nil reports every provider.
	Kinds func() []string
	// Version is included in the user agent of requests to OpenCode.
	Version string
}

// providerEntry is one provider's cached report and its read schedule.
type providerEntry struct {
	provider Provider
	// at is when the provider was last read, successfully or not.
	at time.Time
	// next is when a regular snapshot reads the provider again.
	next  time.Time
	valid bool
}

// Collector gathers and caches the per-agent limit snapshot.
type Collector struct {
	offline          func() bool
	home             string
	codexHome        string
	openCodeStateDir string
	client           *http.Client
	now              func() time.Time
	cacheTTL         time.Duration
	userAgent        string
	claude           func(context.Context) []Provider
	kinds            func() []string
	codexCommand     func(context.Context) *exec.Cmd
	agyCommand       func(context.Context) *exec.Cmd

	// mu serialises refreshes as well as guarding the cache. Collection is
	// cheap and the dashboard polls once a minute; a single flight is simpler
	// and stricter than letting two refreshes race, and it keeps several open
	// browsers from asking a provider twice.
	mu          sync.Mutex
	entries     map[string]providerEntry
	generatedAt time.Time
}

// New builds a collector. A nil client, clock or empty home uses the process
// environment.
func New(opts Options) *Collector {
	home := strings.TrimSpace(opts.Home)
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	userAgent := "platform"
	if v := strings.TrimSpace(opts.Version); v != "" {
		userAgent += "/" + v
	}
	stateHome := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	openCodeState := filepath.Join(home, ".local", "state", "opencode")
	if stateHome != "" {
		openCodeState = filepath.Join(stateHome, "opencode")
	}
	c := &Collector{
		offline:          opts.Offline,
		home:             home,
		codexHome:        firstNonEmpty(opts.CodexHome, os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex")),
		openCodeStateDir: firstNonEmpty(opts.OpenCodeStateDir, openCodeState),
		client:           client,
		now:              now,
		cacheTTL:         ttl,
		userAgent:        userAgent,
		claude:           opts.Claude,
		kinds:            opts.Kinds,
		entries:          make(map[string]providerEntry),
	}
	c.codexCommand = func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "codex", "app-server", "--listen", "stdio://")
		cmd.Dir = c.codexHome
		cmd.Env = append(cmd.Environ(), "CODEX_HOME="+c.codexHome)
		return cmd
	}
	c.agyCommand = func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "agy", "usage", "--json")
		cmd.Dir = home
		env := make([]string, 0, len(os.Environ())+3)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "HOME=") {
				env = append(env, kv)
			}
		}
		cmd.Env = append(env, "HOME="+home, "NO_COLOR=1", "TERM=dumb")
		cmd.WaitDelay = time.Second
		return cmd
	}
	return c
}

// Snapshot returns the current limits, refreshing only the providers whose
// cache window expired. A provider failure does not fail the snapshot; it is
// reported in that provider's Status/Reason so the others stay visible.
func (c *Collector) Snapshot(ctx context.Context) Snapshot {
	return c.snapshot(ctx, false)
}

// Refresh bypasses the cache window and reads every provider. The dashboard
// uses it for the explicit Refresh button, so a just-completed sign-in or a
// restarted OpenCode service is visible without waiting out the cache window.
func (c *Collector) Refresh(ctx context.Context) Snapshot {
	return c.snapshot(ctx, true)
}

func (c *Collector) snapshot(ctx context.Context, force bool) Snapshot {
	if c == nil {
		return Snapshot{Providers: []Provider{}, GeneratedAt: time.Now().UTC()}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.offline != nil && c.offline() {
		return Snapshot{Offline: true, Providers: []Provider{}, GeneratedAt: c.now().UTC()}
	}
	now := c.now()
	plans := c.plans()
	results := make(map[string]Provider, len(plans))
	var (
		wg    sync.WaitGroup
		resMu sync.Mutex
	)
	for _, plan := range plans {
		if entry := c.entries[plan.key]; entry.valid && !force && now.Before(entry.next) {
			continue
		}
		wg.Add(1)
		go func(plan providerPlan) {
			defer wg.Done()
			result := plan.collect(ctx)
			resMu.Lock()
			results[plan.key] = result
			resMu.Unlock()
		}(plan)
	}
	wg.Wait()

	active := make(map[string]bool, len(plans))
	for _, plan := range plans {
		active[plan.key] = true
	}
	// Drop the cached rows of platforms that were removed.
	for key := range c.entries {
		if !active[key] {
			delete(c.entries, key)
		}
	}
	// A cancelled request must not poison the cache with a half-finished
	// provider; the caller is already gone.
	if ctx.Err() == nil {
		for _, plan := range plans {
			if result, ok := results[plan.key]; ok {
				c.entries[plan.key] = c.settle(result, now)
			}
		}
	}

	providers := make([]Provider, 0, len(plans)+1)
	if c.claude != nil && c.reported()[KindClaude] {
		providers = append(providers, c.claude(ctx)...)
	}
	// generated_at is the oldest check behind the rows, so a provider read on
	// a longer window does not look fresher than it is.
	var generated time.Time
	for _, plan := range plans {
		if entry, ok := c.entries[plan.key]; ok && entry.valid {
			providers = append(providers, entry.provider)
			if generated.IsZero() || entry.at.Before(generated) {
				generated = entry.at
			}
			continue
		}
		// Only reachable when the first read was cancelled before it could
		// answer. Name the row so the client still sees every provider.
		providers = append(providers, unavailable(plan.kind, plan.label, "Limits have not been read yet."))
	}
	if generated.IsZero() {
		generated = now
	}
	return Snapshot{Providers: providers, GeneratedAt: generated.UTC()}
}

// providerPlan is one row in a snapshot and the collector that fills it.
type providerPlan struct {
	key     string
	kind    string
	label   string
	collect func(context.Context) Provider
}

// reported returns which provider kinds the current configuration reports.
// Without a Kinds option every provider is.
func (c *Collector) reported() map[string]bool {
	if c.kinds == nil {
		return map[string]bool{KindClaude: true, KindCodex: true, KindOpenCode: true, KindAgy: true}
	}
	out := make(map[string]bool, 4)
	for _, kind := range c.kinds() {
		out[strings.TrimSpace(kind)] = true
	}
	return out
}

// plans builds the provider rows the collector reads itself for the current
// configuration: Codex, OpenCode and Antigravity CLI, each only while its
// agent platform is configured.
func (c *Collector) plans() []providerPlan {
	reported := c.reported()
	plans := make([]providerPlan, 0, 3)
	if reported[KindCodex] {
		plans = append(plans, providerPlan{key: "codex", kind: KindCodex, label: "Codex", collect: c.codex})
	}
	if reported[KindOpenCode] {
		plans = append(plans, providerPlan{key: "opencode", kind: KindOpenCode, label: "OpenCode Go", collect: c.openCode})
	}
	if reported[KindAgy] {
		plans = append(plans, providerPlan{key: "agy", kind: KindAgy, label: "Antigravity CLI", collect: c.agy})
	}
	return plans
}

// settle turns a reading into the provider's next cache entry and schedule.
func (c *Collector) settle(provider Provider, now time.Time) providerEntry {
	entry := providerEntry{provider: provider, at: now, next: now.Add(c.cacheTTL), valid: true}
	if provider.Status != StatusOK {
		entry.next = now.Add(failureCacheTTL)
	}
	return entry
}

// unavailable builds a provider report with no windows.
func unavailable(kind, label, reason string) Provider {
	return Provider{
		Kind:    kind,
		Label:   label,
		Status:  StatusUnavailable,
		Reason:  reason,
		Windows: []Window{},
	}
}

// firstNonEmpty returns the first trimmed non-empty value.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// displayPlan turns a provider plan id ("plus", "go_plus") into a label.
func displayPlan(plan string) string {
	fields := strings.Fields(strings.ReplaceAll(strings.TrimSpace(plan), "_", " "))
	for i, field := range fields {
		if field == "" {
			continue
		}
		fields[i] = strings.ToUpper(field[:1]) + field[1:]
	}
	return strings.Join(fields, " ")
}

// percent clamps negative or non-finite values and keeps one decimal.
func percent(value float64) float64 {
	if value < 0 || value != value {
		return 0
	}
	return float64(int64(value*10+0.5)) / 10
}

// secondsTime converts a unix seconds value to time; providers use 0 for "not
// scheduled". Values above 1e12 are milliseconds, which some providers use.
func secondsTime(value int64) *time.Time {
	if value <= 0 {
		return nil
	}
	var at time.Time
	if value > 1e12 {
		at = time.UnixMilli(value)
	} else {
		at = time.Unix(value, 0)
	}
	at = at.UTC()
	return &at
}
