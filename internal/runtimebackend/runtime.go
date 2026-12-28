// Package runtimebackend builds the client configuration for the runtime
// agents run in: an external herdr session or Delta Agent's built-in terminal
// host. It is shared by `delta-agent serve`/doctor and by the orchestrator when
// the backend changes from Settings.
package runtimebackend

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/termhost"
)

// ErrUnsupported reports a backend this build or operating system cannot run.
var ErrUnsupported = termhost.ErrUnsupported

// HostSupported reports whether the built-in terminal host runs on this
// operating system, so the direct backend can be chosen.
func HostSupported() bool { return termhost.Supported() }

// ClientConfig is the herdr client configuration for cfg's backend. Under
// herdr it names the herdr session; under the direct backend it starts this
// binary's own terminal host on demand.
func ClientConfig(cfg config.Config) (herdr.Config, error) {
	if !cfg.Runtime.Direct() {
		return herdr.Config{
			Session:            cfg.Herdr.Session,
			Binary:             cfg.Herdr.Binary,
			Protocol:           cfg.Herdr.Protocol,
			AcceptNewer:        true,
			Remote:             cfg.Herdr.Remote,
			AutoStart:          cfg.Herdr.AutoStart,
			ReplaceStaleSocket: true,
		}, nil
	}
	if !termhost.Supported() {
		return herdr.Config{}, termhost.ErrUnsupported
	}
	self, err := os.Executable()
	if err != nil {
		return herdr.Config{}, fmt.Errorf("locate the delta-agent binary for the terminal host: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	args := []string{"host", "serve", "--socket", cfg.Runtime.HostSocket}
	if cfg.Runtime.HostRows > 0 {
		args = append(args, "--rows", strconv.Itoa(cfg.Runtime.HostRows))
	}
	if cfg.Runtime.HostCols > 0 {
		args = append(args, "--cols", strconv.Itoa(cfg.Runtime.HostCols))
	}
	bin := self
	if run := hostScopeRunner(cfg); run != "" {
		// Its own transient scope keeps the host, and with it every agent,
		// out of the cgroup of whatever started this server: stopping that
		// unit must not end the agents.
		args = append([]string{"--user", "--scope", "--quiet", "--collect", "--slice", "deltaagent.slice",
			"--description", "Delta Agent terminal host", "--", self}, args...)
		bin = run
	}
	return herdr.Config{
		Session:            "host",
		Socket:             cfg.Runtime.HostSocket,
		Binary:             bin,
		ServerArgs:         args,
		LogPath:            filepath.Join(cfg.Storage.DataDir, "host.log"),
		Protocol:           termhost.Protocol,
		AutoStart:          true,
		ReplaceStaleSocket: true,
	}, nil
}

// Name names the runtime in logs and messages.
func Name(cfg config.Config) string {
	if cfg.Runtime.Direct() {
		return "terminal host"
	}
	return "herdr"
}

// DisplayName names a runtime backend ("herdr" or "direct") for a message.
func DisplayName(backend string) string {
	if backend == config.BackendDirect {
		return "terminal host"
	}
	return "herdr"
}

// hostScopeRunner returns systemd-run when the host should start in a scope
// of its own: task scopes are enabled and a systemd user manager is running.
func hostScopeRunner(cfg config.Config) string {
	if !cfg.TaskScope.TaskScopeEnabled() {
		return ""
	}
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return ""
	}
	if info, err := os.Stat(filepath.Join(runtimeDir, "systemd", "private")); err != nil || info.Mode()&os.ModeSocket == 0 {
		return ""
	}
	run, err := exec.LookPath("systemd-run")
	if err != nil {
		return ""
	}
	return run
}
