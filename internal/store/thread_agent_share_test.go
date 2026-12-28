package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func shareUser(t *testing.T, s *Store, name string) string {
	t.Helper()
	u, err := s.CreateUser(t.Context(), UserRecord{User: model.User{Username: name, Role: "operator", AllProjects: true}})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func sharedAgent(t *testing.T, s *Store, owner, name, instructions string) *model.ThreadAgent {
	t.Helper()
	a, err := s.CreateThreadAgent(t.Context(), owner, model.ThreadAgent{Name: name, Instructions: instructions, ProjectIDs: []string{"prj_a"}, Shared: true}, 50)
	if err != nil || !a.Shared {
		t.Fatalf("shared agent %+v, %v", a, err)
	}
	return a
}

func threadWith(t *testing.T, s *Store, person, title, agent string) *model.AgentThread {
	t.Helper()
	th, err := s.CreateThreadFor(t.Context(), person, title, agent, nil)
	if err != nil {
		t.Fatal(err)
	}
	return th
}

// Sharing is off until the owner switches it on, needs a link, and ends with
// the last one.
func TestThreadAgentSharingNeedsALink(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	on, off := true, false
	if _, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "A", Shared: true}, 5); !errors.Is(err, ErrShareNeedsLink) {
		t.Fatalf("shared without a link: %v", err)
	}
	a, err := s.CreateThreadAgent(ctx, op, model.ThreadAgent{Name: "A"}, 5)
	if err != nil || a.Shared {
		t.Fatalf("a new agent %+v, %v", a, err)
	}
	for _, c := range []struct {
		name  string
		patch ThreadAgentPatch
		want  bool
		err   error
	}{
		{"on without a link", ThreadAgentPatch{Shared: &on}, false, ErrShareNeedsLink},
		{"on with its first link", ThreadAgentPatch{Shared: &on, ProjectIDs: &[]string{"prj_a", "prj_b"}}, true, nil},
		{"one link less", ThreadAgentPatch{ProjectIDs: &[]string{"prj_b"}}, true, nil},
		{"no link left", ThreadAgentPatch{ProjectIDs: &[]string{}}, false, nil},
		{"a link again", ThreadAgentPatch{ProjectIDs: &[]string{"prj_b"}}, false, nil},
		{"on again", ThreadAgentPatch{Shared: &on}, true, nil},
		{"on with no link left", ThreadAgentPatch{Shared: &on, ProjectIDs: &[]string{}}, true, ErrShareNeedsLink},
		{"off", ThreadAgentPatch{Shared: &off}, false, nil},
	} {
		if _, err := s.UpdateThreadAgent(ctx, op, a.ID, c.patch); !errors.Is(err, c.err) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got, err := s.GetThreadAgent(ctx, op, a.ID); err != nil || got.Shared != c.want {
			t.Fatalf("%s: shared %v, %v", c.name, got.Shared, err)
		}
	}
}

// The version counts changes of the text only, so nothing else ends a choice.
func TestInstructionsVersion(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	a := sharedAgent(t, s, op, "A", "one")
	name, same, other, level := "B", "one", "two", model.AutonomyAsk
	for _, c := range []struct {
		patch ThreadAgentPatch
		want  int64
	}{
		{ThreadAgentPatch{Name: &name, Autonomy: &level, ProjectIDs: &[]string{"prj_b"}}, 1},
		{ThreadAgentPatch{Instructions: &same}, 1},
		{ThreadAgentPatch{Instructions: &other}, 2},
		{ThreadAgentPatch{Instructions: &same}, 3},
	} {
		if got, err := s.UpdateThreadAgent(ctx, op, a.ID, c.patch); err != nil || got.InstructionsVersion != c.want {
			t.Fatalf("%+v: version %d, %v, want %d", c.patch, got.InstructionsVersion, err, c.want)
		}
	}
}

// A person's choice is theirs, for a shared agent of somebody else, and only
// for instructions that are still the current ones.
func TestThreadAgentChoice(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ada, bob, cas := shareUser(t, s, "ada"), shareUser(t, s, "bob"), shareUser(t, s, "cas")
	a := sharedAgent(t, s, ada, "A", "one")
	auto, ask := model.AutonomyAutopilot, model.AutonomyAsk
	choice := func(person string) model.AgentChoice {
		t.Helper()
		got, err := s.AnyThreadAgent(ctx, person, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Choice == nil {
			return model.AgentChoice{}
		}
		return *got.Choice
	}
	if _, err := s.SetThreadAgentChoice(ctx, bob, a.ID, &auto, nil, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetThreadAgentChoice(ctx, model.ActorOperator, a.ID, &ask, nil, 1); err != nil {
		t.Fatal(err)
	}
	if choice(bob) != (model.AgentChoice{Autonomy: auto, InstructionsVersion: 1}) || choice(cas) != (model.AgentChoice{}) ||
		choice(model.ActorOperator).Autonomy != ask {
		t.Fatalf("choices %+v, %+v, %+v", choice(bob), choice(cas), choice(model.ActorOperator))
	}
	if own, err := s.GetThreadAgent(ctx, ada, a.ID); err != nil || own.Autonomy != model.AutonomyManage || own.Choice != nil {
		t.Fatalf("the owner's %+v, %v", own, err)
	}
	two := "two"
	if _, err := s.UpdateThreadAgent(ctx, ada, a.ID, ThreadAgentPatch{Instructions: &two}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetThreadAgentChoice(ctx, bob, a.ID, &auto, nil, 1); !errors.Is(err, ErrInstructionsMoved) {
		t.Fatalf("chosen for the older text: %v", err)
	}
	// Seeing the new text does not bring Autopilot back.
	if _, err := s.SetThreadAgentChoice(ctx, bob, a.ID, nil, nil, 2); err != nil || choice(bob) != (model.AgentChoice{Autonomy: model.AutonomyManage, InstructionsVersion: 2}) {
		t.Fatalf("after seeing it: %+v, %v", choice(bob), err)
	}
	if _, err := s.SetThreadAgentChoice(ctx, bob, a.ID, &auto, nil, 2); err != nil || choice(bob).Autonomy != auto {
		t.Fatalf("chosen again: %+v, %v", choice(bob), err)
	}
	off := false
	if _, err := s.UpdateThreadAgent(ctx, ada, a.ID, ThreadAgentPatch{Shared: &off}); err != nil {
		t.Fatal(err)
	}
	for who, person := range map[string]string{"the owner": ada, "not shared": bob} {
		if _, err := s.SetThreadAgentChoice(ctx, person, a.ID, &auto, nil, 2); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: %v", who, err)
		}
	}
}

// parted checks that a thread outlived its agent and never reads as one of
// the built-in Agent.
func parted(t *testing.T, s *Store, person, thread, agent, name string) {
	t.Helper()
	got, err := s.GetThread(t.Context(), person, thread)
	if err != nil {
		t.Fatalf("somebody else's thread went too: %v", err)
	}
	if got.AgentID != agent || got.AgentName != name || got.AgentOff != model.AgentOffDeleted {
		t.Fatalf("parted thread %+v", got.AgentThread)
	}
	var linked bool
	if err := s.db.QueryRowContext(t.Context(), `SELECT agent_id IS NOT NULL FROM agent_thread WHERE id = ?`, thread).Scan(&linked); err != nil || linked {
		t.Fatalf("still names the agent: %v, %v", linked, err)
	}
}

// Deleting an agent, or its owner's account, takes the owner's threads and
// erases the instructions, links and choices; the threads of others stay with
// the agent's name as they last used it.
func TestDeletingASharedAgentKeepsThreadsOfOthers(t *testing.T) {
	const word, link, renamed = "wombatinstructions7781", "prj_wombatlink", "Wombatrenamed4410"
	for _, c := range []struct {
		name   string
		remove func(s *Store, owner, agent string) error
	}{
		{"the agent", func(s *Store, owner, agent string) error {
			gone, others, err := s.DeleteThreadAgent(t.Context(), owner, agent)
			if err == nil && (len(gone) != 1 || !others) {
				t.Errorf("deleted %v, others %v", gone, others)
			}
			return err
		}},
		{"the owner's account", func(s *Store, owner, _ string) error { return s.DeleteUser(t.Context(), owner) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := t.Context()
			ada, bob := shareUser(t, s, "ada"), shareUser(t, s, "bob")
			const op = model.ActorOperator
			a, err := s.CreateThreadAgent(ctx, ada, model.ThreadAgent{Name: "Lead", Instructions: word, ProjectIDs: []string{link}, Shared: true}, 5)
			if err != nil {
				t.Fatal(err)
			}
			his := threadWith(t, s, bob, "His", a.ID)
			operators := threadWith(t, s, op, "Operator's", a.ID)
			hers := threadWith(t, s, ada, "Hers", a.ID)
			plain := threadWith(t, s, bob, "Plain", "")
			if his.AgentName != "Lead" || hers.AgentName != "" {
				t.Fatalf("names %q, %q", his.AgentName, hers.AgentName)
			}
			level := model.AutonomyAutopilot
			if _, err := s.SetThreadAgentChoice(ctx, bob, a.ID, &level, nil, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CreateThreadAgentGroup(ctx, bob, "Mine", []string{a.ID}, 5); err != nil {
				t.Fatal(err)
			}
			// Unshared and renamed since: the new name is not theirs to know.
			off, name := false, renamed
			if _, err := s.UpdateThreadAgent(ctx, ada, a.ID, ThreadAgentPatch{Shared: &off, Name: &name}); err != nil {
				t.Fatal(err)
			}

			if err := c.remove(s, ada, a.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetThread(ctx, ada, hers.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("the owner's thread: %v", err)
			}
			parted(t, s, bob, his.ID, a.ID, "Lead")
			parted(t, s, op, operators.ID, a.ID, "Lead")
			if got, err := s.GetThread(ctx, bob, plain.ID); err != nil || got.AgentID != "" || got.AgentOff != "" {
				t.Fatalf("a thread of the built-in Agent: %+v, %v", got, err)
			}
			wantGroups(t, s, bob, "Mine:[]")
			for _, w := range []string{word, link, renamed} {
				if n := onDisk(t, s, w); n != 0 {
					t.Errorf("%d copies of %s left on disk", n, w)
				}
			}
			if err := s.integrityCheck(ctx); err != nil {
				t.Fatal(err)
			}

			// Its person can still delete it.
			if err := s.DeleteThread(ctx, bob, his.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// What a person learns of an agent counts their own threads only.
func TestThreadCountsArePersonal(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ada, bob := shareUser(t, s, "ada"), shareUser(t, s, "bob")
	a := sharedAgent(t, s, ada, "A", "")
	threadWith(t, s, bob, "1", a.ID)
	threadWith(t, s, bob, "2", a.ID)
	threadWith(t, s, ada, "3", a.ID)
	for person, want := range map[string]int{ada: 1, bob: 2, model.ActorOperator: 0} {
		if got, err := s.AnyThreadAgent(ctx, person, a.ID); err != nil || got.Threads != want {
			t.Errorf("%s counts %d, %v, want %d", person, got.Threads, err, want)
		}
	}
	// A shared agent takes no place of the person's own.
	if _, err := s.CreateThreadAgent(ctx, bob, model.ThreadAgent{Name: "His"}, 1); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListThreadAgents(ctx, bob)
	if err != nil || len(list) != 2 || list[0].Name != "His" || list[1].OwnerID != ada {
		t.Fatalf("list %+v, %v", list, err)
	}
}

// The upgrade of a database with agents and threads: nothing is shared, no
// thread changes hands, and the built-in Agent's threads stay its own.
func TestSharedThreadAgentsUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "agents.db")
	old := openSchema(t, path, 105)
	for _, q := range []string{
		`INSERT INTO app_user(id, username, role, created_at, updated_at) VALUES ('usr_bob', 'bob', 'operator', 1, 1)`,
		`INSERT INTO thread_agent(id, owner_user_id, name, instructions, autonomy, created_at, updated_at) VALUES
			('agt_op', NULL, 'Lead', 'Bullets.', 'autopilot', 1, 1), ('agt_bob', 'usr_bob', 'His', '', 'ask', 2, 2)`,
		`INSERT INTO thread_agent_project(agent_id, project_id) VALUES ('agt_op', 'prj_a'), ('agt_op', 'prj_b')`,
		`INSERT INTO agent_thread(id, owner_user_id, title, agent_id, created_at, updated_at) VALUES
			('thr_plain', NULL, 'Plain', NULL, 1, 1), ('thr_lead', NULL, 'Lead', 'agt_op', 2, 2), ('thr_bob', 'usr_bob', 'His', 'agt_bob', 3, 3)`,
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
	a, err := s.GetThreadAgent(ctx, op, "agt_op")
	if err != nil || a.Shared || a.InstructionsVersion != 1 || a.Instructions != "Bullets." || a.Autonomy != model.AutonomyAutopilot ||
		a.Threads != 1 || !slices.Equal(a.ProjectIDs, []string{"prj_a", "prj_b"}) {
		t.Fatalf("agent %+v, %v", a, err)
	}
	for person, want := range map[string]map[string]string{op: {"thr_plain": "", "thr_lead": "agt_op"}, "usr_bob": {"thr_bob": "agt_bob"}} {
		threads, err := s.ListThreads(ctx, person, "", false)
		if err != nil || len(threads) != len(want) {
			t.Fatalf("threads of %s: %+v, %v", person, threads, err)
		}
		for _, th := range threads {
			if th.AgentID != want[th.ID] || th.AgentName != "" || th.AgentOff != "" {
				t.Errorf("thread %+v", th)
			}
		}
		if list, err := s.ListThreadAgents(ctx, person); err != nil || len(list) != 1 {
			t.Errorf("agents of %s: %+v, %v", person, list, err)
		}
	}
	// It works as a new one from here.
	on := true
	if a, err := s.UpdateThreadAgent(ctx, op, "agt_op", ThreadAgentPatch{Shared: &on}); err != nil || !a.Shared {
		t.Fatalf("sharing %+v, %v", a, err)
	}
	his := threadWith(t, s, "usr_bob", "Shared", "agt_op")
	if _, _, err := s.DeleteThreadAgent(ctx, op, "agt_op"); err != nil {
		t.Fatal(err)
	}
	parted(t, s, "usr_bob", his.ID, "agt_op", "Lead")
	if err := s.integrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
}
