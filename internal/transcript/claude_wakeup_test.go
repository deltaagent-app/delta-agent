package transcript

import (
	"testing"
	"time"
)

// Claude Code 2.1.358 can wake itself: with a cron job, with a wake-up, and by
// sending a finished subagent on. Each keeps the run busy until it is over.
func TestClaudeBackgroundFollowsWhatWakesIt(t *testing.T) {
	const ts = "2026-12-01T10:00:00Z"
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var b claudeBackground
	feed := func(records ...map[string]any) {
		t.Helper()
		for _, line := range claudeLines(t, records...) {
			b.observe(line, start)
		}
	}
	at := func(after time.Duration) string { return jobIDs(b.jobs(start.Add(after))) }
	want := func(what string, after time.Duration, jobs string) {
		t.Helper()
		if got := at(after); got != jobs {
			t.Errorf("%s: jobs = %q, want %q", what, got, jobs)
		}
	}

	feed(
		claudeToolUse(ts, "c1", "CronCreate", map[string]any{"cron": "5 10 1 12 *", "prompt": "Look at the build", "recurring": false}),
		claudeToolResult(ts, "c1", "Scheduled", map[string]any{"id": "job1", "humanSchedule": "at 10:05", "recurring": false, "nextFireAt": start.Add(5 * time.Minute).UnixMilli()}),
	)
	want("a cron job that fires once", time.Minute, "job1:monitor:")
	if jobs := b.jobs(start); len(jobs) != 1 || jobs[0].Description != "at 10:05: Look at the build" {
		t.Errorf("job = %+v", jobs)
	}
	want("it fired", 6*time.Minute, "")

	feed(
		claudeToolUse(ts, "c2", "CronCreate", map[string]any{"cron": "*/5 * * * *", "prompt": "Look again", "recurring": true}),
		claudeToolResult(ts, "c2", "Scheduled", map[string]any{"id": "job2", "humanSchedule": "every 5 minutes", "recurring": true, "nextFireAt": start.Add(5 * time.Minute).UnixMilli(), "maxAgeMs": int64(time.Hour / time.Millisecond)}),
	)
	want("a recurring one after it fired", 6*time.Minute, "job2:monitor:")
	want("a recurring one past its age", 2*time.Hour, "")

	b.resetAll()
	feed(
		claudeToolUse(ts, "c2", "CronCreate", map[string]any{"prompt": "Look again", "recurring": true}),
		claudeToolResult(ts, "c2", "Scheduled", map[string]any{"id": "job2", "recurring": true}),
		claudeToolUse(ts, "d2", "CronDelete", map[string]any{"id": "job2"}),
	)
	want("deleted", 0, "")

	wake := func(id string, result map[string]any) {
		t.Helper()
		feed(claudeToolUse(ts, id, "ScheduleWakeup", map[string]any{"reason": "CI needs a while"}), claudeToolResult(ts, id, "ok", result))
	}
	wake("w1", map[string]any{"clampedDelaySeconds": 600})
	want("a wake-up", time.Minute, "w1:monitor:")
	wake("w2", map[string]any{"clampedDelaySeconds": 1200})
	want("the next one replaces it", time.Minute, "w2:monitor:")
	want("it came", 21*time.Minute, "")
	wake("w3", map[string]any{"clampedDelaySeconds": 1200})
	wake("w4", map[string]any{"stopped": true})
	want("stopped", 0, "")
}

func TestClaudeBackgroundFollowsASubagentSentOn(t *testing.T) {
	const ts = "2026-12-01T10:00:00Z"
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ended := func(call string) string {
		return "<task-notification>\n<task-id>a1</task-id>\n<tool-use-id>" + call + "</tool-use-id>\n<status>completed</status>\n</task-notification>"
	}
	var b claudeBackground
	feed := func(want string, records ...map[string]any) {
		t.Helper()
		for _, line := range claudeLines(t, records...) {
			b.observe(line, start)
		}
		if got := jobIDs(b.jobs(start)); got != want {
			t.Fatalf("jobs = %q, want %q", got, want)
		}
	}
	feed("a1:agent:",
		claudeToolUse(ts, "t1", "Agent", map[string]any{"description": "Read the docs", "run_in_background": true}),
		claudeToolResult(ts, "t1", "Launched", map[string]any{"isAsync": true, "status": "async_launched", "agentId": "a1"}))
	feed("", claudeUserText(ts, ended("t1")))
	feed("a1:agent:",
		claudeToolUse(ts, "t2", "SendMessage", map[string]any{"to": "a1", "message": "And the guides"}),
		claudeToolResult(ts, "t2", "Resumed", map[string]any{"success": true, "resumedAgentId": "a1"}))
	if jobs := b.jobs(start); jobs[0].Description != "Read the docs" {
		t.Errorf("description = %q", jobs[0].Description)
	}
	// The notice of its first end, logged again when Claude reads it.
	feed("a1:agent:", claudeUserText(ts, ended("t1")))
	feed("", claudeUserText(ts, ended("t2")))
	// A message to a subagent still at work starts nothing.
	feed("",
		claudeToolUse(ts, "t3", "SendMessage", map[string]any{"to": "a2", "message": "Hi"}),
		claudeToolResult(ts, "t3", "Sent", map[string]any{"success": true}))
}
