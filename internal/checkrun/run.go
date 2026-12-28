package checkrun

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// KillGrace is how long a terminated check's process group gets to exit
	// after SIGTERM before it is killed.
	KillGrace = 3 * time.Second
	// WaitDelay bounds how long Wait waits for output pipes a stray
	// background process keeps open after the command itself exited.
	WaitDelay = 5 * time.Second
)

// defaultKillWait bounds how long a killed check is waited for after its
// SIGKILL when the Process names no bound.
const defaultKillWait = WaitDelay + 5*time.Second

// Spec is one check to run with Run.
type Spec struct {
	// Dir is the checkout it runs in; it must exist.
	Dir string
	// Command is run with sh -c.
	Command string
	// Env is its whole environment (Environ).
	Env []string
	// Timeout ends it with status timeout.
	Timeout time.Duration
	// MaxOutput is how much of the end of its combined output is kept.
	MaxOutput int
}

// Result is how a check ended.
type Result struct {
	Status    model.CheckRunStatus
	ExitCode  *int
	Output    string
	Truncated bool
	Reason    string
	Duration  time.Duration
}

func isCredential(name string) bool {
	switch strings.ToUpper(name) {
	case "DELTA_AGENT_TOKEN", "DELTA_AGENT_RUNNER_TOKEN", "DELTA_AGENT_CLAUDE_API_KEY", "DELTA_AGENT_OPENCODE_GO_KEY":
		return true
	}
	return false
}

// Environ is this process's environment without the variables named in
// drop: a check is operator configuration, but its command may run code
// from the task's checkout, which an agent wrote, so it never sees a
// Delta Agent credential.
func Environ(drop ...string) []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if isCredential(name) || slices.Contains(drop, name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// EnvironOnly is this process's environment with only the variables named
// in keep: what sudo starts a check as the agent user with (the terminal
// and locale variables and PATH), so a looser sudoers env_keep has nothing
// else to pass on.
func EnvironOnly(keep ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if ok && !isCredential(name) && slices.Contains(keep, name) {
			out = append(out, kv)
		}
	}
	return out
}

// DirResult is the result of a check whose working directory is missing: no
// command runs.
func DirResult(dir string) (Result, bool) {
	if strings.TrimSpace(dir) == "" {
		return Result{Status: model.CheckError, Reason: "the task has no working directory"}, true
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return Result{Status: model.CheckError,
			Reason: fmt.Sprintf("working directory %s does not exist", dir)}, true
	}
	return Result{}, false
}

// Run runs s.Command with sh -c in s.Dir, as this process's user, in a
// process group of its own with stdin closed and stdout and stderr combined
// into a bounded tail (RunProcess). The group is terminated (SIGTERM, then
// SIGKILL after KillGrace) on timeout or when ctx ends, and killed after a
// normal exit so a check never leaves background processes behind. An ended
// ctx yields status cancelled; the caller decides the reason. A check that
// does not end soon after its SIGKILL is given up on, and the reason says
// so.
func Run(ctx context.Context, s Spec) Result {
	if res, bad := DirResult(s.Dir); bad {
		return res
	}
	return RunProcess(ctx, Process{Argv: []string{"sh", "-c", s.Command}, Env: s.Env, Cwd: s.Dir}, s.Timeout, s.MaxOutput)
}
