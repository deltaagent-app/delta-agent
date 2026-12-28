package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testResetRequest = "9a049c5c-2587-49a5-b952-b1d9c025be28"
	testClaudeOrg    = "a9b7ac92-9069-4aa0-81d8-f555b1693932"
)

func TestClaudeRedeemsOneResetForSelectedAccount(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "work")
	writeTestFile(t, filepath.Join(workDir, claudeCredentialsFile),
		`{"claudeAiOauth":{"accessToken":"work-token","subscriptionType":"max"}}`)

	var claims atomic.Int32
	anthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer work-token" {
			t.Error("Claude request used the wrong account")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/oauth/usage":
			if r.Method != http.MethodGet || r.URL.Query().Get(claudeResetProgramID) != "1" ||
				r.Header.Get("User-Agent") != "claude-cli/2.1.327 (external, cli)" {
				t.Error("Claude use did not request reset metadata")
			}
			used := claims.Load()
			_, _ = fmt.Fprintf(w, `{
				"seven_day":{"utilization":%d},
				"cedar_ember":{"eligible":true,"grants":[
					{"id":"work-weekly","label":"Weekly reset","resets_left":%d,"usable_now":true,"ends_at":"2026-11-16T00:00:00Z"},
					{"id":"paused","resets_left":1,"usable_now":true,"paused":true},
					{"id":"expired","resets_left":1,"usable_now":true,"ends_at":"2026-11-14T00:00:00Z"}
				]}
			}`, 94-used*94, 2-used)
		case "/api/oauth/profile":
			_, _ = fmt.Fprintf(w, `{"organization":{"uuid":%q}}`, testClaudeOrg)
		case "/api/organizations/" + testClaudeOrg + "/reset_rate_limits":
			var payload map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload["program"] != claudeResetProgramID || payload["grant_id"] != "work-weekly" ||
				payload["request_id"] != testResetRequest {
				t.Error("Claude reset request was not correctly scoped")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			claims.Add(1)
			_, _ = fmt.Fprint(w, `{"result":"reset","resets_left":1}`)
		default:
			t.Errorf("unexpected Claude request path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer anthropic.Close()

	collector := New(Options{
		Home: home, CodexHome: filepath.Join(home, ".codex"), ClaudeURL: anthropic.URL + "/api/oauth/usage",
		Now: func() time.Time { return testNow },
		Accounts: func() []Account {
			return []Account{{ID: "work", Label: "Work", ConfigDir: workDir}}
		},
	})
	collector.claudeAgent = func() string { return "claude-cli/2.1.327 (external, cli)" }
	ctx := context.Background()
	work := collector.Snapshot(ctx).Providers[1]
	if work.Resets == nil || work.Resets.Available != 2 || len(work.Resets.Credits) != 2 || work.Resets.Credits[1].Redeemable {
		t.Fatalf("unexpected reset summary: %+v", work.Resets)
	}
	input := RedeemInput{
		Kind: KindClaude, Account: "work", ResetID: "work-weekly", Remaining: 2, RequestID: testResetRequest,
	}
	updated, err := collector.Redeem(ctx, input)
	if err != nil || updated.Account != "work" || updated.Resets.Available != 1 || updated.Windows[0].Percent != 0 {
		t.Fatalf("reset returned %+v, %v", updated, err)
	}
	if _, err := collector.Redeem(ctx, input); !errors.Is(err, ErrResetUnavailable) {
		t.Errorf("repeating a stale reset returned %v", err)
	}
	if claims.Load() != 1 {
		t.Errorf("sent %d claims, want 1", claims.Load())
	}
}

// A reset on an account whose sign-in Delta Agent holds uses the held token
// for every request, even when its config directory is not authenticated.
func TestClaudeRedeemsResetWithHeldLoginToken(t *testing.T) {
	home := t.TempDir()
	shared := filepath.Join(home, ".claude")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	const storedToken = "stored-reset-oauth-token"
	var claims atomic.Int32
	anthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+storedToken {
			t.Error("Claude request did not use the held token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/oauth/usage":
			_, _ = fmt.Fprintf(w, `{
				"seven_day":{"utilization":%d},
				"cedar_ember":{"eligible":true,"grants":[{"id":"held-weekly","resets_left":%d,"usable_now":true}]}
			}`, 100-claims.Load()*100, 1-claims.Load())
		case "/api/oauth/profile":
			_, _ = fmt.Fprintf(w, `{"organization":{"uuid":%q}}`, testClaudeOrg)
		case "/api/organizations/" + testClaudeOrg + "/reset_rate_limits":
			if r.Method != http.MethodPost {
				t.Errorf("reset method = %s", r.Method)
			}
			claims.Add(1)
			_, _ = fmt.Fprint(w, `{"result":"reset"}`)
		default:
			t.Errorf("unexpected Claude request path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer anthropic.Close()

	collector := New(Options{
		Home: home, ClaudeDir: shared, ClaudeURL: anthropic.URL + "/api/oauth/usage",
		Now:   func() time.Time { return testNow },
		Kinds: func() []string { return []string{KindClaude} },
		HeldLogins: func() map[string]HeldLogin {
			return map[string]HeldLogin{"default": {Method: "oauth_token", Value: storedToken}}
		},
	})
	collector.claudeAgent = func() string { return "claude-cli/2.1.327 (external, cli)" }
	ctx := context.Background()
	row := collector.Snapshot(ctx).Providers[0]
	if row.Status != StatusOK || row.Resets == nil || row.Resets.Available != 1 {
		t.Fatalf("held account row = %+v", row)
	}
	updated, err := collector.Redeem(ctx, RedeemInput{
		Kind: KindClaude, ResetID: "held-weekly", Remaining: 1, RequestID: testResetRequest,
	})
	if err != nil || updated.Status != StatusOK || updated.Resets == nil || updated.Resets.Available != 0 || updated.Windows[0].Percent != 0 {
		t.Fatalf("reset returned %+v, %v", updated, err)
	}
	if claims.Load() != 1 {
		t.Errorf("sent %d claims, want 1", claims.Load())
	}
}

func TestCodexRedeemsResetAndFetchesLiveLimits(t *testing.T) {
	for _, countOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("count_only=%t", countOnly), func(t *testing.T) {
			home := t.TempDir()
			collector := New(Options{Home: home, Now: func() time.Time { return testNow }})
			collector.codexCommand = func(ctx context.Context) *exec.Cmd {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCodexUsageRPCProcess$")
				cmd.Env = append(os.Environ(), fmt.Sprintf("PLATFORM_USAGE_RPC_TEST_MODE=%t", countOnly))
				return cmd
			}
			ctx := context.Background()
			row := collector.Snapshot(ctx).Providers[1]
			if row.Resets == nil || row.Resets.Available != 1 || len(row.Resets.Credits) != 1 ||
				len(row.Windows) != 1 || row.Windows[0].Key != "weekly" || row.Windows[0].Percent != 89 {
				t.Fatalf("unexpected live Codex row %+v", row)
			}
			updated, err := collector.Redeem(ctx, RedeemInput{
				Kind: KindCodex, ResetID: row.Resets.Credits[0].ID, Remaining: 1, RequestID: testResetRequest,
			})
			if err != nil || updated.Resets == nil || updated.Resets.Available != 0 || updated.Windows[0].Percent != 0 {
				t.Fatalf("reset returned %+v, %v", updated, err)
			}
			if cached := collector.Snapshot(ctx).Providers[1]; cached.Resets.Available != 0 {
				t.Fatalf("snapshot did not cache refreshed usage: %+v", cached)
			}
		})
	}
}

func TestCodexUsageRPCProcess(t *testing.T) {
	mode := os.Getenv("PLATFORM_USAGE_RPC_TEST_MODE")
	if mode == "" {
		return
	}
	reader, writer := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	redeemed := false
	for {
		var request struct {
			ID     int
			Method string
			Params map[string]json.RawMessage
		}
		if reader.Decode(&request) != nil {
			os.Exit(0)
		}
		result := `{}`
		switch request.Method {
		case "initialized":
			continue
		case "initialize":
		case codexReadLimits:
			count, usage := 1, 89
			credits := `[{"id":"reset-1","status":"available","title":"Full reset"}]`
			if mode == "true" {
				credits = "null"
			}
			if redeemed {
				count, usage, credits = 0, 0, "[]"
			}
			result = fmt.Sprintf(`{"accountId":"test-account","rateLimits":{"primary":{"usedPercent":%d,"windowDurationMins":10080}},
				"rateLimitResetCredits":{"availableCount":%d,"credits":%s}}`, usage, count, credits)
		case "account/rateLimitResetCredit/consume":
			creditID := string(request.Params["creditId"])
			if string(request.Params["idempotencyKey"]) != fmt.Sprintf("%q", testResetRequest) ||
				(mode == "true" && creditID != "") || (mode == "false" && creditID != `"reset-1"`) {
				os.Exit(2)
			}
			redeemed = true
			result = `{"outcome":"reset"}`
		default:
			os.Exit(2)
		}
		_ = writer.Encode(map[string]any{"method": "account/rateLimits/updated"})
		_ = writer.Encode(map[string]any{"id": request.ID, "result": json.RawMessage(result)})
	}
}
