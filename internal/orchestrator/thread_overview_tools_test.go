package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

// overviewTools are the tools of a turn of an agent of owner, linked to
// projects.
func overviewTools(t *testing.T, o *Orchestrator, owner string, projects ...string) *TurnTools {
	t.Helper()
	thread := agentThread(t, o, owner, model.AutonomyAutopilot, projects...)
	turn, _, err := o.st.StartThreadTurn(t.Context(), owner, thread, newTestKey(), "What waits?", 0)
	if err != nil {
		t.Fatal(err)
	}
	tools := must(o.openTurnTools(t.Context(), owner, thread, turn.Seq, turnTaint{}))(t)
	t.Cleanup(tools.end)
	return tools
}

func readTool(t *testing.T, tools *TurnTools, name string, input map[string]any) string {
	t.Helper()
	if input == nil {
		input = map[string]any{}
	}
	a := callTool(t, tools, toolCall{name, input})
	if a.failed {
		t.Fatalf("%s: %s", name, a.text)
	}
	if !strings.Contains(a.text, "Untrusted") {
		t.Errorf("%s is not marked as untrusted: %s", name, a.text)
	}
	return string(a.Data)
}

func wants(t *testing.T, name, got string, has, hasNot []string) {
	t.Helper()
	for _, s := range has {
		if !strings.Contains(got, s) {
			t.Errorf("%s misses %q: %s", name, s, got)
		}
	}
	for _, s := range hasNot {
		if strings.Contains(got, s) {
			t.Errorf("%s holds %q: %s", name, s, got)
		}
	}
}

// What waits, a search and insights hold the linked projects the person
// reaches and nothing else, not even in a total.
func TestOverviewToolsStayInReach(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	o.UnlockSecrets(keyTestToken)
	tools := overviewTools(t, o, chatOwner, w.atlas.ID)
	outside := []string{"Pulse", "Orbit", "tsk_pulse", "tsk_orbit", "42.42", sourcePromptCanary, sourceDescriptionCanary}

	now := time.Now().UTC()
	if err := o.st.CreateTask(t.Context(), model.Task{ID: "tsk_asks", ProjectID: w.atlas.ID, Title: "Atlas asks", Prompt: "do it",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskNeedsInput, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := o.st.CreateRun(t.Context(), model.Run{ID: "run_asks", TaskID: "tsk_asks", Attempt: 1, AgentKind: "claude",
		HerdrSession: "test", Status: model.RunEnded, StartedAt: now, LastActivityAt: now}); err != nil {
		t.Fatal(err)
	}

	waiting := readTool(t, tools, "get_waiting", nil)
	wants(t, "get_waiting", waiting, []string{`"tsk_atlas"`, "Atlas review me", "Atlas login bug", w.atlasIssue, `"tsk_asks"`, `"waits_for":`, `"total":3`, screenWaiting}, outside)

	// A brief is searched, never returned.
	found := readTool(t, tools, "search_work", map[string]any{"query": sourcePromptCanary})
	wants(t, "search_work by brief", found, []string{`"tsk_atlas"`}, outside)
	found = readTool(t, tools, "search_work", map[string]any{"query": "login"})
	wants(t, "search_work issues", found, []string{w.atlasIssue}, outside)

	one := readTool(t, tools, "get_insights", map[string]any{"project_id": w.atlas.ID})
	wants(t, "get_insights", one, []string{`"project":"Atlas"`, `"cost_usd":1.5`, screenInsights}, outside)
	all := readTool(t, tools, "get_insights", nil)
	wants(t, "get_insights of all", all, []string{"Atlas", `"cost_usd":1.5`, screenAllProjects}, append(outside, "43.92"))

	for name, input := range map[string]map[string]any{
		"get_waiting":  {"project_id": w.orbit.ID},
		"search_work":  {"query": "Orbit", "project_id": w.orbit.ID},
		"get_insights": {"project_id": w.orbit.ID},
	} {
		if a := callTool(t, tools, toolCall{name, input}); !a.failed || strings.Contains(a.text, "Orbit") {
			t.Errorf("%s of an unlinked project: %s", name, a.text)
		}
	}

	// A link opens nothing its person cannot.
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.atlas.ID, Role: userauth.RoleOperator})
	theirs := overviewTools(t, o, cas, w.atlas.ID)
	relink(t, o, cas, theirs.thread, w.atlas.ID, w.orbit.ID)
	got := readTool(t, theirs, "search_work", map[string]any{"query": "review"}) + readTool(t, theirs, "get_waiting", nil) +
		readTool(t, theirs, "get_insights", nil)
	wants(t, "a limited person", got, []string{"Atlas"}, outside)
}

func TestLimitsTool(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	resets := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	read := time.Now().UTC()
	usage := &fakeUsage{}
	usage.set(limits.Provider{Kind: "claude", Account: "default", Label: "Claude", Plan: "Max", Status: limits.StatusOK, UpdatedAt: &read,
		Windows: []limits.Window{{Key: "session", Label: "Session", Percent: 62, ResetsAt: &resets}, {Key: "weekly", Label: "Weekly", Percent: 104, Limited: true}}})
	o.SetUsageSource(usage)
	name := "attic"
	runner := must(o.CreateRunner(t.Context(), RunnerInput{Name: &name}))(t)
	o.UnlockSecrets(keyTestToken)

	// Limits belong to no project, so an agent linked to none reads them.
	tools := overviewTools(t, o, chatOwner)
	got := readTool(t, tools, "get_limits", nil)
	wants(t, "get_limits", got, []string{`"subscription":"Claude"`, `"plan":"Max"`, `"used_percent":62`, `"left_percent":38`,
		`"resets_at":"` + resets.Format(time.RFC3339) + `"`, `"left_percent":0`, `"used_up":true`, "Runner attic is not connected"},
		[]string{runner.Token})

	// With the secrets key locked and a value sealed nothing can be masked: the
	// figures stay, and a runner is named by its id.
	sealConnection(t, o)
	o.forgetSecretsKey()
	wants(t, "get_limits while locked", readTool(t, tools, "get_limits", nil), []string{`"left_percent":38`, runner.Runner.ID}, []string{"attic"})

	o.SetUsageSource(nil)
	wants(t, "get_limits without readings", readTool(t, tools, "get_limits", nil), []string{"no usage reading"}, []string{"Claude"})
}

func TestMemberConnectionAndRunnerTools(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	o.UnlockSecrets(keyTestToken)
	const secret, address = "sk-canary-0123456789abcdef", "https://mcp.canary.example/path"
	str := func(s string) *string { return &s }
	all, projects := string(model.ShareAll), string(model.ShareProjects)
	for name, scope := range map[string][]string{"everywhere": nil, "for-atlas": {w.atlas.ID}, "for-orbit": {w.orbit.ID}} {
		in := ConnectionInput{Name: str(name), Kind: str("mcp"), Transport: str("http"), URL: str(address), Scope: &all,
			Headers: map[string]*string{"Authorization": str("Bearer " + secret)}}
		if scope != nil {
			in.Scope, in.Projects = &projects, &scope
		}
		mustCreateConnection(t, o, in)
	}
	name := "attic"
	runner := must(o.CreateRunner(t.Context(), RunnerInput{Name: &name, Labels: &[]string{"gpu"}}))(t)

	tools := overviewTools(t, o, chatOwner, w.atlas.ID)
	conns := readTool(t, tools, "list_connections", nil)
	wants(t, "list_connections", conns, []string{"everywhere", "for-atlas", `"projects":["Atlas"]`, screenConnections, `"value_names":["Authorization"]`},
		[]string{"for-orbit", "Orbit", secret, address, "canary.example"})
	runners := readTool(t, tools, "list_runners", nil)
	wants(t, "list_runners", runners, []string{"attic", "gpu", `"connected":false`, screenRunners}, []string{runner.Token, runner.Runner.ID})
	wants(t, "list_members without accounts", readTool(t, tools, "list_members", nil), []string{"no accounts", `"total":0`}, nil)

	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.atlas.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: w.orbit.ID, Role: userauth.RoleViewer})
	// What a connection's values are called is for who may change it.
	wants(t, "an operator's connections", readTool(t, overviewTools(t, o, cas, w.atlas.ID), "list_connections", nil),
		[]string{"everywhere", "Only an admin"}, []string{"connection_id", "Authorization", secret, address})
	// An operator sees names and roles, an admin also who reaches what.
	operator := readTool(t, overviewTools(t, o, cas, w.atlas.ID), "list_members", nil)
	wants(t, "an operator's members", operator, []string{`"username":"ada"`, `"username":"cas"`, `"the_person":true`},
		[]string{"Atlas", "Orbit", "every_project", screenMembers, "password"})
	var ada string
	for _, u := range must(o.ListUsers(t.Context()))(t) {
		if u.Username == "ada" {
			ada = u.ID
		}
	}
	admin := readTool(t, overviewTools(t, o, ada, w.atlas.ID), "list_members", nil)
	wants(t, "an admin's members", admin, []string{`"projects":["Atlas (operator)"]`, `"every_project":true`, screenMembers},
		[]string{"Orbit", "password"})

	// An account that may only look has no turn.
	if _, err := o.UpdateUser(t.Context(), cas, UpdateUserInput{Role: str(userauth.RoleViewer)}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.actionOwner(t.Context(), cas, tools.thread); err == nil {
		t.Error("a viewer's turn can read")
	}
}

// sealConnection stores a value under the secrets key, for every project.
func sealConnection(t *testing.T, o *Orchestrator) {
	t.Helper()
	value := "sk-canary-0123456789abcdef"
	name, kind, transport, url := "sealed", "mcp", "http", "https://mcp.example"
	mustCreateConnection(t, o, ConnectionInput{Name: &name, Kind: &kind, Transport: &transport, URL: &url,
		Headers: map[string]*string{"Authorization": &value}})
}

// While the secrets key is locked no title is shown unmasked.
func TestOverviewToolsWhileLocked(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	o.UnlockSecrets(keyTestToken)
	sealConnection(t, o)
	tools := overviewTools(t, o, chatOwner, w.atlas.ID)
	o.forgetSecretsKey()
	wants(t, "get_waiting while locked", readTool(t, tools, "get_waiting", nil), []string{"tsk_atlas"}, []string{"Atlas review me", "Atlas login bug"})
	wants(t, "search_work while locked", readTool(t, tools, "search_work", map[string]any{"query": "review"}), []string{"tsk_atlas"}, []string{"Atlas review me"})
	if a := callTool(t, tools, toolCall{"list_connections", map[string]any{}}); !a.failed {
		t.Errorf("list_connections while locked: %s", a.text)
	}
}

func TestListArchivedProjects(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	o.UnlockSecrets(keyTestToken)
	// Linked while they were open.
	tools := overviewTools(t, o, chatOwner, w.atlas.ID, w.pulse.ID)
	yes := true
	for _, id := range []string{w.pulse.ID, w.orbit.ID} {
		if _, err := o.UpdateProject(t.Context(), id, ProjectInput{Archived: &yes}); err != nil {
			t.Fatal(err)
		}
	}
	var list sourceList[struct {
		Name string `json:"name"`
	}]
	if err := json.Unmarshal([]byte(readTool(t, tools, "list_projects", map[string]any{"archived": true})), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || list.Items[0].Name != "Pulse" {
		t.Errorf("archived projects %+v", list)
	}
	wants(t, "open projects", readTool(t, tools, "list_projects", nil), []string{"Atlas"}, []string{"Pulse", "Orbit"})
	wants(t, "search", readTool(t, tools, "search_work", map[string]any{"query": "review"}), []string{"tsk_atlas"}, []string{"tsk_pulse"})
	wants(t, "waiting", readTool(t, tools, "get_waiting", nil), []string{"tsk_atlas"}, []string{"tsk_pulse"})
}
