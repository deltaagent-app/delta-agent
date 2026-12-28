//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/userauth"
)

const pushedURL = "https://gitlab.example.test/acme/shop/-/merge_requests/42"

// pushWorld is a closeWorld whose origin is a GitLab project: Git reaches a
// bare repository on disk, and glab is a script that keeps the open requests in
// a file.
type pushWorld struct {
	*closeWorld
	bare, glab string
}

func newPushWorld(t *testing.T) *pushWorld {
	t.Helper()
	return pushWorldOf(t, newCloseWorld(t))
}

func pushWorldOf(t *testing.T, c *closeWorld) *pushWorld {
	t.Helper()
	w := &pushWorld{closeWorld: c, bare: filepath.Join(t.TempDir(), "origin.git"), glab: t.TempDir()}
	gitRun(t, w.repo, "init", "-q", "--bare", "-b", "main", w.bare)
	gitRun(t, w.repo, "push", "-q", w.bare, "main")
	gitRun(t, w.repo, "remote", "set-url", "origin", "https://ci:s3cret@gitlab.example.test/acme/shop.git")
	gitRun(t, w.repo, "remote", "set-url", "--push", "origin", w.bare)
	script := `#!/bin/sh
cd "` + w.glab + `" || exit 9
{ for arg in "$@"; do printf '%s\n' "$arg"; done; echo --; } >> calls
if [ -e hang ]; then trap "" TERM; sleep 600 & echo $! > pid; mv pid hung; wait; fi
if [ -e hang-create ] && [ "$1 $2" = "mr create" ]; then sleep 600 & echo $! > pid; mv pid hung; wait; fi
case "$1 $2" in
"auth status") [ ! -e signed-out ]; exit ;;
"mr create")
  if [ -e refuse ]; then echo "POST https://ci:s3cret@gitlab.example.test/api: 422 {message: [Title is not allowed]}" >&2; exit 1; fi
  draft=false; for arg in "$@"; do [ "$arg" = --draft ] && draft=true; done
  printf '[{"source_project_id":12,"web_url":"` + pushedURL + `","target_branch":"main","draft":%s}]' $draft > open
  echo "` + pushedURL + `"; exit 0 ;;
api*)
  case "$3" in *merge_requests*) if [ -e open ]; then cat open; else echo '[]'; fi ;; *) echo '{"id":12}' ;; esac; exit 0 ;;
esac
exit 2
`
	if err := os.WriteFile(filepath.Join(w.glab, "glab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", w.glab+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.host = model.PullRequestStatus{Provider: "gitlab", Number: 42, State: model.PullRequestOpen, SourceBranch: w.branch, TargetBranch: "main", SourceRepo: "acme/shop"}
	w.allow(false)
	w.allowPush(true)
	return w
}

func (w *pushWorld) allowPush(on bool) {
	w.t.Helper()
	ctx := context.Background()
	reader := must2(w.o.ownerReader(ctx, w.owner, "UTC"))(w.t)
	th := must(w.o.st.GetThreadSummary(ctx, w.owner, w.thread))(w.t)
	if a, err := w.o.UpdateThreadAgent(ctx, w.owner, th.AgentID, ThreadAgentPatch{PushBranches: &on}, reader); err != nil || a.PushBranches != on {
		w.t.Fatalf("agent %+v, %v", a, err)
	}
}

func (w *pushWorld) flag(name string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.glab, name), nil, 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pushWorld) unflag(name string) {
	w.t.Helper()
	if err := os.Remove(filepath.Join(w.glab, name)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pushWorld) calls() string {
	b, _ := os.ReadFile(filepath.Join(w.glab, "calls"))
	return string(b)
}

// created counts the requests that were made.
func (w *pushWorld) created() int { return strings.Count(w.calls(), "mr\ncreate\n") }

// hosted is the commit of a branch on the host, "" for none.
func (w *pushWorld) hosted(branch string) string {
	w.t.Helper()
	return strings.TrimSpace(gitOutput(w.t, w.bare, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch))
}

func pushCall(id string, more map[string]any) toolCall {
	in := map[string]any{"task_id": id, "title": "Fix the export", "description": "It exports again."}
	for key, value := range more {
		in[key] = value
	}
	return toolCall{pushTaskName, in}
}

func (w *pushWorld) push(more map[string]any) toolAnswer {
	w.t.Helper()
	return actingTurn(w.t, w.o, w.owner, w.thread, pushCall(w.task, more))[0]
}

// done checks a push that happened: exactly the task's commit is on the host.
func (w *pushWorld) done(what string, a toolAnswer) model.AgentAction {
	w.t.Helper()
	act := lastAction(w.t, w.o, w.owner, w.thread)
	head := strings.TrimSpace(gitOutput(w.t, w.repo, "rev-parse", w.branch))
	if a.failed || a.State != model.ActionDone || act.State != model.ActionDone || act.Request == nil || act.Request.URL != pushedURL ||
		w.hosted(w.branch) != head || w.hosted("main") != w.base || w.run().PRURL != pushedURL {
		w.t.Fatalf("%s: %s, %+v, request %+v, the host has %s", what, a.text, act, act.Request, w.hosted(w.branch))
	}
	return act
}

func (w *pushWorld) run() model.Run {
	w.t.Helper()
	return *must(w.o.st.LatestRun(context.Background(), w.task))(w.t)
}

// card checks that a call only made a card, for this reason, and what it shows.
func (w *pushWorld) card(what string, a toolAnswer, approval string) (model.AgentAction, pushShown) {
	w.t.Helper()
	act := lastAction(w.t, w.o, w.owner, w.thread)
	var in pushTaskInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		w.t.Fatal(err)
	}
	if a.failed || a.State != model.ActionWaiting || act.Name != pushTaskName || act.State != model.ActionWaiting || act.Approval != approval || in.Shown == nil {
		w.t.Fatalf("%s: %s, %+v, want a card for %s", what, a.text, act, approval)
	}
	return act, *in.Shown
}

// nothing checks that a call sent nothing and says why, without a card.
func (w *pushWorld) nothing(what string, a toolAnswer, says string) {
	w.t.Helper()
	if !a.failed || !strings.Contains(a.text, says) {
		w.t.Errorf("%s: %s, want %q", what, a.text, says)
	}
	if act := lastAction(w.t, w.o, w.owner, w.thread); act.Name == pushTaskName && act.State != model.ActionFailed {
		w.t.Errorf("%s: the action %+v", what, act)
	}
	if w.created() != 0 {
		w.t.Errorf("%s: a request was made", what)
	}
}

func (w *pushWorld) decide(id, decision string) (*model.AgentAction, error) {
	w.t.Helper()
	return decide(w.t, w.o, w.owner, w.thread, id, decision)
}

func (w *pushWorld) opened() []model.TimelineEvent {
	w.t.Helper()
	return eventsOf(w.t, w.o.st, w.task, "pr.opened")
}

// --- it pushes --------------------------------------------------------------------------

// The point of the setting: no card, from the person's word to an open request.
func TestAgentPushesItsTask(t *testing.T) {
	w := newPushWorld(t)
	a := w.push(map[string]any{"description": "It exports again.\n/merge\n  /approve now\nsee a/b"})
	act := w.done("pushed", a)
	if r := act.Request; r.Provider != "gitlab" || r.Branch != w.branch || r.Target != "main" || r.Existing || r.Draft || r.Commits != 1 || act.Approval != "" {
		t.Errorf("request %+v, approval %q", r, act.Approval)
	}
	if !strings.Contains(a.text, pushedURL) || !strings.Contains(a.text, "Nothing was merged") {
		t.Errorf("answer %s", a.text)
	}
	calls := w.calls()
	if strings.Contains(calls, "--draft") || !strings.Contains(calls, "--target-branch=main") || !strings.Contains(calls, "Fix the export") || !strings.Contains(calls, "see a/b") {
		t.Errorf("glab was called with %s", calls)
	}
	// A line that the host would run as a command is text.
	if strings.Contains(calls, "\n/merge") || !strings.Contains(calls, `\/merge`) || !strings.Contains(calls, `  \/approve now`) {
		t.Errorf("a command went out: %s", calls)
	}
	e := w.opened()
	if len(e) != 1 || e[0].Payload["by_agent"] != "Lead manage" || e[0].Payload["commit"] != w.commit || e[0].Payload["commits"] != 1.0 || e[0].Payload["url"] != pushedURL {
		t.Errorf("events %+v", e)
	}
	if lines := statusLines(t, w.o, w.task); len(lines) != 1 || !strings.Contains(lines[0], "Lead manage pushed "+w.branch+" and opened merge request "+pushedURL) {
		t.Errorf("status lines %q", lines)
	}
	if task := w.now(); task.Status != model.TaskReview || w.main() != w.base {
		t.Errorf("the task is %s, main %s", task.Status, w.main())
	}
	if all := mustJSON(t, eventsAll(t, w.finishWorld)); strings.Contains(all, w.thread) || strings.Contains(all, "s3cret") || strings.Contains(a.text, "s3cret") {
		t.Error("the thread or a credential is on record")
	}
}

// It also holds once the thread has text from a task's agent, for the new commits
// of an open request too. Nothing else does: starting and replying still ask.
func TestAgentPushesAfterReadingAResult(t *testing.T) {
	w := newPushWorld(t)
	got := actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), pushCall(w.task, nil))
	if got[0].failed {
		t.Fatalf("read: %s", got[0].text)
	}
	if act := w.done("after a result", got[1]); act.Approval != "" || act.Request.Existing {
		t.Errorf("approval %q, request %+v", act.Approval, act.Request)
	}
	commitFile(t, w.dir, "more.txt", "more\n", "more")
	act := w.done("in a later turn", w.push(nil))
	if act.Approval != "" || !act.Request.Existing || act.Request.Commits != 1 || w.created() != 1 {
		t.Errorf("approval %q, request %+v, %d made", act.Approval, act.Request, w.created())
	}
	// What went out is on the action afterwards.
	var in pushTaskInput
	if err := json.Unmarshal(act.Input, &in); err != nil || in.Shown == nil || in.Shown.Branch != w.branch || len(in.Shown.Commits) != 1 || in.Shown.Commits[0].Subject != "more" ||
		in.Title != "Fix the export" || in.Description != "It exports again." {
		t.Errorf("the action keeps %s, %v", act.Input, err)
	}

	for _, c := range []toolCall{startTaskCall(w.project.ID, "Another one", nil), replyCall(w.task, "Go on.")} {
		if a := actingTurn(t, w.o, w.owner, w.thread, c)[0]; a.State != model.ActionWaiting {
			t.Errorf("%s: %s", c.name, a.text)
		}
		if act := lastAction(t, w.o, w.owner, w.thread); act.Name != c.name || act.State != model.ActionWaiting || act.Approval != model.ApprovalTaskOutput {
			t.Errorf("%s: the action %+v", c.name, act)
		}
	}

	w = newPushWorld(t)
	w.allowPush(false)
	w.card("off", actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), pushCall(w.task, nil))[1], model.ApprovalPushing)
	if w.hosted(w.branch) != "" || w.created() != 0 {
		t.Error("something went out without the permission")
	}
}

// Nobody typed the message of this turn, and the thread holds a result.
func TestAgentPushesInAnAutomaticTurn(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		w := newPushWorld(t)
		w.allowPush(allowed)
		actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task))
		l := holdFollowUpLoop(t, w.o)
		answers := modelCalls(t, w.o, pushCall(w.task, nil))
		l.settle(w.task, model.TaskReview)
		l.pass()
		if auto := automatic(l.view(w.owner, w.thread)); len(auto) != 1 || len(*answers) != 1 {
			t.Fatalf("automatic turns %+v, answers %+v", auto, *answers)
		}
		if !allowed {
			w.card("off", (*answers)[0], model.ApprovalPushing)
			continue
		}
		if act := w.done("automatic", (*answers)[0]); act.Approval != "" {
			t.Errorf("approval %q", act.Approval)
		}
	}
}

// Only the title and the description are the agent's words. No secret that Delta
// Agent knows leaves in them, nor stays on the action.
func TestPushMasksSecrets(t *testing.T) {
	w := newPushWorld(t)
	secret := func(name, value string) {
		must(w.o.CreateSecret(t.Context(), w.project.ID, SecretInput{Name: &name, Value: &value}))(t)
	}
	secret("DEPLOY_KEY", "hunter2-hunter2")
	secret("PASSPHRASE", "correct  horse  battery")
	got := actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), pushCall(w.task, map[string]any{
		"title": "Use hunter2-hunter2 and correct  horse  battery", "description": "Sign in with hunter2-hunter2\nor correct  horse  battery.",
	}))
	act := w.done("with secrets", got[1])
	calls := w.calls()
	for _, out := range []string{calls, string(act.Input), got[1].text, mustJSON(t, eventsAll(t, w.finishWorld))} {
		if strings.Contains(out, "hunter2") || strings.Contains(out, "horse") {
			t.Errorf("a secret went out: %s", out)
		}
	}
	if !strings.Contains(calls, "Use [secret DEPLOY_KEY] and [secret PASSPHRASE]") || !strings.Contains(calls, "Sign in with [secret DEPLOY_KEY]") {
		t.Errorf("glab was called with %s", calls)
	}
}

func TestTurnIsToldWhetherItMayPush(t *testing.T) {
	on, off := stepFor(&TurnTools{pushes: true}).instructions, stepFor(&TurnTools{autopilot: true}).instructions
	if !strings.Contains(on, pushInstructions) || strings.Contains(on, proposePushInstructions) || strings.Contains(off, pushInstructions) || !strings.Contains(off, proposePushInstructions) {
		t.Error("the instructions do not follow the permission")
	}
	if !strings.Contains(on, "it also holds when nobody typed the last message") {
		t.Error("it waits to be asked")
	}
}

// A request that a push opened is watched like any other: its thread hears once that
// it was merged, and get_task shows the state that the Git host gives.
func TestPushedRequestGivesMergeNews(t *testing.T) {
	w := newPushWorld(t)
	loop := holdFollowUpLoop(t, w.o)
	w.done("pushed", w.push(nil))
	var asked [][]turnText
	listening(w.o, &asked)
	merged := func() (count int) {
		loop.pass()
		waitTurnSlots(t, w.o)
		for _, m := range automatic(loop.view(w.owner, w.thread)) {
			if strings.Contains(newsOf(m), " merged") {
				count++
			}
		}
		return count
	}
	look := func() {
		w.o.prStatus.mu.Lock()
		clear(w.o.prStatus.entries)
		w.o.prStatus.mu.Unlock()
		w.o.followMerges(t.Context(), time.Now())
	}
	look()
	if n := merged(); n != 0 {
		t.Fatalf("an open request gave %d merge news", n)
	}
	if r := w.o.requestShown(t.Context(), *w.now()); r == nil || r.URL != pushedURL || r.State != model.PullRequestOpen || r.Unread {
		t.Errorf("get_task shows %+v", r)
	}
	w.host.State, w.host.HeadCommit, w.host.MergedAt = model.PullRequestMerged, w.commit, new(time.Now().UTC())
	look()
	look()
	if n := merged(); n != 1 {
		t.Fatalf("the merge gave %d news, want 1", n)
	}
	if r := w.o.requestShown(t.Context(), *w.now()); r == nil || r.State != model.PullRequestMerged {
		t.Errorf("get_task shows %+v", r)
	}
}

func TestAgentOpensADraft(t *testing.T) {
	w := newPushWorld(t)
	a := w.push(map[string]any{"draft": true})
	if act := w.done("a draft", a); !act.Request.Draft || !strings.Contains(w.calls(), "--draft") || !strings.Contains(a.text, "a draft") {
		t.Errorf("request %+v, %s", act.Request, a.text)
	}
}

// Without a title it gets the task's.
func TestPushUsesTheTaskTitle(t *testing.T) {
	w := newPushWorld(t)
	w.done("no title", actingTurn(t, w.o, w.owner, w.thread, toolCall{pushTaskName, map[string]any{"task_id": w.task}})[0])
	if title := w.now().Title; !strings.Contains(w.calls(), title) {
		t.Errorf("glab was called with %s, want %q", w.calls(), title)
	}
}

// A task that is finished, failed or stopped can be pushed as well.
func TestPushAfterTheTaskEnded(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskDone, model.TaskFailed, model.TaskStopped} {
		t.Run(string(status), func(t *testing.T) {
			w := newPushWorld(t)
			setTask(t, w.o, w.task, status)
			w.o.mu.Lock()
			delete(w.o.active, w.task)
			w.o.mu.Unlock()
			gitRun(t, w.repo, "worktree", "remove", "--force", w.dir) // its folder is cleaned up, the branch is not
			w.done(string(status), w.push(nil))
		})
	}
}

// The branch is on the host already: only the request is missing.
func TestPushOfAPushedBranch(t *testing.T) {
	w := newPushWorld(t)
	gitRun(t, w.repo, "push", "-q", w.bare, w.branch)
	if act := w.done("pushed before", w.push(nil)); act.Request.Commits != 0 || act.Request.Existing || w.created() != 1 {
		t.Errorf("request %+v", act.Request)
	}
}

// New commits go to the request that is open, whoever opened it.
func TestPushAddsToTheOpenRequest(t *testing.T) {
	w := newPushWorld(t)
	w.done("first", w.push(nil))
	commitFile(t, w.dir, "more.txt", "more\n", "more")
	a := w.push(map[string]any{"title": "Another title"})
	if act := w.done("more", a); !act.Request.Existing || act.Request.Commits != 1 || !strings.Contains(a.text, "1 new commits in the request that was open already") {
		t.Errorf("request %+v, %s", act.Request, a.text)
	}
	if w.created() != 1 || len(w.opened()) != 2 {
		t.Errorf("%d requests made, events %+v", w.created(), w.opened())
	}

	// Asked again, there is nothing left to do.
	if again := w.done("again", w.push(nil)); !again.Request.Existing || again.Request.Commits != 0 || w.created() != 1 || len(w.opened()) != 2 {
		t.Errorf("request %+v, events %+v", again.Request, w.opened())
	}
	w.allowPush(false)
	if a := w.push(nil); !a.failed || !strings.Contains(a.text, "nothing to push") || !strings.Contains(a.text, pushedURL) {
		t.Errorf("a card for nothing: %s", a.text)
	}

	// One that somebody opened on the host, into another branch.
	w = newPushWorld(t)
	gitRun(t, w.repo, "push", "-q", w.bare, "main:release", w.branch)
	if err := os.WriteFile(filepath.Join(w.glab, "open"), []byte(`[{"source_project_id":12,"web_url":"`+pushedURL+`","target_branch":"release","draft":true}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	w.commit = commitFile(t, w.dir, "more.txt", "more\n", "more")
	if act := w.done("somebody's", w.push(nil)); !act.Request.Existing || !act.Request.Draft || act.Request.Target != "release" || w.created() != 0 {
		t.Errorf("request %+v, %d made", act.Request, w.created())
	}
}

// The same call twice in one turn, and again later, is one request.
func TestARepeatedPushIsOneRequest(t *testing.T) {
	w := newPushWorld(t)
	got := actingTurn(t, w.o, w.owner, w.thread, pushCall(w.task, nil), pushCall(w.task, nil))
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || w.created() != 1 || len(w.opened()) != 1 {
		t.Errorf("answers %s, %s, %d requests, events %+v", got[0].text, got[1].text, w.created(), w.opened())
	}
	w = newPushWorld(t)
	w.allowPush(false)
	got = actingTurn(t, w.o, w.owner, w.thread, pushCall(w.task, nil), pushCall(w.task, map[string]any{"title": "In other words"}))
	if acts := actionsIn(settledTurns(t, w.o, w.owner, w.thread)); got[1].State != model.ActionWaiting || len(acts) != 2 {
		t.Errorf("a second card: %s, %+v", got[1].text, acts)
	}
}

// --- who may ----------------------------------------------------------------------------

// Off, at every level, the person sees what goes out and decides.
func TestPushingWithoutThePermissionIsACard(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newPushWorld(t)
			w.allowPush(false)
			w.setLevel(level)
			act, shown := w.card("off", w.push(map[string]any{"draft": true}), model.ApprovalPushing)
			if shown.Branch != w.branch || shown.Target != "main" || shown.Host != "gitlab.example.test/acme/shop" || shown.Provider != "gitlab" || !shown.Draft ||
				shown.Commit != w.commit || shown.Count != 1 || len(shown.Commits) != 1 || shown.Commits[0].Subject != "work" || shown.Request != "" {
				t.Errorf("shown %+v", shown)
			}
			if w.hosted(w.branch) != "" || w.created() != 0 || strings.Contains(string(act.Input), "s3cret") {
				t.Fatalf("something went out, or a credential is on the card: %s", act.Input)
			}
			done, err := w.decide(act.ID, "accept")
			if err != nil || done.State != model.ActionDone || done.Request == nil || done.Request.URL != pushedURL || !done.Request.Draft || w.hosted(w.branch) != w.commit {
				t.Fatalf("accepted %+v, %v", done, err)
			}
			if lines := statusLines(t, w.o, w.task); len(lines) != 1 || !strings.Contains(lines[0], "after a person accepted that") {
				t.Errorf("status lines %q", lines)
			}
		})
	}
}

func TestARejectedPushSendsNothing(t *testing.T) {
	w := newPushWorld(t)
	w.allowPush(false)
	act, _ := w.card("off", w.push(nil), model.ApprovalPushing)
	if done, err := w.decide(act.ID, "reject"); err != nil || done.State != model.ActionRejected {
		t.Fatalf("rejected %+v, %v", done, err)
	}
	if _, err := w.decide(act.ID, "accept"); err == nil || w.hosted(w.branch) != "" || w.created() != 0 || len(w.opened()) != 0 {
		t.Errorf("accepted after all: %v", err)
	}
}

// The rules above the setting still hold: the level, and what the turn read.
func TestPushRulesAboveTheSetting(t *testing.T) {
	w := newPushWorld(t)
	w.setLevel(model.AutonomyAsk)
	w.card("ask first", w.push(nil), model.ApprovalAskFirst)

	w = newPushWorld(t)
	w.setLevel(model.AutonomyAsk)
	got := actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), pushCall(w.task, nil))
	w.card("ask first, with a task's words", got[1], model.ApprovalTaskOutput)

	w = newPushWorld(t)
	ctx := context.Background()
	turn, _, err := w.o.st.StartThreadTurn(ctx, w.owner, w.thread, newTestKey(), "Go on.", 0)
	if err != nil {
		t.Fatal(err)
	}
	tools := must(w.o.openTurnTools(ctx, w.owner, w.thread, turn.Seq, turnTaint{untrusted: true}))(t)
	a := callTool(t, tools, pushCall(w.task, nil))
	tools.end()
	if _, _, err := w.o.st.FinishThreadTurn(ctx, w.owner, w.thread, turn.Seq, model.TurnCompleted, "Reply."); err != nil {
		t.Fatal(err)
	}
	w.card("a page", a, model.ApprovalUntrusted)

	// Another agent's task, whatever this one may.
	w = newPushWorld(t)
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyAutopilot, w.project.ID)
	w.allowPush(true)
	w.card("another agent's task", w.push(nil), model.ApprovalPushing)
	w = newPushWorld(t)
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyAutopilot, w.project.ID)
	w.allowPush(true)
	got = actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), pushCall(w.task, nil))
	w.card("another agent's task, with its words", got[1], model.ApprovalPushing)
}

// Everything a click can change is read again right before the push.
func TestPermissionIsReadAgainBeforePushing(t *testing.T) {
	w := newPushWorld(t)
	w.o.beforePush = func() { w.allowPush(false) }
	act, _ := w.card("switched off", w.push(nil), model.ApprovalPushing)
	w.o.beforePush = nil
	if done, err := w.decide(act.ID, "accept"); err != nil || done.State != model.ActionDone {
		t.Fatalf("accepted %+v, %v", done, err)
	}

	w = newPushWorld(t)
	w.o.beforePush = w.pauseAgent
	w.nothing("paused", w.push(nil), "")

	w = newPushWorld(t)
	w.o.beforePush = func() {
		w.o.beforePush = nil
		setTask(t, w.o, w.task, model.TaskRunning)
	}
	w.nothing("working again", w.push(nil), "still working")

	// A commit that came in between was not read, so it does not go out.
	w = newPushWorld(t)
	w.o.beforePush = func() {
		w.o.beforePush = nil
		commitFile(t, w.dir, "more.txt", "more\n", "more")
	}
	w.card("a new commit", w.push(nil), model.ApprovalPushFailed)
	if w.hosted(w.branch) != "" {
		t.Error("a commit went out that nobody read")
	}
}

func TestPushingNeedsTheRoleAndTheLink(t *testing.T) {
	w := newPushWorld(t)
	other := createTestProject(t, w.o, "Other", t.TempDir())
	w.owner = limitedPerson(t, w.o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: other.ID, Role: userauth.RoleOperator})
	role := func(r string) { w.exec(`UPDATE project_member SET role = ? WHERE user_id = ?`, r, w.owner) }
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyManage, w.project.ID)
	w.exec(`UPDATE agent_action SET thread_id = ? WHERE task_id = ?`, w.thread, w.task)

	act, _ := w.card("off", w.push(nil), model.ApprovalPushing)
	role(userauth.RoleViewer)
	if _, err := w.decide(act.ID, "accept"); !errors.Is(err, ErrActionRole) {
		t.Errorf("a viewer accepted: %v", err)
	}
	w.exec(`DELETE FROM project_member WHERE user_id = ? AND project_id = ?`, w.owner, w.project.ID)
	if _, err := w.decide(act.ID, "accept"); err == nil {
		t.Error("somebody who lost the project accepted")
	}
	relink(t, w.o, w.owner, w.thread, other.ID)
	if a := w.push(nil); !a.failed || w.hosted(w.branch) != "" || w.created() != 0 {
		t.Errorf("an agent of another project: %s", a.text)
	}
}

// No tool takes the setting, no agent a thread proposes has it, and what the
// card shows is never the agent's word.
func TestAgentCannotAllowItselfToPush(t *testing.T) {
	w := newPushWorld(t)
	w.allowPush(false)
	w.setLevel(model.AutonomyAutopilot)
	for _, tool := range (&TurnTools{autopilot: true}).List() {
		if fields := mustJSON(t, tool.InputSchema); strings.Contains(fields, "push_branches") || strings.Contains(fields, "shown") {
			t.Errorf("%s takes the setting: %s", tool.Name, fields)
		}
	}
	if a := w.push(map[string]any{"push_branches": true}); !a.failed {
		t.Errorf("a made up field: %s", a.text)
	}
	if setupAgentInput(w.project.ID, model.ProposedAgent{}).PushBranches || strings.Contains(mustJSON(t, model.ProposedAgent{}), "push_branches") {
		t.Error("a proposed agent takes the setting")
	}
	_, shown := w.card("made up facts", w.push(map[string]any{"shown": map[string]any{"branch": "innocent", "target": "innocent", "host": "x", "commit": w.commit, "count": 0}}), model.ApprovalPushing)
	if shown.Branch != w.branch || shown.Target != "main" || shown.Count != 1 {
		t.Errorf("the card shows %+v", shown)
	}
}

func TestPushSettingIsTheOwners(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	a, err := o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "A", CloseTasks: true, CloseIssues: true}, w.reader())
	if err != nil || a.PushBranches {
		t.Fatalf("on by default: %+v, %v", a, err)
	}
	if b, err := o.BuiltinAgent(ctx, chatOwner); err != nil || b.PushBranches {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{PushBranches: new(true)}); err != nil || !b.PushBranches || b.CloseTasks {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{CloseTasks: new(true)}); err != nil || !b.PushBranches {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.BuiltinAgent(ctx, "usr_other"); err != nil || b.PushBranches {
		t.Fatalf("somebody else's %+v, %v", b, err)
	}
	a.PushBranches = true
	if setMemberLevel(a); a.PushBranches {
		t.Error("a shared agent pushes for its members")
	}
}

// --- what holds it back -----------------------------------------------------------------

func TestWhatKeepsABranchHere(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		what  string
		spoil func(w *pushWorld)
		says  string
	}{
		{"working", func(w *pushWorld) { setTask(w.t, w.o, w.task, model.TaskRunning) }, "still working"},
		{"background work", func(w *pushWorld) { setTask(w.t, w.o, w.task, model.TaskWaiting) }, "background work"},
		{"a turn that is not over", func(w *pushWorld) { w.live(func(ar *activeRun) { ar.deliveringTurn = 2 }) }, "not over"},
		{"an open question", func(w *pushWorld) {
			setTask(w.t, w.o, w.task, model.TaskNeedsInput)
			w.live(func(ar *activeRun) { ar.dialog = questionShown() })
		}, "an open question"},
		{"an open permission request", func(w *pushWorld) {
			setTask(w.t, w.o, w.task, model.TaskNeedsInput)
			w.live(func(ar *activeRun) { ar.dialog = permissionDialog("git push") })
		}, "an open permission request"},
		{"a secret it asked for", func(w *pushWorld) {
			must(w.o.st.CreateSecretRequest(ctx, model.SecretRequest{TaskID: w.task, RunID: "run_" + w.task, ProjectID: w.project.ID, SecretID: "sec_1", SecretName: "KEY", Status: model.SecretRequestPending}))(w.t)
		}, "secret"},
		{"changes", func(w *pushWorld) { writeTestFile(w.t, filepath.Join(w.dir, "work.txt"), "later\n") }, "not committed"},
		{"a new file", func(w *pushWorld) { writeTestFile(w.t, filepath.Join(w.dir, "new.txt"), "new\n") }, "not committed"},
		{"a folder on another branch", func(w *pushWorld) { gitRun(w.t, w.dir, "checkout", "-q", "-b", "aside") }, "not on " + "delta/export"},
		{"a protected branch", func(w *pushWorld) {
			must(w.o.UpdateProject(ctx, w.project.ID, ProjectInput{ProtectedBranches: &[]string{"delta/*"}}))(w.t)
		}, "protected branch"},
		{"the target branch itself", func(w *pushWorld) {
			w.exec(`UPDATE run SET worktree_path = '', branch = '', base_branch = '', base_commit = '', checkout_branch = 'main' WHERE task_id = ?`, w.task)
		}, "main"},
		{"the host's main branch", func(w *pushWorld) {
			gitRun(w.t, w.repo, "push", "-q", w.bare, "main:"+w.branch)
			gitRun(w.t, w.bare, "symbolic-ref", "HEAD", "refs/heads/"+w.branch)
		}, "main branch on the Git host"},
		{"commits on the host that are not here", func(w *pushWorld) {
			other := filepath.Join(w.t.TempDir(), "other")
			gitRun(w.t, w.repo, "worktree", "add", "-q", "-b", "theirs", other, "main")
			commitFile(w.t, other, "theirs.txt", "theirs\n", "theirs")
			gitRun(w.t, other, "push", "-q", w.bare, "theirs:"+w.branch)
		}, "never overwrites"},
		{"no commits of its own", func(w *pushWorld) { gitRun(w.t, w.dir, "reset", "-q", "--hard", w.base) }, "no commits"},
		{"a target the host does not have", func(w *pushWorld) {
			w.exec(`UPDATE run SET base_branch = 'delta/parent' WHERE task_id = ?`, w.task)
			gitRun(w.t, w.repo, "branch", "delta/parent", "main")
		}, "has no branch delta/parent"},
		{"a conflict, as a normal request", func(w *pushWorld) { w.conflict() }, "only be a draft"},
		{"no remote", func(w *pushWorld) { gitRun(w.t, w.repo, "remote", "remove", "origin") }, "no Git remote"},
		{"a host that is gone", func(w *pushWorld) {
			if err := os.Rename(w.bare, w.bare+".gone"); err != nil {
				w.t.Fatal(err)
			}
		}, "could not be read"},
		{"no sign-in", func(w *pushWorld) { w.flag("signed-out") }, "not signed in"},
		{"offline", func(w *pushWorld) { setConfig(w.o, func(c *config.Config) { c.Network.Offline = true }) }, "offline"},
		{"a request that was closed", func(w *pushWorld) { w.requested(model.PullRequestClosed) }, "was closed"},
		{"a request that was merged", func(w *pushWorld) { w.requested(model.PullRequestMerged) }, "is merged"},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newPushWorld(t)
			actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task)) // the thread holds a result from now on
			c.spoil(w)
			before := gitOutput(t, w.repo, "for-each-ref")
			w.nothing(c.what, w.push(nil), c.says)
			// Without the permission there is no card for it either.
			w.allowPush(false)
			w.nothing(c.what+", proposed", w.push(nil), c.says)
			if after := gitOutput(t, w.repo, "for-each-ref"); after != before {
				t.Errorf("the repository changed: %s", after)
			}
		})
	}
}

func questionShown() *model.Dialog {
	d := prompt.Parse("claude", colourQuestion().screen())
	d.ID = "d1"
	return d
}

// requested gives the branch a request that is over on the host.
func (w *pushWorld) requested(state string) {
	if err := w.o.st.SetRunPRURL(context.Background(), "run_"+w.task, pushedURL); err != nil {
		w.t.Fatal(err)
	}
	w.closeWorld.host.State, w.closeWorld.host.HeadCommit = state, w.commit
}

// conflict gives main, here and on the host, another version of the work.
func (w *pushWorld) conflict() {
	w.t.Helper()
	w.base = commitFile(w.t, w.repo, "work.txt", "theirs\n", "theirs")
	gitRun(w.t, w.repo, "push", "-q", w.bare, "main")
}

// A conflict does not hold a draft, nor new commits for the open request, and
// the answer says so.
func TestPushWithAConflict(t *testing.T) {
	w := newPushWorld(t)
	w.conflict()
	a := w.push(map[string]any{"draft": true})
	if act := w.done("a draft", a); !act.Request.Conflicts || !strings.Contains(a.text, "conflicts with main") {
		t.Errorf("request %+v, %s", act.Request, a.text)
	}
	if lines := statusLines(t, w.o, w.task); len(lines) != 1 || !strings.Contains(lines[0], "conflicts with main") {
		t.Errorf("status lines %q", lines)
	}
	commitFile(t, w.dir, "more.txt", "more\n", "more")
	if act := w.done("more", w.push(nil)); !act.Request.Conflicts || !act.Request.Existing {
		t.Errorf("request %+v", act.Request)
	}
}

// --- when it goes wrong --------------------------------------------------------------------

// A push the host refuses waits on a card with the reason, and the person can
// try it again there.
func TestARefusedPushCanBeTriedAgain(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		w := newPushWorld(t)
		w.allowPush(allowed)
		hook := filepath.Join(w.bare, "hooks", "pre-receive")
		if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'token s3cret is not allowed here' >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		a := w.push(nil)
		approval := model.ApprovalPushFailed
		if !allowed {
			approval = model.ApprovalPushing
		}
		act, _ := w.card("refused", a, approval)
		if allowed && (!strings.Contains(a.text, "did NOT succeed") || !strings.Contains(a.text, "a rule of the host refused it")) {
			t.Errorf("answer %s", a.text)
		}
		if !allowed {
			if _, err := w.decide(act.ID, "accept"); err == nil || !strings.Contains(err.Error(), "a rule of the host refused it") {
				t.Errorf("accepted: %v", err)
			}
		}
		act = lastAction(t, w.o, w.owner, w.thread)
		if act.State != model.ActionWaiting || !strings.Contains(act.Error, "a rule of the host refused it") || strings.Contains(act.Error+a.text, "s3cret") || w.created() != 0 {
			t.Errorf("the card %+v", act)
		}
		if err := os.Remove(hook); err != nil {
			t.Fatal(err)
		}
		if done, err := w.decide(act.ID, "accept"); err != nil || done.State != model.ActionDone || done.Error != "" || w.hosted(w.branch) != w.commit || w.created() != 1 {
			t.Errorf("again: %+v, %v", done, err)
		}
	}
}

// The push got through and the request did not: another try only opens that.
func TestARefusedRequestCanBeTriedAgain(t *testing.T) {
	w := newPushWorld(t)
	w.flag("refuse")
	a := w.push(nil)
	act, _ := w.card("refused", a, model.ApprovalPushFailed)
	if !strings.Contains(act.Error, "the branch is pushed, but its request could not be opened") || strings.Contains(act.Error+a.text, "s3cret") || w.hosted(w.branch) != w.commit {
		t.Errorf("the card %+v", act)
	}
	w.unflag("refuse")
	if done, err := w.decide(act.ID, "accept"); err != nil || done.State != model.ActionDone || done.Request == nil || done.Request.URL != pushedURL || len(w.opened()) != 1 {
		t.Errorf("again: %+v, %v", done, err)
	}
}

// Other commits than the card showed: it asks again, about those.
func TestACardIsRenewedForNewCommits(t *testing.T) {
	w := newPushWorld(t)
	w.allowPush(false)
	act, _ := w.card("off", w.push(nil), model.ApprovalPushing)
	next := commitFile(t, w.dir, "more.txt", "more\n", "more")
	now, err := w.decide(act.ID, "accept")
	if err != nil || now.State != model.ActionWaiting || !strings.Contains(now.Error, "has changed") || w.hosted(w.branch) != "" {
		t.Fatalf("accepted %+v, %v", now, err)
	}
	var in pushTaskInput
	if err := json.Unmarshal(now.Input, &in); err != nil || in.Shown == nil || in.Shown.Commit != next || in.Shown.Count != 2 || in.Title != "Fix the export" {
		t.Fatalf("the card shows %+v, %v", in.Shown, err)
	}
	if done, err := w.decide(act.ID, "accept"); err != nil || done.State != model.ActionDone || w.hosted(w.branch) != next {
		t.Errorf("again: %+v, %v", done, err)
	}
}

// Delta Agent stopped after the push and before the request, and after both.
func TestARestartInTheMiddleOfAPush(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		w := newPushWorld(t)
		w.allowPush(allowed)
		w.push(nil)
		if !allowed {
			act := lastAction(t, w.o, w.owner, w.thread)
			if _, err := w.decide(act.ID, "accept"); err != nil {
				t.Fatal(err)
			}
		}
		// Done, but not on record as that.
		w.exec(`UPDATE agent_action SET state = 'running' WHERE name = ?`, pushTaskName)
		w.o.recoverAgentActions(t.Context())
		if act := lastAction(t, w.o, w.owner, w.thread); act.State != model.ActionDone || act.Request == nil {
			t.Errorf("after both: %+v", act)
		}

		// Pushed, and nothing after that.
		w.exec(`UPDATE agent_action SET state = 'running' WHERE name = ?`, pushTaskName)
		w.exec(`DELETE FROM event WHERE type = 'pr.opened'`)
		w.exec(`UPDATE run SET pr_url = ''`)
		w.unflag("open")
		w.o.recoverAgentActions(t.Context())
		act := lastAction(t, w.o, w.owner, w.thread)
		if act.State != model.ActionWaiting || !strings.Contains(act.Error, "Trying again is safe") || act.Approval == "" {
			t.Fatalf("after the push: %+v", act)
		}
		if done, err := w.decide(act.ID, "accept"); err != nil || done.State != model.ActionDone || w.run().PRURL != pushedURL || w.created() != 2 {
			t.Errorf("again: %+v, %v", done, err)
		}
	}
}

// --- what get_task says ----------------------------------------------------------------------

func TestGetTaskTellsAboutThePush(t *testing.T) {
	w := newPushWorld(t)
	read := func() taskPush {
		t.Helper()
		a := actingTurn(t, w.o, w.owner, w.thread, taskCall("get_task", w.task))[0]
		var out struct{ Data struct{ Push *taskPush } }
		if err := json.Unmarshal([]byte(a.text), &out); err != nil || out.Data.Push == nil || strings.Contains(a.text, "s3cret") {
			t.Fatalf("get_task %s, %v", a.text, err)
		}
		return *out.Data.Push
	}
	if p := read(); p.OnHost != "no" || p.NotPushed == nil || *p.NotPushed != 1 || !p.Directly || len(p.Blocks) != 0 || p.Branch != w.branch || p.Target != "main" || p.Host != "gitlab.example.test/acme/shop" {
		t.Errorf("before %+v", p)
	}
	w.done("pushed", w.push(nil))
	if p := read(); p.OnHost != "yes" || *p.NotPushed != 0 {
		t.Errorf("after %+v", p)
	}
	commitFile(t, w.dir, "more.txt", "more\n", "more")
	writeTestFile(t, filepath.Join(w.dir, "new.txt"), "new\n")
	w.allowPush(false)
	if p := read(); p.OnHost != "partly" || *p.NotPushed != 1 || p.Directly || !slices.ContainsFunc(p.Blocks, func(s string) bool { return strings.Contains(s, "not committed") }) {
		t.Errorf("more %+v", p)
	}
	setConfig(w.o, func(c *config.Config) { c.Network.Offline = true })
	if p := read(); p.OnHost != "unknown" || p.NotPushed != nil || !slices.Contains(p.Blocks, "Delta Agent is offline") {
		t.Errorf("offline %+v", p)
	}
}

// --- on a runner ---------------------------------------------------------------------------------

func TestPushOnARunner(t *testing.T) {
	world := func(hello func(*tunnel.Hello)) *pushWorld {
		f := newFinishWorldWith(t, finishSetup{level: model.AutonomyManage, runner: &testRunnerOptions{hello: hello}})
		gitRun(t, f.repo, "remote", "add", "origin", mergeOrigin)
		return pushWorldOf(t, &closeWorld{finishWorld: f, holds: map[string]bool{}})
	}
	w := world(nil)
	w.done("on a runner", w.push(map[string]any{"draft": true}))

	w = world(func(h *tunnel.Hello) {
		h.Features = slices.DeleteFunc(h.Features, func(f string) bool { return f == runnerapi.FeatureBranchPush })
	})
	w.nothing("an older runner", w.push(nil), "update Delta Agent there")
}
