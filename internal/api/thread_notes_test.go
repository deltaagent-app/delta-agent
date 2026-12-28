package api

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Notes over HTTP: a person lists, changes, switches and deletes their own;
// with a shared agent neither gets the other's; and an agent out of reach
// leaves theirs to read and delete.
func TestAgentNotesOverHTTP(t *testing.T) {
	w := newMembershipWorld(t)
	send := func(p *person, method, path string, body map[string]any, out any) string {
		t.Helper()
		code, raw := p.do(method, path, body, out)
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
		return string(raw)
	}
	// noted saves a note as a turn of the person's thread does.
	noted := func(p *person, thread, text, project string) string {
		t.Helper()
		ctx, me := t.Context(), p.status().User.ID
		m, _, err := w.st.StartThreadTurn(ctx, me, thread, "c "+text, "Remember it", 0)
		if err != nil {
			t.Fatal(err)
		}
		act, _, err := w.st.AddAgentAction(ctx, me, thread, "k "+text, model.AgentAction{Turn: m.Seq, Name: "save_note", Title: "Note", Input: []byte(`{}`), ProjectID: project})
		if err != nil {
			t.Fatal(err)
		}
		id, err := w.st.SaveAgentNote(ctx, me, thread, act.ID, model.AgentNote{Text: text, ProjectID: project}, 100)
		if err == nil {
			_, _, err = w.st.FinishThreadTurn(ctx, me, thread, m.Seq, model.TurnCompleted, "Done.")
		}
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	var agent model.ThreadAgent
	send(w.ada, http.MethodPost, "/api/thread-agents", map[string]any{"name": "Lead", "shared": true, "project_ids": []string{w.atlas.ID, w.borealis.ID}}, &agent)
	path := "/api/thread-agents/" + agent.ID + "/notes"
	var his model.AgentThread
	send(w.bob, http.MethodPost, "/api/threads", map[string]any{"title": "His", "agent_id": agent.ID}, &his)
	note := noted(w.bob, his.ID, "Prefers bullets.", w.atlas.ID)

	var got model.AgentNotes
	send(w.bob, http.MethodGet, path, nil, &got)
	if !got.On || got.Limit != 100 || got.MaxBytes != 1024 || len(got.Notes) != 1 || got.Notes[0].ID != note || got.Notes[0].ThreadID != his.ID || got.Notes[0].Project.Name != "Atlas" {
		t.Fatalf("Bob's notes %+v", got)
	}
	var view model.AgentThreadView
	send(w.bob, http.MethodGet, "/api/threads/"+his.ID, nil, &view)
	if a := view.Messages[0].Actions; view.NotesMade != 1 || len(a) != 1 || a[0].Note == nil || a[0].Note.Text != "Prefers bullets." {
		t.Fatalf("Bob's thread %+v", view)
	}
	// Ada owns the agent. Hers are hers, and nothing says that he has any.
	if raw := send(w.ada, http.MethodGet, path, nil, nil); !strings.Contains(raw, `"notes":[]`) || strings.Contains(raw, "bullets") {
		t.Errorf("the owner reads %s", raw)
	}
	w.ada.wantRefused(http.MethodPatch, path+"/"+note, map[string]any{"text": "Mine"}, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodDelete, path+"/"+note, nil, http.StatusNotFound, "not_found")
	if raw := send(w.ada, http.MethodDelete, path, nil, nil); !strings.Contains(raw, `"deleted":0`) {
		t.Errorf("the owner deleted %s", raw)
	}

	var changed model.AgentNote
	send(w.bob, http.MethodPatch, path+"/"+note, map[string]any{"text": " Prefers tables. ", "project_id": ""}, &changed)
	if changed.Text != "Prefers tables." || changed.Project != nil {
		t.Fatalf("changed %+v", changed)
	}
	w.bob.wantRefused(http.MethodPatch, path+"/"+note, map[string]any{"project_id": w.borealis.ID}, http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPatch, path+"/"+note, map[string]any{"thread_id": "x"}, http.StatusBadRequest, "invalid_json")
	w.bob.wantRefused(http.MethodPatch, path+"/"+note, map[string]any{}, http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodPatch, path+"/"+note, map[string]any{"text": strings.Repeat("x", 1025)}, http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodPatch, path, map[string]any{}, http.StatusBadRequest, "invalid_input")
	send(w.bob, http.MethodPatch, path, map[string]any{"on": false}, &got)
	if got.On || len(got.Notes) != 1 {
		t.Fatalf("switched off %+v", got)
	}
	send(w.ada, http.MethodGet, path, nil, &got)
	if !got.On {
		t.Error("his switch is the owner's too")
	}
	w.cy.wantRefused(http.MethodPatch, path, map[string]any{"on": false}, http.StatusForbidden, "role_forbidden")
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		w.bob.wantRefused(method, "/api/thread-agents/tag_none/notes", nil, http.StatusNotFound, "not_found")
	}
	if raw := send(w.bob, http.MethodGet, "/api/thread-agents/builtin/notes", nil, nil); !strings.Contains(raw, `"on":true`) {
		t.Errorf("the built-in Agent: %s", raw)
	}

	// Out of reach.
	send(w.bob, http.MethodPatch, path, map[string]any{"on": true}, nil)
	noted(w.bob, his.ID, "A second one.", "")
	send(w.ada, http.MethodPatch, "/api/thread-agents/"+agent.ID, map[string]any{"shared": false}, nil)
	w.bob.wantRefused(http.MethodPatch, path, map[string]any{"on": true}, http.StatusForbidden, "agent_unavailable")
	w.bob.wantRefused(http.MethodPatch, path+"/"+note, map[string]any{"text": "x"}, http.StatusForbidden, "agent_unavailable")
	var list struct {
		Lost []model.LostNotes `json:"lost_notes"`
	}
	send(w.bob, http.MethodGet, "/api/thread-agents", nil, &list)
	if len(list.Lost) != 1 || list.Lost[0].AgentID != agent.ID || list.Lost[0].Notes != 2 || list.Lost[0].AgentOff != model.AgentOffUnshared {
		t.Fatalf("lost notes %+v", list)
	}
	send(w.bob, http.MethodGet, path, nil, &got)
	if got.AgentOff != model.AgentOffUnshared || len(got.Notes) != 2 {
		t.Fatalf("out of reach %+v", got)
	}

	// The thread goes, alone or with its notes.
	w.bob.wantRefused(http.MethodDelete, "/api/threads/"+his.ID+"?notes=maybe", nil, http.StatusBadRequest, "invalid_input")
	send(w.bob, http.MethodDelete, path+"/"+note, nil, nil)
	send(w.bob, http.MethodDelete, "/api/threads/"+his.ID+"?notes=true", nil, nil)
	w.bob.wantRefused(http.MethodGet, path, nil, http.StatusNotFound, "not_found")
}
