package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// shareWorld is an agent of Bob's, linked to Atlas, Pulse and Orbit and
// shared, and Cas, who can open Atlas and Pulse only.
type shareWorld struct {
	*sourceWorld
	bob, cas string
	agent    *model.ThreadAgent
}

const sharedInstructions = "Answer as a release manager."

func newShareWorld(t *testing.T, level model.Autonomy) *shareWorld {
	t.Helper()
	w := &shareWorld{sourceWorld: newSourceWorld(t)}
	w.cas = limitedPerson(t, w.o, userauth.RoleOperator, w.grants(w.atlas, w.pulse)...)
	users, err := w.o.st.ListUsers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.Username == "bob" {
			w.bob = u.ID
		}
	}
	w.agent, err = w.o.CreateThreadAgent(t.Context(), w.bob, ThreadAgentInput{
		Name: "Release lead", Instructions: sharedInstructions, Autonomy: &level, Shared: true,
		ProjectIDs: []string{w.atlas.ID, w.pulse.ID, w.orbit.ID},
	}, w.as(t, w.bob))
	if err != nil || !w.agent.Shared || w.agent.Owner != "" {
		t.Fatalf("shared agent %+v, %v", w.agent, err)
	}
	return w
}

func (w *shareWorld) grants(projects ...*model.Project) []model.ProjectGrant {
	out := []model.ProjectGrant{}
	for _, p := range projects {
		out = append(out, model.ProjectGrant{ProjectID: p.ID, Role: userauth.RoleOperator})
	}
	return out
}

func (w *shareWorld) as(t *testing.T, person string) SourceReader {
	t.Helper()
	r, _, err := w.o.ownerReader(t.Context(), person, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (w *shareWorld) user(t *testing.T, id string, in UpdateUserInput) {
	t.Helper()
	if _, err := w.o.UpdateUser(t.Context(), id, in); err != nil {
		t.Fatal(err)
	}
}

func (w *shareWorld) opens(t *testing.T, projects ...*model.Project) {
	t.Helper()
	grants := w.grants(projects...)
	w.user(t, w.cas, UpdateUserInput{Projects: &grants})
}

func (w *shareWorld) patch(t *testing.T, in ThreadAgentPatch) *model.ThreadAgent {
	t.Helper()
	a, err := w.o.UpdateThreadAgent(t.Context(), w.bob, w.agent.ID, in, w.as(t, w.bob))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (w *shareWorld) share(t *testing.T, on bool) {
	t.Helper()
	w.patch(t, ThreadAgentPatch{Shared: &on})
}

func (w *shareWorld) thread(t *testing.T, person string) string {
	t.Helper()
	th, err := w.o.CreateThreadFor(t.Context(), person, "Week", w.agent.ID, w.as(t, person))
	if err != nil {
		t.Fatal(err)
	}
	return th.ID
}

// seen is the shared agent as the person's list has it, nil without.
func (w *shareWorld) seen(t *testing.T, person string) *model.ThreadAgent {
	t.Helper()
	list, err := w.o.ListThreadAgents(t.Context(), person, w.as(t, person))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.ID == w.agent.ID {
			return &a
		}
	}
	return nil
}

func projectNames(a *model.ThreadAgent) []string {
	out := []string{}
	for _, p := range a.Projects {
		out = append(out, p.Name)
	}
	return out
}

// Somebody else gets of a shared agent only what is theirs: the projects they
// can open, its owner's name and their own threads. Nothing tells that there
// is more, not in the answer and not in what the model is sent.
func TestSharedAgentShowsOnlyWhatThePersonOpens(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	ctx := t.Context()
	bobs := w.thread(t, w.bob)
	a := w.seen(t, w.cas)
	if a == nil || a.Owner != "bob" || !a.Shared || a.Instructions != sharedInstructions || a.Threads != 0 ||
		!slices.Equal(projectNames(a), []string{"Atlas", "Pulse"}) {
		t.Fatalf("for a member: %+v", a)
	}
	thread := w.thread(t, w.cas)
	o := w.o
	if _, err := o.StartThreadTurn(WithSourceReader(ctx, w.as(t, w.cas)), w.cas, thread, "one", "What changed?", 0); err != nil {
		t.Fatal(err)
	}
	view := settledTurns(t, o, w.cas, thread)
	if err := o.DescribeThreadSources(ctx, w.cas, view, w.as(t, w.cas)); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	input := w.inputs[len(w.inputs)-1]
	w.mu.Unlock()
	if p := agentOf(t, input); !slices.Equal(p.Projects, []string{"Atlas", "Pulse"}) || p.Instructions != sharedInstructions {
		t.Fatalf("agent element %+v", p)
	}
	if !strings.Contains(input[0].Content, `"shared":true`) || strings.Contains(input[0].Content, "bob") {
		t.Fatalf("agent element %s", input[0].Content)
	}
	groups, err := o.CreateThreadAgentGroup(ctx, w.cas, ThreadAgentGroupInput{Name: "Mine", AgentIDs: []string{w.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	for what, v := range map[string]any{"agent": w.seen(t, w.cas), "thread": view, "input": input, "group": groups} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "Orbit") || strings.Contains(string(b), w.orbit.ID) {
			t.Errorf("the %s names the hidden project: %s", what, b)
		}
	}
	// The owner sees all links and their own thread only: nothing says that
	// somebody uses the agent.
	own := w.seen(t, w.bob)
	if own.Threads != 1 || own.Owner != "" || own.InstructionsChanged || len(own.Projects) != 3 {
		t.Fatalf("for the owner: %+v", own)
	}
	// Neither reads the other's thread.
	for person, other := range map[string]string{w.bob: thread, w.cas: bobs} {
		if _, err := o.GetThread(ctx, person, other); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("read the other's thread: %v", err)
		}
		if list, err := o.ListThreads(ctx, person, ThreadQuery{}); err != nil || len(list.Threads) != 1 {
			t.Errorf("threads %+v, %v", list, err)
		}
	}
	// Nobody who opens none of its projects sees it, an admin's role gives no
	// more than their projects do, and unshared nobody does.
	w.opens(t)
	if w.seen(t, w.cas) != nil {
		t.Error("shown without a project")
	}
	w.share(t, false)
	for _, person := range []string{w.cas, model.ActorOperator} {
		if w.seen(t, person) != nil {
			t.Errorf("%s sees an agent that is not shared", person)
		}
		if _, err := o.CreateThreadFor(ctx, person, "T", w.agent.ID, w.as(t, person)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s started a chat with it: %v", person, err)
		}
	}
}

// Work reached through a shared agent is the narrowest of both: what the
// agent is linked to and what this person may open and change.
func TestSharedAgentReachesWithThePersonsAccess(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	o := w.o
	w.patch(t, ThreadAgentPatch{ProjectIDs: &[]string{w.atlas.ID, w.orbit.ID}})
	thread := w.thread(t, w.cas)
	got := actingTurn(t, o, w.cas, thread,
		createIssueCall(w.atlas.ID, "In reach"), createIssueCall(w.pulse.ID, "Not linked"), createIssueCall(w.orbit.ID, "Not theirs"))
	if got[0].State != model.ActionDone || !got[1].failed || !got[2].failed || !strings.Contains(got[2].text, "not found") {
		t.Fatalf("answers %+v", got)
	}
	// Whether a project they cannot open is linked is not theirs to know:
	// it reads the same linked or not.
	reason := func() string {
		t.Helper()
		if _, _, err := o.st.SetThreadSources(t.Context(), w.cas, thread, &model.ThreadSources{Projects: []string{w.orbit.ID}, Range: lastWeek}); err != nil {
			t.Fatal(err)
		}
		v, err := o.GetThread(t.Context(), w.cas, thread)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.DescribeThreadSources(t.Context(), w.cas, v, w.as(t, w.cas)); err != nil {
			t.Fatal(err)
		}
		return v.Sources.Projects[0].Access
	}
	linked := reason()
	w.patch(t, ThreadAgentPatch{ProjectIDs: &[]string{w.atlas.ID}})
	if unlinked := reason(); linked != model.SourceAccessNone || unlinked != linked {
		t.Fatalf("access linked %s, not linked %s", linked, unlinked)
	}
}

// Every way an agent goes out of somebody's reach makes their thread
// read-only at once: no turn, action, acceptance, report, file or scheduled
// run, and never a word of the built-in Agent. What brings the agent back
// makes the thread work again.
func TestUnavailableAgentMakesThreadsReadOnly(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name, reason string
		take, give   func(t *testing.T, w *shareWorld)
	}{
		{"unshared", model.AgentOffUnshared,
			func(t *testing.T, w *shareWorld) { w.share(t, false) },
			func(t *testing.T, w *shareWorld) { w.share(t, true) }},
		{"the last link removed", model.AgentOffUnshared,
			func(t *testing.T, w *shareWorld) { w.patch(t, ThreadAgentPatch{ProjectIDs: &[]string{}}) },
			func(t *testing.T, w *shareWorld) {
				w.patch(t, ThreadAgentPatch{ProjectIDs: &[]string{w.atlas.ID}, Shared: &yes})
			}},
		{"membership lost", model.AgentOffAccess,
			func(t *testing.T, w *shareWorld) { w.opens(t) },
			func(t *testing.T, w *shareWorld) { w.opens(t, w.atlas) }},
		{"linked elsewhere", model.AgentOffAccess,
			func(t *testing.T, w *shareWorld) { w.patch(t, ThreadAgentPatch{ProjectIDs: &[]string{w.orbit.ID}}) },
			func(t *testing.T, w *shareWorld) { w.patch(t, ThreadAgentPatch{ProjectIDs: &[]string{w.atlas.ID}}) }},
		{"the owner's account disabled", model.AgentOffOwner,
			func(t *testing.T, w *shareWorld) { w.user(t, w.bob, UpdateUserInput{Disabled: &yes}) },
			func(t *testing.T, w *shareWorld) { w.user(t, w.bob, UpdateUserInput{Disabled: &no}) }},
		{"the agent deleted", model.AgentOffDeleted,
			func(t *testing.T, w *shareWorld) {
				if err := w.o.DeleteThreadAgent(t.Context(), w.bob, w.agent.ID); err != nil {
					t.Fatal(err)
				}
			}, nil},
		{"the owner's account deleted", model.AgentOffDeleted,
			func(t *testing.T, w *shareWorld) {
				if err := w.o.DeleteUser(t.Context(), w.bob); err != nil {
					t.Fatal(err)
				}
			}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newShareWorld(t, model.AutonomyAsk)
			o, ctx := w.o, t.Context()
			thread := w.thread(t, w.cas)
			actingTurn(t, o, w.cas, thread, createIssueCall(w.atlas.ID, "Waits"))
			card := actionsIn(settledTurns(t, o, w.cas, thread))[0]
			if card.State != model.ActionWaiting {
				t.Fatalf("card %+v", card)
			}
			in := weeklyInput()
			in.Output = strp(model.AgentScheduleReply)
			schedule := addSchedule(t, o, w.cas, thread, in)
			group, err := o.CreateThreadAgentGroup(ctx, w.cas, ThreadAgentGroupInput{Name: "Mine", AgentIDs: []string{w.agent.ID}})
			if err != nil || len(group.AgentIDs) != 1 {
				t.Fatalf("group %+v, %v", group, err)
			}
			issues := projectIssueCount(t, o, w.atlas.ID)
			asked := 0
			run := o.turns.run
			count := func() {
				o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
					asked++
					return run(ctx, h, emit)
				}
			}
			count()

			c.take(t, w)

			v, err := o.GetThread(ctx, w.cas, thread)
			if err != nil || v.AgentID != w.agent.ID || v.AgentName != "Release lead" || v.AgentOff != c.reason || len(v.Messages) != 2 {
				t.Fatalf("thread %+v, %v", v, err)
			}
			if err := o.DescribeThreadSources(ctx, w.cas, v, w.as(t, w.cas)); err != nil {
				t.Fatalf("its sources: %v", err)
			}
			if list, err := o.ListThreads(ctx, w.cas, ThreadQuery{}); err != nil || len(list.Threads) != 1 || list.Threads[0].AgentOff != c.reason {
				t.Fatalf("threads %+v, %v", list, err)
			}
			if w.seen(t, w.cas) != nil {
				t.Error("the list still has the agent")
			}
			groups, err := o.ListThreadAgentGroups(ctx, w.cas)
			if err != nil || len(groups) != 1 || len(groups[0].AgentIDs) != 0 {
				t.Errorf("groups %+v, %v", groups, err)
			}

			as := WithSourceReader(ctx, w.as(t, w.cas))
			body := "Edited."
			report := ReportReviseInput{Base: 1, Section: model.ReportSummary, Body: &body}
			_, turn := o.StartThreadTurn(as, w.cas, thread, "two", "And now?", 0)
			_, accept := decide(t, o, w.cas, thread, card.ID, "accept")
			_, _, reportErr := o.CreateReport(as, w.cas, thread, "report")
			_, _, revise := o.ReviseReport(ctx, w.cas, thread, "rep_x", report)
			_, file := o.AddThreadFile(ctx, w.cas, thread, "a.csv", "", []byte("a,b\n1,2\n"))
			_, sources := o.SetThreadSources(ctx, w.cas, thread, ThreadSourcesInput{Range: lastWeek}, w.as(t, w.cas))
			_, filing := o.FileThreadProposals(ctx, w.cas, thread, ThreadProposalsInput{ProjectID: w.atlas.ID, Proposals: []ThreadProposalInput{{Key: "k", Title: "T"}}})
			_, another := o.CreateAgentSchedule(as, w.cas, thread, weeklyInput())
			_, resume := o.UpdateAgentSchedule(as, w.cas, thread, schedule.ID, AgentScheduleInput{Enabled: &yes})
			_, now := o.RunAgentSchedule(as, w.cas, thread, schedule.ID)
			_, research := o.UpdateThread(ctx, w.cas, thread, ThreadPatch{Research: &yes})
			tools := &TurnTools{o: o, owner: w.cas, thread: thread, turnCtx: ctx}
			if a := callTool(t, tools, createIssueCall(w.atlas.ID, "From a running reply")); !a.failed || !strings.Contains(a.text, "read-only") {
				t.Errorf("a tool call: %+v", a)
			}
			for what, err := range map[string]error{
				"turn": turn, "accept": accept, "report": reportErr, "revise": revise, "file": file, "sources": sources, "filing": filing,
				"schedule": another, "resume": resume, "run now": now, "research": research,
			} {
				var off *AgentUnavailableError
				if !errors.As(err, &off) || off.Reason != c.reason {
					t.Errorf("%s: %v, want %s", what, err, c.reason)
				}
			}
			// A due run ends in the thread as a skip that says why.
			dueAt(t, o, w.cas, schedule, time.Now().Add(-time.Second))
			o.runDueAgentSchedules(ctx)
			if s := ranSchedule(t, o, w.cas, schedule); s.LastRun.State != model.TurnFailed || s.LastRun.Failure != model.AgentSkipAgent {
				t.Errorf("due run %+v", s.LastRun)
			}
			if asked != 0 || projectIssueCount(t, o, w.atlas.ID) != issues {
				t.Fatalf("the model was asked %d times, issues %d, before %d", asked, projectIssueCount(t, o, w.atlas.ID), issues)
			}
			if _, err := o.CreateThreadFor(ctx, w.cas, "T", w.agent.ID, w.as(t, w.cas)); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a new chat: %v", err)
			}

			// Reading, renaming, archiving and pausing a schedule stay.
			title := "Renamed"
			if th, err := o.UpdateThread(ctx, w.cas, thread, ThreadPatch{Title: &title}); err != nil || th.AgentOff != c.reason {
				t.Errorf("rename %+v, %v", th, err)
			}
			if _, err := o.UpdateAgentSchedule(as, w.cas, thread, schedule.ID, AgentScheduleInput{Enabled: &no}); err != nil {
				t.Errorf("pausing the schedule: %v", err)
			}

			if c.give != nil {
				c.give(t, w)
				v, err := o.GetThread(ctx, w.cas, thread)
				if err != nil || v.AgentOff != "" || v.AgentName != "Release lead" {
					t.Fatalf("back again: %+v, %v", v, err)
				}
				if groups, err := o.ListThreadAgentGroups(ctx, w.cas); err != nil || len(groups[0].AgentIDs) != 1 {
					t.Errorf("groups when back %+v, %v", groups, err)
				}
				if act, err := decide(t, o, w.cas, thread, card.ID, "accept"); err != nil || act.State != model.ActionDone {
					t.Errorf("accept when back %+v, %v", act, err)
				}
				if _, err := o.StartThreadTurn(WithSourceReader(ctx, w.as(t, w.cas)), w.cas, thread, "three", "Again?", 0); err != nil {
					t.Errorf("turn when back: %v", err)
				}
				settledTurns(t, o, w.cas, thread)
			} else if act, err := decide(t, o, w.cas, thread, card.ID, "reject"); err != nil || act.State != model.ActionRejected {
				t.Errorf("reject %+v, %v", act, err)
			}
			if err := o.DeleteThread(ctx, w.cas, thread, false); err != nil {
				t.Errorf("deleting it: %v", err)
			}
		})
	}
}

// How far a shared agent goes is each person's own: at most Manage until they
// choose, and their Autopilot ends when the instructions change.
func TestSharedAgentLevelIsPersonal(t *testing.T) {
	ask, manage, auto := model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot
	w := newShareWorld(t, auto)
	o, ctx := w.o, t.Context()
	level := func(person string, want model.Autonomy, changed, ended bool) {
		t.Helper()
		if a := w.seen(t, person); a.Autonomy != want || a.InstructionsChanged != changed || a.AutopilotEnded != ended {
			t.Fatalf("%s: %s, changed %v, ended %v; want %s, %v, %v", person, a.Autonomy, a.InstructionsChanged, a.AutopilotEnded, want, changed, ended)
		}
	}
	choose := func(person string, l *model.Autonomy, version int64) error {
		_, err := o.SetThreadAgentLevel(ctx, person, w.agent.ID, ThreadAgentLevel{Autonomy: l, InstructionsVersion: version})
		return err
	}
	const op = model.ActorOperator
	level(w.bob, auto, false, false)
	level(w.cas, manage, false, false)
	w.patch(t, ThreadAgentPatch{Autonomy: &ask})
	level(w.cas, ask, false, false)
	if err := choose(w.cas, &auto, 1); err != nil {
		t.Fatal(err)
	}
	level(w.cas, auto, false, false)
	level(op, ask, false, false)
	level(w.bob, ask, false, false)
	p, err := o.actionPerson(ctx, w.cas, w.thread(t, w.cas))
	if err != nil || p.level != auto {
		t.Fatalf("a turn's level %+v, %v", p, err)
	}

	text := "Answer as a pirate."
	w.patch(t, ThreadAgentPatch{Instructions: &text})
	level(w.cas, manage, true, true)
	if p, err := o.actionPerson(ctx, w.cas, p.thread); err != nil || p.level != manage {
		t.Fatalf("a turn's level after the change %+v, %v", p, err)
	}
	if err := choose(w.cas, &auto, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("chosen for the older text: %v", err)
	}
	if err := choose(w.cas, nil, 2); err != nil {
		t.Fatal(err)
	}
	level(w.cas, manage, false, false)
	if err := choose(w.cas, &auto, 2); err != nil {
		t.Fatal(err)
	}
	level(w.cas, auto, false, false)

	// Any other choice stands through a change of the text.
	if err := choose(w.cas, &ask, 2); err != nil {
		t.Fatal(err)
	}
	w.patch(t, ThreadAgentPatch{Instructions: strp("Plain."), Autonomy: &auto})
	level(w.cas, ask, true, false)

	if err := choose(w.bob, &ask, 3); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the owner's own: %v", err)
	}
	bad := model.Autonomy("root")
	if err := choose(w.cas, &bad, 3); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown level: %v", err)
	}
	w.opens(t)
	if err := choose(w.cas, &ask, 3); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("without access: %v", err)
	}
}

// Only the owner changes an agent. For everyone else, the operator token
// included, it does not exist as something to change.
// Whoever uses a shared agent sets their own model preferences for it: they
// count for their threads alone, and only while they can use the agent.
func TestSharedAgentPreferencesArePersonal(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	ctx := t.Context()
	in := model.ModelPreferences{
		PreferenceScope: model.PreferenceScope{Scope: model.PreferenceAgent, ID: w.agent.ID},
		BlockedPlans:    []model.UsagePlan{{Kind: "claude", Account: "default"}},
	}
	settings := func(person string) int {
		t.Helper()
		v, err := w.o.ModelPreferences(ctx, person, w.as(t, person))
		if err != nil {
			t.Fatal(err)
		}
		return len(v.Settings)
	}
	saved, err := w.o.SetModelPreferences(ctx, w.cas, in, w.as(t, w.cas))
	if err != nil {
		t.Fatal(err)
	}
	if got := settings(w.cas); got != 1 {
		t.Fatalf("Cas has %d settings, want 1", got)
	}
	if got := settings(w.bob); got != 0 {
		t.Fatalf("the owner sees %d settings of Cas", got)
	}
	var refused *PreferenceError
	if err := w.o.chatRunFor(ctx, w.cas, w.thread(t, w.cas)).err; !errors.As(err, &refused) || refused.Refusals[0].Block.Scope != model.PreferenceAgent {
		t.Fatalf("Cas's own block: %v", err)
	}
	if err := w.o.chatRunFor(ctx, w.bob, w.thread(t, w.bob)).err; err != nil {
		t.Fatalf("the owner's thread: %v", err)
	}

	w.share(t, false)
	if got := settings(w.cas); got != 0 {
		t.Fatalf("Cas still sees %d settings of an agent out of reach", got)
	}
	in.Revision = saved.Revision
	if _, err := w.o.SetModelPreferences(ctx, w.cas, in, w.as(t, w.cas)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("preferences for an agent out of reach: %v", err)
	}
	w.share(t, true)
	if got := settings(w.cas); got != 1 {
		t.Fatalf("shared again: %d settings, want 1", got)
	}
}

func TestOnlyTheOwnerChangesAnAgent(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	o, ctx := w.o, t.Context()
	name, off := "Mine", false
	for _, person := range []string{w.cas, model.ActorOperator} {
		for what, in := range map[string]ThreadAgentPatch{
			"edit": {Name: &name}, "instructions": {Instructions: &name}, "link": {ProjectIDs: &[]string{w.pulse.ID}}, "unshare": {Shared: &off},
		} {
			if _, err := o.UpdateThreadAgent(ctx, person, w.agent.ID, in, w.as(t, person)); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s by %s: %v", what, person, err)
			}
		}
		if err := o.DeleteThreadAgent(ctx, person, w.agent.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("delete by %s: %v", person, err)
		}
		if may, err := o.mayChangeAgent(ctx, person, w.agent.ID); may || err != nil {
			t.Errorf("%s may change it: %v, %v", person, may, err)
		}
	}
	for id, want := range map[string]bool{w.agent.ID: true, "": false, "tag_none": false} {
		if may, err := o.mayChangeAgent(ctx, w.bob, id); may != want || err != nil {
			t.Errorf("the owner may change %q: %v, %v", id, may, err)
		}
	}
	if a := w.seen(t, w.bob); a.Name != "Release lead" || len(a.Projects) != 3 || !a.Shared {
		t.Fatalf("changed: %+v", a)
	}
}

// Without accounts there is nobody to share with.
func TestSharingNeedsAccounts(t *testing.T) {
	w := newSourceWorld(t)
	a, _ := w.linkedAgent(t, w.atlas.ID)
	on := true
	_, update := w.o.UpdateThreadAgent(t.Context(), chatOwner, a.ID, ThreadAgentPatch{Shared: &on}, w.reader())
	_, create := w.o.CreateThreadAgent(t.Context(), chatOwner, ThreadAgentInput{Name: "B", ProjectIDs: []string{w.atlas.ID}, Shared: true}, w.reader())
	for _, err := range []error{update, create} {
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("shared without accounts: %v", err)
		}
	}
}

// A group keeps a shared agent that is out of reach, unseen, through a change
// of its other agents.
func TestGroupKeepsAnUnavailableAgent(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	o, ctx := w.o, t.Context()
	own, err := o.CreateThreadAgent(ctx, w.cas, ThreadAgentInput{Name: "Own"}, w.as(t, w.cas))
	if err != nil {
		t.Fatal(err)
	}
	g, err := o.CreateThreadAgentGroup(ctx, w.cas, ThreadAgentGroupInput{Name: "Mine", AgentIDs: []string{w.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	w.share(t, false)
	if _, err := o.UpdateThreadAgentGroup(ctx, w.cas, g.ID, ThreadAgentGroupPatch{AgentIDs: &[]string{w.agent.ID}}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("put in while it is not shared: %v", err)
	}
	if g, err = o.UpdateThreadAgentGroup(ctx, w.cas, g.ID, ThreadAgentGroupPatch{AgentIDs: &[]string{own.ID}}); err != nil || !slices.Equal(g.AgentIDs, []string{own.ID}) {
		t.Fatalf("group %+v, %v", g, err)
	}
	w.share(t, true)
	groups, err := o.ListThreadAgentGroups(ctx, w.cas)
	if err != nil || len(groups[0].AgentIDs) != 2 {
		t.Fatalf("shared again %+v, %v", groups, err)
	}
	if g, err = o.UpdateThreadAgentGroup(ctx, w.cas, g.ID, ThreadAgentGroupPatch{AgentIDs: &[]string{own.ID}}); err != nil || len(g.AgentIDs) != 1 {
		t.Fatalf("taken out %+v, %v", g, err)
	}
}

// A thread keeps the name its person last used the agent under: a rename
// after it went out of their reach never shows.
func TestThreadKeepsTheNameLastUsed(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	thread := w.thread(t, w.cas)
	name := func() string {
		t.Helper()
		v, err := w.o.GetThread(t.Context(), w.cas, thread)
		if err != nil {
			t.Fatal(err)
		}
		return v.AgentName
	}
	w.patch(t, ThreadAgentPatch{Name: strp("Second")})
	if got := name(); got != "Second" {
		t.Fatalf("shared: %q", got)
	}
	actingTurn(t, w.o, w.cas, thread)
	off := false
	w.patch(t, ThreadAgentPatch{Name: strp("Private plans"), Shared: &off})
	if got := name(); got != "Second" {
		t.Fatalf("not shared: %q", got)
	}
}

// A change that opens or closes a shared agent to somebody is announced to
// everyone without saying what changed, so nobody learns who uses it.
func TestSharingIsAnnouncedToEveryone(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	ch, stop := w.o.bus.Subscribe()
	defer stop()
	told := func(change func()) map[string]bool {
		t.Helper()
		change()
		out := map[string]bool{}
		for {
			select {
			case ev := <-ch:
				if ev.Type == events.ThreadUpdated && ev.ThreadID == "" {
					out[ev.ThreadOwner] = true
				}
			case <-time.After(50 * time.Millisecond):
				return out
			}
		}
	}
	yes := true
	for what, change := range map[string]func(){
		"unshare": func() { w.share(t, false) },
		"disable": func() { w.user(t, w.bob, UpdateUserInput{Disabled: &yes}) },
	} {
		if got := told(change); len(got) != 4 || !got[w.cas] || !got[w.bob] || !got[model.ActorOperator] {
			t.Errorf("%s was told to %v", what, got)
		}
	}
}
