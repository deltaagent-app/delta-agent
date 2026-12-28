package api

import (
	"net/http"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Agents of Agent mode over HTTP: owner-only, linked only to projects the
// person opens, and confined to those on every route that touches Work.
func TestThreadAgentsFollowOwnerAndLinks(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agents"
	save := func(p *person, method, path string, body map[string]any) model.ThreadAgent {
		t.Helper()
		var a model.ThreadAgent
		if code, raw := p.do(method, path, body, &a); code != http.StatusCreated && code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
		return a
	}
	links := func(ids ...string) map[string]any {
		return map[string]any{"name": "Atlas", "project_ids": append([]string{}, ids...)}
	}
	w.bob.wantRefused(http.MethodPost, path, links(w.atlas.ID, w.borealis.ID), http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPost, path, map[string]any{"name": "B", "project_id": w.atlas.ID}, http.StatusBadRequest, "invalid_json")
	w.cy.wantRefused(http.MethodPost, path, map[string]any{"name": "C"}, http.StatusForbidden, "role_forbidden")
	w.cy.wantRefused(http.MethodPost, path+"/links-notice/dismiss", nil, http.StatusForbidden, "role_forbidden")

	mine := save(w.bob, http.MethodPost, path, links(w.atlas.ID))
	if len(mine.Projects) != 1 || mine.Projects[0].Name != "Atlas" {
		t.Fatalf("linked agent %+v", mine)
	}
	own := path + "/" + mine.ID
	w.bob.wantRefused(http.MethodPatch, own, links(w.atlas.ID, w.borealis.ID), http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPatch, path+"/agt_none", links(w.borealis.ID), http.StatusNotFound, "not_found")
	// An admin gets no further than anyone else.
	w.ada.wantRefused(http.MethodPatch, own, links(), http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodDelete, own, nil, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodPost, "/api/threads", map[string]any{"title": "x", "agent_id": mine.ID}, http.StatusNotFound, "not_found")

	// Ada opens both projects; her agent for Atlas still files into Atlas only.
	hers := save(w.ada, http.MethodPost, path, links(w.atlas.ID))
	var th model.AgentThread
	threadRequest(t, w.ada, "POST", "", map[string]any{"title": "T", "agent_id": hers.ID}, http.StatusCreated, &th)
	attached := func() []model.SourceProjectRef {
		t.Helper()
		var view model.AgentThreadView
		threadRequest(t, w.ada, "GET", "/"+th.ID, nil, http.StatusOK, &view)
		if view.AgentID != hers.ID || view.Sources == nil {
			t.Fatalf("thread %+v", view.AgentThread)
		}
		return view.Sources.Projects
	}
	if got := attached(); len(got) != 1 || got[0].ID != w.atlas.ID || got[0].Access != model.SourceAccessOK {
		t.Fatalf("attached %+v", got)
	}
	brief := []map[string]any{{"key": "k", "title": "Fix it"}}
	proposals := func(project string) map[string]any { return map[string]any{"project_id": project, "proposals": brief} }
	w.ada.wantRefused(http.MethodPost, "/api/threads/"+th.ID+"/proposals", proposals(w.borealis.ID), http.StatusForbidden, "agent_bound")
	w.ada.wantRefused(http.MethodPut, "/api/threads/"+th.ID+"/sources", map[string]any{"projects": []string{w.borealis.ID},
		"range": map[string]any{"preset": "today", "timezone": "UTC"}}, http.StatusForbidden, "agent_bound")
	threadRequest(t, w.ada, "POST", "/"+th.ID+"/proposals", proposals(w.atlas.ID), http.StatusOK, nil)

	// Her links change, and the thread follows; an edit that names no links
	// keeps them.
	if a := save(w.ada, http.MethodPatch, path+"/"+hers.ID, map[string]any{"project_ids": []string{w.borealis.ID}}); len(a.Projects) != 1 || a.Projects[0].ID != w.borealis.ID {
		t.Fatalf("relinked %+v", a)
	}
	if a := save(w.ada, http.MethodPatch, path+"/"+hers.ID, map[string]any{"name": "Borealis"}); len(a.Projects) != 1 {
		t.Fatalf("renamed %+v", a)
	}
	if got := attached(); len(got) != 1 || got[0].Access != model.SourceAccessUnlinked {
		t.Fatalf("attached after unlinking %+v", got)
	}
	w.ada.wantRefused(http.MethodPost, "/api/threads/"+th.ID+"/proposals", proposals(w.atlas.ID), http.StatusForbidden, "agent_bound")
	threadRequest(t, w.ada, "POST", "/"+th.ID+"/proposals", proposals(w.borealis.ID), http.StatusOK, nil)

	if code, raw := w.ada.do(http.MethodDelete, path+"/"+hers.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}
	threadRequest(t, w.ada, "GET", "/"+th.ID, nil, http.StatusNotFound, nil)

	// Bob loses Atlas: his agent keeps the link, without a name, until he
	// removes it.
	me := w.bob.status().User
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.ID, map[string]any{
		"all_projects": false, "projects": []map[string]any{{"project_id": w.borealis.ID, "role": "operator"}},
	}, nil); code != http.StatusOK {
		t.Fatalf("move Bob = %d %s", code, raw)
	}
	var list struct{ Agents []model.ThreadAgent }
	closed := model.SourceProjectRef{ID: w.atlas.ID, Access: model.SourceAccessNone}
	if code, raw := w.bob.do(http.MethodGet, path, nil, &list); code != http.StatusOK || len(list.Agents) != 1 ||
		!slices.Equal(list.Agents[0].Projects, []model.SourceProjectRef{closed}) {
		t.Fatalf("Bob's agents = %d %s", code, raw)
	}
	if a := save(w.bob, http.MethodPatch, own, links(w.atlas.ID, w.borealis.ID)); len(a.Projects) != 2 || a.Projects[1] != closed {
		t.Fatalf("saved with a closed project %+v", a)
	}
	if a := save(w.bob, http.MethodPatch, own, links()); len(a.Projects) != 0 {
		t.Fatalf("unlinked %+v", a)
	}
	w.bob.wantRefused(http.MethodPatch, own, links(w.atlas.ID), http.StatusForbidden, "project_forbidden")
	if code, raw := w.bob.do(http.MethodPost, path+"/links-notice/dismiss", nil, nil); code != http.StatusOK {
		t.Fatalf("dismiss = %d %s", code, raw)
	}
}

// Closing tasks by judgement is a permission that only the owner of an agent
// gives, for themselves: nobody else can switch it on, or gets it with a share.
func TestOnlyTheOwnerLetsAnAgentCloseTasks(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agents"
	ok := func(p *person, method, path string, body map[string]any, out any) {
		t.Helper()
		if code, raw := p.do(method, path, body, out); code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
	}
	var a model.ThreadAgent
	ok(w.ada, http.MethodPost, path, map[string]any{"name": "Lead", "autonomy": "autopilot", "shared": true, "project_ids": []string{w.atlas.ID}}, &a)
	if a.CloseTasks {
		t.Fatal("a new agent may close tasks")
	}
	own := path + "/" + a.ID
	ok(w.ada, http.MethodPatch, own, map[string]any{"close_tasks": true}, &a)
	if !a.CloseTasks {
		t.Fatal("the owner cannot switch it on")
	}
	var kept model.ThreadAgent
	if ok(w.ada, http.MethodPatch, own, map[string]any{"name": "Lead 2"}, &kept); !kept.CloseTasks {
		t.Fatal("another edit switched it off")
	}

	for _, p := range []*person{w.bob, w.cy} {
		if code, raw := p.do(http.MethodPatch, own, map[string]any{"close_tasks": true}, nil); code == http.StatusOK {
			t.Fatalf("someone else changed it: %s", raw)
		}
	}
	w.bob.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "autopilot", "instructions_version": a.InstructionsVersion, "close_tasks": true},
		http.StatusBadRequest, "invalid_json")
	var his struct{ Agents []model.ThreadAgent }
	ok(w.bob, http.MethodGet, path, nil, &his)
	if len(his.Agents) != 1 || his.Agents[0].CloseTasks {
		t.Fatalf("a shared agent brought the permission along: %+v", his.Agents)
	}

	var builtin, later model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"close_tasks": true}, &builtin); !builtin.CloseTasks {
		t.Fatal("the built-in agent did not get it")
	}
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"autonomy": "ask"}, &later); !later.CloseTasks {
		t.Fatal("another edit switched it off for the built-in agent")
	}
	var off model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"close_tasks": false}, &off); off.CloseTasks {
		t.Fatal("it cannot be switched off")
	}
}

// So is closing issues, apart from the one for tasks.
func TestOnlyTheOwnerLetsAnAgentCloseIssues(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agents"
	ok := func(p *person, method, path string, body map[string]any, out any) {
		t.Helper()
		if code, raw := p.do(method, path, body, out); code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
	}
	var a model.ThreadAgent
	ok(w.ada, http.MethodPost, path, map[string]any{"name": "Lead", "autonomy": "autopilot", "shared": true, "close_tasks": true, "project_ids": []string{w.atlas.ID}}, &a)
	if a.CloseIssues {
		t.Fatal("a new agent may close issues")
	}
	own := path + "/" + a.ID
	ok(w.ada, http.MethodPatch, own, map[string]any{"close_issues": true}, &a)
	if !a.CloseIssues || !a.CloseTasks {
		t.Fatal("the owner cannot switch it on alone")
	}
	var kept model.ThreadAgent
	if ok(w.ada, http.MethodPatch, own, map[string]any{"name": "Lead 2"}, &kept); !kept.CloseIssues {
		t.Fatal("another edit switched it off")
	}

	for _, p := range []*person{w.bob, w.cy} {
		if code, raw := p.do(http.MethodPatch, own, map[string]any{"close_issues": true}, nil); code == http.StatusOK {
			t.Fatalf("someone else changed it: %s", raw)
		}
	}
	w.bob.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "autopilot", "instructions_version": a.InstructionsVersion, "close_issues": true},
		http.StatusBadRequest, "invalid_json")
	var his struct{ Agents []model.ThreadAgent }
	ok(w.bob, http.MethodGet, path, nil, &his)
	if len(his.Agents) != 1 || his.Agents[0].CloseIssues {
		t.Fatalf("a shared agent brought the permission along: %+v", his.Agents)
	}

	var builtin, later model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"close_issues": true}, &builtin); !builtin.CloseIssues {
		t.Fatal("the built-in agent did not get it")
	}
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"autonomy": "ask"}, &later); !later.CloseIssues {
		t.Fatal("another edit switched it off for the built-in agent")
	}
	var off model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"close_issues": false}, &off); off.CloseIssues {
		t.Fatal("it cannot be switched off")
	}
}

// The same for pushing the branch of a task.
func TestAgentMayPushOnlyWhenItsOwnerSaysSo(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agents"
	ok := func(p *person, method, path string, body map[string]any, out any) {
		t.Helper()
		if code, raw := p.do(method, path, body, out); code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
	}
	var a model.ThreadAgent
	ok(w.ada, http.MethodPost, path, map[string]any{"name": "Lead", "autonomy": "autopilot", "shared": true, "close_tasks": true, "project_ids": []string{w.atlas.ID}}, &a)
	if a.PushBranches {
		t.Fatal("a new agent may push")
	}
	own := path + "/" + a.ID
	ok(w.ada, http.MethodPatch, own, map[string]any{"push_branches": true}, &a)
	if !a.PushBranches || !a.CloseTasks {
		t.Fatal("the owner cannot switch it on alone")
	}
	var kept model.ThreadAgent
	if ok(w.ada, http.MethodPatch, own, map[string]any{"name": "Lead 2"}, &kept); !kept.PushBranches {
		t.Fatal("another edit switched it off")
	}

	for _, p := range []*person{w.bob, w.cy} {
		if code, raw := p.do(http.MethodPatch, own, map[string]any{"push_branches": true}, nil); code == http.StatusOK {
			t.Fatalf("someone else changed it: %s", raw)
		}
	}
	w.bob.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "autopilot", "instructions_version": a.InstructionsVersion, "push_branches": true},
		http.StatusBadRequest, "invalid_json")
	var his struct{ Agents []model.ThreadAgent }
	ok(w.bob, http.MethodGet, path, nil, &his)
	if len(his.Agents) != 1 || his.Agents[0].PushBranches {
		t.Fatalf("a shared agent brought the permission along: %+v", his.Agents)
	}

	var builtin, later model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"push_branches": true}, &builtin); !builtin.PushBranches {
		t.Fatal("the built-in agent did not get it")
	}
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"autonomy": "ask"}, &later); !later.PushBranches {
		t.Fatal("another edit switched it off for the built-in agent")
	}
	var off model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"push_branches": false}, &off); off.PushBranches {
		t.Fatal("it cannot be switched off")
	}
}

// And for pulling the main checkout.
func TestAgentMayPullOnlyWhenItsOwnerSaysSo(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agents"
	ok := func(p *person, method, path string, body map[string]any, out any) {
		t.Helper()
		if code, raw := p.do(method, path, body, out); code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
	}
	var a model.ThreadAgent
	ok(w.ada, http.MethodPost, path, map[string]any{"name": "Lead", "autonomy": "autopilot", "shared": true, "close_tasks": true, "project_ids": []string{w.atlas.ID}}, &a)
	if a.PullBranches {
		t.Fatal("a new agent may pull")
	}
	own := path + "/" + a.ID
	ok(w.ada, http.MethodPatch, own, map[string]any{"pull_branches": true}, &a)
	if !a.PullBranches || !a.CloseTasks {
		t.Fatal("the owner cannot switch it on alone")
	}
	var kept model.ThreadAgent
	if ok(w.ada, http.MethodPatch, own, map[string]any{"name": "Lead 2"}, &kept); !kept.PullBranches {
		t.Fatal("another edit switched it off")
	}

	for _, p := range []*person{w.bob, w.cy} {
		if code, raw := p.do(http.MethodPatch, own, map[string]any{"pull_branches": true}, nil); code == http.StatusOK {
			t.Fatalf("someone else changed it: %s", raw)
		}
	}
	w.bob.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "autopilot", "instructions_version": a.InstructionsVersion, "pull_branches": true},
		http.StatusBadRequest, "invalid_json")
	var his struct{ Agents []model.ThreadAgent }
	ok(w.bob, http.MethodGet, path, nil, &his)
	if len(his.Agents) != 1 || his.Agents[0].PullBranches {
		t.Fatalf("a shared agent brought the permission along: %+v", his.Agents)
	}

	var builtin, later model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"pull_branches": true}, &builtin); !builtin.PullBranches {
		t.Fatal("the built-in agent did not get it")
	}
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"autonomy": "ask"}, &later); !later.PullBranches {
		t.Fatal("another edit switched it off for the built-in agent")
	}
	var off model.BuiltinAgent
	if ok(w.ada, http.MethodPatch, path+"/builtin", map[string]any{"pull_branches": false}, &off); off.PullBranches {
		t.Fatal("it cannot be switched off")
	}
}
