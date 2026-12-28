package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

func TestParseScopeUnits(t *testing.T) {
	task, run := "tsk_1", "run_2"
	unit := taskScopeUnit(task, run)
	if gotTask, gotRun, ok := ParseTaskScopeUnit(unit); !ok || gotTask != task || gotRun != run {
		t.Fatalf("ParseTaskScopeUnit(%q) = %q, %q, %v", unit, gotTask, gotRun, ok)
	}
	for _, bad := range []string{"", "delta-agent-task-x.scope", "delta-agent-task-x", "other-tsk-run.scope", "delta-agent-check-a-b.scope"} {
		if _, _, ok := ParseTaskScopeUnit(bad); ok {
			t.Errorf("ParseTaskScopeUnit(%q) ok = true", bad)
		}
	}

	checkUnit := checkScopeUnit("tsk_1", "ckr_2")
	if gotTask, gotRun, ok := ParseCheckScopeUnit(checkUnit); !ok || gotTask != "tsk_1" || gotRun != "ckr_2" {
		t.Fatalf("ParseCheckScopeUnit(%q) = %q, %q, %v", checkUnit, gotTask, gotRun, ok)
	}
	for _, bad := range []string{"", "delta-agent-check-x.scope", "delta-agent-check-x", "delta-agent-task-a-b.scope"} {
		if _, _, ok := ParseCheckScopeUnit(bad); ok {
			t.Errorf("ParseCheckScopeUnit(%q) ok = true", bad)
		}
	}
}

func TestOwnsTaskScopeByMarkAndWrapper(t *testing.T) {
	data := t.TempDir()
	taskID, unit := "tsk_owned", taskScopeUnit("tsk_owned", "run_1")
	mark := filepath.Join(data, taskScopeRootName, fsSafe(taskID), unit)
	if err := os.MkdirAll(filepath.Dir(mark), 0o700); err != nil {
		t.Fatal(err)
	}
	if OwnsTaskScope(data, taskID, unit) {
		t.Fatal("OwnsTaskScope = true without mark or wrapper")
	}
	if err := os.WriteFile(mark, []byte(mark+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !OwnsTaskScope(data, taskID, unit) {
		t.Fatal("OwnsTaskScope = false with matching mark")
	}
	// A copy of the data directory owns no scope: the mark names the other path.
	other := t.TempDir()
	otherMark := filepath.Join(other, taskScopeRootName, fsSafe(taskID), unit)
	if err := os.MkdirAll(filepath.Dir(otherMark), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherMark, []byte(mark+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if OwnsTaskScope(other, taskID, unit) {
		t.Fatal("OwnsTaskScope = true for a mark naming another data directory")
	}
	// Unsafe unit names are refused.
	for _, bad := range []string{"", ".", "..", "../x", "a/b", `a\b`, "a\x00b"} {
		if OwnsTaskScope(data, taskID, bad) {
			t.Errorf("OwnsTaskScope accepted unsafe unit %q", bad)
		}
	}
	if OwnsTaskScope("", taskID, unit) {
		t.Error("OwnsTaskScope accepted an empty data directory")
	}

	// Wrapper fallback: a run started before marks existed.
	wtask, wunit := "tsk_wrapper", taskScopeUnit("tsk_wrapper", "run_2")
	wrapperDir := filepath.Join(data, taskScopeRootName, fsSafe(wtask), "bin")
	if err := os.MkdirAll(wrapperDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\n" + shellQuote(wunit) + "\n" + shellQuote(filepath.Join(wrapperDir, taskScopeKeeperName)) + "\n"
	if err := os.WriteFile(filepath.Join(wrapperDir, "claude"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if !OwnsTaskScope(data, wtask, wunit) {
		t.Fatal("OwnsTaskScope = false with matching wrapper")
	}
	if OwnsTaskScope(data, wtask, taskScopeUnit(wtask, "run_other")) {
		t.Fatal("OwnsTaskScope = true for another unit's wrapper")
	}
	// Hidden files and symlinks are not wrappers.
	if err := os.WriteFile(filepath.Join(wrapperDir, ".hidden"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(data, taskScopeRootName, fsSafe("tsk_hidden"), "bin")
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, ".hidden"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if OwnsTaskScope(data, "tsk_hidden", wunit) {
		t.Error("OwnsTaskScope = true from a hidden file")
	}
}

func TestStripAgentAccessRemovesTreeAndAncestorEntries(t *testing.T) {
	stub := stubAgentUser(t, true)
	root := t.TempDir()
	tree := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(tree)
	stub.mu.Lock()
	stub.acl[parent] = "user:platform-agent:--x\n"
	stub.mu.Unlock()

	cfg := config.Defaults()
	cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: filepath.Join(root, "view")}
	if err := StripAgentAccess(context.Background(), cfg, []string{tree, filepath.Join(root, "missing")}); err != nil {
		t.Fatalf("StripAgentAccess: %v", err)
	}
	calls := stub.log()
	wantTree := "setfacl -R -x u:platform-agent,d:u:platform-agent,d:u:" + strconv.Itoa(os.Getuid()) + " " + tree
	if !containsCall(calls, wantTree) {
		t.Errorf("calls missing tree strip %q:\n%s", wantTree, strings.Join(calls, "\n"))
	}
	if !containsCall(calls, "setfacl -x u:platform-agent "+parent) {
		t.Errorf("calls missing ancestor strip for %s:\n%s", parent, strings.Join(calls, "\n"))
	}

	// A canceled or failing setfacl returns the error.
	oldCmd := agentCommand
	t.Cleanup(func() { agentCommand = oldCmd })
	agentCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "setfacl" {
			return nil, errors.New("denied")
		}
		return oldCmd(ctx, name, args...)
	}
	if err := StripAgentAccess(context.Background(), cfg, []string{tree}); err == nil {
		t.Fatal("StripAgentAccess with failing setfacl returned nil")
	}

	// Without [agent_user] it does nothing at all.
	stub.calls = nil
	plain := config.Defaults()
	if err := StripAgentAccess(context.Background(), plain, []string{tree}); err != nil {
		t.Fatalf("StripAgentAccess without agent user: %v", err)
	}
	if got := stub.log(); len(got) != 0 {
		t.Fatalf("StripAgentAccess without agent user ran %v", got)
	}
}

func containsCall(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}
