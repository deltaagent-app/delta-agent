package limits

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testAgyUsageJSON = `{
  "status":"SUCCESS",
  "response":"Gemini Models\tWeekly Limit Remaining\t99%\t2026-12-26T10:35:44Z\nGemini Models\tFive Hour Limit Remaining\t96%\t2026-12-19T15:35:44Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t\nClaude and GPT models\tFive Hour Limit Remaining\t100%\t\n",
  "command":{"name":"usage","data":{"groups":[
    {"name":"Gemini Models","buckets":[
      {"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.9887922406196594,"reset_time":"2026-12-26T10:35:44Z"},
      {"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.955169141292572,"reset_time":"2026-12-19T15:35:44Z"}
    ]},
    {"name":"Claude and GPT models","buckets":[
      {"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1},
      {"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1}
    ]}
  ]}}
}`

func fakeAgyCommand(stdout, stderr string, code int) func(context.Context) *exec.Cmd {
	return func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgyUsageHelperProcess$")
		cmd.Env = append(os.Environ(),
			"PLATFORM_AGY_USAGE_HELPER=1",
			"PLATFORM_AGY_USAGE_STDOUT="+stdout,
			"PLATFORM_AGY_USAGE_STDERR="+stderr,
			fmt.Sprintf("PLATFORM_AGY_USAGE_EXIT=%d", code),
		)
		return cmd
	}
}

func TestAgyUsageHelperProcess(t *testing.T) {
	if os.Getenv("PLATFORM_AGY_USAGE_HELPER") != "1" {
		return
	}
	_, _ = fmt.Fprint(os.Stdout, os.Getenv("PLATFORM_AGY_USAGE_STDOUT"))
	_, _ = fmt.Fprint(os.Stderr, os.Getenv("PLATFORM_AGY_USAGE_STDERR"))
	code, _ := strconv.Atoi(os.Getenv("PLATFORM_AGY_USAGE_EXIT"))
	os.Exit(code)
}

func TestAgyUsageReadsStructuredBuckets(t *testing.T) {
	collector := New(Options{Home: t.TempDir(), Now: func() time.Time { return testNow }})
	collector.agyCommand = fakeAgyCommand(testAgyUsageJSON, "", 0)

	provider := collector.agy(context.Background())
	if provider.Status != StatusOK || provider.Kind != KindAgy || provider.Label != "Antigravity CLI" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.UpdatedAt == nil || !provider.UpdatedAt.Equal(testNow) {
		t.Errorf("updated_at = %v", provider.UpdatedAt)
	}
	var keys, labels []string
	for _, window := range provider.Windows {
		keys = append(keys, window.Key)
		labels = append(labels, window.Label)
	}
	if !equalStrings(keys, []string{"gemini-weekly", "gemini-5h", "3p-weekly", "3p-5h"}) {
		t.Errorf("keys = %v", keys)
	}
	if !equalStrings(labels, []string{
		"Gemini Models · Weekly", "Gemini Models · 5-hour",
		"Claude and GPT models · Weekly", "Claude and GPT models · 5-hour",
	}) {
		t.Errorf("labels = %v", labels)
	}
	first := provider.Windows[0]
	if first.Percent != 1.1 || first.Limited {
		t.Errorf("gemini weekly = %+v", first)
	}
	if first.ResetsAt == nil || !first.ResetsAt.Equal(time.Date(2026, 12, 26, 10, 35, 44, 0, time.UTC)) {
		t.Errorf("gemini weekly reset = %v", first.ResetsAt)
	}
	if second := provider.Windows[1]; second.Percent != 4.5 || second.Limited ||
		second.ResetsAt == nil || !second.ResetsAt.Equal(time.Date(2026, 12, 19, 15, 35, 44, 0, time.UTC)) {
		t.Errorf("gemini 5h = %+v", second)
	}
	for _, window := range provider.Windows[2:] {
		if window.Percent != 0 || window.Limited || window.ResetsAt != nil {
			t.Errorf("claude and gpt window = %+v", window)
		}
	}
}

func TestAgyUsageReadsDefaultModel(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"),
		`{"model":"Gemini Helium (XHigh)","toolPermission":"request-review"}`)
	collector := New(Options{Home: home, Now: func() time.Time { return testNow }})
	collector.agyCommand = fakeAgyCommand(testAgyUsageJSON, "", 0)
	provider := collector.agy(context.Background())
	if provider.Status != StatusOK || provider.DefaultModel != "Gemini Helium (XHigh)" {
		t.Fatalf("provider = %+v", provider)
	}
	keys := func(windows []Window) []string {
		out := make([]string, len(windows))
		for i, w := range windows {
			out[i] = w.Key
		}
		return out
	}
	if got := keys(provider.WindowsForModel("", nil)); !equalStrings(got, []string{"gemini-weekly", "gemini-5h"}) {
		t.Fatalf("unset model windows = %v, want Gemini windows", got)
	}
}

func TestAgyWindowsForModel(t *testing.T) {
	provider := Provider{Kind: KindAgy, Windows: []Window{
		{Key: "gemini-weekly"}, {Key: "gemini-5h"},
		{Key: "3p-weekly"}, {Key: "3p-5h"},
	}}
	keys := func(windows []Window) []string {
		out := make([]string, len(windows))
		for i, w := range windows {
			out[i] = w.Key
		}
		return out
	}
	gemini := []string{"gemini-weekly", "gemini-5h"}
	thirdParty := []string{"3p-weekly", "3p-5h"}
	all := []string{"gemini-weekly", "gemini-5h", "3p-weekly", "3p-5h"}
	cases := []struct {
		name  string
		model string
		want  []string
	}{
		{"gemini model", "gemini-helium", gemini},
		{"gemini variant", "gemini-4-neon-high", gemini},
		{"gemini label", "Gemini Helium (XHigh)", gemini},
		{"orchestrator label", "Orchestrator (Neon)", gemini},
		{"claude model", "claude-opus-5-5", thirdParty},
		{"gpt model", "gpt-5", thirdParty},
		{"unset model without default", "", all},
		{"unknown model", "custom-model-id", all},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := keys(provider.WindowsForModel(tc.model, nil)); !equalStrings(got, tc.want) {
				t.Fatalf("WindowsForModel(%q) keys = %v, want %v", tc.model, got, tc.want)
			}
		})
	}
	withDefault := provider
	withDefault.DefaultModel = "Claude Opus 5.5 (High)"
	if got := keys(withDefault.WindowsForModel("", nil)); !equalStrings(got, thirdParty) {
		t.Fatalf("unset model with default keys = %v, want %v", got, thirdParty)
	}
	if got := keys(withDefault.WindowsForModel("gemini-helium", nil)); !equalStrings(got, gemini) {
		t.Fatalf("explicit model keys = %v, want %v", got, gemini)
	}
	other := Provider{Kind: KindClaude, Windows: []Window{{Key: "session"}}}
	if got := keys(other.WindowsForModel("gemini-helium", nil)); !equalStrings(got, []string{"session"}) {
		t.Fatalf("non-agy windows = %v, want unchanged", got)
	}
}

func TestAgyUsageLimitedAndPercent(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","command":{"data":{"groups":[{"name":"G","buckets":[
		{"id":"empty","window":"weekly","remaining_fraction":0},
		{"id":"low","window":"5h","remaining_fraction":0.2},
		{"id":"over","window":"weekly","remaining_fraction":-0.05},
		{"id":"missing"}
	]}]}}}`)
	provider, reason := parseAgyUsage(raw, testNow)
	if reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	if len(provider.Windows) != 3 {
		t.Fatalf("windows = %+v", provider.Windows)
	}
	if got := provider.Windows[0]; got.Percent != 100 || !got.Limited {
		t.Errorf("empty bucket = %+v", got)
	}
	if got := provider.Windows[1]; got.Percent != 80 || got.Limited {
		t.Errorf("80%% bucket = %+v", got)
	}
	if got := provider.Windows[2]; got.Percent != 105 || !got.Limited {
		t.Errorf("overused bucket = %+v", got)
	}
}

func TestAgyUsageFailures(t *testing.T) {
	tests := []struct {
		name   string
		stdout string
		stderr string
		code   int
		want   string
	}{
		{"signed out", "", "Error: Please sign in to view account usage. Launch the CLI without arguments to sign in.", 1, "not signed in"},
		{"error status", `{"status":"ERROR","response":"usage is unavailable"}`, "", 0, "usage is unavailable"},
		{"not json", "not json at all", "", 0, "not understood"},
		{"no groups", `{"status":"SUCCESS","command":{"data":{"groups":[]}}}`, "", 0, "no usage limits"},
		{"no buckets", `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"G","buckets":[]}]}}}`, "", 0, "no usage limits"},
		{"exit failure", "", "Error: something broke", 2, "did not report usage"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			collector := New(Options{Home: t.TempDir(), Now: func() time.Time { return testNow }})
			collector.agyCommand = fakeAgyCommand(tt.stdout, tt.stderr, tt.code)
			provider := collector.agy(context.Background())
			if provider.Status != StatusUnavailable {
				t.Fatalf("provider = %+v", provider)
			}
			if !strings.Contains(provider.Reason, tt.want) {
				t.Errorf("reason = %q, want substring %q", provider.Reason, tt.want)
			}
			if provider.Windows == nil || len(provider.Windows) != 0 {
				t.Errorf("windows = %#v", provider.Windows)
			}
		})
	}
}

func TestAgyUsageMissingBinary(t *testing.T) {
	collector := New(Options{Home: t.TempDir(), Now: func() time.Time { return testNow }})
	collector.agyCommand = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing-agy"), "usage", "--json")
	}
	provider := collector.agy(context.Background())
	if provider.Status != StatusUnavailable || !strings.Contains(provider.Reason, "not installed") {
		t.Fatalf("provider = %+v", provider)
	}
}

func TestAgyUsageCommandEnvironment(t *testing.T) {
	bin := t.TempDir()
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "marker")
	jsonPath := filepath.Join(t.TempDir(), "usage.json")
	if err := os.WriteFile(jsonPath, []byte(testAgyUsageJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$*" > "$PLATFORM_AGY_MARKER"
printf '%s\n' "$PWD" >> "$PLATFORM_AGY_MARKER"
printf '%s\n' "$HOME" >> "$PLATFORM_AGY_MARKER"
printf '%s\n' "$NO_COLOR|$TERM" >> "$PLATFORM_AGY_MARKER"
/bin/cat "$PLATFORM_AGY_JSON_PATH"
`
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PLATFORM_AGY_MARKER", marker)
	t.Setenv("PLATFORM_AGY_JSON_PATH", jsonPath)
	t.Setenv("HOME", t.TempDir())

	collector := New(Options{Home: home, Now: func() time.Time { return testNow }})
	provider := collector.agy(context.Background())
	if provider.Status != StatusOK {
		t.Fatalf("provider = %+v", provider)
	}
	body, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	want := []string{"usage --json", home, home, "1|dumb"}
	if !equalStrings(lines, want) {
		t.Errorf("command = %q, want %q", lines, want)
	}
}
