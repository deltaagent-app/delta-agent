package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Each refusal of a move has its own code, so the UI can offer to move a
// task without its branch when the machine it leaves is away. A move whose
// start failed answers with the start's own code.
func TestMoveTaskErrorCodes(t *testing.T) {
	s := &Server{log: slog.New(slog.DiscardHandler)}
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&orchestrator.MoveSourceAwayError{Message: "runner box is not connected"}, http.StatusConflict, "move_source_away"},
		{fmt.Errorf("check out: %w", worktree.ErrDiverged), http.StatusConflict, "branch_diverged"},
		{fmt.Errorf("bundle: %w", worktree.ErrWrongBranch), http.StatusConflict, "wrong_branch"},
		{fmt.Errorf("apply: %w", worktree.ErrBundle), http.StatusConflict, "bundle_unusable"},
		{fmt.Errorf("status: %w", worktree.ErrRepositoryChanged), http.StatusConflict, "repository_changed"},
		{&orchestrator.MoveStartError{To: "box", Err: fmt.Errorf("%w: paused", orchestrator.ErrConflict)}, http.StatusConflict, "illegal_transition"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		s.writeError(rec, tc.err)
		var body errBody
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.status || body.Error.Code != tc.code {
			t.Errorf("%v → %d %q, want %d %q", tc.err, rec.Code, body.Error.Code, tc.status, tc.code)
		}
	}
}

// The route refuses what it cannot move before anything moves.
func TestMoveTaskRoute(t *testing.T) {
	srv, orch := testServer(t)
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "move me", "prompt": "p", "repo_path": t.TempDir(),
	}, &created); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create = %d", code)
	}
	url := srv.URL + "/api/tasks/" + created.ID + "/move"
	var body errBody
	if code := doJSON(t, "POST", url, map[string]any{"runner_id": "rnr_missing"}, &body); code != http.StatusConflict {
		t.Fatalf("moving a queued task = %d %+v, want 409", code, body)
	}
	if _, err := orch.StopTask(t.Context(), created.ID); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if code := doJSON(t, "POST", url, map[string]any{"runner_id": "rnr_missing"}, &body); code != http.StatusBadRequest {
		t.Fatalf("moving to an unknown runner = %d %+v, want 400", code, body)
	}
	if code := doJSON(t, "POST", url, map[string]any{}, &body); code != http.StatusBadRequest {
		t.Fatalf("moving to the machine it is on = %d %+v, want 400", code, body)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/tsk_nope/move", map[string]any{}, &body); code != http.StatusNotFound {
		t.Fatalf("moving a missing task = %d, want 404", code)
	}
}
