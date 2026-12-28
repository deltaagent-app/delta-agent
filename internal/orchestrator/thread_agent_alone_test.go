//go:build unix

package orchestrator

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// setRules is the person's own change of all rules of their thread's agent.
func setRules(t *testing.T, o *Orchestrator, owner, thread string, r store.AgentRules) model.ThreadAgent {
	t.Helper()
	agent := must(o.st.GetThread(t.Context(), owner, thread))(t).AgentID
	a, err := o.UpdateThreadAgent(t.Context(), owner, agent, ThreadAgentPatch{Autonomy: &r.Autonomy, Limits: &r.Limits, CloseTasks: &r.CloseTasks,
		CloseIssues: &r.CloseIssues, PushBranches: &r.PushBranches, PullBranches: &r.PullBranches}, everyProject)
	if err != nil {
		t.Fatal(err)
	}
	return *a
}

// What the card says an agent does without asking is what its real tools do:
// every example, on every level, with the permission it takes and without.
func TestAloneMatchesTheTools(t *testing.T) {
	type world struct {
		o      *Orchestrator
		thread string
		call   toolCall
	}
	start := func(t *testing.T) (*startWorld, string) {
		w := newStartWorld(t)
		return w, agentThread(t, w.o, chatOwner, model.AutonomyManage, w.project.ID)
	}
	// given switches on the permission an example takes, nil when it takes none.
	examples := map[string]struct {
		given func(*store.AgentRules)
		world func(t *testing.T) world
	}{
		aloneIssues: {nil, func(t *testing.T) world {
			w, thread := start(t)
			return world{w.o, thread, createIssueCall(w.project.ID, "Export")}
		}},
		aloneTasks: {nil, func(t *testing.T) world {
			w, thread := start(t)
			return world{w.o, thread, startTaskCall(w.project.ID, "Fix the export", nil)}
		}},
		aloneTracker: {nil, func(t *testing.T) world {
			o, _, project, thread := trackedThread(t, model.AutonomyManage, true)
			iss := createTestIssue(t, o, project, "Exported", IssueInput{})
			o.FlushIssueTrackers(t.Context())
			return world{o, thread, issueCall("comment_issue", iss, map[string]any{"comment": "Outside."})}
		}},
		aloneSecondTask: {nil, func(t *testing.T) world {
			w, thread := start(t)
			iss := createTestIssue(t, w.o, w.project.ID, "Export", IssueInput{})
			startedID(t, actingTurn(t, w.o, chatOwner, thread, startIssueCall(iss, nil))[0])
			return world{w.o, thread, startIssueCall(iss, map[string]any{"again": true})}
		}},
		aloneNewProject: {nil, func(t *testing.T) world {
			o, _ := projectWorld(t)
			return world{o, agentThread(t, o, chatOwner, model.AutonomyManage), createProjectCall(map[string]any{"start": "new_folder", "name": "Borealis"})}
		}},
		aloneStopAll: {nil, func(t *testing.T) world {
			w, thread := start(t)
			startedID(t, actingTurn(t, w.o, chatOwner, thread, startTaskCall(w.project.ID, "Fix the export", nil))[0])
			return world{w.o, thread, gatewayed(projectCall(stopAllName, w.project.ID))}
		}},
		aloneCloseTask: {func(r *store.AgentRules) { r.CloseTasks = true }, func(t *testing.T) world {
			w := newMergedCloseWorld(t)
			return world{w.o, w.thread, closeCall(w.task)}
		}},
		aloneCloseIssue: {func(r *store.AgentRules) { r.CloseIssues = true }, func(t *testing.T) world {
			w := newDoneIssueWorld(t)
			return world{w.o, w.thread, w.call()}
		}},
		alonePush: {func(r *store.AgentRules) { r.PushBranches = true }, func(t *testing.T) world {
			w := newPushWorld(t)
			return world{w.o, w.thread, pushCall(w.task, nil)}
		}},
		alonePull: {func(r *store.AgentRules) { r.PullBranches = true }, func(t *testing.T) world {
			w := newCheckoutWorld(t, finishSetup{})
			w.arrives("new.txt")
			return world{w.o, w.thread, gitToolCall(pullBranchName, map[string]any{"project_id": w.project.ID})}
		}},
		aloneFinish: {nil, func(t *testing.T) world {
			w := newFinishWorldWith(t, finishSetup{level: model.AutonomyManage})
			return world{w.o, w.thread, taskCall(finishTaskName, w.task)}
		}},
	}
	keys := []string{aloneFinish, aloneGoOn} // aloneGoOn is TestAloneGoOn
	for _, item := range aloneItems {
		keys = append(keys, item.key)
	}
	for _, key := range keys {
		if _, ok := examples[key]; !ok && key != aloneGoOn {
			t.Errorf("nothing tries %s", key)
		}
	}
	everything := func(on bool) store.AgentRules {
		return store.AgentRules{CloseTasks: on, CloseIssues: on, PushBranches: on, PullBranches: on}
	}
	for key, example := range examples {
		for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
			for _, with := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, permission %v", key, level, with), func(t *testing.T) {
					w := example.world(t)
					// Everything but its own permission, or only that one.
					rules := everything(!with)
					if example.given != nil {
						only := everything(false)
						example.given(&only)
						if with {
							rules = only
						} else {
							rules.CloseTasks, rules.CloseIssues = !only.CloseTasks, !only.CloseIssues
							rules.PushBranches, rules.PullBranches = !only.PushBranches, !only.PullBranches
						}
					}
					rules.Autonomy = level
					agent := setRules(t, w.o, chatOwner, w.thread, rules)
					says := slices.Contains(agentRulesOf(ownRules(agent).rules).Alone, key)

					got := actingTurn(t, w.o, chatOwner, w.thread, w.call)[0]
					act := lastAction(t, w.o, chatOwner, w.thread)
					if key == aloneFinish && level != model.AutonomyAutopilot {
						// There is no card for it: only Autopilot has the tool.
						if !got.failed || says {
							t.Fatalf("answer %s, the card says %v", got.text, says)
						}
						return
					}
					if act.Approval == "" && act.State != model.ActionDone && act.State != model.ActionRunning {
						t.Fatalf("it did not run: %s", got.text)
					}
					if act.Approval != "" && act.State != model.ActionWaiting {
						t.Fatalf("it neither ran nor waits: %s", got.text)
					}
					if alone := act.Approval == ""; alone != says {
						t.Errorf("it ran without asking: %v (%s); the card says %v", alone, act.Approval, says)
					}
				})
			}
		}
	}
}

// What going on by itself takes, and a limit of nothing.
func TestAloneFollowsLimitsAndPause(t *testing.T) {
	w := newStartWorld(t)
	thread := agentThread(t, w.o, chatOwner, model.AutonomyManage, w.project.ID)
	none, some := new(0), new(3)
	for name, c := range map[string]struct {
		limits      model.AgentLimits
		goOn, tasks bool
	}{
		"defaults":             {goOn: true, tasks: true},
		"no turns":             {limits: model.AgentLimits{TurnsPerDay: none}, tasks: true},
		"some turns":           {limits: model.AgentLimits{TurnsPerDay: some}, goOn: true, tasks: true},
		"unlimited turns":      {limits: model.AgentLimits{TurnsPerDay: none, TurnsUnlimited: true}, goOn: true, tasks: true},
		"no tasks open":        {limits: model.AgentLimits{TasksBeforeAsking: none}, goOn: true},
		"no tasks in a day":    {limits: model.AgentLimits{TasksPerDay: none}, goOn: true},
		"nothing to spend":     {limits: model.AgentLimits{SpendPerDayCents: new(int64(0))}, goOn: true},
		"three tasks in total": {limits: model.AgentLimits{TasksPerDay: some}, goOn: true, tasks: true},
	} {
		agent := setRules(t, w.o, chatOwner, thread, store.AgentRules{Autonomy: model.AutonomyManage, Limits: c.limits})
		alone := agentRulesOf(ownRules(agent).rules).Alone
		if err := w.o.agentMayGoOn(t.Context(), chatOwner, agent.ID, 0); (err == nil) != c.goOn || slices.Contains(alone, aloneGoOn) != c.goOn {
			t.Errorf("%s: going on %v, the card says %v", name, err, alone)
		}
		p := must(w.o.actionPerson(t.Context(), chatOwner, thread))(t)
		if limit := must(p.limitReached(t.Context(), w.o, ""))(t); (limit == "") != c.tasks || slices.Contains(alone, aloneTasks) != c.tasks {
			t.Errorf("%s: a start meets %q, the card says %v", name, limit, alone)
		}
	}
	rules := store.AgentRules{Autonomy: model.AutonomyAutopilot, CloseTasks: true, PullBranches: true, Paused: true}
	if alone := agentRulesOf(rules).Alone; len(alone) != 0 {
		t.Errorf("a paused agent does %v", alone)
	}
}

// Every example has its words on the card.
func TestAloneHasWords(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "i18n", "messages", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var words map[string]json.RawMessage
	if err := json.Unmarshal(raw, &words); err != nil {
		t.Fatal(err)
	}
	keys := []string{aloneFinish, aloneGoOn}
	for _, item := range aloneItems {
		keys = append(keys, item.key)
	}
	for _, key := range keys {
		if words["agentRules.alone."+key] == nil {
			t.Errorf("en.json has no agentRules.alone.%s", key)
		}
	}
}
