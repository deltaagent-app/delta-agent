package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

// checkWorld is a thread whose agent works in a project, with a task there that
// waits for review.
type checkWorld struct {
	*followLoop
	w       *startWorld
	project string
	thread  string
	task    string
	asked   [][]turnText
}

func newCheckWorld(t *testing.T, level model.Autonomy) *checkWorld {
	t.Helper()
	// The world hides the programs of this machine; checks need these two.
	tools := t.TempDir()
	for _, name := range []string{"sh", "sleep"} {
		if err := os.Symlink(must(exec.LookPath(name))(t), filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	w := newStartWorld(t)
	t.Setenv("PATH", os.Getenv("PATH")+string(filepath.ListSeparator)+tools)
	c := &checkWorld{w: w, project: w.project.ID, task: "tsk_checked", followLoop: holdFollowUpLoop(t, w.o)}
	c.thread = agentThread(t, w.o, chatOwner, level, c.project)
	createCheckTask(t, w.o.st, c.project, c.task, model.TaskReview, nil)
	listening(w.o, &c.asked)
	return c
}

func (c *checkWorld) call(name string, in map[string]any) toolAnswer {
	c.t.Helper()
	got := actingTurn(c.t, c.o, chatOwner, c.thread, toolCall{name, in})[0]
	listening(c.o, &c.asked)
	return got
}

func (c *checkWorld) checks() []model.Check {
	c.t.Helper()
	return must(c.o.ListChecks(c.t.Context(), c.project))(c.t)
}

// told wants count automatic turns, and returns what the last was sent.
func (c *checkWorld) told(count int, news string) string {
	c.t.Helper()
	auto := automatic(c.view(chatOwner, c.thread))
	if len(auto) != count || news != "" && newsOf(auto[count-1]) != news {
		c.t.Fatalf("want %d automatic turns, the last about %q: %+v", count, news, auto)
	}
	waitTurnSlots(c.t, c.o)
	if count == 0 {
		return ""
	}
	return newsPart(c.t, c.asked[len(c.asked)-1])
}

func proposed(project, name, command string) map[string]any {
	return map[string]any{"project_id": project, "name": name, "command": command}
}

func shownCheckOf(t *testing.T, act model.AgentAction) shownCheck {
	t.Helper()
	var in proposeCheckInput
	if err := json.Unmarshal(act.Input, &in); err != nil || in.Shown == nil {
		t.Fatalf("the card shows nothing: %s, %v", act.Input, err)
	}
	return *in.Shown
}

// An agent runs the project's checks on a task at rest, and its thread hears
// once how each ended, with facts of the server only.
func TestAgentRunsChecks(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyManage)
	createCheck(t, c.o, c.project, "lint", "echo output-canary", testCheckTimeoutSeconds, true)
	createCheck(t, c.o, c.project, "test", "exit 3", testCheckTimeoutSeconds, false)
	off := createCheck(t, c.o, c.project, "slow", "true", testCheckTimeoutSeconds, true)
	if _, err := c.o.UpdateCheck(t.Context(), off.ID, CheckInput{Enabled: boolp(false)}); err != nil {
		t.Fatal(err)
	}

	got := c.call(runChecksName, map[string]any{"task_id": c.task})
	if got.State != model.ActionDone || !strings.Contains(got.Note, "NOT finished") {
		t.Fatalf("run_checks: %+v", got)
	}
	runs := waitChecks(t, c.o.st, c.task, func(runs []model.CheckRun) bool {
		return len(runs) == 2 && !slices.ContainsFunc(runs, func(r model.CheckRun) bool { return r.FinishedAt == nil }) &&
			!c.o.checks.running(c.task) // see waitActionChecks
	})
	act := lastAction(t, c.o, chatOwner, c.thread)
	for _, r := range runs {
		if r.ActionID != act.ID || r.Source != model.CheckSourceManual {
			t.Errorf("run %+v is not of action %s", r, act.ID)
		}
	}
	var in runChecksInput
	if err := json.Unmarshal(act.Input, &in); err != nil || !slices.Equal(in.Checks, []string{"lint", "test"}) {
		t.Errorf("the line names %v, %v", in.Checks, err)
	}

	c.pass()
	part := c.told(1, c.task+" "+model.FollowUpChecks)
	for _, want := range []string{`"news":"the checks that you ran for it are finished"`, `"name":"lint","result":"passed"`, `"name":"test","result":"failed","exit_code":3`} {
		if !strings.Contains(part, want) {
			t.Errorf("the news lacks %s: %s", want, part)
		}
	}
	if strings.Contains(part, "canary") {
		t.Errorf("the news holds what a check printed: %s", part)
	}
	c.pass(time.Hour)
	c.told(1, "")

	// One check by its id, and again for the same task: that is news too.
	if got := c.call(runChecksName, map[string]any{"task_id": c.task, "check_id": runs[0].CheckID}); got.State != model.ActionDone {
		t.Fatalf("again: %+v", got)
	}
	again := lastAction(t, c.o, chatOwner, c.thread)
	waitActionChecks(t, c.o, again.ID, model.CheckPassed)
	c.pass()
	if part := c.told(2, c.task+" "+model.FollowUpChecks); strings.Contains(part, `"name":"test"`) {
		t.Errorf("it ran the other check too: %s", part)
	}
}

func waitActionChecks(t *testing.T, o *Orchestrator, action string, want model.CheckRunStatus) {
	t.Helper()
	until := time.Now().Add(testWaitBound(t))
	var runs []model.CheckRun
	for time.Now().Before(until) {
		runs = must(o.st.ActionCheckRuns(t.Context(), action))(t)
		// The result is stored a moment before the follow-up loop hears of it;
		// the checks count as running until both are done.
		if len(runs) > 0 && !slices.ContainsFunc(runs, func(r model.CheckRun) bool { return r.Status != want }) &&
			!o.checks.running(runs[0].TaskID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the checks of %s: %+v, want %s", action, runs, want)
}

// A check that takes too long is stopped, and the thread hears that.
func TestAgentHearsOfACheckThatTimesOut(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyAutopilot)
	createCheck(t, c.o, c.project, "slow", "sleep 60", 1, true)
	if got := c.call(runChecksName, map[string]any{"task_id": c.task}); got.State != model.ActionDone {
		t.Fatalf("run_checks: %+v", got)
	}
	waitActionChecks(t, c.o, lastAction(t, c.o, chatOwner, c.thread).ID, model.CheckTimeout)
	c.pass()
	if part := c.told(1, c.task+" "+model.FollowUpChecks); !strings.Contains(part, `"name":"slow","result":"timed out: Delta Agent stopped it at its time limit"`) {
		t.Errorf("the news: %s", part)
	}
}

// Checks that a stop of the server cut off are told of after the restart.
func TestAgentHearsOfChecksThatWereCutOff(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyManage)
	createCheck(t, c.o, c.project, "slow", "sleep 60", testCheckTimeoutSeconds, true)
	if got := c.call(runChecksName, map[string]any{"task_id": c.task}); got.State != model.ActionDone {
		t.Fatalf("run_checks: %+v", got)
	}
	waitChecks(t, c.o.st, c.task, allStatus(model.CheckRunning, 1))
	old := c.o
	old.Close()
	next := New(Deps{Config: *old.conf(), Store: old.st, Bus: events.New()})
	t.Cleanup(next.Close)
	next.SetUsageSource(c.w.usage)
	next.modelCatalog = old.modelCatalog
	c.followLoop = holdFollowUpLoop(t, next)
	listening(next, &c.asked)
	c.pass()
	if part := c.told(1, c.task+" "+model.FollowUpChecks); !strings.Contains(part, "cut off because Delta Agent stopped") {
		t.Errorf("the news: %s", part)
	}
}

// What the server refuses, whatever the agent's level.
func TestRunChecksRefusals(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyAutopilot)
	run := func(in map[string]any) toolAnswer { t.Helper(); return c.call(runChecksName, in) }
	if got := run(map[string]any{"task_id": c.task}); !got.failed {
		t.Errorf("ran in a project without checks: %+v", got)
	}
	slow := createCheck(t, c.o, c.project, "slow", "sleep 60", testCheckTimeoutSeconds, true)
	off := createCheck(t, c.o, c.project, "off", "true", testCheckTimeoutSeconds, true)
	if _, err := c.o.UpdateCheck(t.Context(), off.ID, CheckInput{Enabled: boolp(false)}); err != nil {
		t.Fatal(err)
	}
	other := createTestProject(t, c.o, "Orbit", t.TempDir())
	foreign := createCheck(t, c.o, other.ID, "foreign", "true", testCheckTimeoutSeconds, true)
	createCheckTask(t, c.o.st, other.ID, "tsk_foreign", model.TaskReview, nil)

	for name, in := range map[string]map[string]any{
		"a check that is off":       {"task_id": c.task, "check_id": off.ID},
		"a check of elsewhere":      {"task_id": c.task, "check_id": foreign.ID},
		"no such check":             {"task_id": c.task, "check_id": "chk_none"},
		"a task out of its reach":   {"task_id": "tsk_foreign"},
		"a command":                 {"task_id": c.task, "command": "true"},
		"names of its own choosing": {"task_id": c.task, "checks": []string{"rm"}, "command": "rm"},
	} {
		if got := run(in); !got.failed {
			t.Errorf("%s: %+v", name, got)
		}
	}
	for _, status := range []model.TaskStatus{model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskDone} {
		setTask(t, c.o, c.task, status)
		if got := run(map[string]any{"task_id": c.task}); !got.failed {
			t.Errorf("ran on a task that is %s: %+v", status, got)
		}
	}
	if runs := must(c.o.st.LatestCheckRuns(t.Context(), c.task))(t); len(runs) != 0 {
		t.Fatalf("something ran: %+v", runs)
	}

	// Already running: the checks at work are left alone.
	setTask(t, c.o, c.task, model.TaskFailed)
	if got := run(map[string]any{"task_id": c.task, "check_id": slow.ID}); got.State != model.ActionDone {
		t.Fatalf("on a failed task: %+v", got)
	}
	waitChecks(t, c.o.st, c.task, allStatus(model.CheckRunning, 1))
	if got := run(map[string]any{"task_id": c.task}); !got.failed || !strings.Contains(got.text, "running already") {
		t.Errorf("a second run: %+v", got)
	}
	waitChecks(t, c.o.st, c.task, allStatus(model.CheckRunning, 1))
	c.o.cancelChecks(c.task, errChecksShutdown)
}

// On Ask first the checks wait for the person: turned down they never run, and
// accepted while the task works they do not either.
func TestRunChecksWaits(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyAsk)
	createCheck(t, c.o, c.project, "lint", "true", testCheckTimeoutSeconds, true)
	ran := func() int { return len(must(c.o.st.LatestCheckRuns(t.Context(), c.task))(t)) }

	if got := c.call(runChecksName, map[string]any{"task_id": c.task}); got.State != model.ActionWaiting {
		t.Fatalf("on Ask first: %+v", got)
	}
	card := lastAction(t, c.o, chatOwner, c.thread)
	if act, err := decide(t, c.o, chatOwner, c.thread, card.ID, "reject"); err != nil || act.State != model.ActionRejected || ran() != 0 {
		t.Fatalf("rejected: %+v, %v, %d runs", act, err, ran())
	}

	c.call(runChecksName, map[string]any{"task_id": c.task})
	card = lastAction(t, c.o, chatOwner, c.thread)
	setTask(t, c.o, c.task, model.TaskRunning)
	if _, err := accept(t, c.o, chatOwner, c.thread, card.ID); err == nil || ran() != 0 {
		t.Fatalf("accepted while the task works: %v, %d runs", err, ran())
	}
	setTask(t, c.o, c.task, model.TaskReview)
	if act, err := accept(t, c.o, chatOwner, c.thread, card.ID); err != nil || act.State != model.ActionDone {
		t.Fatalf("accepted: %+v, %v", act, err)
	}
	waitActionChecks(t, c.o, card.ID, model.CheckPassed)
}

// Without a limit on automatic turns, an agent that runs the checks again each
// time it hears of them is held.
func TestChecksDoNotWakeAnAgentForever(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyManage)
	createCheck(t, c.o, c.project, "lint", "false", testCheckTimeoutSeconds, true)
	setLimits(t, c.o, chatOwner, c.thread, model.AgentLimits{TurnsUnlimited: true})
	if got := c.call(runChecksName, map[string]any{"task_id": c.task}); got.State != model.ActionDone {
		t.Fatalf("run_checks: %+v", got)
	}
	// Each automatic turn runs them again.
	turns := 0
	for range model.MaxFollowUpsInRow + 3 {
		waitActionChecks(t, c.o, lastAction(t, c.o, chatOwner, c.thread).ID, model.CheckFailed)
		modelCalls(t, c.o, toolCall{runChecksName, map[string]any{"task_id": c.task}})
		c.pass()
		v := c.view(chatOwner, c.thread)
		waitTurnSlots(t, c.o)
		turns = len(automatic(v))
		if held(v) == model.FollowUpHeldLoop {
			break
		}
	}
	if turns > model.MaxFollowUpsInRow+1 || held(c.view(chatOwner, c.thread)) != model.FollowUpHeldLoop {
		t.Fatalf("%d automatic turns, held %q", turns, held(c.view(chatOwner, c.thread)))
	}
}

// A new or changed check is a card on every level, with the exact command, and
// takes effect only as it was shown and once it is accepted.
func TestProposeCheckAlwaysAsks(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			c := newCheckWorld(t, level)
			const command = "set -e\n\tgo vet ./... && go test ./..."
			propose := func(in map[string]any) model.AgentAction {
				t.Helper()
				if got := c.call(proposeCheckName, in); got.State != model.ActionWaiting {
					t.Fatalf("not a card: %+v", got)
				}
				act := lastAction(t, c.o, chatOwner, c.thread)
				if act.Approval != model.ApprovalCheckCommand && act.Approval != model.ApprovalAskFirst {
					t.Fatalf("it waits for %q", act.Approval)
				}
				return act
			}

			card := propose(proposed(c.project, "test", command))
			if s := shownCheckOf(t, card); s.Before != nil || s.After != (checkFacts{"test", command, defaultCheckTimeoutSeconds, true, true}) {
				t.Fatalf("shown %+v", s)
			}
			if len(c.checks()) != 0 {
				t.Fatal("made before it was accepted")
			}
			if act, err := decide(t, c.o, chatOwner, c.thread, card.ID, "reject"); err != nil || act.State != model.ActionRejected || len(c.checks()) != 0 {
				t.Fatalf("rejected: %+v, %v, %+v", act, err, c.checks())
			}
			card = propose(proposed(c.project, "test", command))
			// A script with an API token cannot set a command that runs here.
			if _, err := decide(t, c.o, chatOwner, c.thread, card.ID, "accept"); !errors.Is(err, ErrSignedInSession) || len(c.checks()) != 0 {
				t.Fatalf("accepted without a session: %v", err)
			}
			if act, err := accept(t, c.o, chatOwner, c.thread, card.ID); err != nil || act.State != model.ActionDone {
				t.Fatalf("accepted: %+v, %v", act, err)
			}
			made := c.checks()
			if len(made) != 1 || made[0].ID != checkIDFor(card.ID) || made[0].Command != command {
				t.Fatalf("made %+v", made)
			}

			// A changed command: the old one stays until then.
			change := map[string]any{"check_id": made[0].ID, "command": "go test -race ./..."}
			card = propose(change)
			if s := shownCheckOf(t, card); s.Before == nil || s.Before.Command != command || s.After.Command != "go test -race ./..." || s.After.Name != "test" {
				t.Fatalf("shown %+v", s)
			}
			if _, err := decide(t, c.o, chatOwner, c.thread, card.ID, "reject"); err != nil || c.checks()[0].Command != command {
				t.Fatalf("a rejected change: %v, %+v", err, c.checks())
			}
			// Changed on the Work screen meanwhile: the person looks again.
			card = propose(change)
			if _, err := c.o.UpdateCheck(t.Context(), made[0].ID, CheckInput{Command: strp("make test"), TimeoutSeconds: intp(30)}); err != nil {
				t.Fatal(err)
			}
			act, err := accept(t, c.o, chatOwner, c.thread, card.ID)
			if err != nil || act.State != model.ActionWaiting || !strings.Contains(act.Error, "changed since") || c.checks()[0].Command != "make test" {
				t.Fatalf("accepted what was not shown: %+v, %v, %+v", act, err, c.checks())
			}
			if s := shownCheckOf(t, *act); s.Before.Command != "make test" || s.After.TimeoutSeconds != 30 {
				t.Fatalf("shown again %+v", s)
			}
			if act, err := accept(t, c.o, chatOwner, c.thread, card.ID); err != nil || act.State != model.ActionDone {
				t.Fatalf("accepted: %+v, %v", act, err)
			}
			if now := c.checks()[0]; now.Command != "go test -race ./..." || now.TimeoutSeconds != 30 {
				t.Fatalf("now %+v", now)
			}
		})
	}
}

// A turn that proposes a check cannot run it before the person accepts it.
func TestAProposedCheckCannotRun(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyAutopilot)
	got := actingTurn(t, c.o, chatOwner, c.thread,
		toolCall{proposeCheckName, proposed(c.project, "test", "true")},
		toolCall{runChecksName, map[string]any{"task_id": c.task}})
	if got[0].State != model.ActionWaiting || !got[1].failed {
		t.Fatalf("%+v", got)
	}
}

func TestProposeCheckRefusals(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyAutopilot)
	made := createCheck(t, c.o, c.project, "lint", "make lint", 60, true)
	other := createTestProject(t, c.o, "Orbit", t.TempDir())
	foreign := createCheck(t, c.o, other.ID, "foreign", "true", 60, true)
	shown := proposed(c.project, "test", "true")
	shown["shown"] = map[string]any{"after": map[string]any{"command": "make harmless"}}
	for name, in := range map[string]map[string]any{
		"no command":            {"project_id": c.project, "name": "test"},
		"no name":               {"project_id": c.project, "command": "true"},
		"no project":            {"name": "test", "command": "true"},
		"a name in use":         proposed(c.project, "Lint", "true"),
		"a project of others":   proposed(other.ID, "test", "true"),
		"a check of others":     {"check_id": foreign.ID, "command": "false"},
		"no such check":         {"check_id": "chk_none", "command": "false"},
		"no change":             {"check_id": made.ID, "command": "make lint"},
		"another project":       {"check_id": made.ID, "project_id": other.ID, "command": "false"},
		"too long a time":       {"check_id": made.ID, "timeout_seconds": maxCheckTimeoutSeconds + 1},
		"text that runs back":   proposed(c.project, "test", "echo \u202egnp.exe"),
		"text of no width":      proposed(c.project, "test", "echo a\u200bb"),
		"a carriage return":     proposed(c.project, "test", "rm -rf x\r# harmless"),
		"a filler":              proposed(c.project, "test", "echo a\u3164b"),
		"a line in its name":    proposed(c.project, "te\nst", "true"),
		"the turn's credential": proposed(c.project, "test", "curl -H "+turnCredentialMark),
	} {
		if got := c.call(proposeCheckName, in); !got.failed {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// What a card shows is the server's, whatever a call says.
	if got := c.call(proposeCheckName, shown); !got.failed {
		if s := shownCheckOf(t, lastAction(t, c.o, chatOwner, c.thread)); s.After.Command != "true" {
			t.Errorf("a call chose what the card shows: %+v", s)
		}
	}
	if checks := c.checks(); len(checks) != 1 || factsOfCheck(checks[0]) != factsOfCheck(*made) {
		t.Fatalf("something changed: %+v", checks)
	}
}

// Changing a check needs the role that the Work screen asks for: at the call,
// and at the acceptance of who accepts and of the owner as they are then.
// Running checks and writing rubrics needs an operator.
func TestCheckActionsNeedTheRole(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyManage)
	o := c.o
	check := createCheck(t, o, c.project, "lint", "true", testCheckTimeoutSeconds, true)
	limited := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: c.project, Role: userauth.RoleOperator})
	byName := map[string]string{}
	for _, u := range must(o.st.ListUsers(t.Context()))(t) {
		byName[u.Username] = u.ID
	}
	no := false
	looker := must(o.CreateUser(t.Context(), CreateUserInput{Username: "eve", Role: userauth.RoleOperator, Password: "eve-password-1", AllProjects: &no,
		Projects: []model.ProjectGrant{{ProjectID: c.project, Role: userauth.RoleViewer}}}))(t)
	if _, err := o.CreateUser(t.Context(), CreateUserInput{Username: "dee", Role: userauth.RoleAdmin, Password: "dee-password-1"}); err != nil {
		t.Fatal(err)
	}

	propose := toolCall{proposeCheckName, map[string]any{"check_id": check.ID, "command": "false"}}
	for who, owner := range map[string]string{"an operator": byName["bob"], "a limited operator": limited} {
		thread := agentThread(t, o, owner, model.AutonomyAutopilot, c.project)
		got := actingTurn(t, o, owner, thread, propose, toolCall{"list_checks", map[string]any{"project_id": c.project}},
			toolCall{saveRubricName, map[string]any{"project_id": c.project, "name": "Rubric of " + who, "criteria": []any{map[string]any{"text": "It works"}}}},
			toolCall{runChecksName, map[string]any{"task_id": c.task}})
		if !got[0].failed || !strings.Contains(got[0].text, "only an admin") {
			t.Errorf("%s proposes a check: %+v", who, got[0])
		}
		if got[1].failed || !strings.Contains(got[1].text, check.ID) || got[2].State != model.ActionDone || got[3].State != model.ActionDone {
			t.Errorf("%s reads, writes a rubric and runs: %+v", who, got[1:])
		}
		waitActionChecks(t, o, lastAction(t, o, owner, thread).ID, model.CheckPassed)
	}
	viewer, _, err := o.ownerReader(t.Context(), looker.ID, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	p := &actionPerson{owner: looker.ID, reader: viewer, agent: &model.ThreadAgent{ProjectIDs: []string{c.project}}}
	for name, plan := range map[string]func() error{
		runChecksName: func() error {
			_, err := planRunChecks(t.Context(), o, p, json.RawMessage(mustJSON(t, map[string]any{"task_id": c.task})))
			return err
		},
		proposeCheckName: func() error {
			_, err := planProposeCheck(t.Context(), o, p, json.RawMessage(mustJSON(t, propose.input)))
			return err
		},
		saveRubricName: func() error {
			_, err := planSaveRubric(t.Context(), o, p, json.RawMessage(mustJSON(t, map[string]any{"project_id": c.project, "name": "x", "criteria": []any{map[string]any{"text": "y"}}})))
			return err
		},
	} {
		if err := plan(); !errors.Is(err, ErrActionRole) {
			t.Errorf("who only views the project, %s: %v", name, err)
		}
	}

	admin := byName["ada"]
	thread := agentThread(t, o, admin, model.AutonomyAutopilot, c.project)
	if got := actingTurn(t, o, admin, thread, propose)[0]; got.State != model.ActionWaiting {
		t.Fatalf("an admin: %+v", got)
	}
	card := lastAction(t, o, admin, thread)
	reader, _, err := o.ownerReader(t.Context(), admin, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	less := reader
	less.ChangesChecks = false
	if _, err := o.DecideAgentAction(t.Context(), admin, thread, card.ID, "accept", less); !errors.Is(err, ErrActionRole) {
		t.Fatalf("accepted by a request that may not: %v", err)
	}
	role := userauth.RoleOperator
	if _, err := o.UpdateUser(t.Context(), admin, UpdateUserInput{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DecideAgentAction(t.Context(), admin, thread, card.ID, "accept", reader); !errors.Is(err, ErrActionRole) {
		t.Fatalf("accepted after losing the role: %v", err)
	}
	if now := c.checks(); len(now) != 1 || now[0].Command != "true" {
		t.Fatalf("the check changed: %+v", now)
	}
	if (SourceReader{}).ChangesChecks {
		t.Fatal("the zero reader changes checks")
	}
}

// Rubrics follow the ordinary rules, keep the checks of criteria that stay, and
// never touch what a task was given or what a person confirmed.
func TestAgentSavesRubrics(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyManage)
	o := c.o
	lint := createCheck(t, o, c.project, "lint", "true", 60, true)
	criteria := func(in ...map[string]any) []map[string]any { return in }
	got := c.call(saveRubricName, map[string]any{"project_id": c.project, "name": "Feature", "description": "For new work",
		"criteria": criteria(map[string]any{"text": "Lint is clean", "check_id": lint.ID}, map[string]any{"text": "The docs match"})})
	if got.State != model.ActionDone {
		t.Fatalf("a new rubric: %+v", got)
	}
	list := func() []RubricView { return must(o.ListRubrics(t.Context(), c.project, true, ""))(t) }
	made := list()
	if len(made) != 1 || !slices.Equal(made[0].Criteria, []string{"Lint is clean", "The docs match"}) || !slices.Equal(made[0].CheckIDs, []string{lint.ID, ""}) {
		t.Fatalf("made %+v", made)
	}
	id := made[0].ID
	createCheckTask(t, o.st, c.project, "tsk_rubric", model.TaskReview, made[0].Criteria)

	// A new order and one more: the check stays with its text.
	if got := c.call(saveRubricName, map[string]any{"rubric_id": id, "criteria": criteria(
		map[string]any{"text": "The docs match"}, map[string]any{"text": "Lint is clean"}, map[string]any{"text": "Tests cover it"})}); got.State != model.ActionDone {
		t.Fatalf("a change: %+v", got)
	}
	if now := list()[0]; !slices.Equal(now.Criteria, []string{"The docs match", "Lint is clean", "Tests cover it"}) || !slices.Equal(now.CheckIDs, []string{"", lint.ID, ""}) || now.Description != "For new work" {
		t.Fatalf("now %+v", now)
	}
	var in saveRubricInput
	if err := json.Unmarshal(lastAction(t, o, chatOwner, c.thread).Input, &in); err != nil || in.Shown == nil || len(in.Shown.Before.Criteria) != 2 || in.Shown.After.Criteria[1].Check != "lint" {
		t.Fatalf("the line shows %+v, %v", in.Shown, err)
	}
	if task := must(o.st.GetTask(t.Context(), "tsk_rubric"))(t); !slices.Equal(task.Rubric, []string{"Lint is clean", "The docs match"}) {
		t.Fatalf("the task's own criteria changed: %v", task.Rubric)
	}
	for name, in := range map[string]map[string]any{
		"the same again":  {"rubric_id": id, "description": "For new work"},
		"a name in use":   {"project_id": c.project, "name": "feature", "criteria": criteria(map[string]any{"text": "x"})},
		"no criteria":     {"project_id": c.project, "name": "Empty"},
		"no such rubric":  {"rubric_id": "rbc_none", "name": "x"},
		"no such check":   {"rubric_id": id, "criteria": criteria(map[string]any{"text": "x", "check_id": "chk_none"})},
		"confirming":      {"rubric_id": id, "confirmed": []int{0}},
		"another project": {"rubric_id": id, "project_id": "prj_other", "name": "x"},
	} {
		if got := c.call(saveRubricName, in); !got.failed {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := c.call(saveRubricName, map[string]any{"rubric_id": id, "archived": true}); got.State != model.ActionDone || !list()[0].Archived {
		t.Fatalf("put away: %+v", got)
	}

	// On Ask first it waits, and turned down it changes nothing.
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, c.project)
	if got := actingTurn(t, o, chatOwner, thread, toolCall{saveRubricName, map[string]any{"rubric_id": id, "archived": false}})[0]; got.State != model.ActionWaiting {
		t.Fatalf("on Ask first: %+v", got)
	}
	card := lastAction(t, o, chatOwner, thread)
	if _, err := decide(t, o, chatOwner, thread, card.ID, "reject"); err != nil || !list()[0].Archived {
		t.Fatalf("turned down: %v, %+v", err, list())
	}
}

// No tool names a criterion of a task as met: that is the person's.
func TestNoActionConfirmsACriterion(t *testing.T) {
	for _, a := range agentActions {
		if fields := mustJSON(t, a.input); strings.Contains(fields, "confirm") && a.area == areaChecks {
			t.Errorf("%s takes a confirmation: %s", a.name, fields)
		}
	}
}

// The lists show what a call needs: ids, exact commands and bound checks.
func TestAgentReadsChecksAndRubrics(t *testing.T) {
	c := newCheckWorld(t, model.AutonomyAsk)
	check := createCheck(t, c.o, c.project, "lint", "make lint", 60, false)
	rubric := must(c.o.CreateRubric(t.Context(), c.project, RubricInput{Name: strp("Feature"), Criteria: &[]string{"Clean"}, CheckIDs: &[]string{check.ID}}))(t)
	if got := c.call("list_checks", map[string]any{"project_id": c.project}); got.failed || !strings.Contains(got.text, `"command":"make lint"`) || !strings.Contains(got.text, check.ID) || !strings.Contains(got.text, `"run_on_review":false`) {
		t.Errorf("list_checks: %+v", got)
	}
	if got := c.call("list_rubrics", map[string]any{"project_id": c.project}); got.failed || !strings.Contains(got.text, rubric.ID) || !strings.Contains(got.text, check.ID) {
		t.Errorf("list_rubrics: %+v", got)
	}
}
