package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func groupAgent(t *testing.T, s *Store, owner, name string) string {
	t.Helper()
	a, err := s.CreateThreadAgent(t.Context(), owner, model.ThreadAgent{Name: name}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// groupList is each group as "name:agents", in order.
func groupList(t *testing.T, s *Store, owner string) []string {
	t.Helper()
	groups, err := s.ListThreadAgentGroups(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, g := range groups {
		out = append(out, fmt.Sprintf("%s:%v", g.Name, g.AgentIDs))
	}
	return out
}

func wantGroups(t *testing.T, s *Store, owner string, want ...string) {
	t.Helper()
	if got := groupList(t, s, owner); !slices.Equal(got, want) {
		t.Fatalf("groups of %s = %v, want %v", owner, got, want)
	}
}

// Groups belong to one owner, the operator without accounts included: they
// hold only the owner's agents, keep an order, and go without their agents.
func TestThreadAgentGroups(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	const op = model.ActorOperator
	one, two, his := groupAgent(t, s, op, "One"), groupAgent(t, s, op, "Two"), groupAgent(t, s, bob.ID, "His")
	// A group lists its oldest agent first; both can be of one millisecond.
	if _, err := s.db.ExecContext(ctx, `UPDATE thread_agent SET created_at = created_at - 1000 WHERE id = ?`, one); err != nil {
		t.Fatal(err)
	}
	create := func(owner, name string, agents ...string) string {
		t.Helper()
		g, err := s.CreateThreadAgentGroup(ctx, owner, name, agents, 3)
		if err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	launch := create(op, "Launch", two, one)
	ops := create(op, "Ops", one)
	third := create(op, "Third")
	hisGroup := create(bob.ID, "Launch", his)
	// Putting an agent in another group moves it.
	left := fmt.Sprintf("Launch:[%s]", two)
	wantGroups(t, s, op, left, fmt.Sprintf("Ops:[%s]", one), "Third:[]")
	wantGroups(t, s, bob.ID, fmt.Sprintf("Launch:[%s]", his))

	// Refusals write nothing.
	ref := func(v string) *string { return &v }
	agents := func(ids ...string) *[]string { return &ids }
	for name, c := range map[string]struct {
		err  error
		want error
	}{
		"over the limit": {second(s.CreateThreadAgentGroup(ctx, op, "Fourth", nil, 3)), ErrAgentGroupsFull},
		"a taken name":   {second(s.CreateThreadAgentGroup(ctx, bob.ID, "LAUNCH", nil, 3)), ErrDuplicate},
		"rename to a taken name": {second(s.UpdateThreadAgentGroup(ctx, op, ops,
			ThreadAgentGroupPatch{Name: ref("launch")})), ErrDuplicate},
		"another's agent": {second(s.UpdateThreadAgentGroup(ctx, op, ops,
			ThreadAgentGroupPatch{Name: ref("Changed"), AgentIDs: agents(one, his)})), ErrNotFound},
		"another's agent in a new group": {second(s.CreateThreadAgentGroup(ctx, bob.ID, "New", []string{one}, 3)), ErrNotFound},
		"another's group": {second(s.UpdateThreadAgentGroup(ctx, op, hisGroup,
			ThreadAgentGroupPatch{Name: ref("Mine")})), ErrNotFound},
		"deleting another's group": {s.DeleteThreadAgentGroup(ctx, op, hisGroup), ErrNotFound},
	} {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v, want %v", name, c.err, c.want)
		}
	}
	wantGroups(t, s, op, left, fmt.Sprintf("Ops:[%s]", one), "Third:[]")
	wantGroups(t, s, bob.ID, fmt.Sprintf("Launch:[%s]", his))

	// Moving clamps to the end and keeps the rest in order; a rename may
	// change only the case.
	move := func(id string, to int, want ...string) {
		t.Helper()
		if _, err := s.UpdateThreadAgentGroup(ctx, op, id, ThreadAgentGroupPatch{Position: &to}); err != nil {
			t.Fatal(err)
		}
		groups, err := s.ListThreadAgentGroups(ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, g := range groups {
			got = append(got, g.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("order after moving %s to %d: %v, want %v", id, to, got, want)
		}
	}
	move(third, 0, third, launch, ops)
	move(third, 1, launch, third, ops)
	move(launch, 99, third, ops, launch)
	if g, err := s.UpdateThreadAgentGroup(ctx, op, launch, ThreadAgentGroupPatch{Name: ref("LAUNCH"), AgentIDs: agents()}); err != nil || g.Name != "LAUNCH" || len(g.AgentIDs) != 0 {
		t.Fatalf("renamed %+v, %v", g, err)
	}

	// A new group comes last, also after a deletion left a gap.
	if err := s.DeleteThreadAgentGroup(ctx, op, ops); err != nil {
		t.Fatal(err)
	}
	create(op, "Late", one, two)
	wantGroups(t, s, op, "Third:[]", "LAUNCH:[]", fmt.Sprintf("Late:[%s %s]", one, two))

	// The agents outlive a group; a deleted agent leaves every group.
	if list, err := s.ListThreadAgents(ctx, op); err != nil || len(list) != 2 {
		t.Fatalf("agents after deleting a group: %+v, %v", list, err)
	}
	if _, _, err := s.DeleteThreadAgent(ctx, op, one); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, s, op, "Third:[]", "LAUNCH:[]", fmt.Sprintf("Late:[%s]", two))
}

func second[T any](_ T, err error) error { return err }

// Rows from before an agent stood in one group: it counts for the first group
// in the owner's order, and the next change keeps it there.
func TestThreadAgentGroupsFromBeforeOneEach(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	agent := groupAgent(t, s, op, "One")
	ids := []string{}
	for _, name := range []string{"First", "Second", "Third"} {
		g, err := s.CreateThreadAgentGroup(ctx, op, name, nil, 3)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, g.ID)
	}
	everywhere := func() {
		t.Helper()
		for _, id := range ids {
			if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO thread_agent_group_member(group_id, agent_id) VALUES (?, ?)`, id, agent); err != nil {
				t.Fatal(err)
			}
		}
	}
	in := fmt.Sprintf("[%s]", agent)
	everywhere()
	wantGroups(t, s, op, "First:"+in, "Second:[]", "Third:[]")

	// Moving another group above it does not move the agent.
	top := 0
	if _, err := s.UpdateThreadAgentGroup(ctx, op, ids[2], ThreadAgentGroupPatch{Position: &top}); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, s, op, "Third:[]", "First:"+in, "Second:[]")

	// Nor does deleting its group put it in the next one.
	everywhere()
	if err := s.DeleteThreadAgentGroup(ctx, op, ids[2]); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, s, op, "First:[]", "Second:[]")
}

// A group's name is as private as an agent's: renamed, deleted or gone with
// its account, no copy stays in the database file.
func TestDeletingAThreadAgentGroupErasesIt(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	const (
		op      = model.ActorOperator
		old     = "dingogroupold1182"
		gone    = "quokkagroupgone2293"
		account = "bilbygroupaccount3304"
		kept    = "wombatgroupkept4415"
	)
	agent, other, his := groupAgent(t, s, op, "Agent"), groupAgent(t, s, op, "Other"), groupAgent(t, s, bob.ID, "His")
	ids := map[string]string{}
	for _, g := range []struct{ owner, name, agent string }{{op, kept, agent}, {op, old, other}, {bob.ID, account, his}} {
		made, err := s.CreateThreadAgentGroup(ctx, g.owner, g.name, []string{g.agent}, 50)
		if err != nil {
			t.Fatal(err)
		}
		if onDisk(t, s, g.name) == 0 {
			t.Fatalf("%s is not on disk: the checks below would prove nothing", g.name)
		}
		ids[g.name] = made.ID
	}
	name := gone
	if _, err := s.UpdateThreadAgentGroup(ctx, op, ids[old], ThreadAgentGroupPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThreadAgentGroup(ctx, op, ids[old]); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{old, gone, account} {
		if n := onDisk(t, s, word); n != 0 {
			t.Errorf("%s is on disk %d times", word, n)
		}
	}
	wantGroups(t, s, op, fmt.Sprintf("%s:[%s]", kept, agent))
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM thread_agent_group) + (SELECT count(*) FROM thread_agent_group_member)`).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("%d group rows left, %v; want the kept group and its agent", rows, err)
	}
	if got := secureDelete(t, s); got != 0 {
		t.Errorf("secure_delete = %d afterwards, want the connection's 0 back", got)
	}
}

// 0105 on a database that has agents: they keep their links and start
// without groups.
func TestThreadAgentGroupsUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	old := openSchema(t, path, 102)
	for _, q := range []string{
		`INSERT INTO project(id, name, path, created_at, updated_at) VALUES ('prj_live', 'Live', '/tmp/live', 1, 1)`,
		`INSERT INTO thread_agent(id, owner_user_id, name, created_at, updated_at) VALUES ('agt_old', NULL, 'Old', 1, 1)`,
		`INSERT INTO thread_agent_project(agent_id, project_id) VALUES ('agt_old', 'prj_live')`,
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
	agents, err := s.ListThreadAgents(ctx, op)
	if err != nil || len(agents) != 1 || !slices.Equal(agents[0].ProjectIDs, []string{"prj_live"}) {
		t.Fatalf("agents after the upgrade: %+v, %v", agents, err)
	}
	wantGroups(t, s, op)
	if _, err := s.CreateThreadAgentGroup(ctx, op, "First", []string{"agt_old"}, 1); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, s, op, "First:[agt_old]")
}
