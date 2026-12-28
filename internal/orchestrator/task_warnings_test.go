package orchestrator

import (
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
)

// A view's advisories read as before, joined with "; ", and each carries the
// message the panel words it by.
func TestTaskWarningMessages(t *testing.T) {
	var w warnings
	w.add(msgWarnStatusUnknown, nil)
	w.add(msgWarnDependencyWaiting, i18n.Args{"task": "tsk_a"})
	text, msgs := w.result()
	if want := "agent status unknown; check the terminal; waiting for dependency tsk_a"; text != want {
		t.Fatalf("warning = %q, want %q", text, want)
	}
	if len(msgs) != 2 || msgs[0].Code != "server.task.warning.statusUnknown" ||
		msgs[1].Code != "server.task.warning.dependencyWaiting" || msgs[1].Params["task"] != "tsk_a" {
		t.Fatalf("messages = %+v", msgs)
	}
	if empty, none := (warnings{}).result(); empty != "" || none != nil {
		t.Fatalf("no advisory = %q, %v", empty, none)
	}
}

// Each permission note carries its message, and the container sentence its
// own, so the panel can word both.
func TestPermissionNoteMessages(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "opencode"} {
		for _, mode := range []string{"read_only", "ask", "edit", "sandbox", "full"} {
			pl := permissionLaunchFor(kind, mode)
			if pl.Note == "" {
				if pl.NoteMsg != nil {
					t.Errorf("%s/%s: a message without a note", kind, mode)
				}
				continue
			}
			if pl.NoteMsg == nil || i18n.Render(pl.NoteMsg) != pl.Note {
				t.Errorf("%s/%s: note %q has message %+v", kind, mode, pl.Note, pl.NoteMsg)
			}
		}
	}
}
