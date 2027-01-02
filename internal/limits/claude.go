package limits

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// Claude's plan usage comes from Claude Code alone. Delta Agent never asks
// Anthropic for it: no request to its usage, profile or reset addresses, and
// no session token read for one (docs/notes/claude-sign-in-policy.md, guarded
// by TestNoDirectClaudeUsageRequests). Claude Code reports it in three ways,
// which the orchestrator collects (claude_run_usage.go, claude_usage_ask.go,
// claude_session.go, thread_claude.go) and hands over as ClaudeAccount.Report:
//
//   - the input of a session's status line command (ParseClaudeStatusLine),
//   - the report of its own /usage command (ParseClaudeUsageReport),
//   - the events of a --print stream (ParseClaudeRateLimitEvent, ParseClaudeRateLimit).

// ClaudeReport is plan usage Claude Code reported for an account.
type ClaudeReport struct {
	Windows []Window
	// At is when Claude Code last heard it from Anthropic.
	At time.Time
}

// ClaudeAccount is one Claude account and what is known of its plan usage.
type ClaudeAccount struct {
	// ID is "default" or an added account's id.
	ID    string
	Label string
	// Plan is the subscription's name, when the sign-in records one.
	Plan string
	// APIKey: its runs are billed to an API key, which has no plan usage.
	APIKey bool
	// Report is its newest reading, nil when there is none.
	Report *ClaudeReport
}

const (
	claudeAPIKeyReason = "This account uses an Anthropic API key, which has no plan usage."
	claudeUnreadReason = "No plan usage yet. It shows after this account's next Claude run."
)

// ClaudeRows are the usage rows of accounts as of now.
func ClaudeRows(accounts []ClaudeAccount, now time.Time) []Provider {
	out := make([]Provider, 0, len(accounts))
	for _, a := range accounts {
		label := "Claude"
		if a.ID != "default" {
			label += " · " + firstNonEmpty(a.Label, a.ID)
		}
		row := unavailable(KindClaude, label, claudeUnreadReason)
		row.Account, row.Plan = a.ID, a.Plan
		switch {
		case a.APIKey:
			row.Plan, row.Reason = "", claudeAPIKeyReason
		case a.Report != nil && len(a.Report.Windows) > 0:
			at := a.Report.At.UTC()
			row.Status, row.Reason, row.UpdatedAt = StatusOK, "", &at
			row.Windows = rolledOver(a.Report.Windows, now)
		}
		out = append(out, row)
	}
	return out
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

// StillFull are the windows of an older reading that are certain to be used
// up still: at their limit, with a reset that is known and has not come. Use
// only grows until then, so anything else such a reading says is a lower
// bound and no more.
func StillFull(windows []Window, now time.Time) []Window {
	var out []Window
	for _, w := range windows {
		if (w.Limited || w.Percent >= 100) && w.ResetsAt != nil && w.ResetsAt.After(now) {
			out = append(out, w)
		}
	}
	return out
}

func claudeWindow(key, label string, used float64, resetsAt *time.Time) Window {
	return Window{Key: key, Label: label, Percent: percent(used), Limited: used >= 100, ResetsAt: resetsAt}
}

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
		if w != nil && w.Used != nil {
			windows = append(windows, claudeWindow(key, label, *w.Used, secondsTime(int64(w.ResetsAt))))
		}
	}
	add("session", "5-hour", in.RateLimits.FiveHour)
	add("weekly", "Weekly", in.RateLimits.SevenDay)
	return windows, in.Cost.APIMS, len(windows) > 0
}

// ParseClaudeRateLimitEvent reads a line of a --print stream that reports plan
// usage: a rate_limit_event. ok is false for any other line.
func ParseClaudeRateLimitEvent(line []byte) (windows []Window, ok bool) {
	var in struct {
		Type string          `json:"type"`
		Info json.RawMessage `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &in) != nil || in.Type != "rate_limit_event" {
		return nil, false
	}
	return ParseClaudeRateLimit(in.Info)
}

// ParseClaudeRateLimit reads the rate_limit_info of such an event. ok is false
// without usage.
func ParseClaudeRateLimit(raw []byte) (windows []Window, ok bool) {
	type window struct {
		Used     *float64 `json:"utilization"` // 0 to 1
		ResetsAt float64  `json:"resetsAt"`
	}
	var in struct {
		Windows struct {
			FiveHour *window `json:"five_hour"`
			SevenDay *window `json:"seven_day"`
		} `json:"unifiedWindows"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil, false
	}
	add := func(key, label string, w *window) {
		if w != nil && w.Used != nil {
			windows = append(windows, claudeWindow(key, label, *w.Used*100, secondsTime(int64(w.ResetsAt))))
		}
	}
	add("session", "5-hour", in.Windows.FiveHour)
	add("weekly", "Weekly", in.Windows.SevenDay)
	return windows, len(windows) > 0
}

var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

// ParseClaudeUsageReport reads the plan usage in the stream-json output of
// `claude -p /usage`: the usage_report of its one message. ok is false when
// it has none, as for a sign-in without a plan or a setup token.
func ParseClaudeUsageReport(stream []byte) (windows []Window, ok bool) {
	for line := range strings.Lines(string(stream)) {
		var in struct {
			Type   string `json:"type"`
			Report struct {
				RateLimits struct {
					Limits []struct {
						Kind     string     `json:"kind"`
						Percent  *float64   `json:"percent"`
						ResetsAt *time.Time `json:"resets_at"`
						Scope    *struct {
							Model *struct {
								Name string `json:"display_name"`
							} `json:"model"`
						} `json:"scope"`
					} `json:"limits"`
				} `json:"rate_limits"`
			} `json:"usage_report"`
		}
		if json.Unmarshal([]byte(line), &in) != nil || in.Type != "assistant" {
			continue
		}
		for _, l := range in.Report.RateLimits.Limits {
			if l.Percent == nil {
				continue
			}
			switch {
			case l.Kind == "session":
				windows = append(windows, claudeWindow("session", "5-hour", *l.Percent, l.ResetsAt))
			case l.Kind == "weekly_all":
				windows = append(windows, claudeWindow("weekly", "Weekly", *l.Percent, l.ResetsAt))
			case l.Kind == "weekly_scoped" && l.Scope != nil && l.Scope.Model != nil && *l.Percent > 0:
				name := strings.TrimSpace(l.Scope.Model.Name)
				if slug := strings.Trim(slugPattern.ReplaceAllString(strings.ToLower(name), "-"), "-"); slug != "" {
					windows = append(windows, claudeWindow("weekly-"+slug, "Weekly · "+name, *l.Percent, l.ResetsAt))
				}
			}
		}
	}
	return windows, len(windows) > 0
}
