package limits

import (
	"encoding/json"
	"slices"
	"time"
)

// Claude Code gives its status line command the plan usage Anthropic sent
// with the session's last answer (rate_limits). It does so for a token from
// `claude setup-token` too, which Anthropic refuses the usage endpoint to, so
// a run on such a token is the one place its plan usage can be read without
// spending any. The orchestrator collects the readings (claude_run_usage.go)
// and WithRunReports shows them where the endpoint gives nothing current.

// RunReport is the newest plan usage a Claude account's runs reported.
type RunReport struct {
	Windows []Window
	// At is when Claude Code last heard it from Anthropic.
	At time.Time
}

// claudeRunReportReason notes on a row that its reading came from a run.
const claudeRunReportReason = "Read from this account's own runs. Use outside Delta Agent shows after the next run."

// claudeHeldRejectedReason is a held token that no longer works. A run's
// reading never hides it.
const claudeHeldRejectedReason = "Anthropic rejected the token Delta Agent holds for this account. " +
	"Store a new token under Settings › Subscriptions › Advanced."

// ParseClaudeStatusLine reads the plan usage in the JSON Claude Code gives its
// status line command. apiMS is the time the session has spent in model calls:
// it grows with every answer, so an unchanged value means unchanged usage. ok
// is false without usage: before the session's first answer, or for a sign-in
// without a plan.
func ParseClaudeStatusLine(raw []byte) (windows []Window, apiMS float64, ok bool) {
	type window struct {
		Used     *float64 `json:"used_percentage"`
		ResetsAt float64  `json:"resets_at"`
	}
	var in struct {
		Cost struct {
			APIMS float64 `json:"total_api_duration_ms"`
		} `json:"cost"`
		RateLimits struct {
			FiveHour *window `json:"five_hour"`
			SevenDay *window `json:"seven_day"`
		} `json:"rate_limits"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, 0, false
	}
	add := func(key, label string, w *window) {
		if w == nil || w.Used == nil {
			return
		}
		windows = append(windows, Window{
			Key: key, Label: label,
			Percent:  percent(*w.Used),
			Limited:  *w.Used >= 100,
			ResetsAt: secondsTime(int64(w.ResetsAt)),
		})
	}
	add("session", "5-hour", in.RateLimits.FiveHour)
	add("weekly", "Weekly", in.RateLimits.SevenDay)
	return windows, in.Cost.APIMS, len(windows) > 0
}

// WithRunReports returns snap with the readings of Claude accounts' own runs,
// by account id, in the rows Anthropic's usage endpoint did not answer for: an
// unavailable row, or one that keeps an older last reading. A current reading
// from the endpoint stays, since it also has the model limits and resets.
func WithRunReports(snap Snapshot, reports map[string]RunReport, now time.Time) Snapshot {
	if len(reports) == 0 {
		return snap
	}
	snap.Providers = slices.Clone(snap.Providers)
	for i, p := range snap.Providers {
		report, ok := reports[firstNonEmpty(p.Account, "default")]
		if p.Kind != KindClaude || !ok || p.Reason == claudeHeldRejectedReason {
			continue
		}
		if p.Status == StatusOK && (p.Reason == "" || (p.UpdatedAt != nil && !report.At.After(*p.UpdatedAt))) {
			continue
		}
		at := report.At.UTC()
		snap.Providers[i] = Provider{
			Kind: p.Kind, Label: p.Label, Account: p.Account, Plan: p.Plan,
			Status:    StatusOK,
			Reason:    claudeRunReportReason,
			Windows:   rolledOver(report.Windows, now),
			UpdatedAt: &at,
		}
	}
	return snap
}

// rolledOver returns windows as of now: one whose reset has passed since it
// was read starts again at zero, with no reset time until it is used.
func rolledOver(windows []Window, now time.Time) []Window {
	out := make([]Window, 0, len(windows))
	for _, w := range windows {
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			w.Percent, w.Limited, w.ResetsAt = 0, false, nil
		}
		out = append(out, w)
	}
	return out
}

// ParseClaudeRateLimit reads the plan usage of a rate_limit_event, which
// Claude Code writes with stream-json where its terminal app would give it to
// the status line. ok is false without usage.
func ParseClaudeRateLimit(raw []byte) (windows []Window, ok bool) {
	type window struct {
		// Used is a share of one, unlike the status line's percentage.
		Used     *float64 `json:"utilization"`
		ResetsAt float64  `json:"resetsAt"`
	}
	var in struct {
		Windows struct {
			FiveHour *window `json:"five_hour"`
			SevenDay *window `json:"seven_day"`
		} `json:"unifiedWindows"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, false
	}
	add := func(key, label string, w *window) {
		if w == nil || w.Used == nil {
			return
		}
		windows = append(windows, Window{
			Key: key, Label: label,
			Percent:  percent(*w.Used * 100),
			Limited:  *w.Used >= 1,
			ResetsAt: secondsTime(int64(w.ResetsAt)),
		})
	}
	add("session", "5-hour", in.Windows.FiveHour)
	add("weekly", "Weekly", in.Windows.SevenDay)
	return windows, len(windows) > 0
}
