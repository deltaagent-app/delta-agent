//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// movingProject is a project with a row of every kind and mode, on a server
// whose container engine answers.
type movingProject struct {
	o  *Orchestrator
	st *store.Store
	p  *model.Project
	// ids of the rows, by name.
	ids map[string]string
}

func newMovingProject(t *testing.T) *movingProject {
	t.Helper()
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: "docker"}, nil)
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Container.Enabled = true
		c.Agents.Allowed = []string{"claude", "codex", "opencode"}
		c.Agents.Custom = []config.CustomAgent{{Kind: "own", Label: "Own", Binary: "own"}}
	})
	ctx := context.Background()
	m := &movingProject{o: o, st: st, p: createTestProject(t, o, "Atlas", newGitRepo(t)), ids: map[string]string{}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, mode := range map[string]string{"tpl none": "", "tpl edit": "edit", "tpl cli": "cli", "tpl read": "read_only"} {
		r, err := o.CreateTemplate(ctx, m.p.ID, TemplateInput{Name: strp(name), Prompt: strp("do"), PermissionMode: strp(mode)})
		must(err)
		m.ids[name] = r.ID
	}
	every := 60
	for name, mode := range map[string]string{"sch cli": "cli", "sch full": "full", "sch edit": "edit"} {
		r, err := o.CreateSchedule(ctx, m.p.ID, ScheduleInput{Name: strp(name), Prompt: strp("do"), AgentKind: strp("claude"), IntervalMinutes: &every, PermissionMode: strp(mode)})
		must(err)
		m.ids[name] = r.ID
	}
	for name, mode := range map[string]string{"trg cli": "cli", "trg box": "sandbox"} {
		r, err := o.CreateTrigger(ctx, m.p.ID, TriggerInput{Name: strp(name), Prompt: strp("do"), AgentKind: strp("claude"), PermissionMode: strp(mode)})
		must(err)
		m.ids[name] = r.ID
	}
	// The project knows the tools of one connection and has decided about one.
	conn := mustCreateConnection(t, o, ConnectionInput{Name: strp("tickets"), Kind: strp("mcp"), Command: strp("tickets-mcp")})
	mustCreateConnection(t, o, ConnectionInput{Name: strp("wiki"), Kind: strp("mcp"), Command: strp("wiki-mcp")})
	must(st.SeeConnectionTools(ctx, m.p.ID, conn.ID, []model.ConnectionTool{
		{Tool: "get_one", Seen: "f1"}, {Tool: "get_all", Seen: "f2"}, {Tool: "add", Seen: "f3"}, {Tool: "delete", Seen: "f4"}}))
	must(st.DecideConnectionTools(ctx, m.p.ID, conn.ID, "", []model.ConnectionTool{{Tool: "delete", Setting: model.ToolRefuse, Decided: "f4"}}))
	m.ids["connection"] = conn.ID
	for _, r := range [][3]string{
		{"command", "prefix", "go test"}, {"edit", "path", "docs/**"}, {"tool", "server", "github"},
		{"tool", "server", "tickets/get_*"}, {"tool", "server", "tickets"}, {"tool", "server", "wiki"},
		{"fetch", "domain", "docs.example.org"}, {"fetch", "domain", "*.example.org"}, {"fetch", "domain", "wiki.internal"},
	} {
		rule, err := o.CreateDialogRule(ctx, m.p.ID, DialogRuleInput{Kind: strp(r[0]), Match: strp(r[1]), Pattern: strp(r[2])})
		must(err)
		m.ids[r[2]] = rule.ID
	}
	return m
}

func (m *movingProject) preview(t *testing.T, to string) *SandboxPreview {
	t.Helper()
	plan, err := m.o.PreviewSandboxMove(context.Background(), Human, m.p.ID, to)
	if err != nil {
		t.Fatalf("preview %s: %v", to, err)
	}
	return plan
}

// choices answers every open choice of plan with mode.
func choices(plan *SandboxPreview, mode string) []SandboxChoice {
	var out []SandboxChoice
	for _, c := range plan.Changes {
		if c.Choose {
			out = append(out, SandboxChoice{c.Kind, c.ID, mode})
		}
	}
	return out
}

func (m *movingProject) move(t *testing.T, in SandboxMoveInput) *model.Project {
	t.Helper()
	plan := m.preview(t, in.To)
	in.Revision = plan.Revision
	if in.Choices == nil {
		in.Choices = choices(plan, model.PermissionSandbox)
	}
	p, err := m.o.MoveProjectSandbox(context.Background(), Human, m.p.ID, in)
	if err != nil {
		t.Fatalf("move %s: %v", in.To, err)
	}
	return p
}

// stored is every value a move can touch, one line each.
func (m *movingProject) stored(t *testing.T) []string {
	t.Helper()
	f, err := m.st.SandboxFacts(context.Background(), m.p.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{fmt.Sprintf("project %s %s %s hosts=%v", f.Project.SandboxState(), f.Project.PermissionMode, f.Project.UnattendedPermissionMode, f.Project.SandboxSettings.Hosts)}
	for _, r := range f.Rows {
		out = append(out, fmt.Sprintf("%s %s=%q", r.Kind, r.Name, r.Mode))
	}
	for _, r := range f.Rules {
		out = append(out, fmt.Sprintf("rule %s %v", r.Pattern, r.Enabled))
	}
	for _, tr := range f.Trust {
		out = append(out, "trust "+tr.Agent)
	}
	for _, tool := range f.Tools {
		out = append(out, fmt.Sprintf("tool %s %q", tool.Tool, tool.Setting))
	}
	slices.Sort(out)
	return out
}

func moveChange(t *testing.T, changes []model.SandboxChange, id string) model.SandboxChange {
	t.Helper()
	i := slices.IndexFunc(changes, func(c model.SandboxChange) bool { return c.ID == id })
	if i < 0 {
		t.Fatalf("no change of %s", id)
	}
	return changes[i]
}

// The preview names each value, what it becomes and why; the move stores just
// that; going to the host restores every stored value.
func TestMoveIntoTheSandboxAndBack(t *testing.T) {
	m := newMovingProject(t)
	ctx := context.Background()
	before := m.stored(t)
	plan := m.preview(t, model.SandboxStateOn)
	for name, want := range map[string]model.SandboxChange{
		"tpl none": {From: "", To: "", Effect: model.SandboxEffectInherits},
		"tpl edit": {From: "edit", To: "ask", Effect: model.SandboxEffectNoQuestions},
		"tpl cli":  {From: "cli", To: "ask", Effect: model.SandboxEffectOwnRules},
		"tpl read": {From: "read_only", To: "read_only", Effect: model.SandboxEffectCommands},
		"sch cli":  {From: "cli", To: "", Effect: model.SandboxEffectOwnRules, Choose: true},
		"sch full": {From: "full", To: "full", Effect: model.SandboxEffectNoMachine},
		"sch edit": {From: "edit", To: "ask", Effect: model.SandboxEffectNoQuestions},
		"trg cli":  {From: "cli", To: "", Effect: model.SandboxEffectOwnRules, Choose: true},
		"trg box":  {From: "sandbox", To: "sandbox", Effect: model.SandboxEffectUnattended},
		// Rules: commands, edits and tools stop, a web address is a host.
		"go test": {Effect: model.SandboxEffectRuleStops}, "docs/**": {Effect: model.SandboxEffectRuleStops},
		// A rule for tools becomes a setting of those nobody decided about.
		"github": {Effect: model.SandboxEffectToolStops}, "wiki": {Effect: model.SandboxEffectToolUnknown},
		"tickets/get_*": {Effect: model.SandboxEffectToolAllowed}, "tickets": {Effect: model.SandboxEffectToolAllowed},
		"docs.example.org": {Effect: model.SandboxEffectHostAdded, Host: "docs.example.org"},
		"*.example.org":    {Effect: model.SandboxEffectHostAdded, Host: "*.example.org"},
		"wiki.internal":    {Effect: model.SandboxEffectHostPrivate, Host: "wiki.internal"},
	} {
		c := moveChange(t, plan.Changes, m.ids[name])
		if c.From != want.From || c.To != want.To || c.Effect != want.Effect || c.Choose != want.Choose || c.Host != want.Host {
			t.Errorf("%s = %+v, want %+v", name, c, want)
		}
	}
	if plan.Blocked || plan.Engine == nil || plan.Engine.Status != health.OK || plan.ClaudeWarning == nil || len(plan.Trust) != 2 {
		t.Errorf("plan = %+v", plan)
	}
	if got := m.stored(t); !slices.Equal(got, before) {
		t.Fatalf("the preview changed something:\n%v\n%v", before, got)
	}

	ctx = model.WithActor(ctx, model.Actor{ID: "usr_1", Name: "Robin"})
	in := SandboxMoveInput{To: model.SandboxStateOn, Revision: plan.Revision, Choices: choices(plan, model.PermissionReadOnly),
		AcceptClaudeWarning: true, Trust: []string{"claude"}}
	frames, unsubscribe := m.o.bus.Subscribe()
	defer unsubscribe()
	p, err := m.o.MoveProjectSandbox(ctx, Human, m.p.ID, in)
	if err != nil || !p.Sandbox || p.PermissionMode != "ask" || p.UnattendedPermissionMode != "sandbox" ||
		!slices.Equal(p.SandboxSettings.Hosts, []string{"docs.example.org", "*.example.org"}) {
		t.Fatalf("moved = %+v, %v", p, err)
	}
	// Settings follow the one, lists and pages of queued tasks the other.
	seen := map[events.Type]bool{}
	for len(frames) > 0 {
		seen[(<-frames).Type] = true
	}
	if !seen[events.SettingsUpdated] || !seen[events.QueueUpdated] {
		t.Errorf("published %v", seen)
	}
	history, err := m.o.SandboxMoves(ctx, Human, m.p.ID)
	if err != nil {
		t.Fatalf("history = %+v, %v", history, err)
	}
	moves := history.Moves
	if len(moves) != 1 || moves[0].By != "Robin" || moves[0].ByID != "usr_1" || moves[0].From != "host" || moves[0].To != "sandbox" {
		t.Fatalf("record = %+v, %v", moves, err)
	}
	// What is stored is what the preview said, with the choices filled in.
	for _, c := range plan.Changes {
		got := moveChange(t, moves[0].Changes, c.ID)
		if c.Kind == model.SandboxChangeUnattended || c.Kind == model.SandboxChangeDefault {
			continue
		}
		if c.Choose {
			c.To = model.PermissionReadOnly
		}
		if !reflect.DeepEqual(got, c) {
			t.Errorf("stored %+v, previewed %+v", got, c)
		}
	}
	tools, err := m.st.ConnectionTools(ctx, m.p.ID, m.ids["connection"])
	for _, tool := range tools {
		if want := map[bool]model.ToolSetting{true: model.ToolRefuse, false: model.ToolAllow}[tool.Tool == "delete"]; tool.Setting != want || tool.Decided != tool.Seen {
			t.Errorf("tool %s = %+v, want %s", tool.Tool, tool, want)
		}
	}
	if err != nil || len(tools) != 4 {
		t.Errorf("tools = %+v, %v", tools, err)
	}
	if sch, err := m.st.GetSchedule(ctx, m.ids["sch cli"]); err != nil || sch.PermissionMode != "read_only" {
		t.Errorf("the chosen schedule = %+v, %v", sch, err)
	}
	if _, err := m.st.AgentNotice(ctx, model.NoticeClaudeSkipPermissions); err != nil {
		t.Errorf("the warning: %v", err)
	}

	back := m.move(t, SandboxMoveInput{To: model.SandboxStateHost})
	if back.Sandbox || back.HostNote != nil {
		t.Errorf("back = %+v", back)
	}
	if got := m.stored(t); !slices.Equal(got, before) {
		t.Errorf("going to the host left:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
	// The accepted warning stays: it is the server's, not the project's.
	if _, err := m.st.AgentNotice(ctx, model.NoticeClaudeSkipPermissions); err != nil {
		t.Errorf("the warning after going to the host: %v", err)
	}
	history, _ = m.o.SandboxMoves(ctx, Human, m.p.ID)
	moves = history.Moves
	if len(moves) != 2 || moves[1].UndoneAt == nil || moves[0].Undoes != moves[1].ID {
		t.Errorf("records = %+v", moves)
	}
	if _, err := m.o.PreviewSandboxMove(ctx, Human, m.p.ID, model.SandboxStateOn); err != nil {
		t.Errorf("into the sandbox again: %v", err)
	}
}

// Going back leaves alone what somebody changed or made since.
func TestBackKeepsWhatChangedSince(t *testing.T) {
	m := newMovingProject(t)
	ctx := context.Background()
	m.move(t, SandboxMoveInput{To: model.SandboxStateOn})
	if _, err := m.o.UpdateTemplate(ctx, m.ids["tpl edit"], TemplateInput{PermissionMode: strp("full")}); err != nil {
		t.Fatal(err)
	}
	made, err := m.o.CreateTemplate(ctx, m.p.ID, TemplateInput{Name: strp("later"), Prompt: strp("do"), PermissionMode: strp("ask")})
	if err != nil {
		t.Fatal(err)
	}
	// Only the sandbox holds an agent a person added to a mode.
	own, err := m.o.CreateTemplate(ctx, m.p.ID, TemplateInput{Name: strp("own"), Prompt: strp("do"), AgentKind: strp("own"), PermissionMode: strp("ask")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.o.UpdateProjectSandbox(ctx, m.p.ID, SandboxProjectInput{Hosts: hostList("*.example.org", "new.test")}); err != nil {
		t.Fatal(err)
	}
	// The admin looks at one tool again and asks for it.
	if err := m.st.DecideConnectionTools(ctx, m.p.ID, m.ids["connection"], "", []model.ConnectionTool{{Tool: "get_one", Setting: model.ToolAsk, Decided: "f1"}}); err != nil {
		t.Fatal(err)
	}
	plan := m.preview(t, model.SandboxStateHost)
	for id, want := range map[string]string{
		m.ids["tpl edit"]: model.SandboxEffectEdited, m.ids["tpl cli"]: model.SandboxEffectRestored,
		made.ID: model.SandboxEffectMadeSince, own.ID: model.SandboxEffectCustomAgent,
	} {
		if c := moveChange(t, plan.Changes, id); c.Effect != want {
			t.Errorf("%s = %+v, want %s", c.Name, c, want)
		}
	}
	p := m.move(t, SandboxMoveInput{To: model.SandboxStateHost})
	if got := m.stored(t); !slices.Contains(got, `tool get_one "ask"`) || !slices.Contains(got, `tool get_all ""`) || !slices.Contains(got, `tool delete "refuse"`) {
		t.Errorf("tools after going to the host: %v", got)
	}
	if !slices.Equal(p.SandboxSettings.Hosts, []string{"new.test"}) {
		t.Errorf("hosts = %v", p.SandboxSettings.Hosts)
	}
	for id, want := range map[string]string{m.ids["tpl edit"]: "full", m.ids["tpl cli"]: "cli", made.ID: "ask", own.ID: "cli"} {
		if r, err := m.st.GetTemplate(ctx, id); err != nil || r.PermissionMode != want {
			t.Errorf("%s = %q, want %q (%v)", r.Name, r.PermissionMode, want, err)
		}
	}
}

func TestMoveIsRefused(t *testing.T) {
	m := newMovingProject(t)
	ctx := context.Background()
	before := m.stored(t)
	plan := m.preview(t, model.SandboxStateOn)
	good := SandboxMoveInput{To: model.SandboxStateOn, Revision: plan.Revision, Choices: choices(plan, model.PermissionAsk)}
	for name, change := range map[string]func(*SandboxMoveInput){
		"no revision":        func(in *SandboxMoveInput) { in.Revision = "" },
		"no choices":         func(in *SandboxMoveInput) { in.Choices = nil },
		"one choice short":   func(in *SandboxMoveInput) { in.Choices = in.Choices[1:] },
		"a mode that is not": func(in *SandboxMoveInput) { in.Choices = choices(plan, model.PermissionCLI) },
		"nothing to choose": func(in *SandboxMoveInput) {
			in.Choices = append(in.Choices, SandboxChoice{"template", m.ids["tpl edit"], "full"})
		},
		"trust nobody asks for": func(in *SandboxMoveInput) { in.Trust = []string{"opencode"} },
		"a note in the sandbox": func(in *SandboxMoveInput) { in.Note = strp("because") },
		"a note that is too long": func(in *SandboxMoveInput) {
			in.To, in.Choices, in.Note, in.Revision = "host", nil, strp(strings.Repeat("x", maxHostNote+1)), m.preview(t, "host").Revision
		},
		"nowhere": func(in *SandboxMoveInput) { in.To = "elsewhere" },
	} {
		in := good
		in.Choices = slices.Clone(good.Choices)
		change(&in)
		if _, err := m.o.MoveProjectSandbox(ctx, Human, m.p.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Anything the preview showed that is different now refuses the move.
	if _, err := m.o.UpdateTemplate(ctx, m.ids["tpl none"], TemplateInput{PermissionMode: strp("edit")}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.o.MoveProjectSandbox(ctx, Human, m.p.ID, good); err == nil || !strings.Contains(err.Error(), "changed since this preview") {
		t.Errorf("a stale preview: %v", err)
	}
	if _, err := m.o.UpdateTemplate(ctx, m.ids["tpl none"], TemplateInput{PermissionMode: strp("")}); err != nil {
		t.Fatal(err)
	}
	if got := m.stored(t); !slices.Equal(got, before) {
		t.Errorf("a refused move changed something:\n%v\n%v", before, got)
	}
	if moves, _ := m.st.SandboxMoves(ctx, m.p.ID, 0); len(moves) != 0 {
		t.Errorf("records = %+v", moves)
	}
	// A task that comes or goes is no change of the project.
	if err := m.st.CreateTask(ctx, model.Task{ID: "tsk_q", ProjectID: m.p.ID, Title: "q", Prompt: "q", RepoPath: m.p.Path, AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	if next := m.preview(t, model.SandboxStateOn); next.Queued != 1 || next.Revision != plan.Revision {
		t.Errorf("queued %d, revision %s was %s", next.Queued, next.Revision, plan.Revision)
	}
}

// No agent previews or makes a move, in a task or in Agent mode, and neither
// does the settings route.
func TestAgentsCannotMoveAProject(t *testing.T) {
	m := newMovingProject(t)
	ctx := context.Background()
	plan := m.preview(t, model.SandboxStateHost)
	for name, c := range map[string]Caller{"a task's agent": AgentCaller("tsk_1"), "an unknown one": AgentCaller(""), "Agent mode": {Agent: true, thread: true}} {
		if _, err := m.o.PreviewSandboxMove(ctx, c, m.p.ID, model.SandboxStateOn); !errors.Is(err, ErrHumanGate) {
			t.Errorf("%s previews: %v", name, err)
		}
		if _, err := m.o.SandboxMoves(ctx, c, m.p.ID); !errors.Is(err, ErrHumanGate) {
			t.Errorf("%s reads the moves: %v", name, err)
		}
		for _, to := range []string{model.SandboxStateOn, model.SandboxStateHost, model.SandboxBack} {
			in := SandboxMoveInput{To: to, Revision: plan.Revision, Note: strp("the graphics card")}
			if _, err := m.o.MoveProjectSandbox(ctx, c, m.p.ID, in); !errors.Is(err, ErrHumanGate) {
				t.Errorf("%s moves to %s: %v", name, to, err)
			}
		}
	}
	if _, err := m.o.UpdateProjectSandbox(ctx, m.p.ID, SandboxProjectInput{Enabled: boolp(true)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("the settings switch the sandbox: %v", err)
	}
	if p, _ := m.o.GetProject(ctx, m.p.ID); p.SandboxState() != model.SandboxStateHost {
		t.Errorf("state = %s", p.SandboxState())
	}
}

// Without an engine the preview says what to do, and the move is refused.
func TestMoveNeedsAnEngine(t *testing.T) {
	m := newMovingProject(t)
	m.o.ctr.mu.Lock()
	m.o.ctr.found = time.Time{}
	m.o.ctr.mu.Unlock()
	stubContainerRuntime(t, container.Runtime{}, errors.New("no docker and no podman"))
	plan := m.preview(t, model.SandboxStateOn)
	if !plan.Blocked || plan.Engine.Fix == nil || plan.Engine.Fix.Command != "docker info" {
		t.Errorf("engine = %+v", plan.Engine)
	}
	in := SandboxMoveInput{To: model.SandboxStateOn, Revision: plan.Revision, Choices: choices(plan, model.PermissionAsk)}
	if _, err := m.o.MoveProjectSandbox(context.Background(), Human, m.p.ID, in); err == nil || !strings.Contains(err.Error(), "cannot start there") {
		t.Errorf("move = %v", err)
	}
	// The host needs none.
	if p := m.move(t, SandboxMoveInput{To: model.SandboxStateHost, Note: strp("the graphics card")}); p.SandboxState() != model.SandboxStateHost {
		t.Errorf("state = %s", p.SandboxState())
	}
}

// On the host a project has a note when somebody wrote one. It can change
// there, goes away in the sandbox, and comes back with the project unless the
// admin writes another.
func TestTheNoteOfAProjectOnTheHost(t *testing.T) {
	m := newMovingProject(t)
	ctx := context.Background()
	before := m.stored(t)
	p := m.move(t, SandboxMoveInput{To: model.SandboxStateHost, Note: strp(" needs the graphics card ")})
	if p.Sandbox || p.HostNote == nil || p.HostNote.Note != "needs the graphics card" ||
		p.HostNote.By != model.OperatorActorName || p.HostNote.At.IsZero() {
		t.Fatalf("note = %+v", p.HostNote)
	}
	if got := m.stored(t); !slices.Equal(got, before) {
		t.Errorf("a note changed more than itself:\n%v\nbefore:\n%v", got, before)
	}
	in := SandboxMoveInput{To: model.SandboxStateHost, Revision: m.preview(t, model.SandboxStateHost).Revision, Note: strp("needs the graphics card")}
	if _, err := m.o.MoveProjectSandbox(ctx, Human, m.p.ID, in); err == nil || !strings.Contains(err.Error(), "on the host already") {
		t.Errorf("the same note again: %v", err)
	}
	if p = m.move(t, SandboxMoveInput{To: model.SandboxStateOn}); !p.Sandbox || p.HostNote != nil {
		t.Errorf("into the sandbox = %+v", p)
	}
	if p = m.move(t, SandboxMoveInput{To: model.SandboxStateHost}); p.SandboxState() != model.SandboxStateHost || p.HostNote == nil || p.HostNote.Note != "needs the graphics card" {
		t.Errorf("on the host again = %+v", p)
	}
	m.move(t, SandboxMoveInput{To: model.SandboxStateOn})
	if p = m.move(t, SandboxMoveInput{To: model.SandboxStateHost, Note: strp("Docker")}); p.HostNote == nil || p.HostNote.Note != "Docker" {
		t.Errorf("another note = %+v", p.HostNote)
	}
	if p = m.move(t, SandboxMoveInput{To: model.SandboxStateHost, Note: strp("")}); p.HostNote != nil {
		t.Errorf("no note = %+v", p.HostNote)
	}
	if got := m.stored(t); !slices.Equal(got, before) {
		t.Errorf("stored:\n%v\nbefore:\n%v", got, before)
	}
}

// A project goes from one to the other as often as an admin wants, and each
// time has the values of that side.
func TestChangingAsOftenAsWanted(t *testing.T) {
	m := newMovingProject(t)
	host := m.stored(t)
	var box []string
	for range 3 {
		m.move(t, SandboxMoveInput{To: model.SandboxStateOn})
		got := m.stored(t)
		if box == nil {
			box = got
		}
		if !slices.Equal(got, box) {
			t.Fatalf("in the sandbox:\n%v\nthe first time:\n%v", got, box)
		}
		m.move(t, SandboxMoveInput{To: model.SandboxStateHost})
		if got := m.stored(t); !slices.Equal(got, host) {
			t.Fatalf("on the host:\n%v\nat first:\n%v", got, host)
		}
	}
	if h, err := m.o.SandboxMoves(context.Background(), Human, m.p.ID); err != nil || len(h.Moves) != 6 {
		t.Errorf("history = %+v, %v", h, err)
	}
}

// The names from before the host was one state still work in a request.
func TestOldNamesOfTheHost(t *testing.T) {
	for _, old := range []string{"outside", "off", "back"} {
		t.Run(old, func(t *testing.T) {
			m := newMovingProject(t)
			before := m.stored(t)
			m.move(t, SandboxMoveInput{To: model.SandboxStateOn})
			p := m.move(t, SandboxMoveInput{To: old, Reason: "the graphics card"})
			if p.SandboxState() != model.SandboxStateHost || p.HostNote == nil || p.HostNote.Note != "the graphics card" {
				t.Errorf("project = %+v", p)
			}
			if got := m.stored(t); !slices.Equal(got, before) {
				t.Errorf("stored:\n%v\nbefore:\n%v", got, before)
			}
		})
	}
}

// A run keeps the note it started under; a task that waits shows its
// project's.
func TestTaskShowsWhereItRuns(t *testing.T) {
	why := &model.HostNote{Note: "the graphics card", By: "Robin", At: time.Now().UTC().Truncate(time.Millisecond)}
	move := func(l *sandboxLaunch, w store.SandboxWrite) {
		t.Helper()
		if _, err := l.st.MoveProjectSandbox(context.Background(), l.task.ProjectID, func(*store.SandboxFacts) (*store.SandboxWrite, error) {
			return &w, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	note := func(l *sandboxLaunch) {
		move(l, store.SandboxWrite{Note: why, Move: model.SandboxMove{From: "host", To: "host"}})
	}
	l := launchInProject(t, false, "claude", model.PermissionAsk, nil, note)
	ctx := context.Background()
	if l.run.Sandbox != nil || l.run.HostNote == nil || l.run.HostNote.Note != why.Note {
		t.Fatalf("run = %+v", l.run)
	}
	check := func(id, want string) {
		t.Helper()
		v, err := l.o.GetTask(ctx, id)
		if err != nil || v.SandboxState != want || (v.HostNote != nil) != (want == "host") {
			t.Errorf("%s: state %q, note %+v, %v; want %s", id, v.SandboxState, v.HostNote, err, want)
		}
		list, err := l.o.ListTasks(ctx, store.TaskFilter{ProjectID: l.task.ProjectID})
		for _, s := range list {
			if s.ID == id && s.SandboxState != want {
				t.Errorf("%s in the list: %q, want %s (%v)", id, s.SandboxState, want, err)
			}
		}
	}
	if err := l.st.CreateTask(ctx, model.Task{ID: "tsk_waits", ProjectID: l.task.ProjectID, Title: "w", Prompt: "w", RepoPath: l.repo, AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	check(l.task.ID, "host")
	check("tsk_waits", "host")
	// The project moves: what runs finishes as it started, what waits follows.
	move(&l, store.SandboxWrite{Sandbox: true, Move: model.SandboxMove{From: "host", To: "sandbox"}})
	check(l.task.ID, "host")
	check("tsk_waits", "sandbox")
	// A task without a project runs on the host.
	if err := l.st.CreateTask(ctx, model.Task{ID: "tsk_unfiled", Title: "u", Prompt: "u", RepoPath: l.repo, AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	if v, err := l.o.GetTask(ctx, "tsk_unfiled"); err != nil || v.SandboxState != "host" {
		t.Errorf("unfiled = %+v, %v", v, err)
	}
}

// A project made in the sandbox has the modes of the sandbox, and can go to
// the host like any other: there its modes keep their names, and the plan says
// what each means.
func TestAProjectMadeInTheSandboxGoesToTheHost(t *testing.T) {
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: "docker"}, nil)
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	ctx := context.Background()
	p, err := o.CreateProject(ctx, ProjectInput{RunsIn: "sandbox", Name: strp("Atlas"), Path: strp(newGitRepo(t))})
	if err != nil || !p.Sandbox || p.PermissionMode != model.PermissionAsk || p.UnattendedPermissionMode != model.PermissionSandbox {
		t.Fatalf("new project = %+v, %v", p, err)
	}
	if h, err := o.SandboxMoves(ctx, Human, p.ID); err != nil || len(h.Moves) != 1 || h.Moves[0].From != "" {
		t.Errorf("history = %+v, %v", h, err)
	}
	full, err := o.CreateTemplate(ctx, p.ID, TemplateInput{Name: strp("full"), Prompt: strp("do"), PermissionMode: strp("full")})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := o.PreviewSandboxMove(ctx, Human, p.ID, model.SandboxStateHost)
	if err != nil {
		t.Fatal(err)
	}
	if c := moveChange(t, plan.Changes, full.ID); c.From != "full" || c.To != "full" || c.Effect != model.SandboxEffectOnHostFull {
		t.Errorf("full on the host = %+v", c)
	}
	if p, err = o.MoveProjectSandbox(ctx, Human, p.ID, SandboxMoveInput{To: "host", Revision: plan.Revision}); err != nil ||
		p.SandboxState() != "host" || p.PermissionMode != "ask" || p.UnattendedPermissionMode != "sandbox" || p.HostNote != nil {
		t.Errorf("on the host = %+v, %v", p, err)
	}
}

func TestHostOfRule(t *testing.T) {
	for pattern, want := range map[string]string{
		"github.com": model.SandboxEffectHostAdded, "*.golang.org": model.SandboxEffectHostAdded,
		"API.listed.test": model.SandboxEffectHostListed, "192.0.2.7": model.SandboxEffectHostAdded,
		"127.0.0.1": model.SandboxEffectHostPrivate, "10.1.2.3": model.SandboxEffectHostPrivate, "169.254.1.1": model.SandboxEffectHostPrivate,
		"wiki": model.SandboxEffectHostPrivate, "nas.local": model.SandboxEffectHostPrivate, "db.internal": model.SandboxEffectHostPrivate,
		"*.lan.example": model.SandboxEffectHostAdded, "a b": model.SandboxEffectHostInvalid,
	} {
		if _, got := hostOfRule(pattern, []string{"api.listed.test"}); got != want {
			t.Errorf("%s: %s, want %s", pattern, got, want)
		}
	}
}

// The project's approval rules stopped with the move: one that matches answers
// nothing for a run in the sandbox, and still does for one outside it.
func TestRulesStopInTheSandbox(t *testing.T) {
	m := newMovingProject(t)
	d := &model.Dialog{ID: "dlg_1", Options: []model.DialogOption{{Label: "Yes"}, {Label: "No"}},
		Request: &model.DialogRequest{Kind: model.DialogRequestCommand, Command: "go test ./..."}}
	for name, recipe := range map[string]*model.SandboxRecipe{"outside": nil, "in the sandbox": {}} {
		m.o.mu.Lock()
		m.o.active["tsk_r"] = &activeRun{run: model.Run{ID: "run_r", Sandbox: recipe}}
		m.o.mu.Unlock()
		in := m.o.inSandbox("tsk_r", "run_r")
		claim, outcome := m.o.claimRule("tsk_r", "run_r", m.p.ID, d, claimOffer)
		if in != (recipe != nil) || recipe != nil && (claim != nil || outcome != ruleNone) || recipe == nil && outcome == ruleNone {
			t.Errorf("%s: in the sandbox %v, claim %+v, outcome %v", name, in, claim, outcome)
		}
	}
	m.o.mu.Lock()
	delete(m.o.active, "tsk_r")
	m.o.mu.Unlock()
}
