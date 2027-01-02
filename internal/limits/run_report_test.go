package limits

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseClaudeStatusLine(t *testing.T) {
	windows, apiMS, ok := ParseClaudeStatusLine([]byte(`{"session_id":"s","cost":{"total_api_duration_ms":2300},
		"rate_limits":{"five_hour":{"used_percentage":23.46,"resets_at":1797942000},"seven_day":{"used_percentage":100,"resets_at":1798466400}}}`))
	if !ok || apiMS != 2300 || len(windows) != 2 {
		t.Fatalf("windows = %+v, %v, %v", windows, apiMS, ok)
	}
	if w := windows[0]; w.Key != "session" || w.Percent != 23.5 || w.Limited || w.ResetsAt == nil || w.ResetsAt.Unix() != 1797942000 {
		t.Errorf("5-hour = %+v", w)
	}
	if w := windows[1]; w.Key != "weekly" || w.Percent != 100 || !w.Limited {
		t.Errorf("weekly = %+v", w)
	}
	// Each window may be missing, and all are before the first answer.
	if windows, _, ok := ParseClaudeStatusLine([]byte(`{"rate_limits":{"seven_day":{"used_percentage":0}}}`)); !ok || len(windows) != 1 || windows[0].ResetsAt != nil {
		t.Errorf("weekly only = %+v, %v", windows, ok)
	}
	for _, raw := range []string{``, `[]`, `{}`, `{"rate_limits":{"five_hour":{}}}`, `{"rate_limits":"no"}`} {
		if windows, _, ok := ParseClaudeStatusLine([]byte(raw)); ok {
			t.Errorf("%q = %+v; want no reading", raw, windows)
		}
	}
}

func TestWithRunReports(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	later := now.Add(time.Hour)
	report := map[string]RunReport{"default": {At: *ago(time.Minute), Windows: []Window{
		{Key: "session", Label: "5-hour", Percent: 90, ResetsAt: ago(time.Second)},
		{Key: "weekly", Label: "Weekly", Percent: 40, ResetsAt: &later},
	}}}
	endpoint := []Window{{Key: "session", Percent: 7}}
	cases := []struct {
		name string
		in   Provider
		used bool
	}{
		{"refused", Provider{Kind: KindClaude, Account: "default", Status: StatusUnavailable, Reason: "refused"}, true},
		{"older last reading", Provider{Kind: KindClaude, Account: "default", Status: StatusOK, Reason: "stale", UpdatedAt: ago(time.Hour), Windows: endpoint}, true},
		{"newer last reading", Provider{Kind: KindClaude, Account: "default", Status: StatusOK, Reason: "stale", UpdatedAt: ago(time.Second), Windows: endpoint}, false},
		{"current reading", Provider{Kind: KindClaude, Account: "default", Status: StatusOK, UpdatedAt: ago(4 * time.Minute), Windows: endpoint}, false},
		{"another account", Provider{Kind: KindClaude, Account: "cacct_1", Status: StatusUnavailable, Reason: "refused"}, false},
		{"another agent", Provider{Kind: KindCodex, Status: StatusUnavailable, Reason: "x"}, false},
		{"rejected token", Provider{Kind: KindClaude, Account: "default", Status: StatusUnavailable, Reason: claudeHeldRejectedReason}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := Snapshot{Providers: []Provider{tc.in}}
			got := WithRunReports(in, report, now).Providers[0]
			if used := got.Reason == claudeRunReportReason; used != tc.used {
				t.Fatalf("row = %+v; want the run's reading: %v", got, tc.used)
			}
			if in.Providers[0].Reason != tc.in.Reason {
				t.Fatal("the caller's snapshot changed")
			}
			if !tc.used {
				return
			}
			if got.Status != StatusOK || got.UpdatedAt == nil || !got.UpdatedAt.Equal(*ago(time.Minute)) || len(got.Windows) != 2 {
				t.Fatalf("row = %+v", got)
			}
			// The 5-hour window reset after the reading: it starts again.
			if w := got.Windows[0]; w.Percent != 0 || w.ResetsAt != nil {
				t.Errorf("reset window = %+v", w)
			}
			if w := got.Windows[1]; w.Percent != 40 || w.ResetsAt == nil {
				t.Errorf("weekly = %+v", w)
			}
		})
	}
}

// An account that runs on a setup token shows its runs' reading, and a newer
// one without asking Anthropic again.
func TestSetupTokenShowsRunUsage(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reports := map[string]RunReport{}
	c := New(Options{
		Home: t.TempDir(), ClaudeURL: srv.URL, Now: func() time.Time { return now },
		Kinds: func() []string { return []string{KindClaude} },
		HeldLogins: func() map[string]HeldLogin {
			return map[string]HeldLogin{"default": {Method: "oauth_token", Value: "t"}}
		},
		RunReports: func(context.Context) map[string]RunReport { return reports },
	})
	if p := c.Snapshot(context.Background()).Providers[0]; p.Status != StatusUnavailable {
		t.Fatalf("before a run = %+v", p)
	}
	for _, used := range []float64{15, 16} {
		now = now.Add(time.Second)
		reset := now.Add(time.Hour)
		reports["default"] = RunReport{At: now, Windows: []Window{{Key: "session", Label: "5-hour", Percent: used, ResetsAt: &reset}}}
		p := c.Snapshot(context.Background()).Providers[0]
		if p.Status != StatusOK || len(p.Windows) != 1 || p.Windows[0].Percent != used || !p.UpdatedAt.Equal(now) {
			t.Fatalf("after a run = %+v", p)
		}
	}
	if requests != 1 {
		t.Errorf("%d usage requests; want the refused one only", requests)
	}
}

func TestParseClaudeRateLimit(t *testing.T) {
	windows, ok := ParseClaudeRateLimit([]byte(`{"status":"rejected","unifiedWindows":{
		"five_hour":{"status":"rejected","utilization":1,"resetsAt":1767400000},
		"seven_day":{"status":"allowed","utilization":0.423,"resetsAt":1767900000},"later":{"utilization":0.5}}}`))
	if !ok || len(windows) != 2 {
		t.Fatalf("windows = %+v, %v", windows, ok)
	}
	session, weekly := windows[0], windows[1]
	if session.Key != "session" || session.Percent != 100 || !session.Limited || session.ResetsAt == nil || session.ResetsAt.Unix() != 1767400000 {
		t.Errorf("session = %+v", session)
	}
	if weekly.Key != "weekly" || weekly.Percent != 42.3 || weekly.Limited {
		t.Errorf("weekly = %+v", weekly)
	}
	for _, raw := range []string{``, `null`, `{"status":"allowed"}`, `{"unifiedWindows":{"five_hour":{"resetsAt":1}}}`} {
		if windows, ok := ParseClaudeRateLimit([]byte(raw)); ok {
			t.Errorf("%s gave %+v", raw, windows)
		}
	}
}
