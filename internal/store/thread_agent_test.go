package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Deleting an agent erases it and its threads from the file, and leaves
// other agents' threads and the built-in Agent's alone.
func TestDeletingAThreadAgentErasesItsThreads(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op, word = model.ActorOperator, "quokkainstructions5521"
	gone, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "Gone", Instructions: word, ProjectIDs: []string{"prj_1", "prj_quokkalink"}}, 2)
	if err != nil || !slices.Equal(gone.ProjectIDs, []string{"prj_1", "prj_quokkalink"}) || gone.LinksNotice {
		t.Fatalf("create %+v, %v", gone, err)
	}
	kept, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "Kept"}, 2)
	if err != nil || len(kept.ProjectIDs) != 0 || kept.LinksNotice {
		t.Fatalf("create %+v, %v", kept, err)
	}
	if _, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "Third"}, 2); !errors.Is(err, ErrThreadAgentsFull) {
		t.Fatalf("over the limit: %v", err)
	}
	doomed, err := s.CreateThreadFor(ctx, op, word+" title", gone.ID, &model.ThreadSources{Projects: []string{"prj_1"}})
	if err != nil || doomed.AgentID != gone.ID {
		t.Fatalf("thread %+v, %v", doomed, err)
	}
	other, err := s.CreateThreadFor(ctx, op, "Other", kept.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := s.CreateThread(ctx, op, "Plain")
	if err != nil {
		t.Fatal(err)
	}
	if plain.AgentID != "" || plain.AgentOff != "" {
		t.Fatalf("built-in agent: %+v", plain)
	}
	if got, err := s.GetThreadAgent(ctx, op, gone.ID); err != nil || got.Threads != 1 {
		t.Fatalf("count %+v, %v", got, err)
	}

	// Another person neither sees, uses, changes nor deletes it.
	const eve = "usr_eve"
	name := "Mine"
	_, getErr := s.GetThreadAgent(ctx, eve, gone.ID)
	_, useErr := s.CreateThreadFor(ctx, eve, "Eve", gone.ID, nil)
	_, patchErr := s.UpdateThreadAgent(ctx, eve, gone.ID, ThreadAgentPatch{Name: &name, ProjectIDs: &[]string{}})
	_, _, deleteErr := s.DeleteThreadAgent(ctx, eve, gone.ID)
	for _, err := range []error{getErr, useErr, patchErr, deleteErr} {
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("another person: %v", err)
		}
	}

	threads, others, err := s.DeleteThreadAgent(ctx, op, gone.ID)
	if err != nil || len(threads) != 1 || threads[0] != doomed.ID || others {
		t.Fatalf("delete %v, %v, %v", threads, others, err)
	}
	if _, err := s.GetThread(ctx, op, doomed.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("its thread: %v", err)
	}
	for _, id := range []string{other.ID, plain.ID} {
		if _, err := s.GetThread(ctx, op, id); err != nil {
			t.Fatalf("another thread went too: %v", err)
		}
	}
	for _, w := range []string{word, "prj_quokkalink"} {
		if n := onDisk(t, s, w); n != 0 {
			t.Fatalf("%d copies of %s left on disk", n, w)
		}
	}
}

// Links are replaced as a set, only when the patch names them, and keep
// their order.
func TestThreadAgentLinksChange(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	a, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "A", ProjectIDs: []string{"prj_b", "prj_a"}}, 5)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "B", ProjectIDs: []string{"prj_a"}}, 5)
	if err != nil {
		t.Fatal(err)
	}
	name := "Renamed"
	for _, c := range []struct {
		patch ThreadAgentPatch
		want  []string
	}{
		{ThreadAgentPatch{Name: &name}, []string{"prj_b", "prj_a"}},
		{ThreadAgentPatch{ProjectIDs: &[]string{"prj_c", "prj_a"}}, []string{"prj_a", "prj_c"}},
		{ThreadAgentPatch{ProjectIDs: &[]string{}}, []string{}},
	} {
		got, err := s.UpdateThreadAgent(ctx, op, a.ID, c.patch)
		if err != nil || !slices.Equal(got.ProjectIDs, c.want) || got.Name != name {
			t.Fatalf("%+v: %+v, %v", c.patch, got, err)
		}
	}
	// An agent without links allows nothing; only the built-in one allows all.
	none, err := s.GetThreadAgent(ctx, op, a.ID)
	if err != nil || none.Allows("prj_a") || none.Allows("") || !(*model.ThreadAgent)(nil).Allows("prj_a") {
		t.Fatalf("no links %+v, %v", none, err)
	}
	if got, err := s.GetThreadAgent(ctx, op, other.ID); err != nil || !got.Allows("prj_a") || got.Allows("prj_c") {
		t.Fatalf("the other agent %+v, %v", got, err)
	}
}

// The upgrade: a bound agent keeps its project as its only link, also when
// that project is gone; a general one reaches nothing and is flagged for its
// owner until they dismiss that or link a project.
func TestThreadAgentLinksUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "agents.db")
	old := openSchema(t, path, 101)
	for _, q := range []string{
		`INSERT INTO project(id, name, path, created_at, updated_at) VALUES ('prj_live', 'Live', '/tmp/live', 1, 1)`,
		`INSERT INTO app_user(id, username, role, created_at, updated_at) VALUES ('usr_bob', 'bob', 'operator', 1, 1)`,
		`INSERT INTO thread_agent(id, owner_user_id, name, project_id, created_at, updated_at) VALUES
			('agt_bound', NULL, 'Bound', 'prj_live', 1, 1), ('agt_gone', NULL, 'Gone', 'prj_deleted', 2, 2),
			('agt_general', NULL, 'General', NULL, 3, 3), ('agt_second', NULL, 'Second', NULL, 4, 4),
			('agt_bob', 'usr_bob', 'Bob', NULL, 5, 5)`,
	} {
		if _, err := old.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	const op = model.ActorOperator
	check := func(owner string, want map[string]bool, links map[string][]string) {
		t.Helper()
		agents, err := s.ListThreadAgents(ctx, owner)
		if err != nil || len(agents) != len(want) {
			t.Fatalf("agents %+v, %v", agents, err)
		}
		for _, a := range agents {
			if a.LinksNotice != want[a.ID] || !slices.Equal(a.ProjectIDs, links[a.ID]) {
				t.Errorf("%s: notice %v, links %v", a.ID, a.LinksNotice, a.ProjectIDs)
			}
		}
	}
	links := map[string][]string{"agt_bound": {"prj_live"}, "agt_gone": {"prj_deleted"}}
	check(op, map[string]bool{"agt_bound": false, "agt_gone": false, "agt_general": true, "agt_second": true}, links)

	// Linking a project answers it for that agent; an edit without links, or
	// to none, does not.
	name := "Still general"
	for _, p := range []struct {
		id    string
		patch ThreadAgentPatch
	}{{"agt_general", ThreadAgentPatch{ProjectIDs: &[]string{"prj_live"}}}, {"agt_second", ThreadAgentPatch{Name: &name}}, {"agt_second", ThreadAgentPatch{ProjectIDs: &[]string{}}}} {
		if _, err := s.UpdateThreadAgent(ctx, op, p.id, p.patch); err != nil {
			t.Fatal(err)
		}
	}
	links["agt_general"] = []string{"prj_live"}
	flags := map[string]bool{"agt_bound": false, "agt_gone": false, "agt_general": false, "agt_second": true}
	check(op, flags, links)

	// Dismissing is for the person's own agents and lasts; a new agent never
	// has the notice.
	if ok, err := s.DismissThreadAgentNotice(ctx, op); !ok || err != nil {
		t.Fatalf("dismiss: %v, %v", ok, err)
	}
	if ok, err := s.DismissThreadAgentNotice(ctx, op); ok || err != nil {
		t.Fatalf("dismiss again: %v, %v", ok, err)
	}
	fresh, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "New"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	flags["agt_second"], flags[fresh.ID] = false, false
	check(op, flags, links)
	check("usr_bob", map[string]bool{"agt_bob": true}, nil)
}

// An agent's new project and its link exist together or not at all.
func TestCreateLinkedProject(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	agent, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "Scout"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateLinkedProject(ctx, model.Project{ID: "prj_a", Name: "Atlas", Path: "/work/atlas"}, op, agent.ID, 1)
	if err != nil || p.ID != "prj_a" {
		t.Fatalf("project %+v, %v", p, err)
	}
	for name, c := range map[string]struct {
		p         model.Project
		owner, id string
		limit     int
		want      error
	}{
		"at the limit":          {model.Project{ID: "prj_b", Name: "Pulse", Path: "/work/pulse"}, op, agent.ID, 1, ErrAgentLinksFull},
		"somebody else's agent": {model.Project{ID: "prj_b", Name: "Pulse", Path: "/work/pulse"}, "usr_eve", agent.ID, 9, ErrNotFound},
		"an id in use":          {model.Project{ID: "prj_a", Name: "Pulse", Path: "/work/pulse"}, op, agent.ID, 9, nil},
	} {
		if _, err := s.CreateLinkedProject(ctx, c.p, c.owner, c.id, c.limit); err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	list, err := s.ListProjects(ctx, ProjectFilter{IncludeArchived: true})
	if err != nil || len(list) != 1 {
		t.Fatalf("projects %+v, %v", list, err)
	}
	if a, err := s.GetThreadAgent(ctx, op, agent.ID); err != nil || !slices.Equal(a.ProjectIDs, []string{"prj_a"}) {
		t.Fatalf("agent %+v, %v", a, err)
	}
}
