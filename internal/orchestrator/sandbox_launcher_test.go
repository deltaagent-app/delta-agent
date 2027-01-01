package orchestrator

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// sandboxLauncher builds the program that stands in for Delta Agent's own in
// a real sandbox, once. The test binary cannot: it reads its fixtures from
// the folder it starts in.
var sandboxLauncherDir string

var sandboxLauncher = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "launcher")
	if err != nil {
		return "", err
	}
	sandboxLauncherDir = dir
	bin := filepath.Join(dir, "delta-agent")
	cmd := exec.Command("go", "build", "-o", bin, "../sandbox/testdata/launcher")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", &exec.Error{Name: string(out), Err: err}
	}
	return bin, nil
})

func removeSandboxLauncher() {
	if sandboxLauncherDir != "" {
		_ = os.RemoveAll(sandboxLauncherDir)
	}
}

// useSandboxLauncher makes sandboxes start from that program in this test.
func useSandboxLauncher(t *testing.T) {
	t.Helper()
	bin, err := sandboxLauncher()
	if err != nil {
		t.Fatalf("build the launcher: %v", err)
	}
	old := sandboxSelf
	sandboxSelf = func() (string, error) { return bin, nil }
	t.Cleanup(func() { sandboxSelf = old })
}
