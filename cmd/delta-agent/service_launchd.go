package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// launchdAgent drives a launchd agent in this account's GUI session: a plist
// in ~/Library/LaunchAgents, loaded at login.
type launchdAgent struct {
	run  serviceRunner
	home string
	uid  int
	// alive reports a process still running; sleep paces the wait for one
	// to go. Tests stand both in.
	alive func(pid int) bool
	sleep func(time.Duration)
}

func (l *launchdAgent) Kind() string            { return "launchd" }
func (l *launchdAgent) Unit(name string) string { return launchdLabelPrefix + name }
func (l *launchdAgent) Dir() string             { return filepath.Join(l.home, "Library", "LaunchAgents") }
func (l *launchdAgent) File(name string) string {
	return filepath.Join(l.Dir(), l.Unit(name)+".plist")
}

func (l *launchdAgent) NameOf(file string) string {
	base := filepath.Base(file)
	if !strings.HasPrefix(base, launchdLabelPrefix) || !strings.HasSuffix(base, ".plist") {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(base, launchdLabelPrefix), ".plist")
}

func (l *launchdAgent) domain() string            { return "gui/" + strconv.Itoa(l.uid) }
func (l *launchdAgent) target(name string) string { return l.domain() + "/" + l.Unit(name) }

func (l *launchdAgent) Usable(ctx context.Context) error {
	if _, err := exec.LookPath("launchctl"); err != nil {
		return errors.New("launchctl was not found on PATH")
	}
	return nil
}

func (l *launchdAgent) AppendsLog(context.Context) bool { return true }

func (l *launchdAgent) Render(d serviceDef) []byte { return renderLaunchdPlist(d) }
func (l *launchdAgent) Parse(data []byte) (serviceDef, bool) {
	return parseLaunchdPlist(data)
}

// Register lifts a `launchctl disable` left on the label. The plist itself
// is loaded at every login; loading it now would start it.
func (l *launchdAgent) Register(ctx context.Context, name string) error {
	_, err := l.run(ctx, "launchctl", "enable", l.target(name))
	return err
}

// Start loads the plist as it is on disk, which starts the server
// (RunAtLoad). A loaded job that does not run is unloaded first, so a
// changed definition is the one that starts.
func (l *launchdAgent) Start(ctx context.Context, name string) error {
	st, err := l.State(ctx, name)
	if err != nil {
		return err
	}
	if st.Running {
		return nil
	}
	if st.Loaded {
		if _, err := l.run(ctx, "launchctl", "bootout", l.target(name)); err != nil {
			return err
		}
	}
	if _, err := l.run(ctx, "launchctl", "bootstrap", l.domain(), l.File(name)); err != nil {
		return fmt.Errorf("%w (a launchd agent starts in the session of someone logged in to this Mac's desktop)", err)
	}
	return nil
}

// Stop unloads the job: launchd sends the server SIGTERM and waits
// ExitTimeOut for it. The plist stays, so the next login starts it again.
func (l *launchdAgent) Stop(ctx context.Context, name string) error {
	st, err := l.State(ctx, name)
	if err != nil || !st.Loaded {
		return err
	}
	ctx, cancel := stopContext(ctx)
	defer cancel()
	if _, err := l.run(ctx, "launchctl", "bootout", l.target(name)); err != nil {
		return err
	}
	if st.PID <= 0 {
		return nil
	}
	alive, sleep := l.alive, l.sleep
	if alive == nil {
		alive = processAlive
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	for alive(st.PID) {
		if ctx.Err() != nil {
			return fmt.Errorf("the server (pid %d) did not exit", st.PID)
		}
		sleep(200 * time.Millisecond)
	}
	return nil
}

func (l *launchdAgent) Restart(ctx context.Context, name string) error {
	if err := l.Stop(ctx, name); err != nil {
		return err
	}
	return l.Start(ctx, name)
}

func (l *launchdAgent) Unregister(ctx context.Context, name string) error {
	return l.Stop(ctx, name)
}

func (l *launchdAgent) Forget(context.Context, string) {}

func (l *launchdAgent) State(ctx context.Context, name string) (serviceState, error) {
	var st serviceState
	st.Enabled = true
	if out, err := l.run(ctx, "launchctl", "print-disabled", l.domain()); err == nil {
		st.Enabled = !launchdDisabled(out, l.Unit(name))
	}
	out, err := l.run(ctx, "launchctl", "print", l.target(name))
	if err != nil {
		// Not loaded: launchctl print knows only loaded jobs.
		return st, nil
	}
	parsed := parseLaunchdPrint(out)
	parsed.Enabled = st.Enabled
	return parsed, nil
}

// parseLaunchdPrint reads `launchctl print`'s state, pid and last exit code
// of a loaded job.
func parseLaunchdPrint(out string) serviceState {
	st := serviceState{Loaded: true}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch k {
		case "state":
			st.Running = v == "running"
		case "pid":
			st.PID, _ = strconv.Atoi(v)
		case "last exit code":
			if code, err := strconv.Atoi(v); err == nil && code != 0 {
				st.Detail = "exit status " + v
			}
		}
	}
	if !st.Running {
		st.PID = 0
		st.Failed = st.Detail != ""
	} else {
		st.Detail = ""
	}
	return st
}

// launchdDisabled reports whether `launchctl print-disabled` lists label
// as disabled ("label" => disabled, or => true before macOS 13).
func launchdDisabled(out, label string) bool {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=>")
		if !ok || strings.Trim(strings.TrimSpace(k), `"`) != label {
			continue
		}
		v = strings.TrimSpace(v)
		return v == "disabled" || v == "true"
	}
	return false
}

func (l *launchdAgent) JournalCommand(string, int, bool) []string { return nil }
