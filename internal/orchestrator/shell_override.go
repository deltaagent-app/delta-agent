package orchestrator

import (
	"context"
	"path"
	"regexp"
	"strings"
	"time"
)

// agent.start types a command line into the pane's interactive shell (herdr
// types the kind's canonical executable, the built-in host the configured
// binary or its wrapper), so a shell alias or function with that name runs
// instead of the binary. The account-switch launcher's
// `env -u CLAUDE_CONFIG_DIR claude` wrapper did exactly that and put a
// Delta Agent run on another account's plan. Before a start that needs the real
// binary (every scoped run, and every Claude account), Delta Agent therefore
// types one line that removes such an override in this pane's shell only; the
// user's rc files are untouched. The account check stays as the fallback for
// shells this does not know and for other ways the environment can be lost.

// shellReadyWindow bounds how long the pane's shell may still be busy with
// its own init (a prompt framework, fastfetch) before the override is
// skipped. shellReadyPoll is the wait between reads. Variables so tests can
// shorten them.
var (
	shellReadyWindow = 5 * time.Second
	shellReadyPoll   = 200 * time.Millisecond
)

// shellWordRE is what an executable name must look like to be put on a
// command line unquoted.
var shellWordRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)

// shellOverrideLine returns the line that makes a later `<binary> ...` in
// shell run the executable on PATH, or "" for a shell it does not know. It
// starts with a space so shells that ignore such lines keep it out of the
// history.
//
//   - POSIX-family shells: aliases expand before functions, so both go.
//   - fish: aliases are functions, and an erased function is autoloaded
//     again from ~/.config/fish/functions, so the name is redefined as a
//     plain pass-through instead; an abbreviation would expand while herdr
//     types the line, so it is erased as well.
func shellOverrideLine(shell, binary string) string {
	if !shellWordRE.MatchString(binary) {
		return ""
	}
	switch shell {
	case "bash", "zsh", "sh", "dash", "ksh", "mksh", "yash":
		return " unalias " + binary + " 2>/dev/null; unset -f " + binary + " 2>/dev/null"
	case "fish":
		return " abbr -e " + binary + " 2>/dev/null; function " + binary + "; command " + binary + " $argv; end"
	}
	return ""
}

// claudeConfigDirEnvName is the variable that moves Claude Code onto another
// account's credentials, settings and transcripts.
const claudeConfigDirEnvName = "CLAUDE_CONFIG_DIR"

// shellUnsetLine returns the command that removes an exported variable from
// shell, or "" for a shell it does not know. name must be a plain identifier.
func shellUnsetLine(shell, name string) string {
	switch shell {
	case "bash", "zsh", "sh", "dash", "ksh", "mksh", "yash":
		return "unset " + name
	case "fish":
		return "set -e " + name
	}
	return ""
}

// shellName is the basename of a shell process name, without the "-" a login
// shell's argv[0] carries.
func shellName(name string) string {
	return path.Base(strings.TrimPrefix(strings.TrimSpace(name), "-"))
}

// paneShell waits until the pane's shell owns the terminal and returns its
// name. ok is false when herdr cannot say, or the shell is still busy when
// shellReadyWindow ends.
func (o *Orchestrator) paneShell(ctx context.Context, paneID string) (string, bool) {
	deadline := time.Now().Add(shellReadyWindow)
	for {
		info, err := o.client().PaneProcessInfo(ctx, paneID)
		if err != nil || info.ShellPID == nil || info.ForegroundPGID == nil {
			return "", false
		}
		if *info.ForegroundPGID == *info.ShellPID {
			for _, p := range info.ForegroundProcesses {
				if p.PID == *info.ShellPID {
					if name := shellName(p.Name); name != "" && name != "." {
						return name, true
					}
					if len(p.Argv) > 0 {
						return shellName(p.Argv[0]), true
					}
				}
			}
			return "", false
		}
		if time.Now().After(deadline) {
			return "", false
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-time.After(shellReadyPoll):
		}
	}
}

// clearShellOverride removes an alias or function that would shadow the
// agent's binary or its wrapper in the pane's shell before agent.start types
// its name. The built-in host types the configured binary's name (or its
// wrapper's), and herdr types the kind's canonical executable, so a custom
// agent's binary and kind can both be affected. For Claude the override can
// drop the account's CLAUDE_CONFIG_DIR, and for any scoped kind it would
// bypass the run's memory scope.
//
// clearConfigDir also unsets CLAUDE_CONFIG_DIR in that shell. A default-account
// Claude run is started without one, but the workspace env can only set
// variables, so the pane would otherwise keep a value inherited from herdr,
// the built-in host or the user's rc files, and Claude would write its log
// under that directory while Delta Agent looks under ~/.claude.
//
// It never fails a start: when it cannot act, the start goes ahead and the
// account check reports a wrong-account run.
func (o *Orchestrator) clearShellOverride(ctx context.Context, taskID string, h *host, kind, paneID string, clearConfigDir bool) {
	shell, ok := o.paneShell(ctx, paneID)
	if !ok {
		o.log.Debug("shell override: pane shell unknown", "task", taskID, "pane", paneID)
		return
	}
	var parts []string
	for _, name := range agentWrapperNames(kind, o.agentBinary(kind), h != nil && h.typesKind()) {
		if line := shellOverrideLine(shell, name); line != "" {
			parts = append(parts, line)
		}
	}
	line := strings.Join(parts, ";")
	if clearConfigDir && line != "" {
		line += "; " + shellUnsetLine(shell, claudeConfigDirEnvName)
	}
	if line == "" {
		o.log.Debug("shell override: unsupported shell", "task", taskID, "shell", shell)
		return
	}
	if err := o.client().PaneRun(ctx, paneID, line); err != nil {
		o.log.Warn("shell override", "task", taskID, "pane", paneID, "err", err)
	}
}
