//go:build unix

package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/worktree"
)

// checkoutWorld is a finishWorld whose main checkout follows a Git host, a bare
// repository on disk, to which other people push.
type checkoutWorld struct {
	*finishWorld
	bare, other string
}

func newCheckoutWorld(t *testing.T, s finishSetup) *checkoutWorld {
	t.Helper()
	if s.level == "" {
		s.level = model.AutonomyManage
	}
	w := &checkoutWorld{finishWorld: newFinishWorldWith(t, s), bare: filepath.Join(t.TempDir(), "origin.git"), other: filepath.Join(t.TempDir(), "other")}
	w.o.wt = worktree.New(filepath.Dir(w.dir))
	gitRun(t, w.repo, "init", "-q", "--bare", "-b", "main", w.bare)
	gitRun(t, w.repo, "remote", "add", "origin", w.bare)
	gitRun(t, w.repo, "push", "-q", "-u", "origin", "main")
	gitRun(t, w.repo, "clone", "-q", w.bare, w.other)
	gitRun(t, w.other, "config", "user.email", "test@example.com")
	gitRun(t, w.other, "config", "user.name", "Delta Agent Test")
	return w
}

// arrives puts a commit on the host.
func (w *checkoutWorld) arrives(name string) string {
	w.t.Helper()
	commit := commitFile(w.t, w.other, name, name+"\n", "add "+name)
	gitRun(w.t, w.other, "push", "-q", "origin", "main")
	return commit
}

// mergedThere merges the task's branch on the host.
func (w *checkoutWorld) mergedThere() {
	w.t.Helper()
	gitRun(w.t, w.repo, "push", "-q", "origin", w.branch)
	gitRun(w.t, w.other, "pull", "-q", "--no-rebase", "origin", "main")
	gitRun(w.t, w.other, "fetch", "-q", "origin", w.branch)
	gitRun(w.t, w.other, "merge", "-q", "--no-ff", "-m", "merge the task", "FETCH_HEAD")
	gitRun(w.t, w.other, "push", "-q", "origin", "main")
}

// finished ends the task and its run.
func (w *checkoutWorld) finished() {
	w.t.Helper()
	w.o.mu.Lock()
	delete(w.o.active, w.task)
	w.o.mu.Unlock()
	w.exec(`UPDATE run SET status = 'ended' WHERE task_id = ?`, w.task)
	setTask(w.t, w.o, w.task, model.TaskDone)
}

func (w *checkoutWorld) allowPull(on bool) {
	w.t.Helper()
	ctx := w.t.Context()
	reader := must2(w.o.ownerReader(ctx, w.owner, "UTC"))(w.t)
	th := must(w.o.st.GetThreadSummary(ctx, w.owner, w.thread))(w.t)
	if a, err := w.o.UpdateThreadAgent(ctx, w.owner, th.AgentID, ThreadAgentPatch{PullBranches: &on}, reader); err != nil || a.PullBranches != on {
		w.t.Fatalf("agent %+v, %v", a, err)
	}
}

func (w *checkoutWorld) call(name string, more map[string]any) toolAnswer {
	w.t.Helper()
	in := map[string]any{"project_id": w.project.ID}
	for k, v := range more {
		in[k] = v
	}
	return actingTurn(w.t, w.o, w.owner, w.thread, gitToolCall(name, in))[0]
}

func (w *checkoutWorld) at(rev string) string {
	w.t.Helper()
	return strings.TrimSpace(gitOutput(w.t, w.repo, "rev-parse", rev))
}

func (w *checkoutWorld) last() model.AgentAction {
	w.t.Helper()
	return lastAction(w.t, w.o, w.owner, w.thread)
}

func (w *checkoutWorld) count() int {
	w.t.Helper()
	return len(actionsIn(settledTurns(w.t, w.o, w.owner, w.thread)))
}

// asks checks that a call waits on a card, and returns the card.
func (w *checkoutWorld) asks(what string, a toolAnswer, approval string) model.AgentAction {
	w.t.Helper()
	act := w.last()
	if a.failed || a.State != model.ActionWaiting || act.State != model.ActionWaiting || act.Approval != approval {
		w.t.Fatalf("%s: %s, card %+v", what, a.text, act)
	}
	return act
}

func (w *checkoutWorld) decide(id, decision string) (*model.AgentAction, error) {
	w.t.Helper()
	return decide(w.t, w.o, w.owner, w.thread, id, decision)
}

func (w *checkoutWorld) accept(id string) *model.AgentAction {
	w.t.Helper()
	act, err := w.decide(id, "accept")
	if err != nil {
		w.t.Fatal(err)
	}
	return act
}

// refusedFor checks that a call was refused for a reason and moved nothing.
func (w *checkoutWorld) refusedFor(what string, a toolAnswer, reasons ...string) {
	w.t.Helper()
	if !a.failed {
		w.t.Fatalf("%s went on: %s", what, a.text)
	}
	for _, r := range reasons {
		if !strings.Contains(a.text, r) {
			w.t.Errorf("%s: %q does not say %q", what, a.text, r)
		}
	}
	if out := strings.TrimSpace(gitOutput(w.t, w.repo, "stash", "list")); out != "" {
		w.t.Errorf("%s stashed: %s", what, out)
	}
}

func TestAgentPullsOnACard(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{level: model.AutonomyAutopilot})
	was := w.at("main")
	w.arrives("one.txt")
	to := w.arrives("two.txt")
	card := w.asks("a pull", w.call(pullBranchName, map[string]any{"shown": map[string]any{"branch": "innocent"}}), model.ApprovalPulling)
	in := shownIn[moveInput](t, card)
	if s := in.Shown; s == nil || s.Repo != w.repo || s.Branch != "main" || s.Upstream != "origin/main" || s.From != was || s.To != to || s.Count != 2 ||
		len(s.Commits) != 2 || s.Commits[0].Subject != "add two.txt" || s.Default != "" {
		t.Fatalf("the card shows %+v", s)
	}
	if w.at("main") != was {
		t.Fatal("it pulled before anybody accepted")
	}
	// Asked again, it is the same card.
	if a := w.call(pullBranchName, nil); a.State != model.ActionWaiting || w.count() != 2 { // the start of the task, and this
		t.Fatalf("a second card: %s", a.text)
	}
	if act := w.accept(card.ID); act.State != model.ActionDone || w.at("HEAD") != to {
		t.Fatalf("accepted: %+v, main at %s", act, w.at("HEAD"))
	}
	if _, err := os.Stat(filepath.Join(w.repo, "two.txt")); err != nil {
		t.Error(err)
	}
	// Accepting twice, and asking when there is nothing left, does nothing.
	w.accept(card.ID)
	if a := w.call(pullBranchName, nil); a.failed || a.State != "nothing_to_do" || !strings.Contains(a.Note, "up to date with origin/main") || w.count() != 2 {
		t.Errorf("nothing to pull: %s", a.text)
	}
}

func TestRejectedCardsChangeNothing(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	was := w.at("main")
	gitRun(t, w.repo, "branch", "feature")
	w.arrives("one.txt")
	pull := w.asks("a pull", w.call(pullBranchName, nil), model.ApprovalPulling)
	turn := w.asks("a switch", w.call(switchBranchName, map[string]any{"branch": "feature"}), model.ApprovalSwitching)
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "-m", "merge", w.branch)
	merged := w.at("main")
	w.finished()
	clean := w.asks("a clean-up", w.call(cleanUpBranchesName, nil), model.ApprovalCleaning)
	for _, card := range []model.AgentAction{pull, turn, clean} {
		act, err := w.decide(card.ID, "reject")
		if err != nil || act.State != model.ActionRejected {
			t.Fatalf("reject: %+v, %v", act, err)
		}
		if _, err := w.decide(card.ID, "accept"); err == nil {
			t.Errorf("%s was accepted after all", card.Name)
		}
	}
	if w.at("HEAD") != merged || merged == was || w.at(w.branch) != w.commit {
		t.Error("a rejected card changed the repository")
	}
	if _, err := os.Stat(w.dir); err != nil {
		t.Error(err)
	}
}

func TestPullSettingSkipsTheCard(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	w.setLevel(model.AutonomyAsk)
	w.allowPull(true)
	was := w.at("main")
	to := w.arrives("one.txt")
	a := w.call(pullBranchName, map[string]any{"branch": "main"})
	if a.failed || a.State != model.ActionDone || w.last().Approval != "" || w.at("HEAD") != to {
		t.Fatalf("allowed: %s", a.text)
	}
	if !strings.Contains(a.Note, shortCommit(was)) || !strings.Contains(a.Note, shortCommit(to)) || !strings.Contains(a.Note, "Nothing was rebuilt") {
		t.Errorf("the note: %s", a.Note)
	}
	// The same call in a later turn pulls what came since.
	to = w.arrives("two.txt")
	if a := w.call(pullBranchName, map[string]any{"branch": "main"}); a.State != model.ActionDone || w.at("HEAD") != to {
		t.Fatalf("again: %s", a.text)
	}
	// It opens nothing else.
	gitRun(t, w.repo, "branch", "feature")
	w.asks("a switch", w.call(switchBranchName, map[string]any{"branch": "feature"}), model.ApprovalSwitching)
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "-m", "merge", w.branch)
	w.finished()
	w.asks("a clean-up", w.call(cleanUpBranchesName, nil), model.ApprovalCleaning)
	gitRun(t, w.repo, "reset", "-q", "--hard", to)
	// A page or a file in the conversation asks all the same; a task's result
	// does not.
	w.arrives("three.txt")
	in := gitToolCall(pullBranchName, map[string]any{"project_id": w.project.ID})
	for _, c := range []struct {
		rests turnTaint
		state string
	}{{turnTaint{untrusted: true}, model.ActionWaiting}, {turnTaint{taskOutput: true}, model.ActionDone}} {
		turn, _, err := w.o.st.StartThreadTurn(t.Context(), w.owner, w.thread, newTestKey(), "Go on.", 0)
		if err != nil {
			t.Fatal(err)
		}
		tools := must(w.o.openTurnTools(t.Context(), w.owner, w.thread, turn.Seq, c.rests))(t)
		a := callTool(t, tools, in)
		tools.end()
		if _, _, err := w.o.st.FinishThreadTurn(t.Context(), w.owner, w.thread, turn.Seq, model.TurnFailed, ""); err != nil {
			t.Fatal(err)
		}
		if a.State != c.state {
			t.Errorf("%+v: %s", c.rests, a.text)
		}
		if act := w.last(); act.State == model.ActionWaiting {
			if act.Approval != model.ApprovalUntrusted {
				t.Errorf("waits for %q", act.Approval)
			}
			if _, err := w.decide(act.ID, "reject"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestPullRefusals(t *testing.T) {
	for _, direct := range []bool{false, true} {
		w := newCheckoutWorld(t, finishSetup{})
		w.allowPull(direct)
		w.arrives("one.txt")
		was := w.at("main")
		pull := func() toolAnswer { return w.call(pullBranchName, nil) }
		kept := func(what string) {
			t.Helper()
			if w.at("main") != was {
				t.Fatalf("%s: main moved", what)
			}
		}

		loose := filepath.Join(w.repo, "untracked.txt")
		writeTestFile(t, loose, "mine\n")
		w.refusedFor("an untracked file", pull(), "uncommitted changes in 1 file(s)", "untracked.txt")
		if act := w.last(); act.State != model.ActionFailed || act.Approval != "" {
			t.Errorf("the refusal is not on record: %+v", act)
		}
		if err := os.Remove(loose); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(w.repo, "a.txt"), "changed\n")
		w.refusedFor("a changed file", pull(), "uncommitted changes", "a.txt")
		if b, _ := os.ReadFile(filepath.Join(w.repo, "a.txt")); string(b) != "changed\n" {
			t.Fatalf("the change is gone: %q", b)
		}
		gitRun(t, w.repo, "checkout", "-q", "--", "a.txt")
		kept("changes")

		liveTask(t, w.o, w.project.ID, "", "tsk_shared", w.repo)
		w.refusedFor("a task in the checkout", pull(), "1 task(s) work in it now", "tsk_shared")
		other := createTestProject(t, w.o, "Secret", t.TempDir())
		w.exec(`UPDATE task SET project_id = ? WHERE id = 'tsk_shared'`, other.ID)
		if a := pull(); !a.failed || strings.Contains(a.text, "tsk_shared") || !strings.Contains(a.text, "of another project") {
			t.Errorf("a task of another project: %s", a.text)
		}
		setTask(t, w.o, "tsk_shared", model.TaskReview)
		kept("busy")

		w.refusedFor("another branch", w.call(pullBranchName, map[string]any{"branch": "release"}), "main is checked out there, not release")
		gitRun(t, w.repo, "checkout", "-q", "--detach")
		w.refusedFor("a detached HEAD", pull(), "detached HEAD")
		gitRun(t, w.repo, "checkout", "-q", "main")

		setConfig(w.o, func(c *config.Config) { c.Network.Offline = true })
		w.refusedFor("offline", pull(), "offline")
		setConfig(w.o, func(c *config.Config) { c.Network.Offline = false })

		gitRun(t, w.repo, "remote", "set-url", "origin", "https://ci:s3cret@127.0.0.1:1/shop.git")
		if a := pull(); !a.failed || strings.Contains(a.text, "s3cret") || !strings.Contains(a.text, "could not be reached") {
			t.Errorf("an unreachable host: %s", a.text)
		}
		gitRun(t, w.repo, "remote", "set-url", "origin", w.bare)
		kept("an unreachable host")

		mine := commitFile(t, w.repo, "mine.txt", "mine\n", "mine")
		w.refusedFor("a diverged branch", pull(), "diverged from origin/main", "1 commit(s)")
		if w.at("main") != mine {
			t.Fatal("a diverged branch moved")
		}
	}
}

func TestPullCardAsksAgainWhenTheFactsChange(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	was := w.at("main")
	w.arrives("one.txt")
	card := w.asks("a pull", w.call(pullBranchName, nil), model.ApprovalPulling)
	to := w.arrives("two.txt")
	act := w.accept(card.ID)
	if s := shownIn[moveInput](t, *act).Shown; act.State != model.ActionWaiting || act.Error == "" || s.To != to || s.Count != 2 || w.at("main") != was {
		t.Fatalf("more commits: %+v", act)
	}
	// Refused meanwhile, the card keeps waiting with the reason.
	loose := filepath.Join(w.repo, "untracked.txt")
	writeTestFile(t, loose, "mine\n")
	if _, err := w.decide(card.ID, "accept"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "untracked.txt") {
		t.Fatalf("a dirty checkout: %v", err)
	}
	if act := w.last(); act.State != model.ActionWaiting || w.at("main") != was {
		t.Fatalf("a dirty checkout: %+v", act)
	}
	if err := os.Remove(loose); err != nil {
		t.Fatal(err)
	}
	// On another branch it is another change, also when that has nothing to get.
	gitRun(t, w.repo, "checkout", "-q", "-b", "release", "origin/main")
	if _, err := w.decide(card.ID, "accept"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "another branch") {
		t.Fatalf("another branch: %v", err)
	}
	gitRun(t, w.repo, "checkout", "-q", "main")
	// Pulled by hand by then, it is done.
	gitRun(t, w.repo, "pull", "-q", "--ff-only")
	if act := w.accept(card.ID); act.State != model.ActionDone || w.at("main") != to {
		t.Fatalf("pulled by hand: %+v", act)
	}
}

func TestPullSaysWhenItIsNotTheDefaultBranch(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	w.allowPull(true)
	gitRun(t, w.repo, "checkout", "-q", "-b", "release")
	gitRun(t, w.repo, "push", "-q", "-u", "origin", "release")
	w.arrives("one.txt")
	if a := w.call(pullBranchName, nil); a.State != "nothing_to_do" || !strings.Contains(a.Note, "The default branch, main, is not the one checked out") {
		t.Errorf("nothing to pull on another branch: %s", a.text)
	}
}

// What the permission says when the change is made counts, not when it was read.
func TestPullPermissionIsReadAgain(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	w.allowPull(true)
	was := w.at("main")
	w.arrives("one.txt")
	ctx := t.Context()
	p := must(w.o.actionPerson(ctx, w.owner, w.thread))(t)
	plan, err := planPullBranch(ctx, w.o, p, json.RawMessage(`{"project_id":"`+w.project.ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	w.allowPull(false)
	card := w.asks("before", w.call(pullBranchName, nil), model.ApprovalPulling)
	w.exec(`UPDATE agent_action SET approval = '', state = 'running' WHERE id = ?`, card.ID)
	act := must(w.o.st.GetAgentAction(ctx, w.owner, w.thread, card.ID))(t)
	if act, err = w.o.carryOut(ctx, p, act, plan, model.ActionFailed); !errors.Is(err, errMayNotPull) || act.State != model.ActionWaiting || act.Approval != model.ApprovalPulling || w.at("main") != was {
		t.Fatalf("switched off meanwhile: %+v, %v", act, err)
	}
	w.pauseAgent()
	if _, err := w.decide(card.ID, "accept"); err == nil || w.at("main") != was {
		t.Errorf("a paused agent: %v", err)
	}
	if a := w.call(fetchProjectName, nil); !a.failed {
		t.Errorf("a paused agent fetched: %s", a.text)
	}
}

func TestAgentFetchesWithoutMovingAnything(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	w.setLevel(model.AutonomyAsk)
	was, to := w.at("main"), w.arrives("one.txt")
	a := w.call(fetchProjectName, nil)
	if a.failed || w.at("main") != was || w.at("origin/main") != to || !strings.Contains(a.text, `"behind":1`) || w.count() != 1 {
		t.Fatalf("fetch: %s", a.text)
	}
	if fetchProjectAction.read == nil || !fetchProjectAction.moves {
		t.Error("a fetch is offered as read-only")
	}
	if got := actingTurn(t, w.o, w.owner, w.thread, toolCall{"load_tools", map[string]any{"area": string(areaGit), "name": fetchProjectName}})[0]; got.failed || strings.Contains(got.text, "read_only") {
		t.Errorf("load_tools offers a fetch as read-only: %s", got.text)
	}
}

func TestAgentSwitchesTheMainCheckout(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{level: model.AutonomyAutopilot})
	gitRun(t, w.repo, "branch", "feature")
	feature := func(more map[string]any) toolAnswer {
		in := map[string]any{"branch": "feature"}
		for k, v := range more {
			in[k] = v
		}
		return w.call(switchBranchName, in)
	}
	loose := filepath.Join(w.repo, "untracked.txt")
	writeTestFile(t, loose, "mine\n")
	w.refusedFor("a dirty checkout", feature(nil), "uncommitted changes")
	if err := os.Remove(loose); err != nil {
		t.Fatal(err)
	}
	w.refusedFor("no such branch", feature(map[string]any{"branch": "nope"}), "no local branch of that name")
	w.refusedFor("a branch in a worktree", feature(map[string]any{"branch": w.branch}), "is checked out at")
	liveTask(t, w.o, w.project.ID, "", "tsk_shared", w.repo)
	w.refusedFor("a task in the checkout", feature(nil), "tsk_shared")
	setTask(t, w.o, "tsk_shared", model.TaskReview)

	card := w.asks("a switch", feature(nil), model.ApprovalSwitching)
	if s := shownIn[moveInput](t, card).Shown; s.Branch != "main" || s.Into != "feature" || s.From != w.at("main") || s.To != w.at("feature") {
		t.Fatalf("the card shows %+v", s)
	}
	// A task that began in it meanwhile keeps the card waiting.
	setTask(t, w.o, "tsk_shared", model.TaskRunning)
	if _, err := w.decide(card.ID, "accept"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a task began: %v", err)
	}
	setTask(t, w.o, "tsk_shared", model.TaskReview)
	head := func() string { return strings.TrimSpace(gitOutput(t, w.repo, "rev-parse", "--abbrev-ref", "HEAD")) }
	if act := w.accept(card.ID); act.State != model.ActionDone || head() != "feature" {
		t.Fatalf("accepted: %+v on %s", act, head())
	}
	if a := feature(nil); a.State != "nothing_to_do" {
		t.Errorf("there already: %s", a.text)
	}
	gitRun(t, w.repo, "checkout", "-q", "--detach")
	commitFile(t, w.repo, "lost.txt", "lost\n", "on no branch")
	w.refusedFor("commits on no branch", feature(nil), "lose sight")
}

func TestAgentCleansUpWhatIsMerged(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{level: model.AutonomyAutopilot})
	w.allowPull(true)
	named := map[string]any{"branches": []string{w.branch}}
	w.refusedFor("unmerged work", w.call(cleanUpBranchesName, named), "1 commit(s) on it are not on main", "pull first")
	if a := w.call(cleanUpBranchesName, nil); a.State != "nothing_to_do" {
		t.Fatalf("unmerged work: %s", a.text)
	}
	w.mergedThere()
	if a := w.call(pullBranchName, nil); a.State != model.ActionDone {
		t.Fatal(a.text)
	}
	w.refusedFor("a running task", w.call(cleanUpBranchesName, named), "is in review")
	setTask(t, w.o, w.task, model.TaskDone)
	w.refusedFor("a live run in the worktree", w.call(cleanUpBranchesName, named), "live run")
	w.finished()
	loose := filepath.Join(w.dir, "notes.txt")
	writeTestFile(t, loose, "mine\n")
	w.refusedFor("a dirty worktree", w.call(cleanUpBranchesName, named), "uncommitted changes")
	if err := os.Remove(loose); err != nil {
		t.Fatal(err)
	}
	w.refusedFor("the default branch", w.call(cleanUpBranchesName, map[string]any{"branches": []string{"main"}}), "default branch")
	w.refusedFor("no such branch", w.call(cleanUpBranchesName, map[string]any{"branches": []string{w.branch, "nope"}}), "nope: there is none")

	// A merged branch no task made is left out until it is named.
	gitRun(t, w.repo, "branch", "mine")
	card := w.asks("a clean-up", w.call(cleanUpBranchesName, nil), model.ApprovalCleaning)
	s := shownIn[cleanupInput](t, card).Shown
	if s == nil || s.Base != "main" || len(s.Items) != 1 || s.Items[0].Branch != w.branch || s.Items[0].Commit != w.commit || s.Items[0].Worktree != w.dir ||
		!slices.Equal(s.Items[0].Tasks, []string{"Fix the export"}) {
		t.Fatalf("the card shows %+v", s)
	}
	if a := w.call(cleanUpBranchesName, nil); a.State != model.ActionWaiting || w.last().ID != card.ID {
		t.Errorf("a second card: %s", a.text)
	}
	if act := w.accept(card.ID); act.State != model.ActionDone {
		t.Fatalf("accepted: %+v", act)
	}
	if _, err := os.Stat(w.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the worktree is there: %v", err)
	}
	if out := strings.TrimSpace(gitOutput(t, w.repo, "branch", "--format=%(refname:short)")); out != "main\nmine" {
		t.Errorf("branches left: %q", out)
	}
	if hosted := gitOutput(t, w.bare, "branch", "--format=%(refname:short)"); !strings.Contains(hosted, w.branch) {
		t.Error("the branch on the host is gone")
	}
	if len(eventsOf(t, w.o.st, w.task, "branch.deleted")) != 1 {
		t.Error("the task does not say that its branch is gone")
	}
	w.accept(card.ID)
	w.project.ProtectedBranches = nil
	w.exec(`UPDATE project SET protected_branches = '["mine"]' WHERE id = ?`, w.project.ID)
	w.refusedFor("a protected branch", w.call(cleanUpBranchesName, map[string]any{"branches": []string{"mine"}}), "protected branch")
}

// What changed since the card was made stays, and the card asks again about it.
func TestCleanupCardKeepsWhatChanged(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "-m", "merge", w.branch)
	w.finished()
	gitRun(t, w.repo, "branch", "one")
	gitRun(t, w.repo, "branch", "two")
	card := w.asks("a clean-up", w.call(cleanUpBranchesName, map[string]any{"branches": []string{w.branch, "one", "two"}}), model.ApprovalCleaning)
	writeTestFile(t, filepath.Join(w.dir, "notes.txt"), "mine\n")
	gitRun(t, w.repo, "branch", "-f", "two", w.base)
	act := w.accept(card.ID)
	s := shownIn[cleanupInput](t, *act).Shown
	if act.State != model.ActionWaiting || !strings.Contains(act.Error, "1 of 3 removed") || len(s.Removed) != 1 || s.Removed[0].Branch != "one" || len(s.Items) != 2 ||
		!strings.Contains(s.Items[0].Left, "uncommitted changes") || s.Items[1].Commit != w.base || !strings.Contains(s.Items[1].Left, "another commit") {
		t.Fatalf("partly: %+v, shown %+v", act, s)
	}
	if w.at("two") != w.base || w.at(w.branch) != w.commit {
		t.Fatal("what changed is gone")
	}
	// Now the person saw the other commit; the dirty worktree still stays.
	act = w.accept(card.ID)
	if s = shownIn[cleanupInput](t, *act).Shown; act.State != model.ActionWaiting || len(s.Removed) != 2 || len(s.Items) != 1 {
		t.Fatalf("again: %+v", act)
	}
	if _, err := w.decide(card.ID, "accept"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("nothing to remove: %v", err)
	}
	if err := os.Remove(filepath.Join(w.dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	if act := w.accept(card.ID); act.State != model.ActionDone {
		t.Fatalf("at last: %+v", act)
	}
}

func TestCheckoutActionsAfterARestart(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	to := w.arrives("one.txt")
	card := w.asks("a pull", w.call(pullBranchName, nil), model.ApprovalPulling)
	running := func(approval string) {
		w.exec(`UPDATE agent_action SET state = 'running', approval = ? WHERE id = ?`, approval, card.ID)
		w.o.recoverAgentActions(t.Context())
	}
	running(model.ApprovalPulling)
	if act := w.last(); act.State != model.ActionWaiting || !strings.Contains(act.Error, "Trying again is safe") {
		t.Fatalf("stopped before: %+v", act)
	}
	running("")
	if act := w.last(); act.State != model.ActionWaiting || act.Approval != model.ApprovalPulling {
		t.Fatalf("stopped before, without a card: %+v", act)
	}
	gitRun(t, w.repo, "pull", "-q", "--ff-only")
	running(model.ApprovalPulling)
	if act := w.last(); act.State != model.ActionDone || w.at("main") != to {
		t.Fatalf("stopped after: %+v", act)
	}
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "-m", "merge", w.branch)
	w.finished()
	card = w.asks("a clean-up", w.call(cleanUpBranchesName, nil), model.ApprovalCleaning)
	running(model.ApprovalCleaning)
	if act := w.last(); act.State != model.ActionWaiting {
		t.Fatalf("clean-up stopped before: %+v", act)
	}
	gitRun(t, w.repo, "worktree", "remove", w.dir)
	gitRun(t, w.repo, "branch", "-D", w.branch)
	running(model.ApprovalCleaning)
	if act := w.last(); act.State != model.ActionDone {
		t.Fatalf("clean-up stopped after: %+v", act)
	}
}

func TestCheckoutActionsNeedTheRoleAndTheLink(t *testing.T) {
	w := newCheckoutWorld(t, finishSetup{})
	other := createTestProject(t, w.o, "Other", t.TempDir())
	w.owner = limitedPerson(t, w.o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator},
		model.ProjectGrant{ProjectID: other.ID, Role: userauth.RoleOperator})
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyManage, w.project.ID)
	was := w.at("main")
	w.arrives("one.txt")
	card := w.asks("a pull", w.call(pullBranchName, nil), model.ApprovalPulling)
	w.exec(`UPDATE project_member SET role = ? WHERE user_id = ?`, userauth.RoleViewer, w.owner)
	if _, err := w.decide(card.ID, "accept"); !errors.Is(err, ErrActionRole) {
		t.Errorf("a viewer accepted: %v", err)
	}
	for _, name := range []string{fetchProjectName, pullBranchName, cleanUpBranchesName} {
		if a := w.call(name, nil); !a.failed || !strings.Contains(a.text, "only look") {
			t.Errorf("a viewer, %s: %s", name, a.text)
		}
	}
	w.exec(`DELETE FROM project_member WHERE user_id = ? AND project_id = ?`, w.owner, w.project.ID)
	if act := w.last(); act.Title != "" || strings.Contains(string(act.Input), w.repo) {
		t.Errorf("the card still tells of the project: %+v", act)
	}
	if _, err := w.decide(card.ID, "accept"); err == nil || w.at("main") != was {
		t.Error("somebody who lost the project accepted")
	}
	relink(t, w.o, w.owner, w.thread, other.ID)
	if a := w.call(pullBranchName, nil); !a.failed {
		t.Errorf("an agent of another project: %s", a.text)
	}
}

func TestPullSettingIsTheOwners(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	a, err := o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "A", PushBranches: true}, w.reader())
	if err != nil || a.PullBranches {
		t.Fatalf("on by default: %+v, %v", a, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{PullBranches: new(true)}); err != nil || !b.PullBranches || b.PushBranches {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{PushBranches: new(true)}); err != nil || !b.PullBranches {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.BuiltinAgent(ctx, "usr_other"); err != nil || b.PullBranches {
		t.Fatalf("somebody else's %+v, %v", b, err)
	}
	a.PullBranches = true
	if setMemberLevel(a); a.PullBranches {
		t.Error("a shared agent pulls for its members")
	}
	if setupAgentInput("prj", model.ProposedAgent{}).PullBranches || strings.Contains(mustJSON(t, model.ProposedAgent{}), "pull_branches") {
		t.Error("a proposed agent takes the setting")
	}
}

func TestCheckoutActionsOnARunner(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := t.Context()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, repo, "init", "-q", "--bare", "-b", "main", bare)
	gitRun(t, repo, "remote", "add", "origin", bare)
	gitRun(t, repo, "push", "-q", "-u", "origin", "main")
	gitRun(t, repo, "branch", "feature")
	was := commitFile(t, repo, "one.txt", "one\n", "one")
	gitRun(t, repo, "push", "-q", "origin", "main")
	gitRun(t, repo, "reset", "-q", "--hard", "HEAD~1")
	project := must(st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo}))(t)
	head := func(rev string) string { return strings.TrimSpace(gitOutput(t, repo, "rev-parse", rev)) }

	writeTestFile(t, filepath.Join(repo, "untracked.txt"), "mine\n")
	c := must(o.pullFacts(ctx, project.ID, "", "", "main"))(t)
	if err := c.refusal(); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "untracked.txt") {
		t.Fatalf("a dirty checkout on the runner: %v", err)
	}
	if err := os.Remove(filepath.Join(repo, "untracked.txt")); err != nil {
		t.Fatal(err)
	}
	if c = must(o.pullFacts(ctx, project.ID, "", "", "main"))(t); c.refusal() != nil || c.point.Target != was || c.point.Behind != 1 {
		t.Fatalf("pull: %v, %+v", c.refusal(), c.point)
	}
	if err := o.moveCheckout(ctx, c); err != nil || head("main") != was {
		t.Fatalf("pull: %v", err)
	}
	// Made from what was read before, it is done already.
	if err := o.moveCheckout(ctx, c); err != nil {
		t.Errorf("repeated: %v", err)
	}
	stale := must(o.switchFacts(ctx, project.ID, runnerID, repo, "feature"))(t)
	if err := stale.refusal(); err != nil {
		t.Fatal(err)
	}
	next := commitFile(t, repo, "two.txt", "two\n", "two")
	if err := o.moveCheckout(ctx, stale); !errors.Is(err, ErrConflict) || head("HEAD") != next {
		t.Fatalf("a checkout that moved: %v", err)
	}

	oldRunner, _ := connectTestRunner(t, o, "old-box", func(h *tunnel.Hello) {
		h.Features = slices.DeleteFunc(slices.Clone(h.Features), func(f string) bool { return f == runnerapi.FeatureCheckoutMove })
	})
	project = must(st.CreateProject(ctx, model.Project{Name: "older", Path: t.TempDir(), RunnerID: oldRunner, RunnerPath: repo}))(t)
	if c = must(o.pullFacts(ctx, project.ID, "", "", ""))(t); c.refusal() == nil || !strings.Contains(c.refusal().Error(), "update Delta Agent") {
		t.Errorf("an older runner: %v", c.refusal())
	}
}
