package orchestrator

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// bakeOffWorld is a startWorld whose project is a git repository, with the
// follow-up loop held still.
type bakeOffWorld struct {
	*followLoop
	w     *startWorld
	o     *Orchestrator
	repo  *model.Project
	asked [][]turnText
}

func newBakeOffWorld(t *testing.T) *bakeOffWorld {
	t.Helper()
	// The world hides the programs of this machine; a bake-off needs git.
	git := must(exec.LookPath("git"))(t)
	tools := t.TempDir()
	if err := os.Symlink(git, filepath.Join(tools, "git")); err != nil {
		t.Fatal(err)
	}
	w := newStartWorld(t)
	t.Setenv("PATH", os.Getenv("PATH")+string(filepath.ListSeparator)+tools)
	b := &bakeOffWorld{w: w, o: w.o, followLoop: holdFollowUpLoop(t, w.o),
		repo: createTestProject(t, w.o, "Orbit", newGitRepo(t))}
	b.o.wt = worktree.New(t.TempDir())
	listening(b.o, &b.asked)
	return b
}

func (b *bakeOffWorld) thread(level model.Autonomy) string {
	b.t.Helper()
	return agentThread(b.t, b.o, chatOwner, level, b.repo.ID)
}

func (b *bakeOffWorld) call(thread, name string, in map[string]any) toolAnswer {
	b.t.Helper()
	got := actingTurn(b.t, b.o, chatOwner, thread, toolCall{name, in})[0]
	listening(b.o, &b.asked)
	return got
}

func (b *bakeOffWorld) create(thread string, contenders ...map[string]any) toolAnswer {
	b.t.Helper()
	if contenders == nil {
		contenders = []map[string]any{{"model": "sonnet"}, {"model": "opus", "subscription": "work"}}
	}
	return b.call(thread, createBakeOffName, map[string]any{"project_id": b.repo.ID, "title": "Fix the export",
		"brief": "The export drops the last row.", "difficulty": "normal", "reason": "one screen", "contenders": contenders})
}

func (b *bakeOffWorld) bakeOffs() []model.BakeOffListItem {
	b.t.Helper()
	return must(b.o.ListBakeOffs(b.t.Context(), b.repo.ID, 10))(b.t)
}

// settled gives the two contenders these statuses and lets the bake-off say
// that it is ready.
func (b *bakeOffWorld) settled(first, second model.TaskStatus) (string, string) {
	b.t.Helper()
	ids := b.bakeOffs()[0].TaskIDs
	setTask(b.t, b.o, ids[0], first)
	setTask(b.t, b.o, ids[1], second)
	b.o.SyncBakeOffs(b.t.Context(), time.Now())
	b.o.SyncBakeOffs(b.t.Context(), time.Now().Add(time.Hour))
	if b.bakeOffs()[0].ReadyAt == nil {
		b.t.Fatal("the bake-off is not ready")
	}
	return ids[0], ids[1]
}

// The card says how many tasks start and on which subscriptions, accepting it
// starts exactly those, the thread hears once with a failed contender among
// them, and keeping one is a card on every level.
func TestBakeOffFromAThread(t *testing.T) {
	b := newBakeOffWorld(t)
	o, ctx := b.o, t.Context()
	thread := b.thread(model.AutonomyAsk)

	got := b.create(thread)
	if got.failed || got.State != model.ActionWaiting {
		t.Fatalf("create: %+v", got)
	}
	if n := len(tasksIn(t, o, b.repo.ID)); n != 0 {
		t.Fatalf("%d tasks before the card was accepted", n)
	}
	card := lastAction(t, o, chatOwner, thread)
	var in createBakeOffInput
	if err := json.Unmarshal(card.Input, &in); err != nil || len(in.Runs) != 2 ||
		in.Runs[0].Subscription == "" || in.Runs[0].Subscription == in.Runs[1].Subscription && in.Runs[0].Account != in.Runs[1].Account ||
		in.Runs[1].Account != b.w.work || !strings.Contains(in.Runs[1].Model, "opus") {
		t.Fatalf("the card shows %s, %v", card.Input, err)
	}
	if _, err := decide(t, o, chatOwner, thread, card.ID, "accept"); err != nil {
		t.Fatal(err)
	}
	list := b.bakeOffs()
	if len(list) != 1 || len(list[0].TaskIDs) != 2 || list[0].ID != bakeOffIDFor(card.ID) {
		t.Fatalf("bake-offs %+v", list)
	}
	done := lastAction(t, o, chatOwner, thread)
	if done.State != model.ActionDone || len(done.Tasks) != 2 {
		t.Fatalf("the action %+v", done)
	}
	if err := json.Unmarshal(done.Input, &in); err != nil || in.BakeOffID != list[0].ID {
		t.Fatalf("the card does not name the bake-off: %s", done.Input)
	}
	view, err := o.GetTaskFor(ctx, chatOwner, list[0].TaskIDs[1])
	if err != nil || view.StartedBy == nil || view.StartedBy.ThreadID != thread || view.AgentAccount != b.w.work || !strings.Contains(view.Context, chatTaskSection) {
		t.Fatalf("contender %+v, %v", view, err)
	}

	first, second := b.settled(model.TaskFailed, model.TaskReview)
	b.pass()
	auto := automatic(b.view(chatOwner, thread))
	if len(auto) != 1 {
		t.Fatalf("%d automatic turns", len(auto))
	}
	waitTurnSlots(t, o)
	part := newsPart(t, b.asked[len(b.asked)-1])
	for _, want := range []string{"every contender of the bake-off has finished", list[0].ID, `"status":"failed"`, `"status":"review"`, first, second} {
		if !strings.Contains(part, want) {
			t.Errorf("the news lacks %s: %s", want, part)
		}
	}
	b.pass(time.Hour)
	if n := len(automatic(b.view(chatOwner, thread))); n != 1 {
		t.Fatalf("told %d times", n)
	}

	read := b.call(thread, getBakeOffName, map[string]any{"bake_off_id": list[0].ID, "results": true})
	if read.failed || !strings.Contains(string(read.Data), `"status":"failed"`) || !strings.Contains(string(read.Data), `"state":"ready"`) {
		t.Fatalf("get_bake_off: %s", read.text)
	}

	for _, level := range []model.Autonomy{model.AutonomyManage, model.AutonomyAutopilot} {
		other := b.thread(level)
		got := b.call(other, keepBakeOffName, map[string]any{"bake_off_id": list[0].ID, "task_id": second, "reason": "It passes; the other failed."})
		if got.failed || got.State != model.ActionWaiting {
			t.Fatalf("keep on %s: %+v", level, got)
		}
	}
	got = b.call(thread, keepBakeOffName, map[string]any{"bake_off_id": list[0].ID, "task_id": second, "reason": "It passes; the other failed."})
	if got.failed || got.State != model.ActionWaiting {
		t.Fatalf("keep: %+v", got)
	}
	card = lastAction(t, o, chatOwner, thread)
	if card.Approval == "" || len(card.Tasks) != 2 {
		t.Fatalf("the keep card %+v", card)
	}

	// The contenders moved on: the card shows them again instead.
	setTask(t, o, first, model.TaskStopped)
	renewed, err := decide(t, o, chatOwner, thread, card.ID, "accept")
	if err != nil || renewed.State != model.ActionWaiting || renewed.Error == "" || b.bakeOffs()[0].Decision != nil {
		t.Fatalf("accept of an old card: %+v, %v", renewed, err)
	}
	kept, err := decide(t, o, chatOwner, thread, card.ID, "accept")
	if err != nil || kept.State != model.ActionDone {
		t.Fatalf("accept: %+v, %v", kept, err)
	}
	if now := b.bakeOffs()[0]; now.KeptTaskID != second || now.Decision == nil || now.Decision.Merged {
		t.Fatalf("decided %+v", now.BakeOff)
	}
	for _, task := range tasksIn(t, o, b.repo.ID) {
		if task.Status == model.TaskDone {
			t.Errorf("%s was marked done", task.ID)
		}
	}
}

// Accepting a card that merges brings the winner's commits into the project.
func TestBakeOffWinnerIsMerged(t *testing.T) {
	b := newBakeOffWorld(t)
	o := b.o
	thread := b.thread(model.AutonomyAutopilot)
	if got := b.create(thread); got.State != model.ActionDone {
		t.Fatalf("create: %+v", got)
	}
	id := b.bakeOffs()[0].ID
	winner := b.bakeOffs()[0].TaskIDs[0]
	// This world runs no queue: the winner gets the checkout and the run a
	// start would have left.
	dir := filepath.Join(t.TempDir(), "winner")
	base := must(worktree.HeadCommit(t.Context(), b.repo.Path))(t)
	gitRun(t, b.repo.Path, "worktree", "add", "-b", "bake/winner", dir)
	now := time.Now().UTC()
	if err := o.st.CreateRun(t.Context(), model.Run{ID: "run_winner", TaskID: winner, Attempt: 1, AgentKind: "claude", HerdrSession: "test",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now, EndedAt: &now,
		WorktreePath: dir, Branch: "bake/winner", BaseCommit: base}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixed.txt"), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=Test", "commit", "-m", "fix")
	b.settled(model.TaskReview, model.TaskReview)
	if got := b.call(thread, keepBakeOffName, map[string]any{"bake_off_id": id, "task_id": winner, "merge": true, "reason": "It passes."}); got.State != model.ActionWaiting {
		t.Fatalf("keep: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(b.repo.Path, "fixed.txt")); err == nil {
		t.Fatal("merged before the card was accepted")
	}
	card := lastAction(t, o, chatOwner, thread)
	kept, err := decide(t, o, chatOwner, thread, card.ID, "accept")
	if err != nil || kept.State != model.ActionDone {
		t.Fatalf("accept: %+v, %v", kept, err)
	}
	if _, err := os.Stat(filepath.Join(b.repo.Path, "fixed.txt")); err != nil {
		t.Fatalf("not merged: %v", err)
	}
	if now := b.bakeOffs()[0]; now.Decision == nil || !now.Decision.Merged || now.KeptTaskID != winner {
		t.Fatalf("decided %+v", now.BakeOff)
	}
}

// Rejecting the recommendation changes nothing, and neither does rejecting a
// bake-off.
func TestBakeOffChoiceRejected(t *testing.T) {
	b := newBakeOffWorld(t)
	o := b.o
	thread := b.thread(model.AutonomyManage)
	if got := b.create(thread); got.failed || got.State != model.ActionDone {
		t.Fatalf("create on Manage: %+v", got)
	}
	_, second := b.settled(model.TaskReview, model.TaskReview)
	before := tasksIn(t, o, b.repo.ID)
	if got := b.call(thread, keepBakeOffName, map[string]any{"bake_off_id": b.bakeOffs()[0].ID, "close": true, "reason": "Neither does it."}); got.State != model.ActionWaiting {
		t.Fatalf("close: %+v", got)
	}
	card := lastAction(t, o, chatOwner, thread)
	rejected, err := decide(t, o, chatOwner, thread, card.ID, "reject")
	if err != nil || rejected.State != model.ActionRejected {
		t.Fatalf("reject: %+v, %v", rejected, err)
	}
	after := tasksIn(t, o, b.repo.ID)
	if b.bakeOffs()[0].Decision != nil || !slices.EqualFunc(before, after, func(a, c model.Task) bool { return a.ID == c.ID && a.Status == c.Status }) {
		t.Fatalf("a rejected choice changed something: %+v", after)
	}

	for name, in := range map[string]map[string]any{
		"no reason":   {"task_id": second},
		"nothing":     {"reason": "x"},
		"not one":     {"task_id": "tsk_none", "reason": "x"},
		"close+merge": {"close": true, "merge": true, "reason": "x"},
	} {
		in["bake_off_id"] = b.bakeOffs()[0].ID
		if got := b.call(thread, keepBakeOffName, in); !got.failed {
			t.Errorf("%s: %s", name, got.text)
		}
	}

	ask := b.thread(model.AutonomyAsk)
	b.create(ask, map[string]any{"model": "opus"}, map[string]any{"model": "haiku"})
	if _, err := decide(t, o, chatOwner, ask, lastAction(t, o, chatOwner, ask).ID, "reject"); err != nil {
		t.Fatal(err)
	}
	if n := len(b.bakeOffs()); n != 1 {
		t.Fatalf("%d bake-offs", n)
	}
}

// The agent's limits count every contender, and hold for the whole bake-off.
func TestBakeOffAtALimit(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits model.AgentLimits
		want   string
	}{
		{"open", model.AgentLimits{TasksBeforeAsking: new(1), TasksPerDay: new(100)}, model.ApprovalManyTasks},
		{"in a day", model.AgentLimits{TasksBeforeAsking: new(50), TasksPerDay: new(1)}, model.ApprovalTasksToday},
		{"kept free", model.AgentLimits{TasksBeforeAsking: new(50), TasksPerDay: new(100), KeptFreePercent: new(90)}, model.ApprovalKeptFree},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBakeOffWorld(t)
			b.w.usage.set(claudeUsage("default", sessionAt(50)), claudeUsage(b.w.work, sessionAt(50)))
			thread := b.thread(model.AutonomyAutopilot)
			setLimits(t, b.o, chatOwner, thread, c.limits)
			got := b.create(thread)
			if got.failed || got.State != model.ActionWaiting || lastAction(t, b.o, chatOwner, thread).Limit != c.want {
				t.Fatalf("create: %+v", got)
			}
			if n := len(tasksIn(t, b.o, b.repo.ID)); n != 0 {
				t.Fatalf("%d tasks", n)
			}
			card := lastAction(t, b.o, chatOwner, thread)
			if got, err := decide(t, b.o, chatOwner, thread, card.ID, "accept"); err != nil || got.State != model.ActionDone {
				t.Fatalf("accept: %+v, %v", got, err)
			}
			if n := len(tasksIn(t, b.o, b.repo.ID)); n != 2 {
				t.Fatalf("%d tasks", n)
			}
		})
	}
}

// Its contenders count as tasks the agent has open and started today.
func TestBakeOffContendersCountAsTheAgentsTasks(t *testing.T) {
	b := newBakeOffWorld(t)
	thread := b.thread(model.AutonomyAutopilot)
	agent := setLimits(t, b.o, chatOwner, thread, model.AgentLimits{TasksBeforeAsking: new(3), TasksPerDay: new(100)})
	if got := b.create(thread); got.State != model.ActionDone {
		t.Fatalf("create: %+v", got)
	}
	if open := must(b.o.st.OpenAgentTasks(t.Context(), chatOwner, agent, ""))(t); open != 2 {
		t.Fatalf("%d open", open)
	}
	if started, _, err := b.o.agentToday(t.Context(), chatOwner, agent); err != nil || started != 2 {
		t.Fatalf("%d started, %v", started, err)
	}
	got := b.create(thread, map[string]any{"model": "opus"}, map[string]any{"model": "haiku"})
	if got.failed || got.State != model.ActionWaiting {
		t.Fatalf("a second one: %+v", got)
	}
}

func TestCreateBakeOffRefusals(t *testing.T) {
	b := newBakeOffWorld(t)
	thread := b.thread(model.AutonomyAutopilot)
	for name, contenders := range map[string][]map[string]any{
		"one":           {{"model": "opus"}},
		"the same":      {{"model": "opus"}, {"model": "opus"}},
		"unknown model": {{"model": "opus"}, {"model": "nothing-9"}},
		"unknown plan":  {{"model": "opus"}, {"subscription": "Home"}},
	} {
		if got := b.create(thread, contenders...); !got.failed {
			t.Errorf("%s: %s", name, got.text)
		}
	}
	// The same model on two subscriptions, when the person named both.
	two := b.thread(model.AutonomyAsk)
	if got := b.create(two, map[string]any{"model": "opus", "subscription": "work"}, map[string]any{"model": "opus", "subscription": "default"}); got.failed {
		t.Errorf("two subscriptions: %s", got.text)
	}
	// What the agent says it runs on is not taken.
	got := b.call(thread, createBakeOffName, map[string]any{"project_id": b.repo.ID, "title": "x", "brief": "y", "difficulty": "normal", "reason": "z",
		"contenders": []map[string]any{{"model": "opus"}, {"model": "haiku"}},
		"runs":       []map[string]any{{"agent_kind": "claude", "agent_model": "made-up"}}})
	if got.State != model.ActionDone {
		t.Fatalf("runs of the agent's own: %s", got.text)
	}
	for _, task := range tasksIn(t, b.o, b.repo.ID) {
		if task.AgentModel == "made-up" {
			t.Errorf("task %+v", task)
		}
	}
	if n := len(b.bakeOffs()); n != 1 {
		t.Fatalf("%d bake-offs", n)
	}
}

// Contenders take the names people use, as a start does: the card shows the
// exact version of each, and its task records it.
func TestBakeOffContendersByPlainModelNames(t *testing.T) {
	b := newBakeOffWorld(t)
	thread := b.thread(model.AutonomyAsk)
	if got := b.create(thread, map[string]any{"model": "Claude Opus"}, map[string]any{"model": "claude-opus-5-5"}); got.failed || got.State != model.ActionWaiting {
		t.Fatalf("create: %+v", got)
	}
	card := lastAction(t, b.o, chatOwner, thread)
	var in createBakeOffInput
	if err := json.Unmarshal(card.Input, &in); err != nil || len(in.Runs) != 2 || len(in.Contenders) != 2 ||
		in.Contenders[0].Model != "Opus 5.6" || in.Runs[0].Model != "claude-opus-5-6" || in.Runs[1].Model != "claude-opus-5-5" {
		t.Fatalf("the card shows %s, %v", card.Input, err)
	}
	if _, err := decide(t, b.o, chatOwner, thread, card.ID, "accept"); err != nil {
		t.Fatal(err)
	}
	var models []string
	for _, task := range tasksIn(t, b.o, b.repo.ID) {
		models = append(models, task.AgentModel)
	}
	slices.Sort(models)
	if !slices.Equal(models, []string{"claude-opus-5-5", "claude-opus-5-6"}) {
		t.Fatalf("tasks run %v", models)
	}
}
