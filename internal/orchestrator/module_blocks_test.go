package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// TestBlocksOfAModuleThatIsOffStayInTheReply pins the refusal through the real
// tailer, once per block kind. With the block's module off in the project,
// the block stays in the stored reply, nothing is filed, one status line and
// one timeline row say why, and a restart that reads the log again adds
// neither a second line nor a filing. Switched back on, a restart leaves the
// held block where it is, and the next block is stripped and filed as before.
// A reply that is nothing but the block is held the same way.
func TestBlocksOfAModuleThatIsOffStayInTheReply(t *testing.T) {
	cases := []struct {
		name    string
		module  string
		event   string
		status  string // the held status line starts with this
		filed   string // a status line containing this reports a filing
		block   func(n string) string
		fence   string
		counted func(t *testing.T, o *Orchestrator, task model.Task) int
	}{
		{
			name: "artifact", module: modules.Artifacts, event: "artifact.refused",
			status: "Artifact not published: the Artifacts module is off in this project",
			filed:  "Artifacts: ",
			fence:  "````delta-agent:artifact",
			block: func(n string) string {
				return "````delta-agent:artifact\nkey: report-" + n + "\ntype: doc\ntitle: Report " + n +
					"\n---\n<!doctype html><title>Report</title><p>Report " + n + "</p>\n````"
			},
			counted: func(t *testing.T, o *Orchestrator, task model.Task) int {
				list, err := o.st.ListArtifacts(context.Background(), store.ArtifactFilter{TaskID: task.ID})
				if err != nil {
					t.Fatalf("ListArtifacts: %v", err)
				}
				return len(list)
			},
		},
		{
			name: "learnings", module: modules.Library, event: "learning.refused",
			status: "Learning not proposed: the Library module is off in this project",
			filed:  "waiting in the library for review",
			fence:  "```delta-agent:learnings",
			block: func(n string) string {
				return "```delta-agent:learnings\n" +
					`{"memories":[{"content":"Run the race detector on change ` + n + `","category":"convention","importance":4}]}` +
					"\n```"
			},
			counted: func(t *testing.T, o *Orchestrator, task model.Task) int {
				list, err := o.TaskLearnings(context.Background(), task.ID, "")
				if err != nil {
					t.Fatalf("TaskLearnings: %v", err)
				}
				return len(list)
			},
		},
		{
			name: "issue", module: modules.Issues, event: "issue.refused",
			status: "Issue not filed: the Issues module is off in this project",
			filed:  "in triage",
			fence:  "````delta-agent:issue",
			block: func(n string) string {
				return "````delta-agent:issue\ntitle: Follow-up number " + n + "\n---\nFound while testing " + n + ".\n````"
			},
			counted: func(t *testing.T, o *Orchestrator, task model.Task) int {
				list, err := o.st.ListIssues(context.Background(), store.IssueFilter{ProjectID: task.ProjectID})
				if err != nil {
					t.Fatalf("ListIssues: %v", err)
				}
				return len(list)
			},
		},
	}
	for _, tc := range cases {
		holds := func(t *testing.T, intro string) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			o, st := newTestOrchestrator(t)
			o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
			o.timing.tailTick = 20 * time.Millisecond
			ctx := context.Background()

			repo := filepath.Join(t.TempDir(), "repo")
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			project := createTestProject(t, o, "Held", repo)
			setModules(t, o, project.ID, map[string]bool{tc.module: false})

			session := "sess-held-" + tc.name
			logPath := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(repo, "/", "-"), session+".jsonl")
			now := time.Now().UTC()
			heldReply := intro + tc.block("1")
			writeClaudeLog(t, logPath, claudeTextLine(now.Add(time.Second), "a1", "assistant", heldReply))
			appendLine := func(line string) {
				t.Helper()
				f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString(line)
				_ = f.Close()
				if err != nil {
					t.Fatal(err)
				}
			}

			task := model.Task{
				ID: "tsk_held_" + tc.name, ProjectID: project.ID, Title: "held " + tc.name, Prompt: "do it",
				RepoPath: repo, AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now,
			}
			if err := st.CreateTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			run := model.Run{
				ID: "run_held_" + tc.name, TaskID: task.ID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
				AgentSessionID: session, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
				PromptDeliveryID: "delivered",
			}
			if err := st.CreateRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = o.transition(task.ID, model.TaskStopped, model.RunEnded, "stopped") }()

			// waitFor polls the conversation until it holds want.
			waitFor := func(want string) []model.Message {
				t.Helper()
				deadline := time.Now().Add(testWaitBound(t))
				for {
					msgs, _, err := st.ListMessages(ctx, run.ID, 0, 0)
					if err != nil {
						t.Fatalf("ListMessages: %v", err)
					}
					for _, m := range msgs {
						if strings.Contains(m.Content, want) {
							return msgs
						}
					}
					if time.Now().After(deadline) {
						t.Fatalf("no message with %q in %+v", want, msgs)
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			countHeld := func(msgs []model.Message) int {
				n := 0
				for _, m := range msgs {
					if m.Kind == model.KindStatus && strings.HasPrefix(m.Content, tc.status) {
						n++
					}
				}
				return n
			}

			o.attach(ctx, task, run, "pane_held_"+tc.name)
			msgs := waitFor(tc.status)
			if msgs[0].Role != model.RoleAssistant || msgs[0].Content != heldReply {
				t.Fatalf("stored reply = %q, want the reply with its block %q", msgs[0].Content, heldReply)
			}
			if n := countHeld(msgs); n != 1 {
				t.Fatalf("%d held status lines, want 1: %+v", n, msgs)
			}
			if !strings.HasSuffix(msgs[1].Content, "(Settings > Modules). The block stays in the reply above.") {
				t.Fatalf("status line = %q", msgs[1].Content)
			}
			if n := tc.counted(t, o, task); n != 0 {
				t.Fatalf("%s off filed %d", tc.module, n)
			}
			if got := eventPayload(t, st, task.ID, tc.event); got["reason"] != "module_off" || got["module"] != tc.module {
				t.Fatalf("%s = %+v", tc.event, got)
			}

			// A restart reads the log from its start again: the held reply
			// is already stored, so it says nothing twice and files nothing.
			// The line is written after the attach: the reader it replaced can
			// store nothing more, so once the line is stored the new reader
			// has passed the held reply.
			o.attach(ctx, task, run, "pane_held_"+tc.name)
			appendLine(claudeTextLine(now.Add(2*time.Second), "a2", "assistant", "after the restart"))
			msgs = waitFor("after the restart")
			if n := countHeld(msgs); n != 1 {
				t.Fatalf("after a re-read: %d held status lines, want 1: %+v", n, msgs)
			}
			if n := tc.counted(t, o, task); n != 0 {
				t.Fatalf("after a re-read: %s off filed %d", tc.module, n)
			}

			// Switched back on, a re-read still files nothing: the
			// conversation shows the block and says it was not filed.
			setModules(t, o, project.ID, map[string]bool{})
			o.attach(ctx, task, run, "pane_held_"+tc.name)
			appendLine(claudeTextLine(now.Add(2500*time.Millisecond), "a2b", "assistant", "after the switch"))
			msgs = waitFor("after the switch")
			if msgs[0].Content != heldReply {
				t.Fatalf("after the switch: stored reply = %q, want %q", msgs[0].Content, heldReply)
			}
			if n := countHeld(msgs); n != 1 {
				t.Fatalf("after the switch: %d held status lines, want 1: %+v", n, msgs)
			}
			if n := tc.counted(t, o, task); n != 0 {
				t.Fatalf("a re-read with %s back on filed %d held blocks", tc.module, n)
			}

			// The next block is control data again.
			appendLine(claudeTextLine(now.Add(3*time.Second), "a3", "assistant", "Again.\n\n"+tc.block("2")))
			msgs = waitFor(tc.filed)
			for _, m := range msgs {
				if m.Role == model.RoleAssistant && strings.HasPrefix(m.Content, "Again.") {
					if strings.Contains(m.Content, tc.fence) {
						t.Fatalf("with %s on the block stayed in the reply: %q", tc.module, m.Content)
					}
				}
			}
			if n := countHeld(msgs); n != 1 {
				t.Fatalf("with %s on: %d held status lines, want 1", tc.module, n)
			}
			if n := tc.counted(t, o, task); n != 1 {
				t.Fatalf("with %s on: filed %d, want 1", tc.module, n)
			}
		}
		t.Run(tc.name, func(t *testing.T) { holds(t, "Done.\n\n") })
		t.Run(tc.name+" alone", func(t *testing.T) { holds(t, "") })
	}
}
