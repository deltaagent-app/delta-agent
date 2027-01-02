package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// protectCard puts a card that protects main of project in owner's thread.
func protectCard(t *testing.T, st *store.Store, owner, thread, project string) string {
	t.Helper()
	ctx := t.Context()
	turn, _, err := st.StartThreadTurn(ctx, owner, thread, "c "+project, "Protect main", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := st.AddAgentAction(ctx, owner, thread, "k "+project, model.AgentAction{Turn: turn.Seq, Name: "change_protected_branches", Title: "Atlas", ProjectID: project,
		Input:    []byte(`{"project_id":"` + project + `","from":[],"to":["main"],"added":["main"],"removed":[],"covered":[],"reason":"Safer."}`),
		Approval: model.ApprovalSensitive})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(ctx, owner, thread, turn.Seq, model.TurnCompleted, "Done."); err != nil {
		t.Fatal(err)
	}
	return "/api/threads/" + thread + "/actions/" + act.ID
}

func protectedNow(t *testing.T, st *store.Store, project string) []string {
	t.Helper()
	p, err := st.GetProject(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	return p.ProtectedBranches
}

func wantCode(t *testing.T, what string, status int, raw []byte, want int, code string) {
	t.Helper()
	if status != want || code != "" && decodeErr(t, raw).Error.Code != code {
		t.Fatalf("%s = %d %s, want %d %s", what, status, raw, want, code)
	}
}

var acceptIt = map[string]any{"decision": "accept"}

// With accounts: only the person's own session accepts. Their API token can
// answer other cards, and keeps doing so.
func TestSensitiveCardNeedsTheSessionOfAnAdmin(t *testing.T) {
	base, ada, bob, _, st := teamServerStore(t)
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	}
	card := func(p *person) string {
		t.Helper()
		var th model.AgentThread
		if code, raw := p.do(http.MethodPost, "/api/threads", map[string]any{"title": "T"}, &th); code != http.StatusCreated {
			t.Fatalf("thread = %d %s", code, raw)
		}
		return protectCard(t, st, p.status().User.ID, th.ID, project.ID)
	}
	hers, his := card(ada), card(bob)
	apiToken := func(p *person) string {
		t.Helper()
		var made struct{ Token string }
		if code, raw := p.do(http.MethodPost, "/api/me/tokens", map[string]any{"name": "ci"}, &made); code != http.StatusCreated || made.Token == "" {
			t.Fatalf("token = %d %s", code, raw)
		}
		return made.Token
	}
	token := apiToken(ada)
	call := func(path string, body any, headers map[string]string) (int, []byte) {
		t.Helper()
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base+path, body, headers)
		return code, raw
	}

	code, raw := call(hers, acceptIt, bearer(token))
	wantCode(t, "a personal API token", code, raw, http.StatusForbidden, "session_required")
	code, raw = call(hers, acceptIt, bearer("plt_run_unknown"))
	if code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("a run token = %d %s", code, raw)
	}
	code, raw = call(hers, acceptIt, nil)
	wantCode(t, "nobody", code, raw, http.StatusUnauthorized, "")
	bob.wantRefused(http.MethodPost, his, acceptIt, http.StatusForbidden, "role_forbidden")
	bob.wantRefused(http.MethodPost, hers, acceptIt, http.StatusNotFound, "not_found")
	ada.wantRefused(http.MethodPost, hers, map[string]any{"decision": "accept", "confirm": "Atlas"}, http.StatusBadRequest, "invalid_input")
	if now := protectedNow(t, st, project.ID); len(now) != 0 {
		t.Fatalf("protected %v", now)
	}

	var done model.AgentAction
	if code, raw := ada.do(http.MethodPost, hers, acceptIt, &done); code != http.StatusOK || done.State != model.ActionDone || !done.Sensitive || done.DecidedAt == nil || done.DecidedBy == "" {
		t.Fatalf("accept = %d %s", code, raw)
	}
	if now := protectedNow(t, st, project.ID); !slices.Equal(now, []string{"main"}) {
		t.Fatalf("protected %v", now)
	}

	// The record is for admins.
	if _, raw := ada.do(http.MethodGet, "/api/settings", nil, nil); !strings.Contains(string(raw), "agent_action.accepted") {
		t.Errorf("Ada's settings history lacks it: %s", raw)
	}
	if _, raw := bob.do(http.MethodGet, "/api/settings", nil, nil); strings.Contains(string(raw), "agent_action.") {
		t.Error("an operator reads who accepted what")
	}

	// A token still turns one down, and answers an ordinary card.
	code, raw = call(his, map[string]any{"decision": "reject"}, bearer(apiToken(bob)))
	wantCode(t, "reject with a token", code, raw, http.StatusOK, "")
	var th model.AgentThread
	if code, raw := ada.do(http.MethodPost, "/api/threads", map[string]any{"title": "Issues"}, &th); code != http.StatusCreated {
		t.Fatalf("thread = %d %s", code, raw)
	}
	me, ctx := ada.status().User.ID, t.Context()
	turn, _, err := st.StartThreadTurn(ctx, me, th.ID, "c", "File it", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := st.AddAgentAction(ctx, me, th.ID, "k", model.AgentAction{Turn: turn.Seq, Name: "create_issue", Title: "One", ProjectID: project.ID,
		Input: []byte(`{"project_id":"` + project.ID + `","title":"One","status":"triage"}`), Approval: model.ApprovalAskFirst})
	if err != nil {
		t.Fatal(err)
	}
	code, raw = call("/api/threads/"+th.ID+"/actions/"+act.ID, acceptIt, bearer(token))
	wantCode(t, "an ordinary card with a token", code, raw, http.StatusOK, "")
}

// Without accounts: a browser signed in with the operator token accepts, the
// token in a header does not, nor its session sent as one.
func TestSensitiveCardWithTheOperatorToken(t *testing.T) {
	const operator = "operator-token-for-sensitive-cards"
	srv, _, st := newPhase4Server(t, Options{Token: operator}, nil)
	var project model.Project
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, bearer(operator)); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	} else {
		mustUnmarshal(t, raw, &project)
	}
	thread, err := st.CreateThread(t.Context(), model.ActorOperator, "T")
	if err != nil {
		t.Fatal(err)
	}
	card := protectCard(t, st, model.ActorOperator, thread.ID, project.ID)
	browser := newPerson(t, srv.URL)
	if code, raw := browser.do(http.MethodPost, "/api/auth/session", map[string]any{"token": operator}, nil); code != http.StatusOK {
		t.Fatalf("sign in = %d %s", code, raw)
	}
	session := browser.cookie(authCookieName)
	for what, headers := range map[string]map[string]string{
		"the operator token":          bearer(operator),
		"its session in a header":     bearer(session),
		"the platform token header":   {"X-Platform-Token": operator},
		"the raw token as the cookie": {"Cookie": authCookieName + "=" + operator},
	} {
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+card, acceptIt, headers)
		wantCode(t, what, code, raw, http.StatusForbidden, "session_required")
	}
	// A run token beside the browser's cookie is still an agent.
	code, _, raw := doRequest(t, browser.client, http.MethodPost, srv.URL+card, acceptIt, bearer("plt_run_agent"))
	if code == http.StatusOK {
		t.Fatalf("a run token beside a session = %d %s", code, raw)
	}
	if now := protectedNow(t, st, project.ID); len(now) != 0 {
		t.Fatalf("protected %v", now)
	}
	if code, raw := browser.do(http.MethodPost, card, acceptIt, nil); code != http.StatusOK {
		t.Fatalf("the browser = %d %s", code, raw)
	}
	if now := protectedNow(t, st, project.ID); !slices.Equal(now, []string{"main"}) {
		t.Fatalf("protected %v", now)
	}
}

// With sign-in off there is no session to ask for: whoever is no agent accepts.
func TestSensitiveCardWithoutSignIn(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{}, nil)
	anyone := newPerson(t, srv.URL)
	var project model.Project
	if code, raw := anyone.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	}
	thread, err := st.CreateThread(t.Context(), model.ActorOperator, "T")
	if err != nil {
		t.Fatal(err)
	}
	card := protectCard(t, st, model.ActorOperator, thread.ID, project.ID)
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+card, acceptIt, bearer("plt_run_agent"))
	wantCode(t, "a run token", code, raw, http.StatusForbidden, "human_gate")
	if code, raw := anyone.do(http.MethodPost, card, acceptIt, nil); code != http.StatusOK {
		t.Fatalf("accept = %d %s", code, raw)
	}
	if now := protectedNow(t, st, project.ID); !slices.Equal(now, []string{"main"}) {
		t.Fatalf("protected %v", now)
	}
}

// Deleting tasks from a card over HTTP: the person's session, the role of the
// Work screen, and items taken off the list.
func TestDeleteCardOverHTTP(t *testing.T) {
	_, ada, bob, _, st := teamServerStore(t)
	ctx := t.Context()
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	}
	type item struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Status string `json:"status"`
		Unsafe bool   `json:"unsafe"`
	}
	var items []item
	for _, id := range []string{"tsk_one", "tsk_two"} {
		if err := st.CreateTask(ctx, model.Task{ID: id, Title: "Task " + id, Prompt: "p", RepoPath: project.Path, AgentKind: "claude", Status: model.TaskDone, ProjectID: project.ID}); err != nil {
			t.Fatal(err)
		}
		items = append(items, item{ID: id, Title: "Task " + id, Status: "done"})
	}
	card := func(p *person, name string, input any) string {
		t.Helper()
		var th model.AgentThread
		if code, raw := p.do(http.MethodPost, "/api/threads", map[string]any{"title": "T"}, &th); code != http.StatusCreated {
			t.Fatalf("thread = %d %s", code, raw)
		}
		me := p.status().User.ID
		turn, _, err := st.StartThreadTurn(ctx, me, th.ID, "c", "Delete them", 0)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		act, _, err := st.AddAgentAction(ctx, me, th.ID, "k", model.AgentAction{Turn: turn.Seq, Name: name, Title: "Atlas", ProjectID: project.ID, Input: raw, Approval: model.ApprovalSensitive})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.FinishThreadTurn(ctx, me, th.ID, turn.Seq, model.TurnCompleted, "Done."); err != nil {
			t.Fatal(err)
		}
		return "/api/threads/" + th.ID + "/actions/" + act.ID
	}
	list := card(bob, "delete_tasks", map[string]any{"project_id": project.ID, "items": items, "left_out": []string{}, "confirm": "Atlas", "reason": "Twice."})
	bob.wantRefused(http.MethodPost, list, map[string]any{"decision": "accept", "leave_out": []string{"tsk_other"}}, http.StatusBadRequest, "invalid_input")
	bob.wantRefused(http.MethodPost, list, map[string]any{"decision": "accept", "leave_out": []string{"tsk_one", "tsk_two"}}, http.StatusBadRequest, "invalid_input")
	var done model.AgentAction
	if code, raw := bob.do(http.MethodPost, list, map[string]any{"decision": "accept", "leave_out": []string{"tsk_two"}}, &done); code != http.StatusOK || done.State != model.ActionDone {
		t.Fatalf("an operator = %d %s", code, raw)
	}
	bob.wantRefused(http.MethodGet, "/api/tasks/tsk_one", nil, http.StatusNotFound, "not_found")
	if code, raw := bob.do(http.MethodGet, "/api/tasks/tsk_two", nil, nil); code != http.StatusOK {
		t.Fatalf("the one left out = %d %s", code, raw)
	}

	// Deleting a project is an admin's, on the card as in Work.
	whole := card(bob, "delete_project", map[string]any{"project_id": project.ID, "name": "Atlas", "contents": map[string]int{}, "folder": project.Path, "reason": "Unused."})
	bob.wantRefused(http.MethodPost, whole, map[string]any{"decision": "accept", "confirm": "Atlas"}, http.StatusForbidden, "role_forbidden")
}

// How far an agent goes is up to its owner, whatever their role, in their own
// session; what the tasks of a project may do is up to an admin.
func TestAccessCardsNeedTheOwnerOrAnAdmin(t *testing.T) {
	base, ada, bob, _, st := teamServerStore(t)
	ctx := t.Context()
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	}
	card := func(p *person, name, project, input string) string {
		t.Helper()
		var th model.AgentThread
		if code, raw := p.do(http.MethodPost, "/api/threads", map[string]any{"title": "T"}, &th); code != http.StatusCreated {
			t.Fatalf("thread = %d %s", code, raw)
		}
		owner := p.status().User.ID
		turn, _, err := st.StartThreadTurn(ctx, owner, th.ID, "c", "Do it", 0)
		if err != nil {
			t.Fatal(err)
		}
		act, _, err := st.AddAgentAction(ctx, owner, th.ID, "k", model.AgentAction{Turn: turn.Seq, Name: name, Title: "It", ProjectID: project,
			Input: []byte(input), Approval: model.ApprovalSensitive})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.FinishThreadTurn(ctx, owner, th.ID, turn.Seq, model.TurnCompleted, "Done."); err != nil {
			t.Fatal(err)
		}
		return "/api/threads/" + th.ID + "/actions/" + act.ID
	}

	var scout model.ThreadAgent
	if code, raw := ada.do(http.MethodPost, "/api/thread-agents", map[string]any{"name": "Scout", "project_ids": []string{project.ID}, "autonomy": "manage", "shared": true}, &scout); code != http.StatusCreated {
		t.Fatalf("agent = %d %s", code, raw)
	}
	rules := `{"agent":"` + scout.ID + `","name":"Scout","self":false,"shared":true,"from":{"autonomy":"manage"},"to":{"autonomy":"autopilot"},"reason":"Faster."}`
	bob.wantRefused(http.MethodPost, card(bob, "change_agent_rules", "", rules), acceptIt, http.StatusForbidden, "role_forbidden")

	permissions := `{"project_id":"` + project.ID + `","from":{},"to":{"permission_mode":"full"},"more":["permission_mode"],"less":[],"reason":"Faster."}`
	bob.wantRefused(http.MethodPost, card(bob, "change_project_permissions", project.ID, permissions), acceptIt, http.StatusForbidden, "role_forbidden")
	rule := `{"project_id":"` + project.ID + `","from":null,"to":{"kind":"command","match":"prefix","pattern":"go test","enabled":true},"reason":"Faster."}`
	bob.wantRefused(http.MethodPost, card(bob, "change_dialog_rule", project.ID, rule), acceptIt, http.StatusForbidden, "role_forbidden")

	hers := card(ada, "change_dialog_rule", project.ID, rule)
	var made struct{ Token string }
	if code, raw := ada.do(http.MethodPost, "/api/me/tokens", map[string]any{"name": "ci"}, &made); code != http.StatusCreated {
		t.Fatalf("token = %d %s", code, raw)
	}
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base+hers, acceptIt, bearer(made.Token))
	wantCode(t, "a personal API token", code, raw, http.StatusForbidden, "session_required")
	if rules, err := st.ListDialogRules(ctx, store.DialogRuleFilter{ProjectID: project.ID}); err != nil || len(rules) != 0 {
		t.Fatalf("rules %v, %v", rules, err)
	}
	if code, raw := ada.do(http.MethodPost, hers, acceptIt, nil); code != http.StatusOK {
		t.Fatalf("accept = %d %s", code, raw)
	}
	if rules, err := st.ListDialogRules(ctx, store.DialogRuleFilter{ProjectID: project.ID}); err != nil || len(rules) != 1 || rules[0].Pattern != "go test" {
		t.Fatalf("rules %v, %v", rules, err)
	}
	if now, err := st.GetThreadAgent(ctx, ada.status().User.ID, scout.ID); err != nil || now.Autonomy != model.AutonomyManage {
		t.Fatalf("the agent is on %v, %v", now, err)
	}
}
