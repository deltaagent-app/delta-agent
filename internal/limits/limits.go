// Package limits reports the plan usage limits of the coding agents the
// platform runs.
//
// There is no common quota API: Claude Code exposes subscription usage through
// its OAuth usage endpoint, Codex exposes limits through its app server,
// OpenCode's background service reports Go plan limits, and Antigravity CLI
// prints its limits through `agy usage --json`. The
// collector caches each provider and can redeem earned Claude and Codex resets
// on explicit request. Claude's endpoint is remote and rate limited, so every
// Claude account is read far less often than the local providers and backs off
// when Anthropic answers 429.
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
	// of staleness. For Claude it only applies when no request was sent (a
	// missing or expired credential).
	failureCacheTTL = 20 * time.Second
	// requestTimeout bounds each provider's own collection.
	requestTimeout = 5 * time.Second

	// defaultClaudeCacheTTL is how long a Claude account's healthy reading is
	// reused. Anthropic rate limits the usage endpoint per account and Claude
	// Code shares that allowance, so each account is asked at most this often.
	defaultClaudeCacheTTL = 5 * time.Minute
	// claudeFailureTTL spaces retries after Anthropic answered with an error
	// other than 429, or the request did not complete.
	claudeFailureTTL = 2 * time.Minute
	// claudeMinInterval is the closest two reads of one Claude account may be,
	// even through the Refresh button.
	claudeMinInterval = 30 * time.Second
	// After a 429 a Claude account waits claudeBackoffBase, doubling for every
	// consecutive 429 up to claudeBackoffMax. A longer Retry-After wins, up to
	// claudeRetryAfterMax.
	claudeBackoffBase   = 10 * time.Minute
	claudeBackoffMax    = time.Hour
	claudeRetryAfterMax = 6 * time.Hour

	// claudeRefreshInterval is the closest two attempts to have Claude Code
	// refresh one account's expired access token may be.
	claudeRefreshInterval = 15 * time.Minute
	// claudeRefreshTimeout bounds one `claude auth status` run.
	claudeRefreshTimeout = 15 * time.Second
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

// HeldLogin is a sign-in Delta Agent holds for a Claude account. Method is
// "oauth_token" or "api_key"; Value is the opened credential, kept in memory
// only. It travels to a connected runner over the tunnel so the runner can
// read the account's plan usage, and is never logged or returned to clients.
type HeldLogin struct {
	Method string `json:"method"`
	Value  string `json:"value,omitempty"`
}

// Account is one Claude Code account reported separately from the default.
// Accounts are read-only to the collector: the caller owns their list and
// supplies a fresh one on every snapshot.
type Account struct {
	ID        string
	Label     string
	ConfigDir string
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
	// ClaudeDir, CodexHome and OpenCodeStateDir override the conventional
	// locations. Environment overrides (CODEX_HOME, XDG_STATE_HOME) apply when
	// these are empty. ClaudeDir defaults to ~/.claude: the default Claude
	// account is always there, and other accounts are supplied through
	// Accounts.
	ClaudeDir        string
	CodexHome        string
	OpenCodeStateDir string
	Client           *http.Client
	Now              func() time.Time
	// CacheTTL is the healthy cache window of the local providers.
	CacheTTL time.Duration
	// ClaudeCacheTTL is the healthy cache window of every Claude account.
	ClaudeCacheTTL time.Duration
	// Accounts returns the additional Claude accounts to report. It is called
	// once per snapshot so adding or removing an account takes effect without a
	// restart. The default account is always reported from ClaudeDir.
	Accounts func() []Account
	// HeldLogins maps a Claude account ("default" or its id) to the sign-in
	// Delta Agent holds for it. A held OAuth token is authoritative for plan
	// usage: the collector asks Anthropic with it instead of reading the
	// config directory, which need not be signed in. A held API key has no
	// plan usage. An empty Value means the held credential could not be
	// opened. It is called on every read; nil holds none.
	HeldLogins func() map[string]HeldLogin
	// SameAccountSignIn answers whether configDir is signed in to the Claude
	// account that owns the OAuth token held for account: nil when it is,
	// otherwise an error saying why not, which the row's reason shows. A
	// token from `claude setup-token` carries only the user:inference scope,
	// and Anthropic refuses plan usage to it (HTTP 403); the collector then
	// reads usage with configDir's own sign-in, but only on nil, so a row
	// never shows another account's plan. nil never falls back.
	SameAccountSignIn func(ctx context.Context, account, configDir string) error
	// RunReports returns the newest plan usage each Claude account's own runs
	// reported, by account ("default" or its id). It is called once per
	// snapshot and fills the rows the usage endpoint gives no current reading
	// for (WithRunReports). nil has none.
	RunReports func(context.Context) map[string]RunReport
	// Kinds returns the agent kinds whose limits are reported: claude (the
	// default account and every additional one), codex, opencode and agy. Other
	// kinds have no provider and are ignored. It is called once per snapshot,
	// so adding or removing an agent platform takes effect without a restart.
	// nil reports every provider.
	Kinds func() []string
	// ClaudeURL overrides the Anthropic usage endpoint (tests only).
	ClaudeURL string
	// Version is included in the Claude user agent.
	Version string
}

// reading is one provider read and what it says about the next one.
type reading struct {
	provider Provider
	// requested is true when the read reached Anthropic, so it counts against
	// the account's rate limit. Local providers never set it.
	requested bool
	// rateLimited marks an HTTP 429; retryAfter is its Retry-After hint, zero
	// when absent.
	rateLimited bool
	retryAfter  time.Duration
	// expired marks a Claude credential whose access token lapsed and could
	// not be refreshed, so the last good reading stays on screen.
	expired bool
	// refused marks a held OAuth token Anthropic refused plan usage to (HTTP
	// 403): it may run Claude but cannot read usage.
	refused bool
}

// local wraps a provider that is read on this machine.
func local(read func(context.Context) Provider) func(context.Context) reading {
	return func(ctx context.Context) reading { return reading{provider: read(ctx)} }
}

// providerEntry is one provider's cached report and its read schedule.
type providerEntry struct {
	provider Provider
	// at is when the provider was last read, successfully or not.
	at time.Time
	// next is when a regular snapshot reads the provider again.
	next time.Time
	// notBefore is the earliest read even for an explicit refresh: a Claude
	// account's minimum spacing, or its back-off after a 429.
	notBefore time.Time
	// strikes counts consecutive 429 answers for a Claude account.
	strikes int
	valid   bool
}

// Collector gathers and caches the per-agent limit snapshot.
type Collector struct {
	offline          func() bool
	home             string
	claudeDir        string
	codexHome        string
	openCodeStateDir string
	client           *http.Client
	now              func() time.Time
	cacheTTL         time.Duration
	claudeCacheTTL   time.Duration
	claudeURL        string
	userAgent        string
	accounts         func() []Account
	heldLogins       func() map[string]HeldLogin
	sameAccount      func(context.Context, string, string) error
	runReports       func(context.Context) map[string]RunReport
	kinds            func() []string
	claudeAgent      func() string
	claudeKeychain   func(context.Context, string) ([]byte, error)
	codexCommand     func(context.Context) *exec.Cmd
	agyCommand       func(context.Context) *exec.Cmd
	// homeClaudeDir is ~/.claude, the directory plain `claude` uses.
	homeClaudeDir string
	// claudeRefresh asks Claude Code to refresh an account's expired access
	// token (tests replace it). refreshMu serialises the attempts and guards
	// refreshedAt, the last attempt per config directory.
	claudeRefresh func(context.Context, Account) error
	refreshMu     sync.Mutex
	refreshedAt   map[string]time.Time
	// refusedMu guards refusedAt: when Anthropic last refused plan usage to
	// a held token, keyed by the token's hash (never the token).
	refusedMu sync.Mutex
	refusedAt map[[32]byte]time.Time

	// mu serialises refreshes as well as guarding the cache. Collection is
	// cheap and the dashboard polls once a minute; a single flight is simpler
	// and stricter than letting two refreshes race, and it keeps several open
	// browsers from asking Anthropic twice.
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
	claudeTTL := opts.ClaudeCacheTTL
	if claudeTTL <= 0 {
		claudeTTL = defaultClaudeCacheTTL
	}
	claudeURL := strings.TrimSpace(opts.ClaudeURL)
	if claudeURL == "" {
		claudeURL = "https://api.anthropic.com/api/oauth/usage"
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
		claudeDir:        firstNonEmpty(opts.ClaudeDir, filepath.Join(home, ".claude")),
		codexHome:        firstNonEmpty(opts.CodexHome, os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex")),
		openCodeStateDir: firstNonEmpty(opts.OpenCodeStateDir, openCodeState),
		client:           client,
		now:              now,
		cacheTTL:         ttl,
		claudeCacheTTL:   claudeTTL,
		claudeURL:        claudeURL,
		userAgent:        userAgent,
		accounts:         opts.Accounts,
		heldLogins:       opts.HeldLogins,
		sameAccount:      opts.SameAccountSignIn,
		runReports:       opts.RunReports,
		kinds:            opts.Kinds,
		claudeAgent:      claudeCodeUserAgent,
		homeClaudeDir:    filepath.Join(home, ".claude"),
		refreshedAt:      make(map[string]time.Time),
		refusedAt:        make(map[[32]byte]time.Time),
		entries:          make(map[string]providerEntry),
	}
	// An alternate endpoint must never receive a login Keychain secret.
	if username := claudeKeychainUser(home); opts.ClaudeURL == "" && username != "" {
		c.claudeKeychain = func(ctx context.Context, service string) ([]byte, error) {
			return readClaudeKeychain(ctx, username, service)
		}
	}
	c.claudeRefresh = c.runClaudeAuthStatus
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
// A Claude account still keeps its minimum spacing and any 429 back-off.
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
	results := make(map[string]reading, len(plans))
	var (
		wg    sync.WaitGroup
		resMu sync.Mutex
	)
	for _, plan := range plans {
		if !c.entryDue(plan.key, now, force) {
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
	// Drop cached rows for accounts that were removed even when every remaining
	// provider is fresh.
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
				c.entries[plan.key] = c.settle(plan.kind, c.entries[plan.key], result, now)
			}
		}
	}

	providers := make([]Provider, 0, len(plans))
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
		provider := unavailable(plan.kind, plan.label, "Limits have not been read yet.")
		provider.Account = plan.account
		providers = append(providers, provider)
	}
	if generated.IsZero() {
		generated = now
	}
	snap := Snapshot{Providers: providers, GeneratedAt: generated.UTC()}
	if c.runReports != nil {
		snap = WithRunReports(snap, c.runReports(ctx), now)
	}
	return snap
}

// providerPlan is one row in a snapshot and the collector that fills it.
type providerPlan struct {
	key     string
	kind    string
	label   string
	account string
	claude  Account
	collect func(context.Context) reading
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

// plans builds the provider rows for the current configuration: the default
// Claude account, every additional Claude account, then Codex, OpenCode and
// Antigravity CLI, each only while its agent platform is configured.
func (c *Collector) plans() []providerPlan {
	reported := c.reported()
	plans := make([]providerPlan, 0, 4)
	if reported[KindClaude] {
		plans = append(plans, c.claudePlans()...)
	}
	if reported[KindCodex] {
		plans = append(plans, providerPlan{key: "codex", kind: KindCodex, label: "Codex", collect: local(c.codex)})
	}
	if reported[KindOpenCode] {
		plans = append(plans, providerPlan{key: "opencode", kind: KindOpenCode, label: "OpenCode Go", collect: local(c.openCode)})
	}
	if reported[KindAgy] {
		plans = append(plans, providerPlan{key: "agy", kind: KindAgy, label: "Antigravity CLI", collect: local(c.agy)})
	}
	return plans
}

// claudePlans are the default Claude account's row and one row per
// additional account.
func (c *Collector) claudePlans() []providerPlan {
	plans := []providerPlan{{
		key:     "claude:default",
		kind:    KindClaude,
		label:   "Claude",
		account: "default",
		claude:  c.defaultClaudeAccount(),
		collect: func(ctx context.Context) reading {
			return c.readClaudeAccount(ctx, c.defaultClaudeAccount())
		},
	}}
	if c.accounts != nil {
		for _, account := range c.accounts() {
			dir := strings.TrimSpace(account.ConfigDir)
			account.ConfigDir = dir
			account.ID = firstNonEmpty(account.ID, dir)
			if account.ID == "" {
				continue
			}
			account.Label = firstNonEmpty(account.Label, account.ID)
			key := "claude:" + account.ID
			label := "Claude · " + account.Label
			plans = append(plans, providerPlan{
				key:     key,
				kind:    KindClaude,
				label:   label,
				account: account.ID,
				claude:  account,
				collect: func(ctx context.Context) reading {
					return c.readClaudeAccount(ctx, account)
				},
			})
		}
	}
	return plans
}

// entryDue reports whether a provider should be read now. A regular snapshot
// waits for the entry's schedule; an explicit refresh only for its floor.
func (c *Collector) entryDue(key string, now time.Time, force bool) bool {
	entry := c.entries[key]
	if !entry.valid {
		return true
	}
	if force {
		return !now.Before(entry.notBefore)
	}
	return !now.Before(entry.next)
}

// settle turns a reading into the provider's next cache entry and schedule.
func (c *Collector) settle(kind string, prev providerEntry, result reading, now time.Time) providerEntry {
	entry := providerEntry{provider: result.provider, at: now, valid: true}
	switch {
	case kind != KindClaude:
		entry.next = now.Add(c.cacheTTL)
		if result.provider.Status != StatusOK {
			entry.next = now.Add(failureCacheTTL)
		}
	case !result.requested:
		// Answered from the credential file. Retry soon so a new sign-in
		// shows up, but keep any back-off Anthropic asked for.
		entry.next = now.Add(failureCacheTTL)
		entry.notBefore = prev.notBefore
		entry.strikes = prev.strikes
		// An expired sign-in keeps the last good reading, as a 429 does; its
		// updated_at tells how old it is and the queue stops trusting it.
		if result.expired && prev.valid && prev.provider.Status == StatusOK {
			entry.provider = prev.provider
			entry.provider.Reason = result.provider.Reason + " This is the last reading."
		}
	case result.rateLimited:
		entry.strikes = prev.strikes + 1
		wait := claudeBackoffMax
		if entry.strikes <= 3 {
			wait = min(claudeBackoffBase<<(entry.strikes-1), claudeBackoffMax)
		}
		if result.retryAfter > wait {
			wait = min(result.retryAfter, claudeRetryAfterMax)
		}
		entry.next = now.Add(wait)
		entry.notBefore = entry.next
		// Keep showing the last good reading rather than blanking the meters;
		// its updated_at tells how old it is.
		if prev.valid && prev.provider.Status == StatusOK {
			entry.provider = prev.provider
			entry.provider.Reason = claudeStaleReason
		}
	case result.provider.Status == StatusOK:
		entry.next = now.Add(c.claudeCacheTTL)
		entry.notBefore = now.Add(claudeMinInterval)
	default:
		entry.next = now.Add(claudeFailureTTL)
		entry.notBefore = now.Add(claudeMinInterval)
	}
	if entry.next.Before(entry.notBefore) {
		entry.next = entry.notBefore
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
