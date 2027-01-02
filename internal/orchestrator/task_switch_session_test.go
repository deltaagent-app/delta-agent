package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const switchSessionTask = "tsk_keep_session"

// limitedOnWork starts a task on the added Claude account Work, lets its first
// turn settle and marks its limit reached. With a log, the session's log is in
// that account's folder.
func limitedOnWork(t *testing.T, o *Orchestrator, st *store.Store, log string) (work model.ClaudeAccount, project string) {
	t.Helper()
	ctx := context.Background()
	work = addTestClaudeAccount(t, o, "Work")
	createSwitchRow(t, st, switchSessionTask, func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AgentAccount, task.AgentConfigDir = work.ID, work.ConfigDir
	})
	if _, err := o.StartTask(ctx, switchSessionTask); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
	project = "-home-dev-app"
	if log != "" {
		writeSessionFile(t, filepath.Join(work.ConfigDir, "projects", project, "sess_1.jsonl"), log)
		writeSessionFile(t, filepath.Join(work.ConfigDir, "projects", project, "sess_1", "tool-results", "a.txt"), "output")
	}
	if !o.markUsageLimited(ctx, switchSessionTask, "screen", "You've hit your limit") {
		t.Fatal("could not mark the task usage limited")
	}
	return work, project
}

func writeSessionFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSessionFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func latestSwitchRun(t *testing.T, st *store.Store) model.Run {
	t.Helper()
	run, err := st.LatestRun(context.Background(), switchSessionTask)
	if err != nil || run == nil {
		t.Fatalf("latest run = %+v, %v", run, err)
	}
	return *run
}

func statusCodes(t *testing.T, st *store.Store, runID string) []string {
	t.Helper()
	msgs, _, err := st.ListMessages(context.Background(), runID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, m := range msgs {
		if m.ContentMsg != nil {
			codes = append(codes, m.ContentMsg.Code)
		}
	}
	return codes
}

func TestSwitchKeepsTheSessionOnAnotherClaudeAccount(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex")
	work, project := limitedOnWork(t, o, st, `{"type":"session-owner","accountUuid":"a"}`+"\n")

	opts, err := o.TaskSwitchOptions(ctx, switchSessionTask)
	if err != nil {
		t.Fatal(err)
	}
	if !findSwitchSub(t, opts, "claude", "default").KeepsSession || findSwitchSub(t, opts, "codex", "").KeepsSession {
		t.Fatalf("keeps_session is for the other Claude account only: %+v", opts.Subscriptions)
	}

	if _, err := o.SwitchTask(ctx, switchSessionTask, SwitchTaskInput{AgentKind: "claude", AgentAccount: "default", KeepSession: true}); err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	waitTaskStatus(t, st, switchSessionTask, model.TaskReview)

	home, _ := os.UserHomeDir()
	to := filepath.Join(home, ".claude", "projects", project)
	from := filepath.Join(work.ConfigDir, "projects", project)
	if got, want := readSessionFile(t, filepath.Join(to, "sess_1.jsonl")), readSessionFile(t, filepath.Join(from, "sess_1.jsonl")); got != want {
		t.Fatalf("copied log = %q, want it as it was: %q", got, want)
	}
	if got := readSessionFile(t, filepath.Join(to, "sess_1", "tool-results", "a.txt")); got != "output" {
		t.Fatalf("copied tool result = %q", got)
	}

	starts := fake.startArgs()
	if got := strings.Join(starts[len(starts)-1], " "); !strings.HasPrefix(got, "--resume sess_1 --fork-session") {
		t.Fatalf("start args = %q", got)
	}
	run := latestSwitchRun(t, st)
	if !run.Resumed || run.Attempt != 2 || run.AgentAccount != DefaultClaudeAccountID || run.PromptDeliveryID == "" || run.PromptDeliveryID == resumedDeliveryMarker {
		t.Fatalf("run = %+v", run)
	}
	if got := fake.lastPrompt(); got != keptSessionPrompt {
		t.Fatalf("the agent was sent %q", got)
	}
	if codes := statusCodes(t, st, run.ID); !slices.Contains(codes, "server.status.switchedKept") || slices.Contains(codes, "server.status.switchedStart") {
		t.Fatalf("status lines = %v", codes)
	}
	starting := eventPayload(t, st, switchSessionTask, "run.starting")
	if starting["resumed"] != true || starting["handoff"] != nil {
		t.Fatalf("run.starting = %v", starting)
	}
	if eventPayload(t, st, switchSessionTask, "task.switched")["keep_session"] != true {
		t.Fatal("task.switched does not say that the session was to be kept")
	}

	// It is an ordinary session from there: a retry goes on with it.
	if _, err := o.StopTask(ctx, switchSessionTask); err != nil {
		t.Fatal(err)
	}
	prompts := fake.promptCount()
	if _, err := o.RetryTask(ctx, switchSessionTask); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
	starts = fake.startArgs()
	if got := strings.Join(starts[len(starts)-1], " "); !strings.HasPrefix(got, "--resume sess_1") || strings.Contains(got, "--fork-session") || fake.promptCount() != prompts {
		t.Fatalf("retry: args %q, %d prompts after %d", got, fake.promptCount(), prompts)
	}
}

// In the sandbox the session is in the task's home. A switch keeps it while the
// other account leaves the task that home, and nothing is copied out of it.
func TestSwitchKeepsTheSessionInTheSandbox(t *testing.T) {
	for name, held := range map[string]bool{"the same home": true, "another home": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var work model.ClaudeAccount
			l := launchPrepared(t, true, SandboxProjectInput{}, "claude", model.PermissionAsk, nil, func(l *sandboxLaunch, task *model.Task) {
				work = addTestClaudeAccount(t, l.o, "Work")
				if _, err := l.o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
					t.Fatal(err)
				}
				if held {
					holdClaude(t)(l)
				}
				task.AgentAccount, task.AgentConfigDir = work.ID, work.ConfigDir
			})
			id := l.task.ID
			waitTaskStatus(t, l.st, id, model.TaskReview)
			if !l.o.markUsageLimited(ctx, id, "screen", "You've hit your limit") {
				t.Fatal("could not mark the task usage limited")
			}
			opts, err := l.o.TaskSwitchOptions(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got := findSwitchSub(t, opts, "claude", "default").KeepsSession; got != held {
				t.Errorf("keeps_session = %v, want %v", got, held)
			}
			if _, err := l.o.SwitchTask(ctx, id, SwitchTaskInput{AgentKind: "claude", AgentAccount: "default", KeepSession: true}); err != nil {
				t.Fatalf("SwitchTask: %v", err)
			}
			waitTaskStatus(t, l.st, id, model.TaskReview)
			run, err := l.st.LatestRun(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			starts := l.fake.startArgs()
			if forked := strings.Contains(strings.Join(starts[len(starts)-1], " "), "--fork-session"); run.Resumed != held || forked != held {
				t.Errorf("resumed %v, args %q", run.Resumed, starts[len(starts)-1])
			}
			line := map[bool]string{true: "server.status.switchedKept", false: "server.status.sessionNotKept"}[held]
			if codes := statusCodes(t, l.st, run.ID); !slices.Contains(codes, line) || slices.Contains(codes, "server.status.sandboxHomeChanged") {
				t.Errorf("status lines = %v, want %s", codes, line)
			}
			home, _ := os.UserHomeDir()
			if _, err := os.Stat(filepath.Join(home, ".claude", "projects")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a log is in the operator's folder: %v", err)
			}
		})
	}
}

func TestSwitchStartsANewSessionUnlessAsked(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	setFakeAgentsOnPath(t, "claude")
	_, project := limitedOnWork(t, o, st, "{}\n")
	if _, err := o.SwitchTask(context.Background(), switchSessionTask, SwitchTaskInput{AgentKind: "claude", AgentAccount: "default"}); err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
	if run := latestSwitchRun(t, st); run.Resumed || !strings.Contains(fake.lastPrompt(), "## The conversation so far") {
		t.Fatalf("run = %+v, prompt %q", run, fake.lastPrompt())
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, ".claude", "projects", project)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the log went to the other account without being asked for: %v", err)
	}
}

func TestSwitchFallsBackToANewSession(t *testing.T) {
	for name, c := range map[string]struct {
		log    string
		refuse bool
		runs   int
	}{
		"no log to copy":           {"", false, 2},
		"claude does not go on it": {"{}\n", true, 3},
	} {
		t.Run(name, func(t *testing.T) {
			o, st, fake := newPhase3Test(t, nil)
			setFakeAgentsOnPath(t, "claude")
			limitedOnWork(t, o, st, c.log)
			fake.mu.Lock()
			fake.failResume = c.refuse
			fake.mu.Unlock()
			if _, err := o.SwitchTask(context.Background(), switchSessionTask, SwitchTaskInput{AgentKind: "claude", AgentAccount: "default", KeepSession: true}); err != nil {
				t.Fatalf("SwitchTask: %v", err)
			}
			waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
			run := latestSwitchRun(t, st)
			if run.Resumed || run.Attempt != c.runs || !strings.Contains(fake.lastPrompt(), "## The conversation so far") {
				t.Fatalf("run = %+v, prompt %q", run, fake.lastPrompt())
			}
			if codes := statusCodes(t, st, run.ID); !slices.Contains(codes, "server.status.sessionNotKept") {
				t.Fatalf("status lines = %v", codes)
			}
		})
	}
}

// Claude Code asks the person whether the other account may have the session.
func TestSwitchWaitsForThePersonsAnswerAboutTheSession(t *testing.T) {
	question, err := os.ReadFile("../prompt/testdata/claude_session_account.ansi")
	if err != nil {
		t.Fatal(err)
	}
	asked := func(t *testing.T) (*Orchestrator, *store.Store, *resumeFakeHerdr) {
		o, st, fake := newPhase3Test(t, nil)
		setFakeAgentsOnPath(t, "claude")
		limitedOnWork(t, o, st, "{}\n")
		fake.setScreen(string(question), "blocked")
		prompts := fake.promptCount()
		view, err := o.SwitchTask(context.Background(), switchSessionTask, SwitchTaskInput{AgentKind: "claude", AgentAccount: "default", KeepSession: true})
		if err != nil {
			t.Fatalf("SwitchTask: %v", err)
		}
		if view.Status != model.TaskNeedsInput || view.Dialog == nil || view.Dialog.Title != "This session belongs to another account" {
			t.Fatalf("task = %s, dialog %+v", view.Status, view.Dialog)
		}
		if fake.promptCount() != prompts || len(fake.sentKeys()) != 0 {
			t.Fatalf("something answered for the person: %d prompts, keys %v", fake.promptCount()-prompts, fake.sentKeys())
		}
		return o, st, fake
	}

	t.Run("agreed", func(t *testing.T) {
		o, st, fake := asked(t)
		fake.setScreen("", "idle")
		if !o.maybeDeliverInitial(context.Background(), switchSessionTask) {
			t.Fatal("nothing was delivered after the answer")
		}
		waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
		if got := fake.lastPrompt(); got != keptSessionPrompt {
			t.Fatalf("the agent was sent %q", got)
		}
	})
	t.Run("declined", func(t *testing.T) {
		o, st, fake := asked(t)
		if _, err := o.StopTask(context.Background(), switchSessionTask); err != nil {
			t.Fatal(err)
		}
		fake.setScreen("", "idle")
		if _, err := o.RetryTask(context.Background(), switchSessionTask); err != nil {
			t.Fatal(err)
		}
		waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
		run := latestSwitchRun(t, st)
		if run.Resumed || !strings.Contains(fake.lastPrompt(), "## The conversation so far") {
			t.Fatalf("a retry asks again instead of starting anew: %+v, prompt %q", run, fake.lastPrompt())
		}
		if codes := statusCodes(t, st, run.ID); !slices.Contains(codes, "server.status.sessionNotKept") {
			t.Fatalf("status lines = %v", codes)
		}
	})
}

// A switch whose start was refused leaves the task on the new account with the
// old account's run. Retry must neither resume that session there nor lose the
// conversation.
func TestRetryAfterASwitchThatDidNotStart(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude")
	limitedOnWork(t, o, st, "{}\n")
	if _, err := o.StopTask(ctx, switchSessionTask); err != nil {
		t.Fatal(err)
	}
	if res, err := st.SwitchTask(ctx, switchSessionTask, "claude", "", defaultClaudeAccount().ConfigDir, "", "", time.Now().UTC()); err != nil || !res.Applied {
		t.Fatalf("SwitchTask = %+v, %v", res, err)
	}
	if _, err := o.RetryTask(ctx, switchSessionTask); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, switchSessionTask, model.TaskReview)
	run := latestSwitchRun(t, st)
	if run.Resumed || !strings.Contains(fake.lastPrompt(), "switched from Claude Code (Work) to Claude Code (Default)") {
		t.Fatalf("run = %+v, prompt %q", run, fake.lastPrompt())
	}
	if codes := statusCodes(t, st, run.ID); !slices.Contains(codes, "server.status.sessionNotKept") {
		t.Fatalf("status lines = %v", codes)
	}
}

func TestSwitchKeepSessionNeedsTheSameAgent(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	setFakeAgentsOnPath(t, "claude", "codex")
	limitedOnWork(t, o, st, "{}\n")
	_, err := o.SwitchTask(context.Background(), switchSessionTask, SwitchTaskInput{AgentKind: "codex", KeepSession: true})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if task, err := st.GetTask(context.Background(), switchSessionTask); err != nil || task.AgentKind != "claude" || !task.UsageLimited {
		t.Fatalf("a refused switch changed the task: %+v, %v", task, err)
	}
}

func TestShareClaudeSessionKeepsAnotherLog(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	from := model.Task{AgentKind: "claude", AgentConfigDir: t.TempDir()}
	to := model.Task{AgentKind: "claude", AgentConfigDir: t.TempDir()}
	src := filepath.Join(from.AgentConfigDir, "projects", "-app", "s1.jsonl")
	dst := filepath.Join(to.AgentConfigDir, "projects", "-app", "s1.jsonl")
	share := func() error { return o.shareClaudeSession(context.Background(), from, to, "s1") }

	if err := share(); err == nil {
		t.Fatal("a session without a log was shared")
	}
	writeSessionFile(t, src, "one\n")
	if err := share(); err != nil {
		t.Fatal(err)
	}
	// Longer now: the earlier copy is replaced.
	writeSessionFile(t, src, "one\ntwo\n")
	if err := share(); err != nil || readSessionFile(t, dst) != "one\ntwo\n" {
		t.Fatalf("copy = %q, %v", readSessionFile(t, dst), err)
	}
	// The one there went on by itself: it stays.
	writeSessionFile(t, dst, "one\nother\n")
	if err := share(); err == nil || readSessionFile(t, dst) != "one\nother\n" {
		t.Fatalf("copy = %q, %v", readSessionFile(t, dst), err)
	}
	left, err := os.ReadDir(filepath.Dir(dst))
	if err != nil || len(left) != 1 {
		t.Fatalf("left in the folder: %v, %v", left, err)
	}
	if err := o.shareClaudeSession(context.Background(), from, to, "../s1"); err == nil {
		t.Fatal("a session id that is a path was taken")
	}
}
