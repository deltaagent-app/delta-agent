package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

type agentPart struct {
	Name, Instructions string
	Projects           []string
}

func agentOf(t *testing.T, input []turnText) agentPart {
	t.Helper()
	var p agentPart
	if input[0].Role != turnAgentRole {
		t.Fatalf("no agent element first: %+v", input)
	}
	if err := json.Unmarshal([]byte(input[0].Content), &p); err != nil {
		t.Fatal(err)
	}
	if p.Projects == nil {
		t.Fatalf("the agent element does not say which projects are linked: %s", input[0].Content)
	}
	return p
}

// linkedAgent makes an agent with links and a thread of it.
func (w *sourceWorld) linkedAgent(t *testing.T, projects ...string) (*model.ThreadAgent, *model.AgentThread) {
	t.Helper()
	a, err := w.o.CreateThreadAgent(t.Context(), chatOwner, ThreadAgentInput{Name: "Lead", ProjectIDs: projects}, w.reader())
	if err != nil {
		t.Fatal(err)
	}
	th, err := w.o.CreateThreadFor(t.Context(), chatOwner, "Week", a.ID, w.reader())
	if err != nil || th.AgentID != a.ID {
		t.Fatalf("thread %+v, %v", th, err)
	}
	return a, th
}

func (w *sourceWorld) relink(t *testing.T, agent string, projects ...string) (*model.ThreadAgent, error) {
	t.Helper()
	if projects == nil {
		projects = []string{}
	}
	return w.o.UpdateThreadAgent(t.Context(), chatOwner, agent, ThreadAgentPatch{ProjectIDs: &projects}, w.reader())
}

// selection is what the thread shows as attached: project and access.
func (w *sourceWorld) selection(t *testing.T, thread string) map[string]string {
	t.Helper()
	v, err := w.o.GetThread(t.Context(), chatOwner, thread)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.DescribeThreadSources(t.Context(), chatOwner, v, w.reader()); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	if v.Sources != nil {
		for _, p := range v.Sources.Projects {
			out[p.ID] = p.Access
		}
	}
	return out
}

func droppedFor(src *model.TurnSources, project string) string {
	if src != nil {
		for _, d := range src.Dropped {
			if d.ID == project {
				return d.Reason
			}
		}
	}
	return ""
}

// lastDropped is why the thread's newest turn left the project out.
func (w *sourceWorld) lastDropped(t *testing.T, thread, project string) string {
	t.Helper()
	turns, err := w.o.st.TurnSources(t.Context(), chatOwner, thread)
	if err != nil {
		t.Fatal(err)
	}
	var newest int64
	for seq := range turns {
		newest = max(newest, seq)
	}
	return droppedFor(turns[newest], project)
}

// An agent works with its one linked project alone, for reading and for
// filing, however wide its owner's own access is.
func TestLinkedAgentIsConfinedToItsProject(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	a, err := o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "  Atlas   lead ", Instructions: "Answer in bullets.", ProjectIDs: []string{w.atlas.ID, w.atlas.ID}}, w.reader())
	if err != nil || a.Name != "Atlas lead" || len(a.Projects) != 1 || a.Projects[0].Name != "Atlas" {
		t.Fatalf("create %+v, %v", a, err)
	}
	th, err := o.CreateThreadFor(ctx, chatOwner, "Week", a.ID, w.reader())
	if err != nil {
		t.Fatal(err)
	}

	// Its project is attached from the start.
	input := w.turn(t, th.ID, "What changed?")
	if p := agentOf(t, input); p.Name != "Atlas lead" || p.Instructions != "Answer in bullets." || !slices.Equal(p.Projects, []string{"Atlas"}) {
		t.Fatalf("agent element %+v", p)
	}
	if b, raw := sourceData(t, input); len(b.Projects) != 1 || projectIn(b, w.atlas.ID) == nil {
		t.Fatalf("sources: %s", raw)
	}

	// Pulse is readable by the person, not for this agent.
	for _, projects := range [][]string{{w.pulse.ID}, {w.atlas.ID, w.pulse.ID}} {
		if _, err := o.SetThreadSources(ctx, chatOwner, th.ID, ThreadSourcesInput{Projects: projects, Range: lastWeek}, w.reader()); !errors.Is(err, ErrAgentBound) {
			t.Fatalf("attach %v: %v", projects, err)
		}
	}
	before := projectIssueCount(t, o, w.pulse.ID)
	if _, err := o.FileThreadProposals(ctx, chatOwner, th.ID, ThreadProposalsInput{ProjectID: w.pulse.ID, Proposals: []ThreadProposalInput{proposal("k", "Sneak")}}); !errors.Is(err, ErrAgentBound) {
		t.Fatalf("file into Pulse: %v", err)
	}
	if n := projectIssueCount(t, o, w.pulse.ID); n != before {
		t.Fatalf("Pulse has %d issues, had %d", n, before)
	}
	if out := fileProposals(t, o, chatOwner, th.ID, w.atlas.ID, proposal("k", "Fine")); !out[0].Created {
		t.Fatalf("file into Atlas: %+v", out[0])
	}

	// A selection stored some other way still reads the agent's project only.
	if _, _, err := o.st.SetThreadSources(ctx, chatOwner, th.ID, &model.ThreadSources{Projects: []string{w.pulse.ID, w.atlas.ID}, Range: lastWeek}); err != nil {
		t.Fatal(err)
	}
	if b, raw := sourceData(t, w.turn(t, th.ID, "Again?")); len(b.Projects) != 1 || strings.Contains(raw, "Pulse") || strings.Contains(raw, w.pulse.ID) {
		t.Fatalf("read outside the links: %s", raw)
	}

	// Access lost: the link gives nothing back, not even the name, and is
	// still there for its owner to remove.
	w.reaches[w.atlas.ID] = false
	input = w.turn(t, th.ID, "And now?")
	if p := agentOf(t, input); len(p.Projects) != 0 {
		t.Fatalf("agent element after losing access %+v", p)
	}
	if b, raw := sourceData(t, input); len(b.Projects) != 0 || strings.Contains(raw, "Atlas") {
		t.Fatalf("sources after losing access: %s", raw)
	}
	if got := w.lastDropped(t, th.ID, w.atlas.ID); got != model.SourceDroppedNoAccess {
		t.Fatalf("dropped as %q", got)
	}
}

// Links change at any time, and an existing thread with Work sources, a
// schedule and a report follows at its next turn.
func TestUnlinkingReachesAnExistingThread(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	a, th := w.linkedAgent(t, w.pulse.ID, w.atlas.ID)
	if got := w.selection(t, th.ID); len(got) != 2 || got[w.atlas.ID] != "ok" || got[w.pulse.ID] != "ok" {
		t.Fatalf("a new thread has %v attached", got)
	}
	input := w.turn(t, th.ID, "What changed?")
	if p := agentOf(t, input); !slices.Equal(p.Projects, []string{"Atlas", "Pulse"}) {
		t.Fatalf("agent element %+v", p)
	}
	if b, raw := sourceData(t, input); len(b.Projects) != 2 {
		t.Fatalf("sources: %s", raw)
	}
	fileProposals(t, o, chatOwner, th.ID, w.pulse.ID, proposal("p", "While linked"))

	var asked [][]turnText
	o.turns.run = func(_ context.Context, in []turnText, _ func(string)) (string, *model.Usage, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		asked = append(asked, slices.Clone(in))
		w.inputs = asked
		return wellFormed, nil, nil
	}
	sch := addSchedule(t, o, chatOwner, th.ID, weeklyInput())

	if a, err := w.relink(t, a.ID, w.atlas.ID); err != nil || len(a.Projects) != 1 {
		t.Fatalf("unlink Pulse: %+v, %v", a, err)
	}
	// The thread still shows it as attached, and why it gives nothing.
	if got := w.selection(t, th.ID); got[w.pulse.ID] != model.SourceAccessUnlinked || got[w.atlas.ID] != "ok" {
		t.Fatalf("selection %v", got)
	}
	// check asserts one input that leaves Pulse out without naming it.
	check := func(what string, input []turnText, src *model.TurnSources) {
		t.Helper()
		b, raw := sourceData(t, input)
		if len(b.Projects) != 1 || projectIn(b, w.atlas.ID) == nil || strings.Contains(raw, "Pulse") || strings.Contains(raw, w.pulse.ID) {
			t.Errorf("%s read: %s", what, raw)
		}
		if p := agentOf(t, input); !slices.Equal(p.Projects, []string{"Atlas"}) {
			t.Errorf("%s: agent element %+v", what, p)
		}
		if got := droppedFor(src, w.pulse.ID); got != model.SourceDroppedUnlinked {
			t.Errorf("%s: dropped as %q", what, got)
		}
	}
	turnSources := func() *model.TurnSources {
		t.Helper()
		v, err := o.GetThread(ctx, chatOwner, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil {
			t.Fatal(err)
		}
		return v.Messages[len(v.Messages)-2].Sources
	}
	check("the turn", w.turn(t, th.ID, "And now?"), turnSources())

	dueAt(t, o, chatOwner, sch, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	ran := ranSchedule(t, o, chatOwner, sch)
	if ran.LastRun.State != model.TurnCompleted {
		t.Fatalf("scheduled run %+v", ran.LastRun)
	}
	check("the schedule", asked[len(asked)-1], turnSources())

	v, err := o.st.GetThread(ctx, chatOwner, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	asReader := WithSourceReader(ctx, w.reader())
	read, err := o.readForReport(asReader, chatOwner, v, o.prepareThreadSources(asReader, chatOwner, th.ID), "Report")
	if err != nil || len(read.basis.Work) == 0 {
		t.Fatalf("report basis %+v, %v", read, err)
	}
	check("the report", read.input, read.basis.Work[len(read.basis.Work)-1])

	if _, err := o.FileThreadProposals(ctx, chatOwner, th.ID, ThreadProposalsInput{ProjectID: w.pulse.ID, Proposals: []ThreadProposalInput{proposal("q", "Too late")}}); !errors.Is(err, ErrAgentBound) {
		t.Fatalf("file into Pulse: %v", err)
	}

	// Without any link left nothing is read, and the turn says why for each.
	if _, err := w.relink(t, a.ID); err != nil {
		t.Fatal(err)
	}
	input = w.turn(t, th.ID, "Anything?")
	if b, raw := sourceData(t, input); len(b.Projects) != 0 || strings.Contains(raw, "Atlas") {
		t.Fatalf("read without links: %s", raw)
	}
	if p := agentOf(t, input); len(p.Projects) != 0 {
		t.Fatalf("agent element %+v", p)
	}
	for _, id := range []string{w.atlas.ID, w.pulse.ID} {
		if got := w.lastDropped(t, th.ID, id); got != model.SourceDroppedUnlinked {
			t.Fatalf("%s dropped as %q", id, got)
		}
	}
	if _, err := o.FileThreadProposals(ctx, chatOwner, th.ID, ThreadProposalsInput{ProjectID: w.atlas.ID, Proposals: []ThreadProposalInput{proposal("z", "No")}}); !errors.Is(err, ErrAgentBound) {
		t.Fatalf("file into Atlas: %v", err)
	}
	// Linked again, the attachment works again.
	if _, err := w.relink(t, a.ID, w.pulse.ID); err != nil {
		t.Fatal(err)
	}
	if b, raw := sourceData(t, w.turn(t, th.ID, "Back?")); len(b.Projects) != 1 || projectIn(b, w.pulse.ID) == nil {
		t.Fatalf("read after linking again: %s", raw)
	}
}

// The link of a deleted project stays and gives nothing: its agent never
// becomes one that reaches everything.
func TestAgentOfADeletedProjectReachesNothing(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	doomed := createTestProject(t, o, "Doomed", t.TempDir())
	w.reaches[doomed.ID] = true
	a, _ := w.linkedAgent(t, doomed.ID)
	archived := true
	if _, err := o.UpdateProject(ctx, doomed.ID, ProjectInput{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteProject(ctx, doomed.ID); err != nil {
		t.Fatal(err)
	}
	list, err := o.ListThreadAgents(ctx, chatOwner, w.reader())
	if err != nil || len(list) != 1 || len(list[0].Projects) != 1 || list[0].Projects[0] != (model.SourceProjectRef{ID: doomed.ID, Access: model.SourceAccessMissing}) {
		t.Fatalf("agents %+v, %v", list, err)
	}
	th, err := o.CreateThreadFor(ctx, chatOwner, "T", a.ID, w.reader())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetThreadSources(ctx, chatOwner, th.ID, ThreadSourcesInput{Projects: []string{w.atlas.ID}, Range: lastWeek}, w.reader()); !errors.Is(err, ErrAgentBound) {
		t.Fatalf("attach: %v", err)
	}
	if b, _ := sourceData(t, w.turn(t, th.ID, "?")); len(b.Projects) != 0 {
		t.Fatalf("read %+v", b.Projects)
	}
	if got := w.lastDropped(t, th.ID, doomed.ID); got != model.SourceDroppedMissing {
		t.Fatalf("dropped as %q", got)
	}
	// It may stay next to a new link, and goes only when left out.
	if a, err := w.relink(t, a.ID, doomed.ID, w.atlas.ID); err != nil || len(a.Projects) != 2 || a.Projects[0].ID != w.atlas.ID {
		t.Fatalf("add Atlas: %+v, %v", a, err)
	}
	if a, err := w.relink(t, a.ID, w.atlas.ID); err != nil || len(a.Projects) != 1 {
		t.Fatalf("remove the deleted one: %+v, %v", a, err)
	}
	if _, err := w.relink(t, a.ID, w.atlas.ID, doomed.ID); !errors.Is(err, ErrLinkNotFound) {
		t.Fatalf("link a deleted project: %v", err)
	}
}

// A project its owner can no longer open keeps its link through a save, and
// only a project they can open now can be added.
func TestSavingAnAgentKeepsLinksOutOfReach(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	a, _ := w.linkedAgent(t, w.atlas.ID, w.pulse.ID)
	w.reaches[w.pulse.ID] = false
	name := "Renamed"
	got, err := o.UpdateThreadAgent(t.Context(), chatOwner, a.ID, ThreadAgentPatch{Name: &name}, w.reader())
	want := []model.SourceProjectRef{{ID: w.atlas.ID, Name: "Atlas", Access: model.SourceAccessOK}, {ID: w.pulse.ID, Access: model.SourceAccessNone}}
	if err != nil || !slices.Equal(got.Projects, want) {
		t.Fatalf("rename: %+v, %v", got, err)
	}
	if got, err = w.relink(t, a.ID, w.pulse.ID); err != nil || !slices.Equal(got.Projects, want[1:]) {
		t.Fatalf("keep only the closed one: %+v, %v", got, err)
	}
	if _, err := w.relink(t, a.ID, w.pulse.ID, w.orbit.ID); !errors.Is(err, ErrLinkNotFound) {
		t.Fatalf("link Orbit: %v", err)
	}
	if got, err = w.relink(t, a.ID); err != nil || len(got.Projects) != 0 {
		t.Fatalf("remove it: %+v, %v", got, err)
	}
	if _, err := w.relink(t, a.ID, w.pulse.ID); !errors.Is(err, ErrLinkNotFound) {
		t.Fatalf("link it again without access: %v", err)
	}
	if _, err := w.relink(t, "agt_other", w.atlas.ID); !errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrLinkNotFound) {
		t.Fatalf("an unknown agent: %v", err)
	}
	archived := true
	if _, err := o.UpdateProject(t.Context(), w.atlas.ID, ProjectInput{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.relink(t, a.ID, w.atlas.ID); !errors.Is(err, ErrProjectArchived) {
		t.Fatalf("link an archived project: %v", err)
	}
}

// No link is no project; the built-in Agent is the one without a limit.
func TestAgentWithoutLinksReachesNoProject(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	a, th := w.linkedAgent(t)
	if a.Projects == nil || len(a.Projects) != 0 || a.LinksNotice {
		t.Fatalf("agent %+v", a)
	}
	if input := w.turn(t, th.ID, "Hello"); len(input) != 2 || len(agentOf(t, input).Projects) != 0 {
		t.Fatalf("input %+v", input)
	}
	builtIn, err := o.CreateThreadFor(ctx, chatOwner, "T", "", w.reader())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		thread string
		want   error
	}{{th.ID, ErrAgentBound}, {builtIn.ID, nil}} {
		for i, p := range []string{w.atlas.ID, w.pulse.ID} {
			if _, err := o.SetThreadSources(ctx, chatOwner, c.thread, ThreadSourcesInput{Projects: []string{p}, Range: lastWeek}, w.reader()); !errors.Is(err, c.want) {
				t.Errorf("attach %s: %v, want %v", p, err, c.want)
			}
			if _, err := o.FileThreadProposals(ctx, chatOwner, c.thread, ThreadProposalsInput{ProjectID: p, Proposals: []ThreadProposalInput{proposal(fmt.Sprint("k", i), "One")}}); !errors.Is(err, c.want) {
				t.Errorf("file into %s: %v, want %v", p, err, c.want)
			}
		}
	}
	// The built-in Agent is no wider than the person, and gets no agent
	// element.
	if _, err := o.SetThreadSources(ctx, chatOwner, builtIn.ID, ThreadSourcesInput{Projects: []string{w.orbit.ID}, Range: lastWeek}, w.reader()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("attach Orbit: %v", err)
	}
	if input := w.turn(t, builtIn.ID, "Hello"); input[0].Role != sourceRole {
		t.Fatalf("built-in input %+v", input)
	}

	// New instructions count from the next turn, and reports follow them.
	text := "Be thorough."
	if _, err := o.UpdateThreadAgent(ctx, chatOwner, a.ID, ThreadAgentPatch{Instructions: &text}, w.reader()); err != nil {
		t.Fatal(err)
	}
	if got := agentOf(t, w.turn(t, th.ID, "More")).Instructions; got != text {
		t.Fatalf("instructions %q", got)
	}
	v, err := o.st.GetThread(ctx, chatOwner, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	read, err := o.readForReport(ctx, chatOwner, v, nil, "Report")
	if err != nil || agentOf(t, read.input).Instructions != text {
		t.Fatalf("report input %+v, %v", read.input, err)
	}
}

// What a new thread has attached, by how many projects the agent links.
func TestStartProjects(t *testing.T) {
	agent := func(access ...string) *model.ThreadAgent {
		a := &model.ThreadAgent{}
		for i, x := range access {
			id := fmt.Sprintf("p%d", i)
			a.ProjectIDs = append(a.ProjectIDs, id)
			a.Projects = append(a.Projects, model.SourceProjectRef{ID: id, Access: x})
		}
		return a
	}
	ok := func(n int) []string { return slices.Repeat([]string{model.SourceAccessOK}, n) }
	for _, c := range []struct {
		access []string
		want   int
	}{
		{nil, 0}, {ok(1), 1}, {[]string{model.SourceAccessNone}, 1}, {ok(3), 3},
		{append(ok(2), model.SourceAccessNone, model.SourceAccessMissing, model.SourceAccessArchived), 2},
		{ok(maxSourceProjects), maxSourceProjects}, {ok(maxSourceProjects + 1), 0},
		{append(ok(maxSourceProjects), model.SourceAccessNone), maxSourceProjects},
	} {
		if got := startProjects(agent(c.access...)); len(got) != c.want {
			t.Errorf("%v: %v, want %d", c.access, got, c.want)
		}
	}
}

func TestThreadAgentInputIsChecked(t *testing.T) {
	w := newSourceWorld(t)
	many := make([]string, MaxAgentProjects+1)
	for i := range many {
		many[i] = fmt.Sprintf("prj_%d", i)
	}
	for _, c := range []struct {
		in   ThreadAgentInput
		want error
	}{
		{ThreadAgentInput{Name: "  "}, ErrInvalid},
		{ThreadAgentInput{Name: strings.Repeat("é", 81)}, ErrInvalid},
		{ThreadAgentInput{Name: "A", Instructions: strings.Repeat("x", maxAgentInstructions+1)}, ErrInvalid},
		{ThreadAgentInput{Name: "A", ProjectIDs: []string{w.atlas.ID, " "}}, ErrInvalid},
		{ThreadAgentInput{Name: "A", ProjectIDs: many}, ErrInvalid},
		{ThreadAgentInput{Name: "A", ProjectIDs: []string{w.atlas.ID, w.orbit.ID}}, ErrLinkNotFound},
	} {
		if _, err := w.o.CreateThreadAgent(t.Context(), chatOwner, c.in, w.reader()); !errors.Is(err, c.want) {
			t.Errorf("%.40q %.3q: %v, want %v", c.in.Name, c.in.ProjectIDs, err, c.want)
		}
	}
	if _, err := w.o.UpdateThreadAgent(t.Context(), chatOwner, "agt_any", ThreadAgentPatch{}, w.reader()); !errors.Is(err, ErrInvalid) {
		t.Errorf("an empty patch: %v", err)
	}
	// The agent's own instructions survive a history too long to send.
	long := strings.Repeat("x", 300<<10)
	raw, err := turnStdin([]turnText{{turnAgentRole, "{}"}, {"user", long}, {"assistant", long}, {"user", "q"}})
	if err != nil || !strings.Contains(string(raw), `"role":"agent"`) || strings.Contains(string(raw), "xxx") {
		t.Fatalf("stdin %d bytes, %v", len(raw), err)
	}
}
