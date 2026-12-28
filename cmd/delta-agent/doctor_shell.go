package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// claudeShellProbeTimeout bounds the interactive shell doctor starts; a slow
// rc file must not hang the report.
const claudeShellProbeTimeout = 15 * time.Second

// checkClaudeShellWrapper reports when `claude` is a shell function or alias
// in the user's interactive shell. herdr types `claude ...` into such a shell,
// where a wrapper could drop the CLAUDE_CONFIG_DIR that selects a task's
// Claude account; Delta Agent clears it in the pane first.
func checkClaudeShellWrapper(ctx context.Context) (health.Check, bool) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "bash"
	}
	cctx, cancel := context.WithTimeout(ctx, claudeShellProbeTimeout)
	defer cancel()
	kind, where, err := claudeShellKind(cctx, shell)
	var line health.Line
	if err != nil {
		line = health.Line{Status: health.Info, Msg: msgShellUnchecked, Args: i18n.Args{"shell": filepath.Base(shell), "error": err.Error()}}
	} else {
		line = claudeShellLine(filepath.Base(shell), kind, where)
	}
	return claudeShellCheck(line), true
}

// claudeShellCheck is the check a line about claude in the shell makes.
func claudeShellCheck(line health.Line) health.Check {
	c := health.Check{ID: "tools.claude_shell", Group: health.GroupTools, Status: line.Status}
	c.Title, c.TitleMsg = msgShellTitle.Say(nil)
	c.Summary, c.SummaryMsg = line.Say()
	return c
}

// The claude shell wrapper check. claude is the command, CLAUDE_CONFIG_DIR
// an environment variable, {shell} a shell's name (bash, zsh, fish): names
// that stay.
var (
	msgShellTitle = i18n.Define("server.health.tools.claudeShell.title", "claude in your shell",
		"Settings › Health: the title of the check what the claude command is in the operator's interactive shell. claude is a command: keep it.")
	msgShellUnchecked = i18n.Define("server.health.tools.claudeShell.unchecked", "claude shell wrapper not checked ({shell}: {error})",
		"Settings › Health: a check's finding, in lower case like the other findings. {error} is the raw error, in English.")
	msgShellWrapper = i18n.Define("server.health.tools.claudeShell.wrapper",
		"claude is a {shell} {kind, select, alias {alias} other {function}} in your interactive {shell}{hasWhere, select, yes { ({where})} other {}}; "+
			"Delta Agent clears it in task panes before starting Claude, so it cannot drop the CLAUDE_CONFIG_DIR that selects a task's account",
		"Settings › Health: the claude command is a shell function or alias. {where} is a file and line. CLAUDE_CONFIG_DIR is an environment variable: keep it.")
	msgShellNotFound = i18n.Define("server.health.tools.claudeShell.notFound", "claude not found in your interactive {shell}",
		"Settings › Health: a check's finding.")
	msgShellResolves = i18n.Define("server.health.tools.claudeShell.resolves",
		"claude resolves to a {kind, select, file {file} builtin {builtin} keyword {keyword} other {{kind}}} in your interactive {shell}",
		"Settings › Health: what the claude command is in the shell: usually a file (a program on the PATH).")
)

// claudeShellKind asks an interactive shell what `claude` resolves to:
// "function", "alias", "file", "builtin" or "" when it is not found. For a
// bash function it also returns where it is defined.
func claudeShellKind(ctx context.Context, shell string) (kind, where string, err error) {
	name := filepath.Base(shell)
	var script string
	switch name {
	case "bash":
		// extdebug makes declare -F print the function's file and line.
		script = `t=$(type -t claude); echo "@@kind $t"; if [ "$t" = function ]; then shopt -s extdebug; echo "@@where $(declare -F claude)"; fi`
	case "zsh":
		script = `echo "@@kind ${$(whence -w claude 2>/dev/null)#claude: }"`
	case "fish":
		script = `echo "@@kind "(type -t claude 2>/dev/null)`
	default:
		return "", "", fmt.Errorf("unsupported shell")
	}
	cmd := exec.CommandContext(ctx, shell, "-ic", script)
	cmd.Stdin = nil
	out, runErr := cmd.Output()
	kind, where, found := parseClaudeShellProbe(string(out))
	if !found {
		if runErr != nil {
			return "", "", runErr
		}
		return "", "", fmt.Errorf("no answer")
	}
	if name == "zsh" && kind == "command" {
		kind = "file"
	}
	if name == "zsh" && kind == "none" {
		kind = ""
	}
	return kind, where, nil
}

// parseClaudeShellProbe reads the marked lines of the probe's output; an
// interactive shell may print anything else around them.
func parseClaudeShellProbe(out string) (kind, where string, found bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "@@kind"):
			kind, found = strings.TrimSpace(strings.TrimPrefix(line, "@@kind")), true
		case strings.HasPrefix(line, "@@where"):
			// "claude <line> <file>"
			f := strings.Fields(strings.TrimPrefix(line, "@@where"))
			if len(f) >= 3 {
				where = strings.Join(f[2:], " ") + ":" + f[1]
			}
		}
	}
	return kind, where, found
}

// claudeShellReport is the doctor line for the probe's answer.
func claudeShellReport(shell, kind, where string) string {
	return claudeShellLine(shell, kind, where).String()
}

// claudeShellLine is claudeShellReport's line with its message.
func claudeShellLine(shell, kind, where string) health.Line {
	args := i18n.Args{"shell": shell, "kind": kind, "where": where, "hasWhere": yesNo(where != "")}
	switch kind {
	case "function", "alias":
		// Delta Agent removes the override in each task pane before herdr types
		// `claude`, for every shell this probe knows. It stays
		// worth knowing: the pane's shell is herdr's, which can differ.
		return health.Line{Status: health.Info, Msg: msgShellWrapper, Args: args}
	case "":
		return health.Line{Status: health.Info, Msg: msgShellNotFound, Args: args}
	default:
		return health.Line{Status: health.OK, Msg: msgShellResolves, Args: args}
	}
}
