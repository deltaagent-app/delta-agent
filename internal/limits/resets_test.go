package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	testResetRequest = "9a049c5c-2587-49a5-b952-b1d9c025be28"
	testClaudeOrg    = "a9b7ac92-9069-4aa0-81d8-f555b1693932"
)

// A Claude reset is used in Claude: nothing is read or sent for it.
func TestClaudeResetIsRefused(t *testing.T) {
	c := New(Options{Home: t.TempDir(), Kinds: func() []string { t.Error("the collector read its providers"); return nil }})
	_, err := c.Redeem(t.Context(), RedeemInput{Kind: KindClaude, Account: "default", ResetID: "r1", Remaining: 1, RequestID: testResetRequest})
	if !errors.Is(err, ErrResetUnavailable) || !strings.Contains(err.Error(), "in Claude") {
		t.Fatalf("redeem = %v; want it pointed to Claude", err)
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
			row := collector.Snapshot(ctx).Providers[0]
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
			if cached := collector.Snapshot(ctx).Providers[0]; cached.Resets.Available != 0 {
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
