package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestMigration0138ReadsHowFarALiveRunWas: a run that is live at the upgrade
// gets the time up to which its log was read, any other run gets none.
func TestMigration0138ReadsHowFarALiveRunWas(t *testing.T) {
	const reply, status, user = "reply", "server.status.artifactCreated", "user"
	type row struct {
		kind string
		at   int64
	}
	for name, tc := range map[string]struct {
		runner string
		status string
		rows   []row
		want   int64 // 0 for none
	}{
		"nothing stored":                {},
		"an ended run":                  {status: "ended", rows: []row{{reply, 5000}}},
		"a reply is last":               {rows: []row{{reply, 5000}, {status, 5100}, {reply, 9000}}, want: 9000},
		"an artifact line is last":      {rows: []row{{reply, 5000}, {status, 9000}}, want: 10000},
		"the same on a runner":          {runner: "rnr_1", rows: []row{{reply, 5000}, {status, 9000}}, want: 69000},
		"only an artifact line":         {rows: []row{{status, 9000}}, want: 10000},
		"a person's message proves nil": {rows: []row{{reply, 5000}, {user, 90000}}, want: 5000},
		"another status line too":       {rows: []row{{reply, 5000}, {"server.status.artifactRefsNotExported", 90000}}, want: 5000},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "before.db")
			db := openSchema(t, path, 137)
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := db.Exec(q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			runStatus := tc.status
			if runStatus == "" {
				runStatus = "running"
			}
			exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at) VALUES ('t', 't', 'p', '/r', 'claude', 'running', 1, 1)`)
			exec(`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, started_at, last_activity_at, runner_id) VALUES ('r', 't', 1, 's', 'claude', ?, 1, 1, ?)`, runStatus, tc.runner)
			for i, m := range tc.rows {
				switch m.kind {
				case reply:
					exec(`INSERT INTO message (run_id, seq, role, kind, content, source_key, created_at) VALUES ('r', ?, 'assistant', 'text', 'x', ?, ?)`, i+1, fmt.Sprintf("a%d:0", i), m.at)
				case user:
					exec(`INSERT INTO message (run_id, seq, role, kind, content, source_key, created_at) VALUES ('r', ?, 'user', 'text', 'x', ?, ?)`, i+1, fmt.Sprintf("user:%d", i), m.at)
				default:
					exec(`INSERT INTO message (run_id, seq, role, kind, content, content_msg, created_at) VALUES ('r', ?, 'system', 'status', 'x', ?, ?)`, i+1, `{"code":"`+m.kind+`"}`, m.at)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s := migrateSchema(t, path, 138)
			var got int64
			if err := s.db.QueryRow(`SELECT COALESCE(captured_until, 0) FROM run WHERE id = 'r'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("captured_until = %d, want %d", got, tc.want)
			}
			if tc.want == 0 {
				return
			}
			for at, want := range map[int64]bool{tc.want: true, tc.want + 1: false} {
				_, done, err := s.ReplyCaptured(context.Background(), "r", "only-a-block", "artifacts", time.UnixMilli(at))
				if err != nil || done != want {
					t.Fatalf("a reply at %d: captured %v, %v; want %v", at, done, err, want)
				}
			}
			// A log without times: only a stored row tells.
			for key, want := range map[string]bool{"a0:0": tc.rows[0].kind == reply, "new": false} {
				if _, done, err := s.ReplyCaptured(context.Background(), "r", key, "artifacts", time.Time{}); err != nil || done != want {
					t.Fatalf("reply %s without a time: captured %v, %v; want %v", key, done, err, want)
				}
			}
		})
	}
}

// An artifact write and the mark of its block happen together or not at all,
// and the marks go with the task while the artifact stays.
func TestReplyBlockIsClaimedOnce(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "claim.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.CreateTask(ctx, model.Task{ID: "t", Title: "t", Prompt: "p", RepoPath: "/r", AgentKind: "claude", Status: model.TaskDone, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for i, r := range []model.Run{{ID: "r1"}, {ID: "r2", Resumed: true}, {ID: "r3"}} {
		r.TaskID, r.Attempt, r.HerdrSession, r.AgentKind, r.AgentSessionID = "t", i+1, "s", "claude", "sess"
		r.Status, r.StartedAt, r.LastActivityAt = model.RunEnded, now, now
		if err := s.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	art := model.Artifact{TaskID: "t", RunID: "r1", Type: "doc", Title: "One", HTML: "<p>1</p>", Version: 1, CreatedBy: model.ArtifactByAgent}
	from := ReplyBlock{RunID: "r1", SourceKey: "a1:0", Module: "artifacts"}
	created, err := s.CreateArtifactFrom(ctx, art, &from)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateArtifactFrom(ctx, art, &from); !errors.Is(err, ErrReplyBlockApplied) {
		t.Fatalf("a second create = %v, want ErrReplyBlockApplied", err)
	}
	changed := *created
	changed.HTML = "<p>old</p>"
	if _, err := s.UpdateArtifactFrom(ctx, changed, &from); !errors.Is(err, ErrReplyBlockApplied) {
		t.Fatalf("an update for the same block = %v, want ErrReplyBlockApplied", err)
	}
	// A write that fails leaves its block to do.
	second := from
	second.Index = 1
	gone := changed
	gone.ID = "art_missing"
	if _, err := s.UpdateArtifactFrom(ctx, gone, &second); err == nil {
		t.Fatal("updating a missing artifact succeeded")
	}
	check := func(run string, blocks int, done bool) {
		t.Helper()
		b, d, err := s.ReplyCaptured(ctx, run, "a1:0", "artifacts", now)
		if err != nil || b != blocks || d != done {
			t.Fatalf("%s: %d blocks, done %v, %v; want %d, %v", run, b, d, err, blocks, done)
		}
	}
	check("r1", 1, false)
	if err := s.MarkReplyBlock(ctx, second); err != nil {
		t.Fatal(err)
	}
	check("r1", 2, false)
	if err := s.MarkReplyCaptured(ctx, "r1", "a1:0", "artifacts"); err != nil {
		t.Fatal(err)
	}
	check("r1", 2, true)
	// A resumed run shares the session's log; one that started anew does not,
	// whatever its replies are called.
	check("r2", 2, true)
	check("r3", 0, false)

	if _, err := s.DeleteTask(ctx, "t"); err != nil {
		t.Fatal(err)
	}
	var marks int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM reply_capture`).Scan(&marks); err != nil || marks != 0 {
		t.Fatalf("%d marks left after the task was deleted, %v", marks, err)
	}
	if a, err := s.GetArtifact(ctx, created.ID); err != nil || a.HTML != "<p>1</p>" {
		t.Fatalf("artifact after the task was deleted = %+v, %v", a, err)
	}
}
