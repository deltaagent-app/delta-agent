//go:build unix

package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// A sign-in that hangs reads the same from a runner as from this machine, and
// before the failure it caused.
func TestPublishProblemNamesAHungSignIn(t *testing.T) {
	const detail = "gitlab.example.test; unlock the keyring on the machine of this task"
	here := fmt.Errorf("%w: %s", worktree.ErrSignInNoAnswer, detail)
	for what, err := range map[string]error{
		"here":     here,
		"a runner": &runnerapi.Error{Code: runnerapi.CodeFor(here), Message: here.Error()},
		"wrapped":  fmt.Errorf("%w: %w", worktree.ErrPRFailed, here),
	} {
		if got := publishProblem(err); got != "the Git sign-in did not answer in time: "+detail {
			t.Errorf("%s: %q", what, got)
		}
	}
	if got := publishProblem(fmt.Errorf("%w: run glab auth login", worktree.ErrGLabAuth)); !strings.Contains(got, "not signed in") {
		t.Errorf("signed out: %q", got)
	}
}

// The card of a push says that the
// sign-in hangs, and the same card gets through once it answers.
func TestAPushCardSaysThatTheSignInHangs(t *testing.T) {
	t.Cleanup(worktree.SetWaitsForTest(3*time.Second, 2*time.Second))
	w := newPushWorld(t)
	// The sign-in answers until the branch is pushed.
	glab := filepath.Join(w.glab, "glab")
	script, err := os.ReadFile(glab)
	if err != nil {
		t.Fatal(err)
	}
	hang := `if [ -e hang-create ] && [ "$1 $2" = "mr create" ]; then touch hang; fi` + "\n"
	at := strings.Index(string(script), "if [ -e hang ]")
	if err := os.WriteFile(glab, []byte(string(script[:at])+hang+string(script[at:])), 0o755); err != nil {
		t.Fatal(err)
	}
	w.flag("hang-create")
	a := w.push(nil)
	act, _ := w.card("hung", a, model.ApprovalPushFailed)
	for _, want := range []string{"did not answer in time", "gitlab.example.test", "unlock the keyring", "already pushed"} {
		if !strings.Contains(act.Error, want) {
			t.Errorf("the card says %q, want %q", act.Error, want)
		}
	}
	if strings.Contains(act.Error+a.text, "s3cret") {
		t.Error("a secret is on the card")
	}
	w.unflag("hang-create")
	w.unflag("hang")
	if done, err := w.decide(act.ID, "accept"); err != nil || done.State != model.ActionDone || done.Error != "" {
		t.Errorf("again: %+v, %v", done, err)
	}
}
