//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

const (
	mergeURL    = "https://git.example.test/acme/shop/-/merge_requests/7"
	mergeOrigin = "https://git.example.test/acme/shop.git"
)

// mergeWorld is a project that marks tasks done after their merge, with a task
// in review whose request a person merged on a fake Git host. Each test takes
// one thing away.
type mergeWorld struct {
	t                         *testing.T
	o                         *Orchestrator
	project                   *model.Project
	task, dir, branch, commit string
	// host is what the Git host says about the request, hostErr that it says
	// nothing, and holds the commits it finds in the request.
	host    model.PullRequestStatus
	hostErr error
	holds   map[string]bool
	asked   int
}

func newMergeWorld(t *testing.T, rubric ...string) *mergeWorld {
	t.Helper()
	repo := newGitRepo(t)
	gitRun(t, repo, "remote", "add", "origin", mergeOrigin)
	o, st := newTestOrchestrator(t)
	w := &mergeWorld{t: t, o: o, task: "tsk_merge", branch: "fix-the-export", holds: map[string]bool{}}
	w.project = createTestProject(t, o, "Shop", repo)
	w.set(ProjectInput{CloseMergedTasks: new(true), CloseMergedExisting: new(true)})
	base := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main"))
	w.dir = filepath.Join(t.TempDir(), "wt")
	gitRun(t, repo, "worktree", "add", "-q", "-b", w.branch, w.dir)
	w.commit = commitFile(t, w.dir, "work.txt", "work\n", "work")
	ctx := t.Context()
	if err := st.CreateTask(ctx, model.Task{ID: w.task, ProjectID: w.project.ID, Title: "Fix the export", Prompt: "Fix it",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskReview, Rubric: rubric, Worktree: true}); err != nil {
		t.Fatal(err)
	}
	early := time.Now().UTC().Add(-time.Hour)
	run := model.Run{ID: "run_merge", TaskID: w.task, Attempt: 1, HerdrSession: "s", AgentKind: "claude", Status: model.RunRunning,
		StartedAt: early, LastActivityAt: early, PromptDeliveryID: "seq:1", WorktreePath: w.dir, Branch: w.branch,
		BaseBranch: "main", BaseCommit: base, PRURL: mergeURL}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.timeline(ctx, w.task, run.ID, "task.status", map[string]any{"from": "running", "to": "review"})
	for i := range rubric {
		if _, err := o.SetRubricCheck(ctx, w.task, RubricCheckInput{Position: i, State: model.RubricStatePass}); err != nil {
			t.Fatal(err)
		}
	}
	o.mu.Lock()
	o.active[w.task] = &activeRun{task: *w.now(), run: run, turnID: 1}
	o.mu.Unlock()
	w.host = model.PullRequestStatus{URL: mergeURL, Provider: "gitlab", Number: 7, State: model.PullRequestMerged,
		SourceBranch: w.branch, TargetBranch: "main", SourceRepo: "acme/shop", HeadCommit: w.commit, MergedAt: new(time.Now().UTC())}
	w.fakeHost(o)
	return w
}

func (w *mergeWorld) fakeHost(o *Orchestrator) {
	o.prStatus.read = readEach(func(_ context.Context, url, _ string) (*model.PullRequestStatus, error) {
		if w.hostErr != nil {
			return nil, w.hostErr
		}
		st := w.host
		st.URL = url
		return &st, nil
	})
	o.merges.holds = func(_ context.Context, _, commit string) (bool, error) {
		w.asked++
		return w.holds[commit], w.hostErr
	}
}

func (w *mergeWorld) set(in ProjectInput) {
	w.t.Helper()
	p, err := w.o.UpdateProject(context.Background(), w.project.ID, in)
	if err != nil {
		w.t.Fatal(err)
	}
	w.project = p
}

func (w *mergeWorld) now() *model.Task {
	w.t.Helper()
	task, err := w.o.st.GetTask(context.WithoutCancel(w.t.Context()), w.task)
	if err != nil || task == nil {
		w.t.Fatalf("task %+v, %v", task, err)
	}
	return task
}

func (w *mergeWorld) live(change func(ar *activeRun)) {
	w.o.mu.Lock()
	defer w.o.mu.Unlock()
	change(w.o.active[w.task])
}

// pass runs one round of the loop as if after had gone by, with a host that is
// asked again.
func (w *mergeWorld) pass(after time.Duration) {
	w.t.Helper()
	w.o.prStatus.mu.Lock()
	clear(w.o.prStatus.entries)
	w.o.prStatus.mu.Unlock()
	w.o.followMerges(context.Background(), time.Now().Add(after))
}

// rounds is enough of them for whatever is told late.
func (w *mergeWorld) rounds() {
	w.t.Helper()
	for _, after := range []time.Duration{0, time.Minute, 2 * mergePatience, 3 * mergePatience} {
		w.pass(after)
	}
}

func (w *mergeWorld) shown() model.MergeFollow {
	w.t.Helper()
	view, err := w.o.GetTask(context.Background(), w.task)
	if err != nil {
		w.t.Fatal(err)
	}
	if view.MergeFollow == nil {
		return model.MergeFollow{}
	}
	return *view.MergeFollow
}

// stays checks that the task is in review, for reason, told once ("" not at
// all).
func (w *mergeWorld) stays(reason string) {
	w.t.Helper()
	w.rounds()
	if s := w.now().Status; s != model.TaskReview {
		w.t.Fatalf("the task is %s, want review", s)
	}
	if got := w.shown().Held; got != reason {
		w.t.Errorf("held for %q, want %q", got, reason)
	}
	told, lines := eventsOf(w.t, w.o.st, w.task, eventMergeHeld), statusLines(w.t, w.o, w.task)
	if reason == "" {
		if len(told) != 0 || len(lines) != 0 {
			w.t.Errorf("told %+v, %q, want nothing", told, lines)
		}
		return
	}
	if len(told) != 1 || told[0].Payload["reason"] != reason || len(lines) != 1 {
		w.t.Errorf("told %+v, %q, want %q once", told, lines, reason)
	}
}

func (w *mergeWorld) closes() {
	w.t.Helper()
	w.pass(time.Minute)
	if s := w.now().Status; s != model.TaskDone {
		w.t.Fatalf("the task is %s, held for %q, want done", s, w.shown().Held)
	}
}

// --- it closes ------------------------------------------------------------------------

func TestAMergedTaskIsMarkedDone(t *testing.T) {
	w := newMergeWorld(t, "The export opens")
	w.closes()
	done := eventsOf(t, w.o.st, w.task, "task.done")
	if len(done) != 1 {
		t.Fatalf("task.done %+v", done)
	}
	for key, want := range map[string]any{"by": doneByMerge, "setting": mergeSetting, "url": mergeURL, "number": 7.0,
		"branch": w.branch, "base_branch": "main", "commit": w.commit, "criteria": 1.0} {
		if done[0].Payload[key] != want {
			t.Errorf("event %s = %v, want %v", key, done[0].Payload[key], want)
		}
	}
	if len(eventsOf(t, w.o.st, w.task, eventRequestMerged)) != 1 {
		t.Error("the merge itself is not on the timeline once")
	}
	if lines := statusLines(t, w.o, w.task); len(lines) != 1 || !strings.Contains(lines[0], "merge request !7 was merged into main") || !strings.Contains(lines[0], shortCommit(w.commit)) {
		t.Errorf("status lines %q", lines)
	}
	if _, err := os.Stat(w.dir); err != nil {
		t.Errorf("the worktree went: %v", err)
	}
	if w.asked != 0 {
		t.Error("asked for the commits of a request that ends at the task's own")
	}
}

// The turn may still be read for a moment after it settled.
func TestAMergedTaskWaitsForAQuietTurn(t *testing.T) {
	w := newMergeWorld(t)
	w.live(func(ar *activeRun) { ar.run.LastActivityAt = time.Now().UTC() })
	w.pass(0)
	if s := w.now().Status; s != model.TaskReview {
		t.Fatalf("the task is %s right after its turn", s)
	}
	w.closes()
}

// A squash or a rebase leaves none of the task's commits on the target; what
// counts is the request's own head. A rebase on the host rewrites that too.
func TestSquashAndRebaseMergesCount(t *testing.T) {
	w := newMergeWorld(t)
	w.host.HeadCommit, w.holds[w.commit] = strings.Repeat("ab", 20), true
	w.closes()
	if w.asked != 1 {
		t.Errorf("asked %d times", w.asked)
	}
}

func TestATaskIsClosedAfterARestart(t *testing.T) {
	w := newMergeWorld(t)
	w.live(func(ar *activeRun) { ar.answering = true }) // merged, and not closed yet
	w.pass(0)
	run := must(w.o.st.LatestRun(t.Context(), w.task))(t)
	old := w.o
	old.Close()
	w.o = New(Deps{Config: *old.conf(), Store: old.st, Bus: events.New()})
	stubScratchpadCleanup(w.o)
	t.Cleanup(w.o.Close)
	w.fakeHost(w.o)
	w.pass(0)
	if s := w.now().Status; s != model.TaskReview {
		t.Fatalf("closed as %s before its agent was back", s)
	}
	w.o.mu.Lock()
	w.o.active[w.task] = &activeRun{task: *w.now(), run: *run, turnID: 1}
	w.o.mu.Unlock()
	w.closes()
	if len(eventsOf(t, w.o.st, w.task, eventRequestMerged)) != 1 {
		t.Error("the merge is noted twice")
	}
}

// A request opened outside Delta Agent is found first.
func TestAMergedRequestIsLookedUp(t *testing.T) {
	w := newMergeWorld(t)
	w.o.prLookup.find = (&fakeFinder{url: mergeURL}).find
	run := must(w.o.st.LatestRun(t.Context(), w.task))(t)
	if err := w.o.st.SetRunPRURL(t.Context(), run.ID, ""); err != nil {
		t.Fatal(err)
	}
	w.pass(time.Minute)
	waitRunPRURL(t, w.o, run.ID, mergeURL)
	w.closes()
}

// --- it stays open --------------------------------------------------------------------

func TestAMergedTaskStaysInReview(t *testing.T) {
	other := strings.Repeat("cd", 20)
	cases := []struct {
		name   string
		change func(w *mergeWorld)
		reason string
	}{
		{"setting off", func(w *mergeWorld) { w.set(ProjectInput{CloseMergedTasks: new(false)}) }, ""},
		{"open", func(w *mergeWorld) { w.host.State, w.host.MergedAt = model.PullRequestOpen, nil }, ""},
		{"closed", func(w *mergeWorld) { w.host.State, w.host.MergedAt = model.PullRequestClosed, nil }, ""},
		{"draft", func(w *mergeWorld) { w.host.State, w.host.Draft, w.host.MergedAt = model.PullRequestOpen, true, nil }, ""},
		{"merged as a draft", func(w *mergeWorld) { w.host.Draft = true }, ""},
		{"merged before it was switched on", func(w *mergeWorld) {
			w.host.MergedAt = new(time.Now().UTC().Add(-time.Minute))
			w.set(ProjectInput{CloseMergedExisting: new(false)})
		}, ""},
		{"unreachable host", func(w *mergeWorld) { w.hostErr = errors.New("dial tcp: no route to host") }, model.MergeHeldHost},
		{"no head commit", func(w *mergeWorld) { w.host.HeadCommit = "" }, model.MergeHeldUnsupported},
		{"no merge time", func(w *mergeWorld) { w.host.MergedAt, w.host.UpdatedAt = nil, new(time.Now().UTC()) }, model.MergeHeldUnsupported},
		{"later commit", func(w *mergeWorld) { commitFile(w.t, w.dir, "more.txt", "more\n", "more") }, model.MergeHeldCommit},
		{"other work merged", func(w *mergeWorld) { w.host.HeadCommit = other }, model.MergeHeldCommit},
		{"uncommitted", func(w *mergeWorld) {
			if err := os.WriteFile(filepath.Join(w.dir, "work.txt"), []byte("later\n"), 0o644); err != nil {
				w.t.Fatal(err)
			}
		}, model.MergeHeldUncommitted},
		{"untracked", func(w *mergeWorld) {
			if err := os.WriteFile(filepath.Join(w.dir, "new.txt"), []byte("new\n"), 0o644); err != nil {
				w.t.Fatal(err)
			}
		}, model.MergeHeldUncommitted},
		{"another branch checked out", func(w *mergeWorld) { gitRun(w.t, w.dir, "checkout", "-q", "-b", "aside") }, model.MergeHeldUncommitted},
		{"folder gone", func(w *mergeWorld) {
			if err := os.RemoveAll(w.dir); err != nil {
				w.t.Fatal(err)
			}
		}, model.MergeHeldUnreadable},
		{"request of another branch", func(w *mergeWorld) { w.host.SourceBranch = "other" }, model.MergeHeldRequest},
		{"request from a fork", func(w *mergeWorld) { w.host.SourceRepo = "someone/shop" }, model.MergeHeldRequest},
		{"request from an unknown repository", func(w *mergeWorld) { w.host.SourceRepo = "" }, model.MergeHeldRequest},
		{"request in another repository", func(w *mergeWorld) {
			gitRun(w.t, w.project.Path, "remote", "set-url", "origin", "https://git.example.test/acme/other.git")
		}, model.MergeHeldRequest},
		{"request on another host", func(w *mergeWorld) {
			gitRun(w.t, w.project.Path, "remote", "set-url", "origin", "https://git.example.org/acme/shop.git")
		}, model.MergeHeldRequest},
		{"question or permission request", func(w *mergeWorld) {
			w.live(func(ar *activeRun) { ar.dialog = &model.Dialog{ID: "dlg_1"} })
		}, model.MergeHeldWorking},
		{"message on its way", func(w *mergeWorld) { w.live(func(ar *activeRun) { ar.deliveringTurn = 2 }) }, model.MergeHeldWorking},
		{"background work", func(w *mergeWorld) {
			w.live(func(ar *activeRun) { ar.background = []model.BackgroundJob{{ID: "bg_1"}} })
		}, model.MergeHeldWorking},
		{"secret request", func(w *mergeWorld) {
			if _, err := w.o.st.CreateSecretRequest(w.t.Context(), model.SecretRequest{TaskID: w.task, RunID: "run_merge",
				ProjectID: w.project.ID, SecretID: "sec_1", SecretName: "KEY", Status: model.SecretRequestPending}); err != nil {
				w.t.Fatal(err)
			}
		}, model.MergeHeldSecret},
		{"open subtask", func(w *mergeWorld) {
			if err := w.o.st.CreateTask(w.t.Context(), model.Task{ID: "tsk_sub", ProjectID: w.project.ID, ParentID: w.task, SubtaskKey: "sub", Title: "Sub",
				Prompt: "p", RepoPath: w.project.Path, AgentKind: "claude", Status: model.TaskReview}); err != nil {
				w.t.Fatal(err)
			}
		}, model.MergeHeldSubtasks},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newMergeWorld(t)
			c.change(w)
			w.stays(c.reason)
		})
	}
}

func TestAMergedTaskNeedsItsRubricConfirmed(t *testing.T) {
	t.Run("open criterion", func(t *testing.T) {
		w := newMergeWorld(t, "The export opens", "It works on a phone")
		if _, err := w.o.SetRubricCheck(t.Context(), w.task, RubricCheckInput{Position: 1, State: model.RubricStateOpen}); err != nil {
			t.Fatal(err)
		}
		w.stays(model.MergeHeldRubric)
		if got := w.shown().What; got != "1/2" {
			t.Errorf("what %q", got)
		}
		if _, err := w.o.SetRubricCheck(t.Context(), w.task, RubricCheckInput{Position: 1, State: model.RubricStatePass}); err != nil {
			t.Fatal(err)
		}
		w.closes()
	})
	// A forced one was done once with a criterion open; reopened, that force
	// says nothing about it.
	t.Run("forced before", func(t *testing.T) {
		w := newMergeWorld(t, "The export opens")
		if _, err := w.o.SetRubricCheck(t.Context(), w.task, RubricCheckInput{Position: 0, State: model.RubricStateOpen}); err != nil {
			t.Fatal(err)
		}
		if err := w.o.st.AppendEvent(t.Context(), model.TimelineEvent{TaskID: w.task, RunID: "run_merge", Type: "task.done",
			Payload: map[string]any{"rubric_forced": true}, CreatedAt: time.Now().UTC().Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
		w.stays(model.MergeHeldRubric)
	})
}

func TestAPersonKeepsATaskOpen(t *testing.T) {
	w := newMergeWorld(t)
	view, err := w.o.KeepTaskOpen(t.Context(), w.task, true)
	if err != nil || !view.MergeFollow.KeptOpen() {
		t.Fatalf("%+v, %v", view.MergeFollow, err)
	}
	w.stays("")
	if _, err := w.o.KeepTaskOpen(t.Context(), w.task, false); err != nil {
		t.Fatal(err)
	}
	w.closes()
	if n := len(eventsOf(t, w.o.st, w.task, eventKeepOpen)); n != 2 {
		t.Errorf("%d choices on the timeline, want 2", n)
	}
	if _, err := w.o.KeepTaskOpen(t.Context(), w.task, true); !errors.Is(err, ErrConflict) {
		t.Errorf("kept a done task open: %v", err)
	}
}

// A person who reopens a task keeps it: the same merge does not close it
// again, whoever marked it done. Another merge does.
func TestAReopenedTaskIsNotClosedAgain(t *testing.T) {
	for _, by := range []string{"merge", "person"} {
		t.Run(by, func(t *testing.T) {
			w := newMergeWorld(t)
			w.host.MergedAt = new(time.Now().UTC().Add(mergeSkew / 2)) // the host's clock is ahead
			live := func() *activeRun {
				w.o.mu.Lock()
				defer w.o.mu.Unlock()
				return w.o.active[w.task]
			}()
			if by == "merge" {
				w.closes()
			} else if _, err := w.o.MarkDone(t.Context(), w.task); err != nil {
				t.Fatal(err)
			}
			lines := len(statusLines(t, w.o, w.task))
			setTask(t, w.o, w.task, model.TaskReview)
			w.o.mu.Lock()
			w.o.active[w.task] = &activeRun{task: *w.now(), run: live.run, turnID: 2}
			w.o.mu.Unlock()
			w.rounds()
			if s := w.now().Status; s != model.TaskReview {
				t.Fatalf("the reopened task is %s", s)
			}
			if got := statusLines(t, w.o, w.task); len(got) != lines || w.shown().Held != "" {
				t.Errorf("said %q", got)
			}
			if err := w.o.st.SetRunPRURL(t.Context(), "run_merge", strings.Replace(mergeURL, "/7", "/8", 1)); err != nil {
				t.Fatal(err)
			}
			w.host.Number, w.host.MergedAt = 8, new(time.Now().UTC().Add(2*mergeSkew))
			w.closes()
		})
	}
}

// Whatever changes between judging a task and marking it done counts.
func TestAChangeJustBeforeClosingCounts(t *testing.T) {
	cases := map[string]func(w *mergeWorld){
		"switched off": func(w *mergeWorld) { w.set(ProjectInput{CloseMergedTasks: new(false)}) },
		"kept open": func(w *mergeWorld) {
			if _, err := w.o.KeepTaskOpen(context.Background(), w.task, true); err != nil {
				w.t.Fatal(err)
			}
		},
		"a new turn": func(w *mergeWorld) { w.live(func(ar *activeRun) { ar.turnID++ }) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := newMergeWorld(t)
			hit := false
			w.o.merges.beforeDone = func() { hit = true; change(w) }
			w.pass(time.Minute)
			if s := w.now().Status; !hit || s != model.TaskReview {
				t.Fatalf("reached %v, the task is %s", hit, s)
			}
		})
	}
}

// A reason that is gone is no longer shown, and is not told again when it
// comes back.
func TestAMergeHoldIsToldOnce(t *testing.T) {
	w := newMergeWorld(t)
	file := filepath.Join(w.dir, "new.txt")
	write := func() {
		if err := os.WriteFile(file, []byte("new\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write()
	w.stays(model.MergeHeldUncommitted)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w.live(func(ar *activeRun) { ar.run.LastActivityAt = time.Now().UTC().Add(time.Hour) }) // not quiet yet
	w.pass(0)
	write()
	w.stays(model.MergeHeldUncommitted)
	w.set(ProjectInput{CloseMergedTasks: new(false)})
	if got := w.shown().Held; got != "" {
		t.Errorf("still shows %q with the setting off", got)
	}
}

// --- switching it on ------------------------------------------------------------------

func TestCloseMergedTasksSetting(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	p := createTestProject(t, o, "Shop", newGitRepo(t))
	if p.CloseMergedTasks || p.CloseMergedSince != nil {
		t.Fatalf("on by default: %+v", p)
	}
	change := func(in ProjectInput) *model.Project {
		t.Helper()
		out, err := o.UpdateProject(t.Context(), p.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	on := change(ProjectInput{CloseMergedTasks: new(true)})
	if !on.CloseMergedTasks || on.CloseMergedSince == nil || time.Since(*on.CloseMergedSince) > time.Minute {
		t.Fatalf("switched on: %+v", on)
	}
	if again := change(ProjectInput{CloseMergedTasks: new(true), Name: new("Shop 2")}); !again.CloseMergedSince.Equal(*on.CloseMergedSince) {
		t.Error("saving the project again moved the moment")
	}
	if all := change(ProjectInput{CloseMergedExisting: new(true)}); !all.CloseMergedTasks || all.CloseMergedSince != nil {
		t.Errorf("including earlier merges: %+v", all)
	}
	if off := change(ProjectInput{CloseMergedTasks: new(false)}); off.CloseMergedTasks || off.CloseMergedSince != nil {
		t.Errorf("switched off: %+v", off)
	}
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{CloseMergedExisting: new(true)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("earlier merges without the setting: %v", err)
	}
}

func TestMergedTasksSaysWhatWouldClose(t *testing.T) {
	w := newMergeWorld(t)
	w.set(ProjectInput{CloseMergedTasks: new(false)})
	look := func() model.MergedTasks {
		t.Helper()
		out, err := w.o.MergedTasks(t.Context(), w.project.ID)
		if err != nil {
			t.Fatal(err)
		}
		return *out
	}
	if got := look(); len(got.Tasks) != 1 || got.Tasks[0].ID != w.task || got.Tasks[0].Merge.Number != 7 || got.Held+got.Unread != 0 {
		t.Errorf("%+v", got)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "new.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := look(); len(got.Tasks) != 0 || got.Held != 1 {
		t.Errorf("with a change: %+v", got)
	}
	w.hostErr = errors.New("no route to host")
	if got := look(); len(got.Tasks) != 0 || got.Unread != 1 {
		t.Errorf("without a host: %+v", got)
	}
	if f := w.now().MergeFollow; f != nil || w.now().Status != model.TaskReview || len(statusLines(t, w.o, w.task)) != 0 {
		t.Errorf("looking changed the task: %+v", f)
	}
}

func TestRequestOfRepoIgnoresThePort(t *testing.T) {
	st := &model.PullRequestStatus{URL: "https://git.example.test:8443/Acme/shop/-/merge_requests/3", SourceRepo: "acme/shop"}
	remote, err := worktree.ParseRequestURL(st.URL)
	if err != nil || remote.Host != "git.example.test" {
		t.Fatalf("%+v, %v", remote, err)
	}
	w := newMergeWorld(t)
	gitRun(t, w.project.Path, "remote", "set-url", "origin", "https://git.example.test:8443/acme/shop.git")
	w.host.URL = st.URL
	if err := w.o.st.SetRunPRURL(t.Context(), "run_merge", st.URL); err != nil {
		t.Fatal(err)
	}
	w.closes()
}

// A runner is asked with its own CLI whether a request holds a commit; one of
// an older build answers with the status, which is no answer to that.
func TestRunnerSaysWhatARequestHeld(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in\n*merge_requests/7/commits*) echo '[{\"id\":\"aaa1\"}]' ;;\n*merge_requests/7/versions*) echo '[]' ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "glab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	o, _ := newTestOrchestrator(t)
	var older atomic.Bool
	runnerID, _ := connectTestRunnerWith(t, o, "box", testRunnerOptions{wrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if older.Load() && r.URL.Path == runnerapi.PathRequestStatus {
				runnerapi.WriteJSON(w, http.StatusOK, model.PullRequestStatus{State: model.PullRequestMerged})
				return
			}
			next.ServeHTTP(w, r)
		})
	}})
	r := reviewRequest{task: model.Task{RepoPath: newGitRepo(t)}, status: &model.PullRequestStatus{URL: strings.Replace(mergeURL, "git.example.test", "gitlab.com", 1)}}
	for commit, want := range map[string]bool{"aaa1": true, "new5": false} {
		if got, err := o.requestHoldsOnRunner(t.Context(), runnerID, r, commit); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %v", commit, got, err, want)
		}
	}
	older.Store(true)
	if got, err := o.requestHoldsOnRunner(t.Context(), runnerID, r, "aaa1"); got || !errors.Is(err, worktree.ErrRequestStatus) {
		t.Errorf("older runner: %v, %v", got, err)
	}
}
