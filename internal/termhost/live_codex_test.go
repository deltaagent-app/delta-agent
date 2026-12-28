//go:build linux || darwin

package termhost

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
)

// TestLiveCodexLaunch starts the installed Codex in the built-in host, in a
// new git folder it has not trusted, and checks that the host reads it idle
// only on the input box of a configured session. Codex 0.177 draws an input
// box at launch and replaces it with its folder-trust question about a
// second later. The test uses this machine's shell and Codex
// sign-in, never answers the question, and runs only with
// TERMHOST_LIVE=codex:
//
//	TERMHOST_LIVE=codex go test -v -run TestLiveCodexLaunch ./internal/termhost
func TestLiveCodexLaunch(t *testing.T) {
	if os.Getenv("TERMHOST_LIVE") != "codex" {
		t.Skip("set TERMHOST_LIVE=codex to start the installed Codex")
	}
	path, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not on PATH")
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	var args []string
	if help, _ := exec.Command(path, "--help").Output(); strings.Contains(string(help), "--no-daemon") {
		args = append(args, "--no-daemon") // as Delta Agent starts it
	}

	h := New(Options{})
	defer h.Close()
	call := func(method string, params any) any {
		t.Helper()
		raw, _ := json.Marshal(params)
		res, err := h.dispatch(t.Context(), method, raw)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return res
	}
	created := call("workspace.create", map[string]any{"cwd": dir, "label": "live-codex"})
	pn, err := h.pane(created.(map[string]any)["root_pane"].(herdr.Pane).PaneID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // the shell's rc files and prompt
	start := time.Now()
	call("agent.start", map[string]any{"name": "live-codex", "kind": "codex", "pane_id": pn.id, "args": args})
	defer func() {
		pn.mu.Lock()
		pgrp := 0
		if pn.agent != nil {
			pgrp = pn.agent.pgrp
		}
		pn.mu.Unlock()
		_ = signalGroup(pgrp, syscall.SIGTERM)
	}()

	// Follow the status until the trust question or a ready session shows,
	// and a few seconds after a ready one in case the question follows.
	var seen []string
	last, idleAt := statusUnknown, time.Time{}
	for deadline := start.Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		pn.mu.Lock()
		a := pn.agent
		if a == nil {
			pn.mu.Unlock()
			t.Fatalf("codex exited; screen:\n%s", pn.term.Visible(false))
		}
		status := a.status
		s := newScreen(pn.term.Visible(false), pn.term.Title(), pn.term.Progress(), pn.term.AltScreen())
		pn.mu.Unlock()
		if status != last {
			last = status
			v := classify("codex", s)
			seen = append(seen, status)
			t.Logf("%5d ms %s (%s, title %q)", time.Since(start).Milliseconds(), status, v.rule, s.title)
			if status == statusIdle && idleAt.IsZero() {
				idleAt = time.Now()
				if !codexComposerReady(s) {
					t.Errorf("idle before Codex showed a configured session; screen:\n%s", strings.Join(s.lines, "\n"))
				}
			}
		}
		if status == statusBlocked {
			if !idleAt.IsZero() {
				t.Errorf("read idle before a dialog: %v", seen)
			}
			if v := classify("codex", s); v.rule != "trust_directory" {
				t.Logf("blocked on %s, not the trust question", v.rule)
			}
			return
		}
		if !idleAt.IsZero() && time.Since(idleAt) > 3*time.Second {
			t.Logf("Codex did not ask about trust: %v", seen)
			return
		}
	}
	t.Fatalf("no idle or blocked within 30 s: %v", seen)
}
