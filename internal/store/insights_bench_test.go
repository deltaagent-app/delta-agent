package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// seedInsightsVolume fills s with a busy history: tasks in this project and a
// second one, spread over the last 26 weeks, each with runs, a timeline and a
// conversation of about a hundred messages per run, plus scheduler events.
func seedInsightsVolume(tb testing.TB, s *Store, tasksPerProject int, now time.Time) {
	tb.Helper()
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	prep := func(q string) func(args ...any) {
		st, err := tx.PrepareContext(ctx, q)
		if err != nil {
			tb.Fatal(err)
		}
		return func(args ...any) {
			if _, err := st.ExecContext(ctx, args...); err != nil {
				tb.Fatal(err)
			}
		}
	}
	insTask := prep(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at,
		updated_at, project_id, profile_id, schedule_id) VALUES (?, 'T', 'P', '/r', ?, ?, ?, ?, ?, ?, ?)`)
	insRun := prep(`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, started_at,
		last_activity_at, cost_usd, tokens_input, tokens_output, model, resumed)
		VALUES (?, ?, ?, 'p', ?, 'ended', ?, ?, ?, 1000, 200, 'm', ?)`)
	insEvent := prep(`INSERT INTO event (task_id, run_id, type, payload, created_at) VALUES (?, ?, ?, ?, ?)`)
	insMsg := prep(`INSERT INTO message (id, run_id, seq, role, kind, content, created_at)
		VALUES (?, ?, ?, ?, 'text', 'x', ?)`)

	span := 26 * 7 * 24 * time.Hour
	kinds := []string{"claude", "codex", "opencode"}
	statuses := []string{"done", "done", "done", "failed", "stopped", "review"}
	msg := 0
	for p, project := range []string{"prj_a", "prj_b"} {
		for i := range tasksPerProject {
			id := fmt.Sprintf("t%d_%d", p, i)
			created := now.Add(-span + time.Duration(i)*(span/time.Duration(tasksPerProject)))
			ms := created.UnixMilli()
			profile := any(nil)
			if i%3 != 0 {
				profile = fmt.Sprintf("prf_%d", i%5)
			}
			schedule := any(nil)
			if i%10 == 0 {
				schedule = fmt.Sprintf("sch_%d", i%4)
			}
			status := statuses[i%len(statuses)]
			insTask(id, kinds[i%3], status, ms, ms+6*3600_000, project, profile, schedule)
			runs := 1 + i%5/4
			for a := 1; a <= runs; a++ {
				runID := fmt.Sprintf("%s_r%d", id, a)
				start := ms + int64(a-1)*3600_000
				insRun(runID, id, a, kinds[i%3], start, start, 0.01, a-1)
				insEvent(id, runID, "run.starting", `{"attempt":1}`, start)
				insEvent(id, runID, "agent.started", `{"status":"idle"}`, start+1000)
				for turn := range 3 {
					at := start + int64(turn+1)*600_000
					insEvent(id, runID, "agent.status", `{"from":"running","to":"needs_input"}`, at)
					insEvent(id, runID, "dialog.answer", `{"answer":"Yes"}`, at+60_000)
					insEvent(id, runID, "turn.settled", `{"agent_status":"idle"}`, at+300_000)
				}
				for m := range 100 {
					msg++
					role := "assistant"
					if m%20 == 0 {
						role = "user"
					}
					insMsg(fmt.Sprintf("m%d", msg), runID, m, role, start+int64(m)*1000)
				}
			}
			insEvent(id, nil, "task.done", `{}`, ms+6*3600_000)
		}
	}
	insEvent(nil, nil, "schedule.skipped", `{"schedule":"sch_1"}`, now.Add(-time.Hour).UnixMilli())
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
}

// BenchmarkProjectInsights measures the endpoint's query on 3,000 tasks per
// project (6,000 in all, ~720k messages). Run with -bench ProjectInsights.
func BenchmarkProjectInsights(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	seedInsightsVolume(b, s, 3000, now)
	ctx := context.Background()
	for _, weeks := range []int{8, 26} {
		b.Run(fmt.Sprintf("weeks=%d", weeks), func(b *testing.B) {
			for b.Loop() {
				if _, err := s.ProjectInsights(ctx, "prj_a", weeks, now, time.Local); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
