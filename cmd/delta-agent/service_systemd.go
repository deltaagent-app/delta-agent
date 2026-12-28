package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// serviceRunner runs a service manager's command and returns its combined
// output; the error carries that output too.
type serviceRunner func(ctx context.Context, name string, args ...string) (string, error)

// execService runs the command on this machine.
func execService(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(out))
		if text == "" {
			return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
		}
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text)
	}
	return string(out), nil
}

// serviceState is what the service manager says about one service.
type serviceState struct {
	// Loaded: the manager knows the service now.
	Loaded bool
	// Enabled: it starts at login.
	Enabled bool
	Running bool
	PID     int
	// Failed: its last start or run ended with an error.
	Failed bool
	// Restarting: the manager waits to start it again after a crash.
	Restarting bool
	// Detail is the manager's word on the last exit, for a failed one.
	Detail string
}

// serviceManager installs and drives a login service: systemd's user
// manager on Linux, launchd on macOS.
type serviceManager interface {
	// Kind is "systemd" or "launchd".
	Kind() string
	// Unit names the service the way its manager does.
	Unit(name string) string
	// Dir holds the definitions; File is one's path, NameOf the name of a
	// file in Dir, or "".
	Dir() string
	File(name string) string
	NameOf(file string) string
	// Usable is nil when this account's service manager answers.
	Usable(ctx context.Context) error
	// AppendsLog reports whether the server's output can go to a file.
	AppendsLog(ctx context.Context) bool
	Render(d serviceDef) []byte
	Parse(data []byte) (serviceDef, bool)
	// Register makes a definition just written start at login, without
	// starting it.
	Register(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	// Stop and Restart end the server only, never the agents.
	Stop(ctx context.Context, name string) error
	Restart(ctx context.Context, name string) error
	// Unregister stops the service and keeps it from starting at login;
	// Forget runs once its file is gone.
	Unregister(ctx context.Context, name string) error
	Forget(ctx context.Context, name string)
	State(ctx context.Context, name string) (serviceState, error)
	// JournalCommand shows the output of a service whose definition has no
	// log file, or is nil.
	JournalCommand(name string, lines int, follow bool) []string
}

// bootStarter is a manager that can start services at boot, before anyone
// logs in: systemd's linger.
type bootStarter interface {
	StartsAtBoot() bool
	EnableBoot(ctx context.Context) error
	// BootCommand is what a person runs when EnableBoot is refused.
	BootCommand() string
}

// newServiceManager is the login service manager of goos, or nil where
// there is none Delta Agent supports.
func newServiceManager(goos string, getenv func(string) string, run serviceRunner) serviceManager {
	home, _ := os.UserHomeDir()
	switch goos {
	case "linux":
		user := getenv("USER")
		if user == "" {
			user = getenv("LOGNAME")
		}
		return &systemdUser{run: run, getenv: getenv, home: home, user: user}
	case "darwin":
		return &launchdAgent{run: run, home: home, uid: os.Getuid()}
	}
	return nil
}

// --- systemd -----------------------------------------------------------------

// systemdUser drives this account's systemd user manager.
type systemdUser struct {
	run    serviceRunner
	getenv func(string) string
	home   string
	user   string
	// lingerDir is where systemd marks accounts that linger; tests move it.
	lingerDir string
}

func (s *systemdUser) Kind() string            { return "systemd" }
func (s *systemdUser) Unit(name string) string { return name + ".service" }

func (s *systemdUser) Dir() string {
	base := s.getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(s.home, ".config")
	}
	return filepath.Join(base, "systemd", "user")
}

func (s *systemdUser) File(name string) string { return filepath.Join(s.Dir(), s.Unit(name)) }

func (s *systemdUser) NameOf(file string) string {
	name, ok := strings.CutSuffix(filepath.Base(file), ".service")
	if !ok || strings.Contains(name, "@") {
		return ""
	}
	return name
}

func (s *systemdUser) Usable(ctx context.Context) error {
	dir := strings.TrimSpace(s.getenv("XDG_RUNTIME_DIR"))
	if dir == "" {
		return errors.New("no systemd user manager: XDG_RUNTIME_DIR is not set (log in through a session that starts one)")
	}
	if info, err := os.Stat(filepath.Join(dir, "systemd", "private")); err != nil || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("no systemd user manager runs for this account (%s has no systemd/private socket)", dir)
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl was not found on PATH")
	}
	return nil
}

// AppendsLog: StandardOutput=append: came with systemd 240; an older one
// leaves the output in the journal.
func (s *systemdUser) AppendsLog(ctx context.Context) bool {
	out, err := s.run(ctx, "systemctl", "--version")
	if err != nil {
		return true
	}
	v := systemdVersion(out)
	return v == 0 || v >= 240
}

func (s *systemdUser) Render(d serviceDef) []byte { return renderSystemdUnit(d) }
func (s *systemdUser) Parse(data []byte) (serviceDef, bool) {
	return parseSystemdUnit(data)
}

func (s *systemdUser) ctl(ctx context.Context, args ...string) error {
	_, err := s.run(ctx, "systemctl", append([]string{"--user"}, args...)...)
	return err
}

func (s *systemdUser) Register(ctx context.Context, name string) error {
	if err := s.ctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	return s.ctl(ctx, "enable", s.Unit(name))
}

// Start clears an earlier failure first: after StartLimitBurst failed
// starts systemd refuses to start the unit until then.
func (s *systemdUser) Start(ctx context.Context, name string) error {
	_ = s.ctl(ctx, "reset-failed", s.Unit(name))
	return s.ctl(ctx, "start", s.Unit(name))
}

// stopContext outlasts the server's own drain, which systemctl waits for.
func stopContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, serviceStopTimeout+30*time.Second)
}

func (s *systemdUser) Stop(ctx context.Context, name string) error {
	ctx, cancel := stopContext(ctx)
	defer cancel()
	return s.ctl(ctx, "stop", s.Unit(name))
}

func (s *systemdUser) Restart(ctx context.Context, name string) error {
	ctx, cancel := stopContext(ctx)
	defer cancel()
	_ = s.ctl(ctx, "reset-failed", s.Unit(name))
	return s.ctl(ctx, "restart", s.Unit(name))
}

func (s *systemdUser) Unregister(ctx context.Context, name string) error {
	ctx, cancel := stopContext(ctx)
	defer cancel()
	return s.ctl(ctx, "disable", "--now", s.Unit(name))
}

func (s *systemdUser) Forget(ctx context.Context, name string) {
	_ = s.ctl(ctx, "daemon-reload")
	_ = s.ctl(ctx, "reset-failed", s.Unit(name))
}

func (s *systemdUser) State(ctx context.Context, name string) (serviceState, error) {
	out, err := s.run(ctx, "systemctl", "--user", "show", s.Unit(name),
		"--property=LoadState,ActiveState,SubState,MainPID,UnitFileState,Result,ExecMainStatus")
	if err != nil {
		return serviceState{}, err
	}
	return parseSystemdShow(out), nil
}

// parseSystemdShow reads `systemctl show`'s Key=Value lines.
func parseSystemdShow(out string) serviceState {
	v := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			v[k] = val
		}
	}
	st := serviceState{
		Loaded:  v["LoadState"] == "loaded",
		Enabled: v["UnitFileState"] == "enabled" || v["UnitFileState"] == "enabled-runtime",
		Running: v["ActiveState"] == "active",
		Failed:  v["ActiveState"] == "failed",
		// auto-restart, and auto-restart-queued since systemd 254.
		Restarting: strings.HasPrefix(v["SubState"], "auto-restart"),
	}
	if st.Running {
		st.PID, _ = strconv.Atoi(v["MainPID"])
	}
	if r := v["Result"]; r != "" && r != "success" && (st.Failed || st.Restarting) {
		st.Detail = r
		if code := v["ExecMainStatus"]; code != "" && code != "0" {
			st.Detail += ", exit status " + code
		}
	}
	return st
}

func (s *systemdUser) JournalCommand(name string, lines int, follow bool) []string {
	cmd := []string{"journalctl", "--user", "-u", s.Unit(name), "-n", strconv.Itoa(lines)}
	if follow {
		cmd = append(cmd, "-f")
	}
	return cmd
}

// StartsAtBoot reports systemd's linger mark for this account: its user
// manager, and with it the service, starts at boot.
func (s *systemdUser) StartsAtBoot() bool {
	if s.user == "" {
		return false
	}
	dir := s.lingerDir
	if dir == "" {
		dir = "/var/lib/systemd/linger"
	}
	_, err := os.Stat(filepath.Join(dir, s.user))
	return err == nil
}

func (s *systemdUser) EnableBoot(ctx context.Context) error {
	args := []string{"enable-linger"}
	if s.user != "" {
		args = append(args, s.user)
	}
	_, err := s.run(ctx, "loginctl", args...)
	return err
}

func (s *systemdUser) BootCommand() string {
	if s.user == "" {
		return "sudo loginctl enable-linger \"$USER\""
	}
	return "sudo loginctl enable-linger " + shellArg(s.user)
}
