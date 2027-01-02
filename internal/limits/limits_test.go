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

func TestSnapshotReadsAllProviders(t *testing.T) {
	home := t.TempDir()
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
		Home:   home,
		Client: openCode.Client(),
		Now:    func() time.Time { return testNow },
		Claude: claudeRowsOf("default", "work"),
	})
	collector.agyCommand = fakeAgyCommand(testAgyUsageJSON, "", 0)
	snap := collector.Snapshot(context.Background())
	if len(snap.Providers) != 5 {
		t.Fatalf("providers = %d, want 5", len(snap.Providers))
	}
	if !snap.GeneratedAt.Equal(testNow) {
		t.Errorf("generated_at = %s", snap.GeneratedAt)
	}

	if a, b := snap.Providers[0], snap.Providers[1]; a.Kind != KindClaude || a.Account != "default" || b.Account != "work" {
		t.Fatalf("claude rows = %+v, %+v", a, b)
	}

	codexProvider := snap.Providers[2]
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

	openCodeProvider := snap.Providers[3]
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

	agyProvider := snap.Providers[4]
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
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":{"go":{"rolling":{"percent":1}}}}`))
	}))
	t.Cleanup(srv.Close)
	writeTestFile(t, filepath.Join(home, ".local", "state", "opencode", "service.json"), fmt.Sprintf(`{"url":%q,"password":"secret"}`, srv.URL))

	now := testNow
	collector := New(Options{Home: home, Client: srv.Client(), Now: func() time.Time { return now }, CacheTTL: time.Minute})
	read := func(what string, want int64, f func(context.Context) Snapshot) Snapshot {
		t.Helper()
		snap := f(context.Background())
		if hits.Load() != want {
			t.Fatalf("%s: %d reads, want %d", what, hits.Load(), want)
		}
		return snap
	}
	first := read("first", 1, collector.Snapshot)
	if second := read("cached", 1, collector.Snapshot); !second.GeneratedAt.Equal(first.GeneratedAt) {
		t.Errorf("cached generated_at changed: %s -> %s", first.GeneratedAt, second.GeneratedAt)
	}
	read("refresh", 2, collector.Refresh)
	// Codex is unavailable here and is retried sooner; OpenCode is not.
	now = testNow.Add(failureCacheTTL + time.Second)
	if snap := read("failure window", 2, collector.Snapshot); !snap.GeneratedAt.Equal(testNow) {
		t.Errorf("generated_at = %s, want the oldest read %s", snap.GeneratedAt, testNow)
	}
	if at := collector.entries["codex"].at; !at.Equal(now) {
		t.Errorf("codex was last tried at %s, want %s", at, now)
	}
	now = testNow.Add(time.Minute + time.Second)
	read("healthy window", 3, collector.Snapshot)
}

// claudeRowsOf reports these Claude accounts, without a reading.
func claudeRowsOf(ids ...string) func(context.Context) []Provider {
	return func(context.Context) []Provider {
		accounts := make([]ClaudeAccount, 0, len(ids))
		for _, id := range ids {
			accounts = append(accounts, ClaudeAccount{ID: id})
		}
		return ClaudeRows(accounts, testNow)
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
	kinds := []string{"opencode", "aider"}
	collector := New(Options{
		Home:   home,
		Now:    func() time.Time { return testNow },
		Claude: claudeRowsOf("default", "work"),
		Kinds:  func() []string { return kinds },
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

func TestOfflineSkipsEvenForcedUsageReads(t *testing.T) {
	offline, asked := true, 0
	c := New(Options{Home: t.TempDir(), Offline: func() bool { return offline }, Kinds: func() []string {
		if offline {
			t.Error("offline collector enumerated providers")
		}
		return []string{KindClaude}
	}, Claude: func(context.Context) []Provider {
		asked++
		return ClaudeRows([]ClaudeAccount{{ID: "default"}}, testNow)
	}})
	for _, read := range []func(context.Context) Snapshot{c.Snapshot, c.Refresh} {
		if snap := read(t.Context()); !snap.Offline || len(snap.Providers) != 0 || asked != 0 {
			t.Fatalf("offline snapshot: %+v, asked %d", snap, asked)
		}
	}
	offline = false
	if snap := c.Refresh(t.Context()); snap.Offline || len(snap.Providers) != 1 {
		t.Fatalf("online snapshot: %+v", snap)
	}
}
