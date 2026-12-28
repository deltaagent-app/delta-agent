package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Only an admin switches on that merged tasks are marked done, and only a
// person keeps one open: an agent does neither, whoever started it.
func TestWhoDecidesAboutMergedTasks(t *testing.T) {
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	project, keep := "/api/projects/"+w.atlas.ID, "/api/tasks/"+w.atlasTask+"/keep-open"
	on, open := map[string]any{"close_merged_tasks": true}, map[string]any{"keep_open": true}

	if w.atlas.CloseMergedTasks {
		t.Error("a new project marks merged tasks done")
	}
	agent.wantRefused(http.MethodPatch, project, on, http.StatusForbidden, "human_gate")
	agent.wantRefused(http.MethodPut, keep, open, http.StatusForbidden, "human_gate")
	w.bob.wantRefused(http.MethodPatch, project, on, http.StatusForbidden, "role_forbidden")
	w.cy.wantRefused(http.MethodPut, keep, open, http.StatusForbidden, "role_forbidden")
	w.bob.wantRefused(http.MethodPut, "/api/tasks/"+w.borealisTask+"/keep-open", open, http.StatusNotFound, "not_found")
	w.bob.wantRefused(http.MethodGet, "/api/projects/"+w.borealis.ID+"/merged-tasks", nil, http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPut, keep, map[string]any{}, http.StatusBadRequest, "invalid_input")

	var task model.TaskView
	if code, raw := w.bob.do(http.MethodPut, keep, open, &task); code != http.StatusOK || !task.MergeFollow.KeptOpen() {
		t.Errorf("keep open = %d %s", code, raw)
	}
	var found model.MergedTasks
	if code, raw := w.ada.do(http.MethodGet, project+"/merged-tasks", nil, &found); code != http.StatusOK || found.Tasks == nil || len(found.Tasks) != 0 {
		t.Errorf("merged tasks = %d %s", code, raw)
	}
	var p model.Project
	if code, raw := w.ada.do(http.MethodPatch, project, on, &p); code != http.StatusOK || !p.CloseMergedTasks || p.CloseMergedSince == nil {
		t.Errorf("switch on = %d %s", code, raw)
	}
	if code, raw := w.ada.do(http.MethodPatch, project, map[string]any{"name": "Atlas 2"}, &p); code != http.StatusOK || !p.CloseMergedTasks {
		t.Errorf("another change switched it off: %d %s", code, raw)
	}
}
