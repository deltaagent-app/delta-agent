package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The records below have the shape each CLI writes; only a used-up plan is
// marked, and only where the CLI itself says so.
func TestUsageLimitRecords(t *testing.T) {
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	claude := func(fields, text string) string {
		return `{"type":"assistant","uuid":"e-1","timestamp":"2026-12-20T12:00:00Z","message":{"id":"m","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"` + text + `"}]}` + fields + `}`
	}
	codex := func(payload string) string {
		return `{"timestamp":"2026-12-20T12:00:00Z","type":"event_msg","payload":` + payload + `}`
	}
	const hit = `You've hit your 5-hour limit · resets 4:30pm (Europe/Amsterdam)`
	parseClaude := func(line string) []model.Message { return parseClaudeLine([]byte(line), at) }
	parseCodex := func(line string) []model.Message { return parseCodexLine([]byte(line), at, 1) }
	for _, tc := range []struct {
		name  string
		parse func(string) []model.Message
		line  string
		limit bool
	}{
		{"claude limit", parseClaude, claude(`,"isApiErrorMessage":true,"error":"rate_limit","apiErrorStatus":429`, hit), true},
		{"claude limit named", parseClaude, claude(`,"isApiErrorMessage":true,"error":"rate_limit","apiError":"usage_limit_reached"`, "Limit"), true},
		{"claude limit info", parseClaude, claude(`,"isApiErrorMessage":true,"error":"rate_limit","apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":1797800000}}`, "Limit"), true},
		{"claude weekly", parseClaude, claude(`,"isApiErrorMessage":true,"error":"rate_limit"`, "You've hit your weekly limit · resets 3pm (UTC)"), true},
		{"claude passing rate limit", parseClaude, claude(`,"isApiErrorMessage":true,"error":"rate_limit","apiErrorStatus":429`, "API Error: Request rejected (429)"), false},
		{"claude sign-in", parseClaude, claude(`,"isApiErrorMessage":true,"error":"authentication_failed"`, hit), false},
		{"claude's own words", parseClaude, claude("", hit), false},
		{"codex limit", parseCodex, codex(`{"type":"task_complete","turn_id":"t-1","last_agent_message":null,"error":{"message":"You've hit your usage limit.","codex_error_info":"usage_limit_exceeded"}}`), true},
		{"codex other error", parseCodex, codex(`{"type":"task_complete","turn_id":"t-1","error":{"message":"You've hit your usage limit.","codex_error_info":"other"}}`), false},
		{"codex error object", parseCodex, codex(`{"type":"task_complete","turn_id":"t-1","error":{"message":"x","codex_error_info":{"http":{"status":500}}}}`), false},
		{"codex finished", parseCodex, codex(`{"type":"task_complete","turn_id":"t-1","last_agent_message":"You've hit your usage limit."}`), false},
		{"codex message", parseCodex, codex(`{"type":"agent_message","message":"You've hit your usage limit."}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := false
			for _, m := range tc.parse(tc.line) {
				if m.ToolName == model.ErrorUsageLimit {
					got = true
					if m.Role != model.RoleSystem || m.Kind != model.KindError || m.Content == "" || m.SourceKey == "" {
						t.Errorf("message %+v", m)
					}
				}
			}
			if got != tc.limit {
				t.Errorf("limit = %v", got)
			}
		})
	}
	for raw, want := range map[string]bool{
		`{"type":"provider.go-limit","message":"5 hour usage limit reached"}`:            true,
		`{"type":"provider.chatgpt-limit","message":"x"}`:                                true,
		`{"type":"provider.free-limit","message":"x"}`:                                   true,
		`{"type":"unknown","message":"Workspace usage limit reached. Resets in 2 days"}`: true,
		`{"type":"provider.rate-limit","message":"usage limit reached for a minute"}`:    false,
		`{"type":"provider.quota","message":"Insufficient balance"}`:                     false,
		`{"type":"aborted","message":"Aborted"}`:                                         false,
	} {
		if got := opencodeUsageLimit(json.RawMessage(raw)); got != want {
			t.Errorf("OpenCode %s = %v", raw, got)
		}
	}
}
