package limits

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	claudeCredentialsFile = ".credentials.json"
	claudeUsageBeta       = "oauth-2025-04-20"
	maxClaudeBodyBytes    = 1 << 20

	claudeRateLimitedReason = "Anthropic is rate limiting Claude usage reads. Delta Agent waits before asking again."
	claudeStaleReason       = "Anthropic is rate limiting Claude usage reads, so this is the last reading. Delta Agent waits before asking again."
)

// claudeCredentials is the subset of Claude Code’s stored sign-in this package
// reads. The refresh token itself is deliberately not loaded: the platform
// never refreshes a shared credential, because that would race Claude Code
// itself. Only its expiry is read, to decide whether asking Claude Code to
// refresh can help (see refreshClaudeSignIn).
type claudeCredentials struct {
	OAuth struct {
		AccessToken           string `json:"accessToken"`
		ExpiresAt             int64  `json:"expiresAt"`
		RefreshTokenExpiresAt int64  `json:"refreshTokenExpiresAt"`
		SubscriptionType      string `json:"subscriptionType"`
	} `json:"claudeAiOauth"`
}

// claudeUsageLimit is one legacy window in the usage response.
type claudeUsageLimit struct {
	Utilization float64    `json:"utilization"`
	ResetsAt    *time.Time `json:"resets_at"`
}

// claudeUsageLimitRow is one entry of the newer limits array.
type claudeUsageLimitRow struct {
	Kind     string     `json:"kind"`
	Percent  float64    `json:"percent"`
	ResetsAt *time.Time `json:"resets_at"`
	IsActive bool       `json:"is_active"`
	Scope    *struct {
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

type claudeUsageResponse struct {
	FiveHour       *claudeUsageLimit     `json:"five_hour"`
	SevenDay       *claudeUsageLimit     `json:"seven_day"`
	SevenDayOpus   *claudeUsageLimit     `json:"seven_day_opus"`
	SevenDaySonnet *claudeUsageLimit     `json:"seven_day_sonnet"`
	Limits         []claudeUsageLimitRow `json:"limits"`
	Resets         json.RawMessage       `json:"cedar_ember"`
}

var claudeVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+`)

// Anthropic uses the installed Claude Code version to decide whether to
// include reset offers in the usage response.
var claudeCodeUserAgent = sync.OnceValue(func() string {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, "claude", "--version").Output()
	if err != nil {
		return ""
	}
	version := claudeVersionPattern.FindString(strings.TrimSpace(string(output)))
	if version == "" {
		return ""
	}
	return "claude-cli/" + version + " (external, cli)"
})

// claude reads the default account's usage, bypassing the cache. Tests use it
// to check parsing.
func (c *Collector) claude(ctx context.Context) Provider {
	return c.readClaudeAccount(ctx, c.defaultClaudeAccount()).provider
}

// defaultClaudeAccount is the account in ~/.claude (or Options.ClaudeDir).
func (c *Collector) defaultClaudeAccount() Account {
	return Account{ID: "default", Label: "Default", ConfigDir: c.claudeDir}
}

func claudeLabel(account Account) string {
	if account.ID == "" || account.ID == "default" {
		return "Claude"
	}
	return "Claude · " + firstNonEmpty(account.Label, account.ID)
}

func claudeUnavailable(account Account, reason string) Provider {
	provider := unavailable(KindClaude, claudeLabel(account), reason)
	provider.Account = account.ID
	return provider
}

// readClaudeAccount reads one account. A held sign-in is authoritative: a
// held OAuth token is used directly, even when the account's config directory
// has no sign-in or an expired one, and a held API key has no plan usage.
// Without one, a missing or expired credential is answered locally and never
// reaches Anthropic; an expired access token is first handed to Claude Code
// to refresh.
//
// The one exception is a held token Anthropic refuses plan usage to, as it
// does every token from `claude setup-token` (user:inference only): usage is
// then read with the config directory's own sign-in when it belongs to the
// same account (Options.SameAccountSignIn), and the refusal is remembered so
// later reads do not spend a request on it.
func (c *Collector) readClaudeAccount(ctx context.Context, account Account) reading {
	creds, held, err := c.claudeAuth(ctx, account)
	if err != nil {
		return claudeAuthFailed(account, err)
	}
	if !held {
		return c.readClaude(ctx, account, creds, false)
	}
	var refused reading
	if c.heldUsageRefused(creds) {
		refused = reading{provider: claudeUnavailable(account, c.claudeHeldRefusedReason(account, nil))}
	} else {
		refused = c.readClaude(ctx, account, creds, true)
		if !refused.refused {
			return refused
		}
		c.markHeldUsageRefused(creds)
	}
	if why := c.localUsageBlocked(ctx, account); why != nil {
		refused.provider.Reason = c.claudeHeldRefusedReason(account, why)
		return refused
	}
	local, err := c.localUsageCredentials(ctx, account)
	if err != nil {
		r := claudeAuthFailed(account, err)
		r.requested = refused.requested
		return r
	}
	return c.readClaude(ctx, account, local, false)
}

// claudeAuthFailed answers a read that never got a usable credential. An
// expired one keeps the last good reading on screen.
func claudeAuthFailed(account Account, err error) reading {
	var expired *claudeExpiredError
	return reading{provider: claudeUnavailable(account, err.Error()), expired: errors.As(err, &expired)}
}

// claudeHeldRefusedRetry is how long a held token Anthropic refused plan usage
// to is not asked again. Anthropic rate limits the usage endpoint, and a
// setup token's scope does not change; a new token has another hash.
const claudeHeldRefusedRetry = 6 * time.Hour

func claudeTokenKey(creds claudeCredentials) [32]byte {
	return sha256.Sum256([]byte(creds.OAuth.AccessToken))
}

// heldUsageRefused reports whether Anthropic refused plan usage to this held
// token within claudeHeldRefusedRetry.
func (c *Collector) heldUsageRefused(creds claudeCredentials) bool {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	at, ok := c.refusedAt[claudeTokenKey(creds)]
	return ok && c.now().Sub(at) < claudeHeldRefusedRetry
}

func (c *Collector) markHeldUsageRefused(creds claudeCredentials) {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	if c.refusedAt == nil {
		c.refusedAt = make(map[[32]byte]time.Time)
	}
	c.refusedAt[claudeTokenKey(creds)] = c.now()
}

// errNoLocalUsage is an account whose usage is never read with a local
// sign-in: it has no config directory, or the collector has no
// SameAccountSignIn (a runner).
var errNoLocalUsage = errors.New("no local sign-in to read usage with")

// localUsageBlocked answers whether the account's config directory is signed
// in to the account its held token belongs to, so its sign-in may read the
// plan usage the token cannot: nil when it may, otherwise why not.
func (c *Collector) localUsageBlocked(ctx context.Context, account Account) error {
	if c.sameAccount == nil || claudeConfigLess(account) || strings.TrimSpace(account.ConfigDir) == "" {
		return errNoLocalUsage
	}
	return c.sameAccount(ctx, firstNonEmpty(account.ID, "default"), account.ConfigDir)
}

// localUsageCredentials is the config directory's own sign-in, read in place
// of a held token Anthropic refuses plan usage to. The caller has checked
// that it belongs to the same account (localUsageBlocked).
func (c *Collector) localUsageCredentials(ctx context.Context, account Account) (claudeCredentials, error) {
	creds, err := c.claudeCredentials(ctx, account)
	if err == nil {
		return creds, nil
	}
	var expired *claudeExpiredError
	if errors.As(err, &expired) {
		return creds, &claudeExpiredError{reason: claudeHeldRefusedLocal + " " + err.Error()}
	}
	return creds, errors.New(c.claudeHeldRefusedReason(account, nil))
}

// claudeHeldRefusedReason explains a row whose held token cannot read plan
// usage and how to make it readable. why is the reason the config
// directory's sign-in is not used instead, nil when none is known.
func (c *Collector) claudeHeldRefusedReason(account Account, why error) string {
	const refused = "Anthropic does not let the token Delta Agent holds for this account read plan usage: " +
		"a token from `claude setup-token` can run Claude, but not read usage."
	if why != nil && !errors.Is(why, errNoLocalUsage) {
		return refused + " Claude Code's sign-in in " + account.ConfigDir + " is not used instead: " +
			strings.TrimSuffix(why.Error(), ".") + "."
	}
	hint := "Give this account a config directory signed in to Claude Code with the same account."
	if !claudeConfigLess(account) && strings.TrimSpace(account.ConfigDir) != "" {
		hint = c.claudeSignInHint(account, "sign in with the same account")
	}
	return refused + " " + hint + " Usage then shows here, and after the account's next Claude Code run in any case."
}

const claudeHeldRefusedLocal = "The token Delta Agent holds cannot read plan usage, so Delta Agent reads it with " +
	"Claude Code's own sign-in for the same account."

// claudeAuth returns the credential to read an account's plan usage with and
// whether it is the sign-in Delta Agent holds. A held sign-in never falls
// back to the config directory unasked: that could spend or report another
// account's plan (readClaudeAccount falls back only for a token Anthropic
// refuses usage to, and only to the same account's sign-in). An added account without a config directory never falls back to
// ~/.claude's local sign-in either; without a held sign-in it has no usage to
// read.
func (c *Collector) claudeAuth(ctx context.Context, account Account) (claudeCredentials, bool, error) {
	if creds, held, err := c.heldClaudeCredentials(account); held {
		return creds, true, err
	}
	if claudeConfigLess(account) {
		return claudeCredentials{}, false, errors.New("Delta Agent holds no sign-in for this Claude account and it has no config directory. " +
			"Store a token from `claude setup-token` under Settings › Subscriptions › Advanced.")
	}
	creds, err := c.claudeCredentials(ctx, account)
	return creds, false, err
}

// claudeConfigLess reports whether account is an added account with no config
// directory, which runs with the default ~/.claude config and needs a held
// sign-in. The default account itself is never config-less.
func claudeConfigLess(account Account) bool {
	return account.ID != "" && account.ID != "default" && strings.TrimSpace(account.ConfigDir) == ""
}

// heldClaudeCredentials resolves the sign-in Delta Agent holds for account.
// held is false when it holds none.
func (c *Collector) heldClaudeCredentials(account Account) (creds claudeCredentials, held bool, err error) {
	login, ok := c.heldLogin(account)
	if !ok {
		return creds, false, nil
	}
	switch login.Method {
	case claudeLoginAPIKey:
		return creds, true, errors.New("Delta Agent signs this account's runs in with an API key, which has no plan usage.")
	case claudeLoginOAuthToken:
		token := strings.TrimSpace(login.Value)
		if token == "" {
			return creds, true, errors.New("Delta Agent holds this account's sign-in, but it cannot be opened. " +
				"Open Delta Agent with the operator's token, then refresh.")
		}
		creds.OAuth.AccessToken = token
		return creds, true, nil
	default:
		return creds, true, fmt.Errorf("Delta Agent holds an unknown sign-in method for this account (%q). "+
			"Store a token from `claude setup-token` again under Settings › Subscriptions › Advanced.", login.Method)
	}
}

// claudeExpiredError is a credential whose access token lapsed and could not
// be refreshed. The collector keeps the last good reading for it.
type claudeExpiredError struct{ reason string }

func (e *claudeExpiredError) Error() string { return e.reason }

// claudeCredentials reads an account's credential. When the access token has
// expired but the refresh token has not, it asks Claude Code to refresh the
// sign-in (at most once per claudeRefreshInterval per account) and reads the
// credential again. Delta Agent itself never writes the credential.
func (c *Collector) claudeCredentials(ctx context.Context, account Account) (claudeCredentials, error) {
	creds, err := c.readClaudeCredentials(ctx, account.ConfigDir)
	if err != nil || !c.claudeTokenExpired(creds) {
		return creds, err
	}
	if c.claudeRefreshTokenExpired(creds) {
		return creds, &claudeExpiredError{reason: "Claude Code's sign-in expired. " + c.claudeSignInHint(account, "sign in again")}
	}
	if c.refreshClaudeSignIn(ctx, account) {
		if fresh, err := c.readClaudeCredentials(ctx, account.ConfigDir); err == nil && !c.claudeTokenExpired(fresh) {
			return fresh, nil
		}
	}
	return creds, &claudeExpiredError{reason: "Claude Code's sign-in expired. " + c.claudeSignInHint(account, "refresh it")}
}

func (c *Collector) claudeTokenExpired(creds claudeCredentials) bool {
	return creds.OAuth.ExpiresAt > 0 && c.now().UnixMilli() >= creds.OAuth.ExpiresAt
}

// claudeRefreshTokenExpired is false when Claude Code did not record the
// refresh token's expiry: an attempt then decides.
func (c *Collector) claudeRefreshTokenExpired(creds claudeCredentials) bool {
	return creds.OAuth.RefreshTokenExpiresAt > 0 && c.now().UnixMilli() >= creds.OAuth.RefreshTokenExpiresAt
}

// claudeSignInHint tells the user how to reach the account's Claude Code. Plain
// claude only uses ~/.claude, so another account names its config directory.
func (c *Collector) claudeSignInHint(account Account, action string) string {
	if c.isHomeClaudeDir(account.ConfigDir) {
		return "Open Claude Code to " + action + "."
	}
	return "Run Claude Code with CLAUDE_CONFIG_DIR=" + account.ConfigDir + " to " + action + "."
}

func (c *Collector) isHomeClaudeDir(dir string) bool {
	return filepath.Clean(dir) == filepath.Clean(c.homeClaudeDir)
}

// refreshClaudeSignIn asks Claude Code to refresh an account's expired access
// token. It reports whether an attempt ran and succeeded; an account tried in
// the last claudeRefreshInterval is not tried again. Attempts run one at a
// time, so several idle accounts never start several Claude Code processes.
func (c *Collector) refreshClaudeSignIn(ctx context.Context, account Account) bool {
	if c.claudeRefresh == nil {
		return false
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	key := filepath.Clean(account.ConfigDir)
	now := c.now()
	if last, ok := c.refreshedAt[key]; ok && now.Sub(last) < claudeRefreshInterval {
		return false
	}
	c.refreshedAt[key] = now
	// The caller going away must not kill Claude Code mid-refresh; the
	// attempt keeps its own bound.
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claudeRefreshTimeout)
	defer cancel()
	return c.claudeRefresh(runCtx, account) == nil
}

// runClaudeAuthStatus runs `claude auth status` for the account. Claude Code
// refreshed an expired access token as a side effect, with its own locking and
// without a model turn, until about 2.1.353, which leaves it expired. The side
// effect is undocumented: a failure only means the expired message stays.
func (c *Collector) runClaudeAuthStatus(ctx context.Context, account Account) error {
	cmd := exec.CommandContext(ctx, "claude", "auth", "status")
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") && !strings.HasPrefix(kv, "HOME=") {
			env = append(env, kv)
		}
	}
	if c.isHomeClaudeDir(account.ConfigDir) {
		// Plain claude resolves ~/.claude from HOME.
		env = append(env, "HOME="+filepath.Dir(c.homeClaudeDir))
	} else {
		env = append(env, "CLAUDE_CONFIG_DIR="+account.ConfigDir)
	}
	cmd.Env = env
	cmd.Dir = filepath.Dir(c.homeClaudeDir)
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// claudeResponse is the part of an Anthropic response the readers use.
type claudeResponse struct {
	status int
	header http.Header
	body   []byte
}

func (c *Collector) claudeRequest(ctx context.Context, method, endpoint string, creds claudeCredentials, payload io.Reader) (claudeResponse, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, endpoint, payload)
	if err != nil {
		return claudeResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+creds.OAuth.AccessToken)
	req.Header.Set("anthropic-beta", claudeUsageBeta)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", firstNonEmpty(c.claudeAgent(), c.userAgent))
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		return claudeResponse{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxClaudeBodyBytes))
	return claudeResponse{status: resp.StatusCode, header: resp.Header, body: body}, err
}

// readClaudeProvider reads usage for a caller that only needs the row, such as
// a reset redemption.
func (c *Collector) readClaudeProvider(ctx context.Context, account Account, creds claudeCredentials, held bool) Provider {
	return c.readClaude(ctx, account, creds, held).provider
}

// readClaude calls the usage endpoint. The reading records that Anthropic was
// asked and, on HTTP 429, its Retry-After hint, so the cache can back off.
func (c *Collector) readClaude(ctx context.Context, account Account, creds claudeCredentials, held bool) reading {
	failed := func(reason string) reading {
		return reading{provider: claudeUnavailable(account, reason), requested: true}
	}
	endpoint, err := claudeUsageURL(c.claudeURL)
	if err != nil {
		return reading{provider: claudeUnavailable(account, "Claude usage could not be requested.")}
	}
	resp, err := c.claudeRequest(ctx, http.MethodGet, endpoint, creds, nil)
	if err != nil {
		return failed("Claude usage could not be read. Check the network.")
	}
	switch resp.status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		if held {
			if resp.status == http.StatusForbidden {
				r := failed(c.claudeHeldRefusedReason(account, nil))
				r.refused = true
				return r
			}
			return failed(claudeHeldRejectedReason)
		}
		return failed("Claude Code's sign-in was rejected. Open Claude Code and sign in again.")
	case http.StatusNotFound:
		return failed("Claude usage is not available for this account.")
	case http.StatusTooManyRequests:
		r := failed(claudeRateLimitedReason)
		r.rateLimited = true
		r.retryAfter = retryAfter(resp.header, c.now())
		return r
	default:
		return failed(fmt.Sprintf("Claude usage request failed (HTTP %d).", resp.status))
	}

	var usage claudeUsageResponse
	if err := json.Unmarshal(resp.body, &usage); err != nil {
		return failed("Claude usage response was not understood.")
	}
	at := c.now().UTC()
	var resets *claudeResetProgram
	if len(usage.Resets) != 0 {
		if err := json.Unmarshal(usage.Resets, &resets); err != nil {
			resets = nil
		}
	}
	return reading{requested: true, provider: Provider{
		Kind:      KindClaude,
		Account:   account.ID,
		Label:     claudeLabel(account),
		Plan:      displayPlan(creds.OAuth.SubscriptionType),
		Status:    StatusOK,
		Windows:   claudeWindows(usage),
		Resets:    claudeResets(resets, at),
		UpdatedAt: &at,
	}}
}

// retryAfter parses a Retry-After header given in seconds or as an HTTP date.
// It returns zero when the header is absent or unusable.
func retryAfter(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

// errClaudeNotSignedIn is an account without local credentials.
var errClaudeNotSignedIn = errors.New("Claude Code is not signed in on this machine")

const (
	claudeLoginOAuthToken = "oauth_token"
	claudeLoginAPIKey     = "api_key"
)

// heldLogin is the sign-in Delta Agent holds for account, or false when it
// holds none.
func (c *Collector) heldLogin(account Account) (HeldLogin, bool) {
	if c.heldLogins == nil {
		return HeldLogin{}, false
	}
	login, ok := c.heldLogins()[firstNonEmpty(account.ID, "default")]
	if !ok || strings.TrimSpace(login.Method) == "" {
		return HeldLogin{}, false
	}
	return login, true
}

// readClaudeCredentials follows Claude Code's store for this account, both
// before and after a refresh. Only a missing Keychain item falls back to disk.
func (c *Collector) readClaudeCredentials(ctx context.Context, dir string) (claudeCredentials, error) {
	var creds claudeCredentials
	var body []byte
	if c.claudeKeychain != nil {
		service := claudeKeychainService(dir, c.isHomeClaudeDir(dir))
		keyCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		data, err := c.claudeKeychain(keyCtx, service)
		cancel()
		switch {
		case err == nil:
			body = data
		case !errors.Is(err, errClaudeNotSignedIn):
			return creds, errors.New("Claude Code credentials could not be read from the macOS Keychain. Check Keychain access.")
		}
	}
	if body == nil {
		var err error
		body, err = os.ReadFile(filepath.Join(dir, claudeCredentialsFile))
		if errors.Is(err, os.ErrNotExist) {
			return creds, errClaudeNotSignedIn
		}
		if err != nil {
			return creds, errors.New("Claude Code credentials could not be read")
		}
	}
	if err := json.Unmarshal(body, &creds); err != nil || strings.TrimSpace(creds.OAuth.AccessToken) == "" {
		return claudeCredentials{}, errors.New("Claude Code credentials could not be read")
	}
	return creds, nil
}

// claudeWindows prefers the newer limits array and falls back to the legacy
// five_hour/seven_day pair. Model-scoped weekly limits are only shown once
// they carry usage, so an unused promotional allowance stays quiet.
func claudeWindows(usage claudeUsageResponse) []Window {
	out := make([]Window, 0, 3)
	for _, row := range usage.Limits {
		key, label := "", ""
		switch row.Kind {
		case "session":
			key, label = "session", "5-hour"
		case "weekly_all":
			key, label = "weekly", "Weekly"
		case "monthly":
			key, label = "monthly", "Monthly"
		case "weekly_scoped":
			name := ""
			if row.Scope != nil && row.Scope.Model != nil {
				name = strings.TrimSpace(row.Scope.Model.DisplayName)
			}
			if name == "" || (row.Percent <= 0 && !row.IsActive) {
				continue
			}
			key, label = "weekly-"+slug(name), "Weekly · "+name
		default:
			continue
		}
		out = append(out, Window{
			Key:      key,
			Label:    label,
			Percent:  percent(row.Percent),
			Limited:  row.Percent >= 100,
			ResetsAt: row.ResetsAt,
		})
	}
	if len(out) > 0 {
		sort.SliceStable(out, func(i, j int) bool {
			return windowRank(out[i].Key) < windowRank(out[j].Key)
		})
		return out
	}

	add := func(key, label string, limit *claudeUsageLimit) {
		if limit == nil {
			return
		}
		out = append(out, Window{
			Key:      key,
			Label:    label,
			Percent:  percent(limit.Utilization),
			Limited:  limit.Utilization >= 100,
			ResetsAt: limit.ResetsAt,
		})
	}
	add("session", "5-hour", usage.FiveHour)
	add("weekly", "Weekly", usage.SevenDay)
	add("weekly-opus", "Weekly · Opus", usage.SevenDayOpus)
	add("weekly-sonnet", "Weekly · Sonnet", usage.SevenDaySonnet)
	return out
}

func windowRank(key string) int {
	switch {
	case key == "session":
		return 0
	case key == "weekly":
		return 1
	case key == "monthly":
		return 2
	default:
		return 3
	}
}

// slug makes a stable window key from a model name.
func slug(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
