package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testNow = time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)

// writeTestFile creates a file and its parents.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func claudeServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("anthropic-beta"); got != claudeUsageBeta {
			t.Errorf("anthropic-beta = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeClaudeCredentials(t *testing.T, home string, expiresAt time.Time) {
	t.Helper()
	body := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"test-token","expiresAt":%d,"subscriptionType":"team"}}`, expiresAt.UnixMilli())
	writeTestFile(t, filepath.Join(home, ".claude", ".credentials.json"), body)
}

func TestSnapshotReadsAllProviders(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(2*time.Hour))

	claudeBody := `{
	  "five_hour": {"utilization": 12.5, "resets_at": "2026-11-15T20:00:00+00:00"},
	  "seven_day": {"utilization": 91.0, "resets_at": "2026-11-16T14:00:00.083494+00:00"},
	  "limits": [
	    {"kind":"session","percent":12.5,"resets_at":"2026-11-15T20:00:00Z","is_active":true},
	    {"kind":"weekly_all","percent":91,"resets_at":"2026-11-16T14:00:00Z","is_active":true},
	    {"kind":"weekly_scoped","percent":4,"resets_at":"2026-11-16T14:00:00Z","is_active":true,"scope":{"model":{"display_name":"Fable"}}},
	    {"kind":"weekly_scoped","percent":0,"is_active":false,"scope":{"model":{"display_name":"Unused"}}}
	  ]
	}`
	claude := claudeServer(t, claudeBody)

	rollout := `{"timestamp":"2026-11-15T15:30:27.694Z","type":"session_meta","payload":{"id":"abc"}}
{"timestamp":"2026-11-15T15:31:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":27,"window_minutes":300,"resets_at":1794772842},"secondary":{"used_percent":46,"window_minutes":10080,"resets_at":1795171123},"plan_type":"plus"}}}
{"timestamp":"2026-11-15T15:32:00.000Z","type":"response_item","payload":{"type":"message","role":"assistant"}}
`
	writeTestFile(t, filepath.Join(home, ".codex", "sessions", "2026", "11", "15", "rollout-2026-11-15T16-31-00-abc.jsonl"), rollout)

	openCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != openCodeUsagePath {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"workspace":{"id":"wrk_1","name":"Default"},"go":{"rolling":{"percent":1,"limited":false,"resetsAt":1794771911000},"weekly":{"percent":23,"limited":false,"resetsAt":1794787200000},"monthly":{"percent":15,"limited":false,"resetsAt":1796388617000}},"budgets":[]}}`))
	}))
	t.Cleanup(openCode.Close)
	service := fmt.Sprintf(`{"url":%q,"password":"secret","pid":1,"version":"2.2.5"}`, openCode.URL)
	writeTestFile(t, filepath.Join(home, ".local", "state", "opencode", "service.json"), service)

	collector := New(Options{
		Home:      home,
		Client:    openCode.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: claude.URL,
	})
	collector.agyCommand = fakeAgyCommand(testAgyUsageJSON, "", 0)
	snap := collector.Snapshot(context.Background())
	if len(snap.Providers) != 4 {
		t.Fatalf("providers = %d, want 4", len(snap.Providers))
	}
	if !snap.GeneratedAt.Equal(testNow) {
		t.Errorf("generated_at = %s", snap.GeneratedAt)
	}

	claudeProvider := snap.Providers[0]
	if claudeProvider.Kind != KindClaude || claudeProvider.Status != StatusOK {
		t.Fatalf("claude = %+v", claudeProvider)
	}
	if claudeProvider.Plan != "Team" {
		t.Errorf("claude plan = %q", claudeProvider.Plan)
	}
	if labels := windowLabels(claudeProvider.Windows); !equalStrings(labels, []string{"5-hour", "Weekly", "Weekly · Fable"}) {
		t.Errorf("claude windows = %v", labels)
	}
	if got := claudeProvider.Windows[1]; got.Percent != 91 || got.ResetsAt == nil || got.Limited {
		t.Errorf("claude weekly = %+v", got)
	}

	codexProvider := snap.Providers[1]
	if codexProvider.Kind != KindCodex || codexProvider.Status != StatusOK {
		t.Fatalf("codex = %+v", codexProvider)
	}
	if codexProvider.Plan != "Plus" {
		t.Errorf("codex plan = %q", codexProvider.Plan)
	}
	if labels := windowLabels(codexProvider.Windows); !equalStrings(labels, []string{"5-hour", "Weekly"}) {
		t.Errorf("codex windows = %v", labels)
	}
	if got := codexProvider.Windows[0]; got.Percent != 27 || got.ResetsAt == nil || !got.ResetsAt.Equal(time.Unix(1794772842, 0).UTC()) {
		t.Errorf("codex primary = %+v", got)
	}
	if codexProvider.UpdatedAt == nil || !codexProvider.UpdatedAt.Equal(time.Date(2026, 11, 15, 15, 31, 0, 0, time.UTC)) {
		t.Errorf("codex updated_at = %v", codexProvider.UpdatedAt)
	}

	openCodeProvider := snap.Providers[2]
	if openCodeProvider.Kind != KindOpenCode || openCodeProvider.Status != StatusOK {
		t.Fatalf("opencode = %+v", openCodeProvider)
	}
	if labels := windowLabels(openCodeProvider.Windows); !equalStrings(labels, []string{"5-hour", "Weekly", "Monthly"}) {
		t.Errorf("opencode windows = %v", labels)
	}
	if got := openCodeProvider.Windows[2]; got.Percent != 15 || got.ResetsAt == nil {
		t.Errorf("opencode monthly = %+v", got)
	}
	if openCodeProvider.UpdatedAt == nil || !openCodeProvider.UpdatedAt.Equal(testNow) {
		t.Errorf("opencode updated_at = %v", openCodeProvider.UpdatedAt)
	}

	agyProvider := snap.Providers[3]
	if agyProvider.Kind != KindAgy || agyProvider.Status != StatusOK {
		t.Fatalf("agy = %+v", agyProvider)
	}
	if labels := windowLabels(agyProvider.Windows); !equalStrings(labels, []string{
		"Gemini Models · Weekly", "Gemini Models · 5-hour",
		"Claude and GPT models · Weekly", "Claude and GPT models · 5-hour",
	}) {
		t.Errorf("agy windows = %v", labels)
	}
	if got := agyProvider.Windows[0]; got.Percent != 1.1 || got.Limited ||
		got.ResetsAt == nil || !got.ResetsAt.Equal(time.Date(2026, 12, 26, 10, 35, 44, 0, time.UTC)) {
		t.Errorf("agy weekly = %+v", got)
	}
	if agyProvider.UpdatedAt == nil || !agyProvider.UpdatedAt.Equal(testNow) {
		t.Errorf("agy updated_at = %v", agyProvider.UpdatedAt)
	}
}

// writeClaudeAccountCredentials writes a credential with both expiries into a
// config directory.
func writeClaudeAccountCredentials(t *testing.T, dir string, expiresAt, refreshExpiresAt time.Time) {
	t.Helper()
	body := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"test-token","refreshToken":"secret","expiresAt":%d,"refreshTokenExpiresAt":%d,"subscriptionType":"team"}}`,
		expiresAt.UnixMilli(), refreshExpiresAt.UnixMilli())
	writeTestFile(t, filepath.Join(dir, ".credentials.json"), body)
}

// expiredAccountCollector has an additional "rd" account whose access token
// expired a minute ago, and counts the usage requests that reach the server.
func expiredAccountCollector(t *testing.T, refreshExpiresAt time.Time, now *time.Time) (*Collector, Account, *atomic.Int64) {
	t.Helper()
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(24*time.Hour))
	account := Account{ID: "rd", Label: "R&D", ConfigDir: filepath.Join(home, ".claude-rd")}
	writeClaudeAccountCredentials(t, account.ConfigDir, testNow.Add(-time.Minute), refreshExpiresAt)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"limits":[{"kind":"session","percent":42,"is_active":true}]}`))
	}))
	t.Cleanup(srv.Close)
	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return *now },
		ClaudeURL: srv.URL,
		Accounts:  func() []Account { return []Account{account} },
	})
	collector.claudeRefresh = func(context.Context, Account) error {
		t.Fatal("unexpected refresh")
		return nil
	}
	return collector, account, &hits
}

func TestClaudeExpiredTokenIsRefreshedByClaudeCode(t *testing.T) {
	now := testNow
	collector, account, hits := expiredAccountCollector(t, testNow.Add(30*24*time.Hour), &now)
	var refreshes atomic.Int64
	collector.claudeRefresh = func(ctx context.Context, got Account) error {
		refreshes.Add(1)
		if got.ConfigDir != account.ConfigDir {
			t.Errorf("refreshed %q, want %q", got.ConfigDir, account.ConfigDir)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("refresh has no deadline")
		}
		// What Claude Code does: a new access token in the same file.
		writeClaudeAccountCredentials(t, account.ConfigDir, testNow.Add(8*time.Hour), testNow.Add(30*24*time.Hour))
		return nil
	}
	reading := collector.readClaudeAccount(context.Background(), account)
	if reading.provider.Status != StatusOK || len(reading.provider.Windows) != 1 || reading.expired {
		t.Fatalf("refreshed account = %+v", reading)
	}
	if refreshes.Load() != 1 || hits.Load() != 1 {
		t.Fatalf("refreshes = %d, usage requests = %d", refreshes.Load(), hits.Load())
	}
}

func TestClaudeExpiredTokenRefreshFailsSoftAndIsThrottled(t *testing.T) {
	now := testNow
	collector, account, hits := expiredAccountCollector(t, testNow.Add(30*24*time.Hour), &now)
	var refreshes atomic.Int64
	collector.claudeRefresh = func(context.Context, Account) error {
		refreshes.Add(1)
		return nil // ran, but the token stayed expired
	}
	reading := collector.readClaudeAccount(context.Background(), account)
	if reading.provider.Status != StatusUnavailable || !reading.expired || reading.requested {
		t.Fatalf("reading = %+v", reading)
	}
	want := "Claude Code's sign-in expired. Run Claude Code with CLAUDE_CONFIG_DIR=" + account.ConfigDir + " to refresh it."
	if reading.provider.Reason != want {
		t.Errorf("reason = %q, want %q", reading.provider.Reason, want)
	}
	if hits.Load() != 0 {
		t.Errorf("expired token triggered %d usage requests", hits.Load())
	}

	// A failing command is no different, and neither is asked again within
	// the interval.
	collector.claudeRefresh = func(context.Context, Account) error {
		refreshes.Add(1)
		return errors.New("exit status 1")
	}
	now = testNow.Add(claudeRefreshInterval - time.Second)
	collector.readClaudeAccount(context.Background(), account)
	if refreshes.Load() != 1 {
		t.Fatalf("refresh retried within the interval: %d", refreshes.Load())
	}
	now = testNow.Add(claudeRefreshInterval)
	if r := collector.readClaudeAccount(context.Background(), account); r.provider.Status != StatusUnavailable || !r.expired {
		t.Fatalf("failed refresh = %+v", r)
	}
	if refreshes.Load() != 2 || hits.Load() != 0 {
		t.Fatalf("refreshes = %d, usage requests = %d", refreshes.Load(), hits.Load())
	}
}

func TestClaudeExpiredRefreshTokenAsksToSignIn(t *testing.T) {
	now := testNow
	collector, account, hits := expiredAccountCollector(t, testNow.Add(-time.Hour), &now)
	reading := collector.readClaudeAccount(context.Background(), account)
	want := "Claude Code's sign-in expired. Run Claude Code with CLAUDE_CONFIG_DIR=" + account.ConfigDir + " to sign in again."
	if reading.provider.Status != StatusUnavailable || reading.provider.Reason != want {
		t.Fatalf("reading = %+v", reading.provider)
	}
	if hits.Load() != 0 {
		t.Errorf("expired token triggered %d usage requests", hits.Load())
	}
}

func TestClaudeExpiredDefaultAccountDoesNotCall(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(-time.Minute))

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: srv.URL,
	})
	// A credential without refreshTokenExpiresAt (older Claude Code) is still
	// worth one attempt.
	var refreshes atomic.Int64
	collector.claudeRefresh = func(context.Context, Account) error {
		refreshes.Add(1)
		return errors.New("not refreshed")
	}
	provider := collector.claude(context.Background())
	if provider.Status != StatusUnavailable {
		t.Fatalf("status = %q", provider.Status)
	}
	if provider.Reason != "Claude Code's sign-in expired. Open Claude Code to refresh it." {
		t.Errorf("reason = %q", provider.Reason)
	}
	if hits.Load() != 0 || refreshes.Load() != 1 {
		t.Errorf("usage requests = %d, refreshes = %d", hits.Load(), refreshes.Load())
	}
}

func TestClaudeExpiredSignInKeepsLastReading(t *testing.T) {
	now := testNow
	collector, account, hits := expiredAccountCollector(t, testNow.Add(30*24*time.Hour), &now)
	writeClaudeAccountCredentials(t, account.ConfigDir, testNow.Add(time.Hour), testNow.Add(30*24*time.Hour))
	if rd := collector.Snapshot(context.Background()).Providers[1]; rd.Status != StatusOK || hits.Load() != 2 {
		t.Fatalf("first read = %+v after %d requests", rd, hits.Load())
	}

	collector.claudeRefresh = func(context.Context, Account) error { return errors.New("offline") }
	now = testNow.Add(2 * time.Hour)
	for range 2 { // the second pass keeps the kept reading, without stacking notes
		rd := collector.Snapshot(context.Background()).Providers[1]
		if rd.Status != StatusOK || len(rd.Windows) != 1 || rd.Windows[0].Percent != 42 {
			t.Fatalf("expired sign-in blanked the meters: %+v", rd)
		}
		if rd.UpdatedAt == nil || !rd.UpdatedAt.Equal(testNow) {
			t.Fatalf("kept reading must keep its age: %+v", rd)
		}
		want := "Claude Code's sign-in expired. Run Claude Code with CLAUDE_CONFIG_DIR=" + account.ConfigDir + " to refresh it. This is the last reading."
		if rd.Reason != want {
			t.Fatalf("reason = %q", rd.Reason)
		}
		now = now.Add(claudeRefreshInterval)
	}
}

// TestClaudeAuthStatusCommand checks the command and environment the refresh
// runs with, through a stand-in claude on PATH.
func TestClaudeAuthStatusCommand(t *testing.T) {
	bin := t.TempDir()
	out := filepath.Join(bin, "out")
	script := "#!/bin/sh\nprintf '%s|%s|%s\\n' \"$*\" \"${CLAUDE_CONFIG_DIR-unset}\" \"$HOME\" >> " + out + "\n"
	writeTestFile(t, filepath.Join(bin, "claude"), script)
	if err := os.Chmod(filepath.Join(bin, "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("CLAUDE_CONFIG_DIR", "/elsewhere")

	home := t.TempDir()
	collector := New(Options{Home: home})
	rd := filepath.Join(home, ".claude-rd")
	if err := collector.runClaudeAuthStatus(context.Background(), Account{ID: "rd", ConfigDir: rd}); err != nil {
		t.Fatal(err)
	}
	if err := collector.runClaudeAuthStatus(context.Background(), collector.defaultClaudeAccount()); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 2 {
		t.Fatalf("runs = %q", body)
	}
	if want := "auth status|" + rd + "|"; !strings.HasPrefix(lines[0], want) {
		t.Errorf("additional account ran %q, want prefix %q", lines[0], want)
	}
	if want := "auth status|unset|" + home; lines[1] != want {
		t.Errorf("default account ran %q, want %q", lines[1], want)
	}
}

func TestClaudeFallsBackToLegacyWindows(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(time.Hour))
	srv := claudeServer(t, `{
	  "five_hour": {"utilization": 8, "resets_at": "2026-11-15T20:00:00Z"},
	  "seven_day": {"utilization": 55, "resets_at": "2026-11-16T14:00:00Z"}
	}`)

	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: srv.URL,
	})
	provider := collector.claude(context.Background())
	if provider.Status != StatusOK {
		t.Fatalf("provider = %+v", provider)
	}
	if labels := windowLabels(provider.Windows); !equalStrings(labels, []string{"5-hour", "Weekly"}) {
		t.Errorf("windows = %v", labels)
	}
	if provider.Windows[1].Percent != 55 {
		t.Errorf("weekly = %+v", provider.Windows[1])
	}
}

func TestCodexNewestRolloutWins(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, ".codex", "sessions", "2026", "11", "14", "rollout-2026-11-14T10-00-00-old.jsonl"),
		`{"timestamp":"2026-11-14T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":80,"window_minutes":300,"resets_at":1794700000},"secondary":{"used_percent":90,"window_minutes":10080,"resets_at":1795100000},"plan_type":"plus"}}}`+"\n")
	writeTestFile(t, filepath.Join(home, ".codex", "sessions", "2026", "11", "15", "rollout-2026-11-15T16-00-00-new.jsonl"),
		`{"timestamp":"2026-11-15T15:30:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":11,"window_minutes":300,"resets_at":1794772842},"secondary":{"used_percent":22,"window_minutes":10080,"resets_at":1795171123},"plan_type":"pro"}}}`+"\n"+
			`{"timestamp":"2026-11-15T15:31:00Z","type":"response_item","payload":{"type":"message"}}`+"\n")

	collector := New(Options{Home: home, Now: func() time.Time { return testNow }})
	provider := collector.codex(context.Background())
	if provider.Status != StatusOK {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.Plan != "Pro" {
		t.Errorf("plan = %q", provider.Plan)
	}
	if provider.Windows[0].Percent != 11 || provider.Windows[1].Percent != 22 {
		t.Errorf("windows = %+v", provider.Windows)
	}
	if provider.UpdatedAt == nil || !provider.UpdatedAt.Equal(time.Date(2026, 11, 15, 15, 30, 0, 0, time.UTC)) {
		t.Errorf("updated_at = %v", provider.UpdatedAt)
	}
}

func TestCodexWithoutSessions(t *testing.T) {
	collector := New(Options{Home: t.TempDir(), Now: func() time.Time { return testNow }})
	provider := collector.codex(context.Background())
	if provider.Status != StatusUnavailable {
		t.Fatalf("provider = %+v", provider)
	}
	if !strings.Contains(provider.Reason, "No Codex session") {
		t.Errorf("reason = %q", provider.Reason)
	}
}

func TestOpenCodeMissingService(t *testing.T) {
	collector := New(Options{Home: t.TempDir(), Now: func() time.Time { return testNow }})
	provider := collector.openCode(context.Background())
	if provider.Status != StatusUnavailable {
		t.Fatalf("provider = %+v", provider)
	}
	if !strings.Contains(provider.Reason, "not running") {
		t.Errorf("reason = %q", provider.Reason)
	}
}

func TestOpenCodeWithoutGoPlan(t *testing.T) {
	home := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"workspace":{"id":"wrk_1"},"go":null,"budgets":[]}}`))
	}))
	t.Cleanup(srv.Close)
	service, _ := json.Marshal(map[string]any{"url": srv.URL, "password": "secret"})
	writeTestFile(t, filepath.Join(home, ".local", "state", "opencode", "service.json"), string(service))

	collector := New(Options{Home: home, Client: srv.Client(), Now: func() time.Time { return testNow }})
	provider := collector.openCode(context.Background())
	if provider.Status != StatusUnavailable || !strings.Contains(provider.Reason, "Go plan") {
		t.Fatalf("provider = %+v", provider)
	}
}

func TestSnapshotCachesAndRetriesSoonAfterFailure(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(time.Hour))
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"limits":[{"kind":"session","percent":1,"is_active":true}]}`))
	}))
	t.Cleanup(srv.Close)

	now := testNow
	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return now },
		ClaudeURL: srv.URL,
		CacheTTL:  time.Minute,
	})

	first := collector.Snapshot(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("hits after first snapshot = %d", hits.Load())
	}
	second := collector.Snapshot(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("second snapshot did not use the cache: %d hits", hits.Load())
	}
	if !second.GeneratedAt.Equal(first.GeneratedAt) {
		t.Errorf("cached generated_at changed: %s -> %s", first.GeneratedAt, second.GeneratedAt)
	}

	// An explicit refresh still keeps Claude's minimum spacing.
	collector.Refresh(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("refresh asked Claude again within its minimum interval: %d hits", hits.Load())
	}
	now = testNow.Add(claudeMinInterval)
	collector.Refresh(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("explicit refresh did not bypass the cache: %d hits", hits.Load())
	}
	readAt := now

	// Codex and OpenCode are unavailable in this fixture and retry on the
	// short failure window, but the healthy Claude answer must keep its
	// longer cache window instead of riding along with them.
	now = readAt.Add(failureCacheTTL + time.Second)
	collector.Snapshot(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("healthy provider was refreshed with the failure window: %d hits", hits.Load())
	}

	// The local providers' one-minute window does not apply to Claude.
	now = readAt.Add(time.Minute + time.Second)
	snap := collector.Snapshot(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("Claude was refreshed on the local providers' window: %d hits", hits.Load())
	}
	if !snap.GeneratedAt.Equal(readAt) {
		t.Errorf("generated_at = %s, want the older Claude read %s", snap.GeneratedAt, readAt)
	}

	now = readAt.Add(defaultClaudeCacheTTL)
	collector.Snapshot(context.Background())
	if hits.Load() != 3 {
		t.Fatalf("healthy provider was not refreshed after its TTL: %d hits", hits.Load())
	}
}

func TestClaudeRateLimitBacksOffAndKeepsLastReading(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(24*time.Hour))
	var hits atomic.Int64
	var limited atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if limited.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"limits":[{"kind":"session","percent":42,"is_active":true}]}`))
	}))
	t.Cleanup(srv.Close)

	now := testNow
	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return now },
		ClaudeURL: srv.URL,
	})
	collector.Snapshot(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("hits after first snapshot = %d", hits.Load())
	}

	limited.Store(true)
	now = testNow.Add(defaultClaudeCacheTTL)
	limitedAt := now
	claude := collector.Snapshot(context.Background()).Providers[0]
	if hits.Load() != 2 {
		t.Fatalf("hits after expiry = %d", hits.Load())
	}
	if claude.Status != StatusOK || len(claude.Windows) != 1 || claude.Windows[0].Percent != 42 {
		t.Fatalf("rate limited row did not keep the last reading: %+v", claude)
	}
	if claude.UpdatedAt == nil || !claude.UpdatedAt.Equal(testNow) || claude.Reason != claudeStaleReason {
		t.Fatalf("kept reading must show its age and why: %+v", claude)
	}

	// Neither the regular window nor the Refresh button asks again during the
	// back-off.
	now = limitedAt.Add(defaultClaudeCacheTTL)
	collector.Snapshot(context.Background())
	collector.Refresh(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("Claude was asked again during the back-off: %d hits", hits.Load())
	}

	// The back-off doubles while Anthropic keeps answering 429.
	now = limitedAt.Add(claudeBackoffBase)
	secondLimit := now
	collector.Snapshot(context.Background())
	if hits.Load() != 3 {
		t.Fatalf("Claude was not retried after the back-off: %d hits", hits.Load())
	}
	now = secondLimit.Add(claudeBackoffBase)
	collector.Snapshot(context.Background())
	if hits.Load() != 3 {
		t.Fatalf("second back-off did not double: %d hits", hits.Load())
	}

	// A success clears the back-off and the stale note.
	limited.Store(false)
	now = secondLimit.Add(2 * claudeBackoffBase)
	claude = collector.Snapshot(context.Background()).Providers[0]
	if hits.Load() != 4 || claude.Reason != "" || claude.UpdatedAt == nil || !claude.UpdatedAt.Equal(now) {
		t.Fatalf("recovered read = %+v after %d hits", claude, hits.Load())
	}
	now = now.Add(defaultClaudeCacheTTL)
	collector.Snapshot(context.Background())
	if hits.Load() != 5 {
		t.Fatalf("schedule did not return to the normal window: %d hits", hits.Load())
	}
}

func TestClaudeRateLimitHonoursRetryAfter(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(24*time.Hour))
	workDir := filepath.Join(home, ".claude-work")
	writeTestFile(t, filepath.Join(workDir, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"test-token","expiresAt":4294967296000,"subscriptionType":"max"}}`)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "7200")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)

	now := testNow
	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return now },
		ClaudeURL: srv.URL,
		Accounts: func() []Account {
			return []Account{{ID: "work", Label: "Work", ConfigDir: workDir}}
		},
	})
	snap := collector.Snapshot(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want one per Claude account", hits.Load())
	}
	for _, provider := range snap.Providers[:2] {
		if provider.Status != StatusUnavailable || provider.Reason != claudeRateLimitedReason {
			t.Fatalf("rate limited account without a reading = %+v", provider)
		}
	}
	now = testNow.Add(2*time.Hour - time.Second)
	collector.Refresh(context.Background())
	if hits.Load() != 2 {
		t.Fatalf("Retry-After was not honoured: %d hits", hits.Load())
	}
	now = testNow.Add(2 * time.Hour)
	collector.Snapshot(context.Background())
	if hits.Load() != 4 {
		t.Fatalf("accounts were not retried after Retry-After: %d hits", hits.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	header := http.Header{}
	if got := retryAfter(header, testNow); got != 0 {
		t.Errorf("absent = %s", got)
	}
	header.Set("Retry-After", "120")
	if got := retryAfter(header, testNow); got != 2*time.Minute {
		t.Errorf("seconds = %s", got)
	}
	header.Set("Retry-After", testNow.Add(15*time.Minute).Format(http.TimeFormat))
	if got := retryAfter(header, testNow); got != 15*time.Minute {
		t.Errorf("date = %s", got)
	}
	header.Set("Retry-After", "soon")
	if got := retryAfter(header, testNow); got != 0 {
		t.Errorf("garbage = %s", got)
	}
}

func TestSnapshotReportsAdditionalClaudeAccounts(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(2*time.Hour))
	workDir := filepath.Join(home, ".claude-work")
	writeTestFile(t, filepath.Join(workDir, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"test-token","expiresAt":4294967296000,"subscriptionType":"max"}}`)

	claudeBody := `{"limits":[{"kind":"session","percent":10,"is_active":true},{"kind":"weekly_all","percent":20,"is_active":true}]}`
	claude := claudeServer(t, claudeBody)

	collector := New(Options{
		Home:      home,
		Client:    claude.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: claude.URL,
		Accounts: func() []Account {
			return []Account{{ID: "work", Label: "Work", ConfigDir: workDir}}
		},
	})
	collector.agyCommand = fakeAgyCommand(testAgyUsageJSON, "", 0)
	snap := collector.Snapshot(context.Background())
	if len(snap.Providers) != 5 {
		t.Fatalf("providers = %d, want 5", len(snap.Providers))
	}
	if snap.Providers[0].Kind != KindClaude || snap.Providers[0].Account != "default" {
		t.Fatalf("default claude = %+v", snap.Providers[0])
	}
	work := snap.Providers[1]
	if work.Kind != KindClaude || work.Account != "work" || work.Label != "Claude · Work" {
		t.Fatalf("work account = %+v", work)
	}
	if work.Status != StatusOK || work.Plan != "Max" || len(work.Windows) != 2 {
		t.Fatalf("work limits = %+v", work)
	}
	if snap.Providers[2].Kind != KindCodex || snap.Providers[3].Kind != KindOpenCode || snap.Providers[4].Kind != KindAgy {
		t.Fatalf("provider order = %+v", snap.Providers)
	}
}

func windowLabels(windows []Window) []string {
	out := make([]string, len(windows))
	for i, window := range windows {
		out[i] = window.Label
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestSnapshotReportsConfiguredKindsOnly follows the configured agent
// platforms: an unconfigured provider is neither read nor listed, and a
// platform removed later loses its cached row at the next snapshot.
func TestSnapshotReportsConfiguredKindsOnly(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, ".claude-work")
	kinds := []string{"opencode", "aider"}
	collector := New(Options{
		Home: home,
		Now:  func() time.Time { return testNow },
		Accounts: func() []Account {
			return []Account{{ID: "work", Label: "Work", ConfigDir: workDir}}
		},
		Kinds: func() []string { return kinds },
	})
	keys := func(snap Snapshot) []string {
		out := make([]string, 0, len(snap.Providers))
		for _, p := range snap.Providers {
			out = append(out, p.Kind+":"+p.Account)
		}
		return out
	}

	if got := keys(collector.Snapshot(context.Background())); !equalStrings(got, []string{"opencode:"}) {
		t.Fatalf("opencode only = %v", got)
	}
	_, err := collector.Redeem(context.Background(), RedeemInput{
		Kind: KindCodex, ResetID: "r1", Remaining: 1, RequestID: "9a049c5c-2587-49a5-b952-b1d9c025be28",
	})
	if !errors.Is(err, ErrResetUnavailable) || !strings.Contains(err.Error(), "Codex is not a configured agent platform") {
		t.Fatalf("redeem for an unconfigured platform = %v", err)
	}

	// Claude brings every account; the removed OpenCode row goes.
	kinds = []string{"claude"}
	if got := keys(collector.Snapshot(context.Background())); !equalStrings(got, []string{"claude:default", "claude:work"}) {
		t.Fatalf("claude only = %v", got)
	}
	if _, ok := collector.entries["opencode"]; ok {
		t.Fatal("the removed platform's cached reading was kept")
	}

	kinds = nil
	snap := collector.Snapshot(context.Background())
	if snap.Providers == nil || len(snap.Providers) != 0 {
		t.Fatalf("no platform = %#v, want an empty list", snap.Providers)
	}
}

// A held OAuth token is authoritative for plan usage: Anthropic is asked
// with it even when the config directory has no sign-in or another account's
// credential, and a held API key has no plan usage. Local files are neither
// read nor refreshed for an account with a held credential.
func TestClaudeHeldLoginUsage(t *testing.T) {
	home := t.TempDir()
	const storedToken = "stored-oauth-token"
	workDir := filepath.Join(home, ".claude-work")
	// A valid local sign-in for another account must not be used for Work.
	writeClaudeAccountCredentials(t, workDir, testNow.Add(time.Hour), testNow.Add(30*24*time.Hour))

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer "+storedToken {
			t.Errorf("Authorization = %q, want the held token", got)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"limits":[{"kind":"session","percent":42,"is_active":true}]}`))
	}))
	t.Cleanup(srv.Close)
	held := map[string]HeldLogin{
		"default": {Method: "oauth_token", Value: storedToken},
		"work":    {Method: "api_key"},
	}
	collector := New(Options{
		Home:       home,
		Client:     srv.Client(),
		Now:        func() time.Time { return testNow },
		ClaudeURL:  srv.URL,
		Kinds:      func() []string { return []string{KindClaude} },
		HeldLogins: func() map[string]HeldLogin { return held },
		Accounts: func() []Account {
			return []Account{{ID: "work", Label: "Work", ConfigDir: workDir}}
		},
	})
	collector.claudeRefresh = func(context.Context, Account) error {
		t.Fatal("refresh asked for a held token")
		return nil
	}
	collector.claudeKeychain = func(context.Context, string) ([]byte, error) {
		t.Fatal("Keychain read for a held token")
		return nil, nil
	}

	snap := collector.Snapshot(context.Background())
	def, work := snap.Providers[0], snap.Providers[1]
	if def.Status != StatusOK || len(def.Windows) != 1 || def.Windows[0].Percent != 42 {
		t.Errorf("default = %+v, want usage from the held token", def)
	}
	if work.Status != StatusUnavailable || !strings.Contains(work.Reason, "API key") {
		t.Errorf("work = %+v, want no plan usage for the held API key", work)
	}
	if hits.Load() != 1 {
		t.Errorf("usage requests = %d, want only the held OAuth token's", hits.Load())
	}
	if strings.Contains(def.Reason+work.Reason, storedToken) {
		t.Error("a reason carries the held credential")
	}
}

// Two Claude accounts may share one unauthenticated config directory: each
// row reports the usage of its own held token.
func TestClaudeAccountsShareConfigDirWithHeldTokens(t *testing.T) {
	home := t.TempDir()
	shared := filepath.Join(home, ".claude")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		defaultToken = "stored-default-token"
		workToken    = "stored-work-token"
	)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		percent := 0
		switch r.Header.Get("Authorization") {
		case "Bearer " + defaultToken:
			percent = 11
		case "Bearer " + workToken:
			percent = 77
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"limits":[{"kind":"session","percent":%d,"is_active":true}]}`, percent)
	}))
	t.Cleanup(srv.Close)
	held := map[string]HeldLogin{
		"default": {Method: "oauth_token", Value: defaultToken},
		"work":    {Method: "oauth_token", Value: workToken},
	}
	collector := New(Options{
		Home:      home,
		ClaudeDir: shared,
		Client:    srv.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: srv.URL,
		Kinds:     func() []string { return []string{KindClaude} },
		Accounts: func() []Account {
			return []Account{{ID: "work", Label: "Work", ConfigDir: shared}}
		},
		HeldLogins: func() map[string]HeldLogin { return held },
	})
	snap := collector.Snapshot(context.Background())
	if len(snap.Providers) != 2 {
		t.Fatalf("providers = %+v, want default and work rows for the shared directory", snap.Providers)
	}
	def, work := snap.Providers[0], snap.Providers[1]
	if def.Status != StatusOK || len(def.Windows) != 1 || def.Windows[0].Percent != 11 {
		t.Errorf("default = %+v", def)
	}
	if work.Status != StatusOK || len(work.Windows) != 1 || work.Windows[0].Percent != 77 {
		t.Errorf("work = %+v", work)
	}
	if hits.Load() != 2 {
		t.Errorf("usage requests = %d, want one per held token", hits.Load())
	}
}

// A held OAuth token that cannot be opened is reported as such, without
// falling back to a local sign-in or asking Anthropic.
func TestClaudeHeldLoginUnopenableDoesNotFallBack(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, testNow.Add(time.Hour))
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: srv.URL,
		Kinds:     func() []string { return []string{KindClaude} },
		HeldLogins: func() map[string]HeldLogin {
			return map[string]HeldLogin{"default": {Method: "oauth_token"}}
		},
	})
	collector.claudeRefresh = func(context.Context, Account) error {
		t.Fatal("refresh asked for an unopenable held token")
		return nil
	}
	collector.claudeKeychain = func(context.Context, string) ([]byte, error) {
		t.Fatal("Keychain read for an unopenable held token")
		return nil, nil
	}
	p := collector.Snapshot(context.Background()).Providers[0]
	if p.Status != StatusUnavailable || !strings.Contains(p.Reason, "cannot be opened") {
		t.Fatalf("default = %+v, want the held token cannot be opened", p)
	}
	if hits.Load() != 0 {
		t.Errorf("usage requests = %d, want none", hits.Load())
	}
}

// A rejected or forbidden held token names the held credential, not a local
// Claude Code sign-in, and never echoes the token.
func TestClaudeHeldLoginRejected(t *testing.T) {
	const storedToken = "stored-rejected-token"
	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "Anthropic rejected the token Delta Agent holds for this account."},
		{http.StatusForbidden, "Anthropic does not let the token Delta Agent holds for this account read plan usage"},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
			}))
			t.Cleanup(srv.Close)
			collector := New(Options{
				Home:      t.TempDir(),
				Client:    srv.Client(),
				Now:       func() time.Time { return testNow },
				ClaudeURL: srv.URL,
				Kinds:     func() []string { return []string{KindClaude} },
				HeldLogins: func() map[string]HeldLogin {
					return map[string]HeldLogin{"default": {Method: "oauth_token", Value: storedToken}}
				},
			})
			p := collector.Snapshot(context.Background()).Providers[0]
			if p.Status != StatusUnavailable || !strings.Contains(p.Reason, tc.want) {
				t.Fatalf("default = %+v, want %q", p, tc.want)
			}
			if strings.Contains(p.Reason, storedToken) || strings.Contains(p.Reason, "Claude Code's") {
				t.Errorf("reason = %q, want the held credential named without the token or a local sign-in", p.Reason)
			}
		})
	}
}

// Anthropic refuses plan usage to a token from `claude setup-token`. The row
// then reads usage with the config directory's own sign-in, but only when
// SameAccountSignIn confirms it belongs to the token's account, and the
// refused token is not asked again on later reads.
func TestClaudeHeldTokenRefusedFallsBackToSameAccountSignIn(t *testing.T) {
	const storedToken = "stored-setup-token"
	for _, tc := range []struct {
		name      string
		same      bool
		localExp  time.Duration // local access token expiry from now
		status    string
		reason    string
		percent   float64
		firstHits int64 // usage requests on the first read
		laterHits int64 // usage requests on a read after the cache window
		refreshed bool
	}{
		{name: "same account", same: true, localExp: time.Hour, status: StatusOK, percent: 42, firstHits: 2, laterHits: 1},
		{name: "another account", same: false, localExp: time.Hour, status: StatusUnavailable,
			reason: `is not used instead: this sign-in belongs to Claude account "Work", not "Default".`, firstHits: 1, laterHits: 0},
		{name: "same account, local sign-in expired", same: true, localExp: -time.Minute, status: StatusUnavailable,
			reason: "Claude Code's own sign-in for the same account. Claude Code's sign-in expired.", firstHits: 1, laterHits: 0, refreshed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			claudeDir := filepath.Join(home, ".claude")
			writeClaudeAccountCredentials(t, claudeDir, testNow.Add(tc.localExp), testNow.Add(30*24*time.Hour))
			var held, local atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Header.Get("Authorization") {
				case "Bearer " + storedToken:
					held.Add(1)
					w.WriteHeader(http.StatusForbidden)
				case "Bearer test-token":
					local.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"limits":[{"kind":"session","percent":42,"is_active":true}]}`))
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(srv.Close)
			now := testNow
			var asked atomic.Int64
			collector := New(Options{
				Home:      home,
				Client:    srv.Client(),
				Now:       func() time.Time { return now },
				ClaudeURL: srv.URL,
				Kinds:     func() []string { return []string{KindClaude} },
				HeldLogins: func() map[string]HeldLogin {
					return map[string]HeldLogin{"default": {Method: "oauth_token", Value: storedToken}}
				},
				SameAccountSignIn: func(_ context.Context, account, dir string) error {
					asked.Add(1)
					if account != "default" || dir != claudeDir {
						t.Errorf("SameAccountSignIn(%q, %q), want default and %s", account, dir, claudeDir)
					}
					if !tc.same {
						return errors.New(`this sign-in belongs to Claude account "Work", not "Default"`)
					}
					return nil
				},
			})
			var refreshed atomic.Bool
			collector.claudeRefresh = func(context.Context, Account) error {
				refreshed.Store(true)
				return errors.New("no refresh")
			}

			p := collector.Snapshot(context.Background()).Providers[0]
			if p.Status != tc.status || (tc.reason != "" && !strings.Contains(p.Reason, tc.reason)) {
				t.Fatalf("default = %+v, want %s with %q", p, tc.status, tc.reason)
			}
			if tc.status == StatusOK && (len(p.Windows) != 1 || p.Windows[0].Percent != tc.percent || p.Plan == "") {
				t.Errorf("default = %+v, want the local sign-in's usage and plan", p)
			}
			if strings.Contains(p.Reason, storedToken) || strings.Contains(p.Reason, "test-token") {
				t.Errorf("reason = %q carries a credential", p.Reason)
			}
			if got := held.Load() + local.Load(); got != tc.firstHits {
				t.Errorf("first read: usage requests = %d, want %d", got, tc.firstHits)
			}
			if held.Load() != 1 {
				t.Errorf("held token asked %d times, want once", held.Load())
			}
			if refreshed.Load() != tc.refreshed {
				t.Errorf("local refresh asked = %v, want %v", refreshed.Load(), tc.refreshed)
			}
			if asked.Load() == 0 {
				t.Error("SameAccountSignIn was not asked")
			}

			before := held.Load() + local.Load()
			now = now.Add(defaultClaudeCacheTTL + time.Minute)
			collector.Snapshot(context.Background())
			if got := held.Load() + local.Load() - before; got != tc.laterHits {
				t.Errorf("later read: usage requests = %d, want %d", got, tc.laterHits)
			}
			if held.Load() != 1 {
				t.Errorf("held token asked %d times after the refusal, want once", held.Load())
			}

			// After claudeHeldRefusedRetry the token is tried again.
			now = now.Add(claudeHeldRefusedRetry)
			collector.Snapshot(context.Background())
			if held.Load() != 2 {
				t.Errorf("held token asked %d times after the retry window, want twice", held.Load())
			}
		})
	}
}

// Without SameAccountSignIn (a runner) or for an account with no config
// directory, a refused held token never falls back to a local sign-in.
func TestClaudeHeldTokenRefusedNoFallback(t *testing.T) {
	const storedToken = "stored-setup-token"
	home := t.TempDir()
	writeClaudeAccountCredentials(t, filepath.Join(home, ".claude"), testNow.Add(time.Hour), testNow.Add(30*24*time.Hour))
	var local atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+storedToken {
			local.Add(1)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	collector := New(Options{
		Home:      home,
		Client:    srv.Client(),
		Now:       func() time.Time { return testNow },
		ClaudeURL: srv.URL,
		Kinds:     func() []string { return []string{KindClaude} },
		HeldLogins: func() map[string]HeldLogin {
			return map[string]HeldLogin{
				"default":    {Method: "oauth_token", Value: storedToken},
				"configless": {Method: "oauth_token", Value: storedToken},
			}
		},
		Accounts: func() []Account { return []Account{{ID: "configless", Label: "Spare"}} },
	})
	snap := collector.Snapshot(context.Background())
	if len(snap.Providers) != 2 {
		t.Fatalf("providers = %+v", snap.Providers)
	}
	for _, p := range snap.Providers {
		if p.Status != StatusUnavailable || !strings.Contains(p.Reason, "cannot read plan usage") &&
			!strings.Contains(p.Reason, "not read usage") {
			t.Errorf("%s = %+v, want the held token's refusal", p.Account, p)
		}
	}
	if !strings.Contains(snap.Providers[1].Reason, "Give this account a config directory") {
		t.Errorf("config-less reason = %q", snap.Providers[1].Reason)
	}
	if local.Load() != 0 {
		t.Errorf("local sign-in asked %d times, want none", local.Load())
	}
}

// An added Claude account with no config directory never reads ~/.claude
// files: a held sign-in is authoritative for its row, and without one it is
// unavailable naming the missing stored sign-in.
func TestClaudeConfigLessAccountUsage(t *testing.T) {
	const storedToken = "configless-stored-token"
	for _, tc := range []struct {
		name       string
		held       *HeldLogin
		hits       int64
		status     string
		reason     string
		percent    float64
		authHeader string
	}{
		{
			name:       "held token",
			held:       &HeldLogin{Method: "oauth_token", Value: storedToken},
			hits:       1,
			status:     StatusOK,
			percent:    63,
			authHeader: "Bearer " + storedToken,
		},
		{
			name:   "held API key",
			held:   &HeldLogin{Method: "api_key"},
			status: StatusUnavailable,
			reason: "API key",
		},
		{
			name:   "no held sign-in",
			status: StatusUnavailable,
			reason: "no config directory",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			// A valid local default credential must not be used for the
			// config-less account.
			writeClaudeCredentials(t, home, testNow.Add(time.Hour))
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if tc.authHeader == "" || r.Header.Get("Authorization") != tc.authHeader {
					t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"limits":[{"kind":"session","percent":%g,"is_active":true}]}`, tc.percent)
			}))
			t.Cleanup(srv.Close)

			held := map[string]HeldLogin{
				"default": {Method: "api_key"},
			}
			if tc.held != nil {
				held["shared"] = *tc.held
			}
			collector := New(Options{
				Home:       home,
				Client:     srv.Client(),
				Now:        func() time.Time { return testNow },
				ClaudeURL:  srv.URL,
				Kinds:      func() []string { return []string{KindClaude} },
				HeldLogins: func() map[string]HeldLogin { return held },
				Accounts: func() []Account {
					return []Account{{ID: "shared", Label: "Shared"}}
				},
			})
			collector.claudeRefresh = func(context.Context, Account) error {
				t.Fatal("refresh asked for a config-less account")
				return nil
			}
			collector.claudeKeychain = func(context.Context, string) ([]byte, error) {
				t.Fatal("Keychain read for a config-less account")
				return nil, nil
			}

			snap := collector.Snapshot(context.Background())
			if len(snap.Providers) != 2 {
				t.Fatalf("providers = %+v, want default and config-less account", snap.Providers)
			}
			p := snap.Providers[1]
			if p.Kind != KindClaude || p.Account != "shared" || p.Label != "Claude · Shared" {
				t.Fatalf("provider = %+v, want keyed by the account id", p)
			}
			if p.Status != tc.status {
				t.Fatalf("status = %q, reason %q; want %q", p.Status, p.Reason, tc.status)
			}
			if tc.reason != "" && !strings.Contains(p.Reason, tc.reason) {
				t.Errorf("reason = %q, want %q", p.Reason, tc.reason)
			}
			if tc.percent != 0 {
				if len(p.Windows) != 1 || p.Windows[0].Percent != tc.percent {
					t.Errorf("windows = %+v, want percent %g", p.Windows, tc.percent)
				}
			}
			if got := hits.Load(); got != tc.hits {
				t.Errorf("usage requests = %d, want %d", got, tc.hits)
			}
			if strings.Contains(p.Reason, storedToken) {
				t.Error("a reason carries the held credential")
			}
		})
	}
}

func TestOfflineSkipsEvenForcedUsageReads(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, time.Now().Add(time.Hour))
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, "{}") }))
	defer server.Close()
	offline := true
	c := New(Options{Home: home, ClaudeURL: server.URL, Offline: func() bool { return offline }, Kinds: func() []string {
		if offline {
			t.Error("offline collector enumerated providers")
		}
		return []string{KindClaude}
	}})
	for _, read := range []func(context.Context) Snapshot{c.Snapshot, c.Refresh} {
		if snap := read(t.Context()); !snap.Offline || len(snap.Providers) != 0 || calls.Load() != 0 {
			t.Fatalf("offline snapshot: %+v, calls %d", snap, calls.Load())
		}
	}
	offline = false
	if snap := c.Refresh(t.Context()); snap.Offline || calls.Load() != 1 {
		t.Fatalf("online snapshot: %+v, calls %d", snap, calls.Load())
	}
}
