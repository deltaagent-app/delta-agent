package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// TestBakeOffEndpoints covers the routes and their error codes. The engine
// itself is tested in internal/orchestrator.
func TestBakeOffEndpoints(t *testing.T) {
	repo := newAPIRepo(t)
	srv, _, st := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Git.Worktrees = false
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	contenders := []map[string]any{
		{"agent_kind": "claude", "agent_model": "sonnet"},
		{"agent_kind": "claude", "agent_model": "opus", "agent_effort": "high"},
	}
	imageBytes := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	source, err := st.CreateImage(context.Background(), model.Image{
		ID: "img_bake_off_brief", Name: "brief.gif", MIME: "image/gif",
	}, imageBytes)
	if err != nil {
		t.Fatal(err)
	}

	code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/bake-offs", map[string]any{
		"title": "Fix the parser", "prompt": "Fix the parser bug", "repo_path": repo,
		"autostart": false, "contenders": contenders, "image_ids": []string{source.ID},
	}, nil)
	if code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", code, raw)
	}
	var created model.BakeOffView
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || len(created.TaskIDs) != 2 || len(created.Contenders) != 2 {
		t.Fatalf("created = %+v", created)
	}
	imageIDs := make(map[string]bool)
	for _, contender := range created.Contenders {
		if contender.Task == nil || len(contender.Task.ImageRefs) != 1 {
			t.Fatalf("contender images = %+v", contender.Task)
		}
		ref := contender.Task.ImageRefs[0]
		if ref.ID == source.ID || ref.Name != source.Name || ref.MIME != source.MIME || ref.Size != source.Size || imageIDs[ref.ID] {
			t.Fatalf("contender image ref = %+v, source = %+v", ref, source)
		}
		imageIDs[ref.ID] = true
		image, body, err := st.GetImageData(context.Background(), ref.ID)
		if err != nil || image.TaskID != contender.TaskID || string(body) != string(imageBytes) {
			t.Fatalf("contender %s image = %+v, %d bytes, %v", contender.TaskID, image, len(body), err)
		}
	}
	first := created.Contenders[0].TaskID

	// Task views link back to the comparison.
	var task model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+first, nil, &task); code != http.StatusOK || task.BakeOffID != created.ID || !task.Worktree {
		t.Fatalf("task = %d bake_off_id %q worktree %v", code, task.BakeOffID, task.Worktree)
	}

	var got model.BakeOffView
	if code := doJSON(t, "GET", srv.URL+"/api/bake-offs/"+created.ID, nil, &got); code != http.StatusOK || got.ID != created.ID {
		t.Fatalf("get = %d %+v", code, got.BakeOff)
	}
	var list struct {
		BakeOffs []model.BakeOffListItem `json:"bake_offs"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/bake-offs", nil, &list); code != http.StatusOK || len(list.BakeOffs) != 1 {
		t.Fatalf("list = %d %+v", code, list)
	}
	if row := list.BakeOffs[0]; row.ID != created.ID || row.State != model.BakeOffRunning || row.Settled != 0 ||
		len(row.Contenders) != 2 || row.Contenders[0].TaskID != first || row.Contenders[0].Status != model.TaskQueued ||
		row.Contenders[1].Label != "claude · opus · high" {
		t.Fatalf("list row = %+v", row)
	}

	errorCases := []struct {
		name, method, path string
		body               any
		status             int
		code               string
	}{
		{"not a repository", "POST", "/api/bake-offs", map[string]any{
			"prompt": "x", "repo_path": t.TempDir(), "contenders": contenders,
		}, http.StatusConflict, "not_a_repository"},
		{"identical contenders", "POST", "/api/bake-offs", map[string]any{
			"prompt": "x", "repo_path": repo, "contenders": []map[string]any{contenders[0], contenders[0]},
		}, http.StatusBadRequest, "invalid_input"},
		{"missing bake-off", "GET", "/api/bake-offs/bko_missing", nil, http.StatusNotFound, "not_found"},
		{"close missing bake-off", "POST", "/api/bake-offs/bko_missing/keep", map[string]any{"close": true}, http.StatusNotFound, "not_found"},
		{"keep without task", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{}, http.StatusBadRequest, "invalid_input"},
		{"keep without body", "POST", "/api/bake-offs/" + created.ID + "/keep", nil, http.StatusBadRequest, "invalid_input"},
		{"misspelled task id", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"taskId": first}, http.StatusBadRequest, "invalid_input"},
		{"null task id", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"task_id": nil}, http.StatusBadRequest, "invalid_input"},
		{"whitespace task id", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"task_id": " \t"}, http.StatusBadRequest, "invalid_input"},
		{"close false without task", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"close": false}, http.StatusBadRequest, "invalid_input"},
		{"merge without task", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"merge": true}, http.StatusBadRequest, "invalid_input"},
		{"close with task", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"close": true, "task_id": first}, http.StatusBadRequest, "invalid_input"},
		{"close with whitespace task", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"close": true, "task_id": " \t"}, http.StatusBadRequest, "invalid_input"},
		{"close with merge", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"close": true, "merge": true}, http.StatusBadRequest, "invalid_input"},
		{"keep unstarted", "POST", "/api/bake-offs/" + created.ID + "/keep", map[string]any{"task_id": first}, http.StatusConflict, "illegal_transition"},
	}
	for _, tc := range errorCases {
		code, _, raw := doRequest(t, http.DefaultClient, tc.method, srv.URL+tc.path, tc.body, nil)
		if code != tc.status || decodeErr(t, raw).Error.Code != tc.code {
			t.Fatalf("%s: %d %s, want %d %s", tc.name, code, raw, tc.status, tc.code)
		}
	}
	var undecided model.BakeOffView
	if code := doJSON(t, "GET", srv.URL+"/api/bake-offs/"+created.ID, nil, &undecided); code != http.StatusOK || undecided.Decision != nil {
		t.Fatalf("refused decisions changed the bake-off: %d %+v", code, undecided.BakeOff)
	}
	for _, id := range created.TaskIDs {
		var task model.TaskView
		if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+id, nil, &task); code != http.StatusOK || task.Status != model.TaskQueued {
			t.Fatalf("refused decision changed contender %s: %d %+v", id, code, task)
		}
	}

	// The same human-gated endpoint closes only when close is explicitly true.
	code, _, raw = doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/bake-offs/"+created.ID+"/keep", map[string]any{"close": true}, nil)
	if code != http.StatusOK {
		t.Fatalf("close status = %d: %s", code, raw)
	}
	var closed model.BakeOffView
	if err := json.Unmarshal(raw, &closed); err != nil {
		t.Fatal(err)
	}
	if closed.ID != created.ID || closed.KeptTaskID != "" || closed.KeptAt != nil ||
		closed.Decision == nil || !closed.Decision.Closed || closed.Decision.TaskID != "" ||
		closed.Decision.DecidedAt == nil || len(closed.Decision.Discarded) != len(created.TaskIDs) {
		t.Fatalf("closed = %+v", closed)
	}
	for _, id := range created.TaskIDs {
		var task model.TaskView
		if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+id, nil, &task); code != http.StatusOK || task.Status != model.TaskStopped {
			t.Fatalf("closed contender %s = %d %+v", id, code, task)
		}
		events, err := st.ListEvents(context.Background(), id, 50)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, event := range events {
			if event.Type == "bake_off.closed" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("contender %s has no bake_off.closed timeline event", id)
		}
	}
	for _, body := range []map[string]any{{"close": true}, {"task_id": first}} {
		code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/bake-offs/"+created.ID+"/keep", body, nil)
		if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "illegal_transition" {
			t.Fatalf("decision after close: %d %s", code, raw)
		}
	}
}
