package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/termhost"
)

// The orchestrator repeats the host's size bounds because it may not import
// termhost; this keeps the two copies in step.
func TestTerminalSizeBoundsMatchHost(t *testing.T) {
	if orchestrator.TerminalMinRows != termhost.MinRows || orchestrator.TerminalMaxRows != termhost.MaxRows ||
		orchestrator.TerminalMinCols != termhost.MinCols || orchestrator.TerminalMaxCols != termhost.MaxCols {
		t.Fatalf("orchestrator bounds %d..%d x %d..%d differ from termhost %d..%d x %d..%d",
			orchestrator.TerminalMinRows, orchestrator.TerminalMaxRows, orchestrator.TerminalMinCols, orchestrator.TerminalMaxCols,
			termhost.MinRows, termhost.MaxRows, termhost.MinCols, termhost.MaxCols)
	}
}

func TestTerminalSize(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)

	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "say OK", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	url := srv.URL + "/api/tasks/" + created.ID + "/terminal/size"

	// Before the task starts there is no pane to resize.
	var eb errBody
	if code := doJSON(t, "POST", url, map[string]any{"rows": 40, "cols": 120}, &eb); code != http.StatusNotFound {
		t.Fatalf("unstarted status = %d (%+v), want 404", code, eb)
	}

	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &model.TaskView{}); code != http.StatusOK {
		t.Fatalf("start status = %d", code)
	}

	var got orchestrator.TerminalSize
	if code := doJSON(t, "POST", url, map[string]any{"rows": 40, "cols": 120}, &got); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if got != (orchestrator.TerminalSize{Rows: 40, Cols: 120}) {
		t.Fatalf("response = %+v, want 40x120", got)
	}
	fake.mu.Lock()
	size := fake.paneSize
	fake.mu.Unlock()
	if size != (herdr.PaneSize{Rows: 40, Cols: 120}) {
		t.Fatalf("pane size = %+v, want 40x120", size)
	}

	for _, bad := range []map[string]any{
		{"rows": termhost.MinRows - 1, "cols": 120},
		{"rows": termhost.MaxRows + 1, "cols": 120},
		{"rows": 40, "cols": termhost.MinCols - 1},
		{"rows": 40, "cols": termhost.MaxCols + 1},
		{},
	} {
		eb = errBody{}
		if code := doJSON(t, "POST", url, bad, &eb); code != http.StatusBadRequest || eb.Error.Code != "invalid_input" {
			t.Fatalf("%v: status = %d code = %q, want 400 invalid_input", bad, code, eb.Error.Code)
		}
	}

	fake.mu.Lock()
	fake.noSetSize = true
	fake.mu.Unlock()
	eb = errBody{}
	if code := doJSON(t, "POST", url, map[string]any{"rows": 40, "cols": 120}, &eb); code != http.StatusNotImplemented || eb.Error.Code != "resize_unsupported" {
		t.Fatalf("herdr backend: status = %d code = %q, want 501 resize_unsupported", code, eb.Error.Code)
	}
}
