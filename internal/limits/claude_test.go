package limits

import (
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

func TestParseClaudeRateLimitEvent(t *testing.T) {
	windows, ok := ParseClaudeRateLimitEvent([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{
		"five_hour":{"utilization":0.14,"resetsAt":1797942000,"status":"allowed"},"seven_day":{"utilization":1,"resetsAt":1798466400}}}}`))
	if !ok || len(windows) != 2 || windows[0].Key != "session" || windows[0].Percent != 14 || windows[0].ResetsAt.Unix() != 1797942000 ||
		windows[1].Key != "weekly" || !windows[1].Limited {
		t.Fatalf("windows = %+v, %v", windows, ok)
	}
	for _, raw := range []string{``, `{}`, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`,
		`{"type":"assistant","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":1}}}}`} {
		if windows, ok := ParseClaudeRateLimitEvent([]byte(raw)); ok {
			t.Errorf("%q = %+v; want no reading", raw, windows)
		}
	}
}

func TestParseClaudeRateLimit(t *testing.T) {
	windows, ok := ParseClaudeRateLimit([]byte(`{"status":"rejected","unifiedWindows":{
		"five_hour":{"status":"rejected","utilization":1,"resetsAt":1767400000},
		"seven_day":{"status":"allowed","utilization":0.423,"resetsAt":1767900000},"later":{"utilization":0.5}}}`))
	if !ok || len(windows) != 2 || windows[0].Percent != 100 || !windows[0].Limited || windows[1].Percent != 42.3 || windows[1].Limited {
		t.Fatalf("windows = %+v, %v", windows, ok)
	}
	for _, raw := range []string{``, `null`, `{"status":"allowed"}`, `{"unifiedWindows":{"five_hour":{"resetsAt":1}}}`} {
		if windows, ok := ParseClaudeRateLimit([]byte(raw)); ok {
			t.Errorf("%s gave %+v", raw, windows)
		}
	}
}

func TestParseClaudeUsageReport(t *testing.T) {
	stream := `{"type":"system","subtype":"init"}
{"type":"assistant","usage_report":{"rate_limits":{"limits":[` +
		`{"kind":"session","percent":15,"resets_at":"2027-01-02T14:00:00+00:00","scope":null},` +
		`{"kind":"weekly_all","percent":100,"resets_at":"2027-01-04T05:00:00+00:00","scope":null},` +
		`{"kind":"weekly_scoped","percent":3,"resets_at":null,"scope":{"model":{"display_name":"Opus 5"}}},` +
		`{"kind":"weekly_scoped","percent":0,"scope":{"model":{"display_name":"Sonnet"}}},{"kind":"new","percent":9}]}}}
{"type":"result","subtype":"success"}
`
	windows, ok := ParseClaudeUsageReport([]byte(stream))
	if !ok || !equalStrings(windowLabels(windows), []string{"5-hour", "Weekly", "Weekly · Opus 5"}) {
		t.Fatalf("windows = %+v, %v", windows, ok)
	}
	if w := windows[1]; !w.Limited || w.ResetsAt == nil || w.ResetsAt.Hour() != 5 || windows[2].Key != "weekly-opus-5" {
		t.Errorf("windows = %+v", windows)
	}
	for _, raw := range []string{"", "no json", `{"type":"assistant","usage_report":{"rate_limits":null}}`, `{"type":"assistant","message":{}}`} {
		if windows, ok := ParseClaudeUsageReport([]byte(raw)); ok {
			t.Errorf("%q = %+v; want no reading", raw, windows)
		}
	}
}

func TestClaudeRows(t *testing.T) {
	ago := func(d time.Duration) *time.Time { at := testNow.Add(-d); return &at }
	later := testNow.Add(time.Hour)
	rows := ClaudeRows([]ClaudeAccount{
		{ID: "default", Plan: "Max", Report: &ClaudeReport{At: *ago(time.Hour), Windows: []Window{
			{Key: "session", Percent: 90, ResetsAt: ago(time.Second)}, {Key: "weekly", Percent: 40, ResetsAt: &later},
		}}},
		{ID: "cacct_1", Label: "Work"},
		{ID: "cacct_2", Label: "Key", Plan: "Max", APIKey: true},
	}, testNow)
	if p := rows[0]; p.Status != StatusOK || p.Label != "Claude" || p.Plan != "Max" || p.Reason != "" || !p.UpdatedAt.Equal(*ago(time.Hour)) ||
		p.Windows[0].Percent != 0 || p.Windows[0].ResetsAt != nil || p.Windows[1].Percent != 40 {
		t.Errorf("read account = %+v", p)
	}
	if p := rows[1]; p.Status != StatusUnavailable || p.Label != "Claude · Work" || p.Reason != claudeUnreadReason || p.Windows == nil {
		t.Errorf("account without a run = %+v", p)
	}
	if p := rows[2]; p.Status != StatusUnavailable || p.Reason != claudeAPIKeyReason || p.Plan != "" {
		t.Errorf("API key = %+v", p)
	}
}

// Of an older reading only a window that was used up and has not reset yet is
// still known.
func TestStillFull(t *testing.T) {
	later, passed := testNow.Add(time.Hour), testNow.Add(-time.Hour)
	got := StillFull([]Window{
		{Key: "full", Percent: 100, ResetsAt: &later}, {Key: "limited", Limited: true, ResetsAt: &later},
		{Key: "nearly", Percent: 99, ResetsAt: &later}, {Key: "reset", Percent: 100, ResetsAt: &passed}, {Key: "no reset time", Percent: 100},
	}, testNow)
	if len(got) != 2 || got[0].Key != "full" || got[1].Key != "limited" {
		t.Fatalf("still full = %+v", got)
	}
}
