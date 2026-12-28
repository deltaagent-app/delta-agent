package api

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// A dialog the parser does not recognise is recorded on the task's timeline
// once, and the screen can be captured for a bug report with the agent's
// version and what the parser made of it.
func TestScreenCaptureOfAnUnrecognisedDialog(t *testing.T) {
	srv, fake, st := testServerWithHerdr(t)
	screen := "\x1b[1mA brand new question\x1b[0m\n  Press y to continue, n to stop"
	fake.mu.Lock()
	fake.rawScreen = screen
	fake.mu.Unlock()
	started := startBlockedOn(t, srv, fake, newFakeDialog("unused", "Yes", "No"))
	if started.Dialog != nil {
		t.Fatalf("an unknown screen parsed as %+v", started.Dialog)
	}

	var capture orchestrator.ScreenCapture
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.ID+"/screen-capture", nil, &capture); code != http.StatusOK {
		t.Fatalf("capture status = %d", code)
	}
	if capture.Format != orchestrator.ScreenCaptureFormat || capture.TaskID != started.ID || capture.RunID == "" ||
		capture.AgentKind != "claude" || capture.TaskStatus != model.TaskNeedsInput || capture.Recognised ||
		capture.OS != runtime.GOOS || capture.Runtime != "herdr" || capture.Tested == nil || capture.Tested.Min == "" {
		t.Fatalf("capture = %+v", capture)
	}
	if capture.Screen != screen || !strings.Contains(capture.Plain, "A brand new question") || strings.Contains(capture.Plain, "\x1b") {
		t.Fatalf("capture screen = %q, plain %q", capture.Screen, capture.Plain)
	}

	evs, err := st.ListEvents(context.Background(), started.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, ev := range evs {
		counts[ev.Type]++
	}
	if counts["dialog.unrecognised"] != 1 || counts["screen.captured"] != 1 {
		t.Fatalf("timeline = %v, want one dialog.unrecognised and one screen.captured", counts)
	}

	// The same screen read again is the same episode.
	var view model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.ID, nil, &view); code != http.StatusOK {
		t.Fatalf("get status = %d", code)
	}

	// A recognised dialog says so, with its title.
	fake.mu.Lock()
	fake.rawScreen = ""
	fake.mu.Unlock()
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.ID+"/screen-capture", nil, &capture); code != http.StatusOK {
		t.Fatalf("capture status = %d", code)
	}
	if !capture.Recognised {
		t.Fatalf("a dialog the parser reads was captured as unrecognised: %+v", capture)
	}

	// A task without a pane has no screen.
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "later", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/screen-capture", nil, nil); code != http.StatusNotFound {
		t.Fatalf("capture of a task without a run = %d, want 404", code)
	}
}
