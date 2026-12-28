package orchestrator

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/transcript"
)

// codexNoDaemonFlag keeps an interactive codex session in the TUI process.
//
// From codex 0.170 the TUI hands its session to a shared background
// app-server daemon by default (feature daemon_auto_start). Hooks then run in
// the daemon's environment, which never saw the herdr pane's HERDR_* variables,
// so herdr's SessionStart hook (~/.codex/herdr-agent-state.sh) exits without
// reporting the session id. Without that id Delta Agent cannot find the rollout
// and the conversation stays empty. --no-daemon runs the session in the pane
// even when a daemon (for example one the Codex desktop app started) is up.
const codexNoDaemonFlag = "--no-daemon"

// codexHelpTimeout bounds the `codex --help` flag probe.
const codexHelpTimeout = 5 * time.Second

// codexContainerHelpTimeout bounds the probe when codex runs in a
// container, which first has to start.
const codexContainerHelpTimeout = 60 * time.Second

// codexHelpFunc returns the help text of the codex binary at path.
type codexHelpFunc func(ctx context.Context, path string) ([]byte, error)

// codexFlagCache remembers whether the installed codex accepts --no-daemon.
// It is keyed by the binary's path, size and mtime, so an upgrade under a
// running server is noticed on the next launch.
type codexFlagCache struct {
	mu       sync.Mutex
	key      string
	noDaemon bool
}

// codexNoDaemon reports whether codex launches should pass --no-daemon. Older
// releases reject the unknown flag, so it is only passed when `codex --help`
// lists it. A failed probe is not cached and the launch goes ahead without it.
func (o *Orchestrator) codexNoDaemon(ctx context.Context) bool {
	var key, path string
	help := o.codexHelp
	if o.containerEnabled() {
		// The codex that runs is the image's, not the host's.
		// A project image copies the built-in image's codex, so the
		// default image answers for every project.
		image := o.containerDefaultPlan().Image
		path = filepath.Base(o.agentBinary(transcript.AgentCodex))
		key = "container|" + image + "|" + path
		if help == nil {
			help = func(ctx context.Context, path string) ([]byte, error) {
				ctx, cancel := context.WithTimeout(ctx, codexContainerHelpTimeout)
				defer cancel()
				return o.runInContainer(ctx, "", path, "--help")
			}
		}
	} else {
		p, err := exec.LookPath(o.agentBinary(transcript.AgentCodex))
		if err != nil {
			return false
		}
		path, key = p, p
		if fi, err := os.Stat(path); err == nil {
			key = fmt.Sprintf("%s|%d|%d", path, fi.Size(), fi.ModTime().UnixNano())
		}
	}

	o.codexFlags.mu.Lock()
	defer o.codexFlags.mu.Unlock()
	if o.codexFlags.key == key {
		return o.codexFlags.noDaemon
	}
	if help == nil {
		help = runCodexHelp
	}
	out, err := help(ctx, path)
	if err != nil {
		o.log.Warn("probe codex flags", "path", path, "err", err)
		return false
	}
	o.codexFlags.key = key
	o.codexFlags.noDaemon = bytes.Contains(out, []byte(codexNoDaemonFlag))
	return o.codexFlags.noDaemon
}

// runCodexHelp is the production codexHelpFunc.
func runCodexHelp(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, codexHelpTimeout)
	defer cancel()
	return exec.CommandContext(ctx, path, "--help").Output()
}
