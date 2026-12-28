package orchestrator

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

func TestResumeArgsPerKind(t *testing.T) {
	cases := map[string][]string{
		"claude":   {"--resume", "sess-1"},
		"codex":    {"resume", "sess-1"},
		"opencode": {"--session", "sess-1"},
		"agy":      {"--conversation", "sess-1"},
	}
	for kind, want := range cases {
		got := resumeArgs(kind, "sess-1")
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("resumeArgs(%q) = %v, want %v", kind, got, want)
		}
	}
	if got := resumeArgs("aider", "sess-1"); got != nil {
		t.Errorf("resumeArgs(aider) = %v, want nil", got)
	}
	if got := resumeArgs("claude", "  "); got != nil {
		t.Errorf("resumeArgs(empty session) = %v, want nil", got)
	}
}

func TestStartRunArgs(t *testing.T) {
	if got := startRunArgs(model.Run{AgentKind: "claude"}); got != nil {
		t.Fatalf("fresh start args = %v, want nil", got)
	}
	got := startRunArgs(model.Run{AgentKind: "codex", Resumed: true, AgentSessionID: "s1"})
	if strings.Join(got, " ") != "resume s1" {
		t.Fatalf("resumed start args = %v, want [resume s1]", got)
	}
}

func TestResumeCandidate(t *testing.T) {
	runWithSession := model.Run{ID: "run_1", Attempt: 1, AgentKind: "claude", AgentSessionID: "sess", PromptDeliveryID: "msg:1"}
	runWithoutSession := model.Run{ID: "run_2", Attempt: 2, AgentKind: "claude"}
	// A fresh run whose agent failed before the brief: Delta Agent named the
	// session, the CLI never wrote it.
	undelivered := model.Run{ID: "run_u", Attempt: 1, AgentKind: "claude", AgentSessionID: "sess"}
	resumedOf := func(id string, attempt int, session string) model.Run {
		return model.Run{ID: id, Attempt: attempt, AgentKind: "claude", AgentSessionID: session,
			Resumed: true, PromptDeliveryID: resumedDeliveryMarker}
	}

	cases := []struct {
		name string
		task model.Task
		runs []model.Run
		opts startOptions
		want string
	}{
		{
			name: "terminal task with session resumes",
			task: model.Task{Status: model.TaskStopped, AgentKind: "claude"},
			runs: []model.Run{runWithSession},
			opts: startOptions{Resume: true},
			want: "run_1",
		},
		{
			name: "manual start never resumes",
			task: model.Task{Status: model.TaskStopped, AgentKind: "claude"},
			runs: []model.Run{runWithSession},
			opts: startOptions{},
		},
		{
			name: "queued task never resumes",
			task: model.Task{Status: model.TaskQueued, AgentKind: "claude"},
			runs: []model.Run{runWithSession},
			opts: startOptions{Resume: true},
		},
		{
			name: "run without session starts fresh",
			task: model.Task{Status: model.TaskFailed, AgentKind: "claude"},
			runs: []model.Run{runWithoutSession},
			opts: startOptions{Resume: true},
		},
		{
			name: "unknown kind starts fresh",
			task: model.Task{Status: model.TaskFailed, AgentKind: "aider"},
			runs: []model.Run{{ID: "run_3", AgentKind: "aider", AgentSessionID: "sess"}},
			opts: startOptions{Resume: true},
		},
		{
			name: "no runs starts fresh",
			task: model.Task{Status: model.TaskStopped, AgentKind: "claude"},
			opts: startOptions{Resume: true},
		},
		{
			name: "latest attempt wins",
			task: model.Task{Status: model.TaskDone, AgentKind: "claude"},
			runs: []model.Run{runWithSession, {ID: "run_4", Attempt: 2, AgentKind: "claude", AgentSessionID: "sess-2", PromptDeliveryID: "msg:9"}},
			opts: startOptions{Resume: true},
			want: "run_4",
		},
		{
			name: "session that never got the brief starts fresh",
			task: model.Task{Status: model.TaskFailed, AgentKind: "claude"},
			runs: []model.Run{undelivered},
			opts: startOptions{Resume: true},
		},
		{
			name: "failed resumes of an undelivered session start fresh",
			task: model.Task{Status: model.TaskFailed, AgentKind: "claude"},
			runs: []model.Run{undelivered, resumedOf("run_r2", 2, "sess"), resumedOf("run_r3", 3, "sess")},
			opts: startOptions{Resume: true},
		},
		{
			name: "resumes of a delivered session resume",
			task: model.Task{Status: model.TaskStopped, AgentKind: "claude"},
			runs: []model.Run{runWithSession, resumedOf("run_r2", 2, "sess"), resumedOf("run_r3", 3, "sess")},
			opts: startOptions{Resume: true},
			want: "run_r3",
		},
		{
			name: "session a resumed agent reported resumes",
			task: model.Task{Status: model.TaskStopped, AgentKind: "claude"},
			runs: []model.Run{undelivered, resumedOf("run_r2", 2, "sess-cleared")},
			opts: startOptions{Resume: true},
			want: "run_r2",
		},
		{
			name: "a fresh run after an undelivered one is its own session",
			task: model.Task{Status: model.TaskStopped, AgentKind: "claude"},
			runs: []model.Run{undelivered, {ID: "run_f2", Attempt: 2, AgentKind: "claude", AgentSessionID: "sess-2", PromptDeliveryID: "msg:4"}},
			opts: startOptions{Resume: true},
			want: "run_f2",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := resumeCandidate(c.task, c.runs, c.opts)
			if c.want == "" {
				if got != nil {
					t.Fatalf("resumeCandidate = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.ID != c.want {
				t.Fatalf("resumeCandidate = %+v, want %s", got, c.want)
			}
		})
	}
}

func TestNewStartRunResumedSeedsSessionAndUsage(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	usage := model.Usage{Input: 12, Output: 3, CostUSD: 0.25}
	prev := model.Run{ID: "run_prev", AgentSessionID: "sess-prev", Usage: &usage}
	now := time.Now().UTC()
	run := o.newStartRun(model.Task{ID: "tsk_resume", Title: "resume", AgentKind: "claude"}, 2, nil, &prev, now)
	if !run.Resumed || run.AgentSessionID != "sess-prev" || run.PromptDeliveryID != resumedDeliveryMarker {
		t.Fatalf("resumed run = %+v", run)
	}
	if run.Usage == nil || *run.Usage != usage {
		t.Fatalf("resumed usage = %+v, want %+v", run.Usage, usage)
	}
	if run.Usage == prev.Usage {
		t.Fatal("resumed usage aliases the previous run's pointer")
	}
	if initialPromptPending(run, false, "do the thing") {
		t.Fatal("resumed marker did not suppress prompt delivery")
	}

	fresh := o.newStartRun(model.Task{ID: "tsk_fresh", Title: "fresh", AgentKind: "claude"}, 1, nil, nil, now)
	if fresh.Resumed || fresh.AgentSessionID != "" || fresh.Usage != nil || fresh.PromptDeliveryID != "" {
		t.Fatalf("fresh run = %+v", fresh)
	}
}

func TestNewStartRunKeepsUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	o, _ := newTestOrchestrator(t)
	parent := t.TempDir()
	path := filepath.Join(parent, "worktree")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := os.Stat(path); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}
	previous := model.Run{
		ID: "run_prev", AgentSessionID: "sess-prev", WorktreePath: path,
		Branch: "platform/keep", BaseCommit: "base", BaseBranch: "main", PRURL: "https://example.com/pr/1",
	}
	run := o.newStartRun(model.Task{ID: "tsk_resume", AgentKind: "claude"}, 2, &previous, &previous, time.Now().UTC())
	if !run.Resumed || run.WorktreePath != path || run.Branch != previous.Branch ||
		run.BaseCommit != previous.BaseCommit || run.BaseBranch != previous.BaseBranch || run.PRURL != previous.PRURL {
		t.Fatalf("resumed run lost its uninspectable worktree: %+v", run)
	}
}

func TestAgentsCapabilitiesUseRegistryAndTable(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = config.BuiltinAgentKinds() })
	o.tr = transcript.NewRegistry(transcript.Deps{})

	agents := o.Agents()
	if len(agents) != 4 {
		t.Fatalf("agents = %+v, want four built-ins", agents)
	}
	labels := map[string]string{}
	for _, a := range agents {
		labels[a.Kind] = a.Label
		caps := make(map[string]bool, len(a.Capabilities))
		for _, c := range a.Capabilities {
			caps[c] = true
		}
		if a.Transcripts != "native" {
			t.Errorf("%s transcripts = %q, want native", a.Kind, a.Transcripts)
		}
		for _, want := range []string{"structured_tools", "thinking", "usage", "resume", "approvals", "model", "effort"} {
			if !caps[want] {
				t.Errorf("%s capabilities = %v, missing %q", a.Kind, a.Capabilities, want)
			}
		}
	}
	wantLabels := map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode", "agy": "Antigravity CLI"}
	for kind, want := range wantLabels {
		if labels[kind] != want {
			t.Errorf("label(%s) = %q, want %q", kind, labels[kind], want)
		}
	}
}

func TestAgentsUnknownKindIsTerminalWithoutResume(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"aider"} })
	o.tr = transcript.NewRegistry(transcript.Deps{})

	agents := o.Agents()
	if len(agents) != 1 {
		t.Fatalf("agents = %+v", agents)
	}
	a := agents[0]
	if a.Transcripts != "terminal" {
		t.Fatalf("transcripts = %q, want terminal", a.Transcripts)
	}
	if len(a.Capabilities) != 0 {
		t.Fatalf("capabilities = %v, want none", a.Capabilities)
	}
	if a.Label != "aider" {
		t.Fatalf("label = %q, want the kind", a.Label)
	}
}
