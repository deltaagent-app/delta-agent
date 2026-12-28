package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A task that an agent started from a thread names that thread to the person
// whose thread it is, and to nobody else: not to a member of the project, and
// not to an agent with a run token.
func TestOnlyThePersonSeesWhichThreadStartedATask(t *testing.T) {
	w := newMembershipWorld(t)
	ctx := t.Context()
	var th model.AgentThread
	if code, raw := w.ada.do(http.MethodPost, "/api/threads", map[string]any{"title": "Private plans"}, &th); code != http.StatusCreated {
		t.Fatalf("thread = %d %s", code, raw)
	}
	owner := w.ada.status().User.ID
	turn, _, err := w.st.StartThreadTurn(ctx, owner, th.ID, "one", "Start it", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := w.st.AddAgentAction(ctx, owner, th.ID, "key", model.AgentAction{Turn: turn.Seq, Name: "start_task", Title: "T",
		Input: json.RawMessage(`{}`), ProjectID: w.atlas.ID, TaskID: w.atlasTask})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.MoveAgentAction(ctx, owner, th.ID, act.ID, model.ActionRunning, model.ActionDone, "", ""); err != nil {
		t.Fatal(err)
	}
	path := "/api/tasks/" + w.atlasTask
	var view model.TaskView
	if code, raw := w.ada.do(http.MethodGet, path, nil, &view); code != http.StatusOK || view.StartedBy == nil || view.StartedBy.ThreadID != th.ID {
		t.Fatalf("for the person = %d %s", code, raw)
	}
	agent := w.atlasAgent(t)
	for who, get := range map[string]func(path string) (int, []byte){
		"a member": func(path string) (int, []byte) { return w.bob.do(http.MethodGet, path, nil, nil) },
		"an agent": func(path string) (int, []byte) { return agent.do(http.MethodGet, path, nil, nil) },
	} {
		for _, path := range []string{path, path + "/conversation", "/api/tasks?project_id=" + w.atlas.ID} {
			if code, raw := get(path); code != http.StatusOK || strings.Contains(string(raw), "started_by") || strings.Contains(string(raw), th.ID) {
				t.Errorf("%s gets %s = %d %s", who, path, code, raw)
			}
		}
	}
	// The list is the same for everybody, the person included.
	if code, raw := w.ada.do(http.MethodGet, "/api/tasks?project_id="+w.atlas.ID, nil, nil); code != http.StatusOK || strings.Contains(string(raw), th.ID) {
		t.Errorf("the list = %d %s", code, raw)
	}
}
