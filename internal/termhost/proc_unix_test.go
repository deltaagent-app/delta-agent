//go:build linux || darwin

package termhost

import (
	"os/exec"
	"syscall"
	"testing"
)

func TestPgroupNamesAgent(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "10")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	})

	if !pgroupNamesAgent(cmd.Process.Pid, "sleep") {
		t.Fatal("a sleep process was not recognised by its name")
	}
	if !pgroupNamesAgent(cmd.Process.Pid, "customkind", "sleep") {
		t.Fatal("a sleep process was not recognised by its configured binary")
	}
	if !pgroupNamesAgent(cmd.Process.Pid, "customkind", "/bin/sleep") {
		t.Fatal("a sleep process was not recognised by a path to its binary")
	}
	if pgroupNamesAgent(cmd.Process.Pid, "codex") {
		t.Fatal("a sleep process was mistaken for codex")
	}
}
