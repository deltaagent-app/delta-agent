package main

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// The sudo terminal check. use_pty and !use_pty are sudo's settings: names
// that stay. {user} is the agent user's name.
var (
	msgSudoPtyTitle = i18n.Define("server.health.security.sudoPty.title", "sudo terminal",
		"Settings › Health: the title of the check whether sudo keeps the agent on the pane's terminal. sudo is a program: keep its name.")
	msgSudoPtyUnread = i18n.Define("server.health.security.sudoPty.unread", "sudo use_pty for {user}: could not list sudo defaults",
		"Settings › Health: a check's finding, in lower case like the other findings. {user} is an account name.")
	msgSudoPtyUnreadFix = i18n.Define("server.health.security.sudoPty.unread.fix",
		"The agent user setup script sets !use_pty for the agent user",
		"Settings › Health: a fix; the script's path is shown beside it. The agent user is the separate account agents run as.")
	msgSudoPtyOn = i18n.Define("server.health.security.sudoPty.on", "sudo runs {user} on a pty of its own (use_pty)",
		"Settings › Health: a check's finding. A pty is a pseudo-terminal.")
	msgSudoPtyOnExplain = i18n.Define("server.health.security.sudoPty.on.explain",
		"The runtime then sees only sudo in the pane, never detects the agent, and every start times out.",
		"Settings › Health: what sudo's own terminal means for agents.")
	msgSudoPtyOnFix = i18n.Define("server.health.security.sudoPty.on.fix",
		"Rerun the agent user setup script, which sets !use_pty for the agent user",
		"Settings › Health: a fix; the script's path is shown beside it.")
	msgSudoPtyOff = i18n.Define("server.health.security.sudoPty.off", "sudo keeps {user} on the pane's terminal (!use_pty)",
		"Settings › Health: a check's finding. {user} is an account name.")
)

// checkSudoPty warns when sudo would run the agent user's processes on a
// pseudo-terminal of its own (use_pty). herdr then sees only "sudo" in the
// pane's foreground process group, never detects the agent, and every start
// times out. scripts/agent-user-setup.sh sets "Defaults>agent !use_pty".
func checkSudoPty(ctx context.Context, sudo, agent string) health.Check {
	c := health.Check{ID: "security.sudo_pty", Group: health.GroupSecurity}
	c.Title, c.TitleMsg = msgSudoPtyTitle.Say(nil)
	args := i18n.Args{"user": agent}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := exec.CommandContext(ctx, sudo, "-n", "-l").Output()
	if err != nil {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgSudoPtyUnread.Say(args)
		c.Detail = err.Error()
		c.Fix = health.NewFix(msgSudoPtyUnreadFix, nil).WithCommand(setupScript.Command)
		return c
	}
	ver, _ := exec.CommandContext(ctx, sudo, "-V").Output()
	if sudoUsesPty(string(list), string(ver), agent) {
		c.Status = health.Fail
		c.Summary, c.SummaryMsg = msgSudoPtyOn.Say(args)
		c.Explain, c.ExplainMsg = msgSudoPtyOnExplain.Say(nil)
		c.Fix = health.NewFix(msgSudoPtyOnFix, nil).WithCommand(setupScript.Command)
		return c
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgSudoPtyOff.Say(args)
	return c
}

var sudoVersionRE = regexp.MustCompile(`Sudo version (\d+)\.(\d+)\.(\d+)`)

// sudoUsesPty reads `sudo -l` and `sudo -V` output and reports whether
// use_pty is in effect for commands run as agent: the built-in default (on
// from sudo 1.9.14), then the global Defaults, then Defaults>runas entries
// naming agent or ALL.
func sudoUsesPty(list, version, agent string) bool {
	on := false
	if m := sudoVersionRE.FindStringSubmatch(version); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		c, _ := strconv.Atoi(m[3])
		on = a > 1 || (a == 1 && (b > 9 || (b == 9 && c >= 14)))
	}
	apply := func(opts string) {
		for _, o := range strings.FieldsFunc(opts, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			switch o {
			case "use_pty":
				on = true
			case "!use_pty":
				on = false
			}
		}
	}
	section := ""
	var runas []string
	for _, line := range strings.Split(list, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			switch {
			case strings.HasPrefix(line, "Matching Defaults entries"):
				section = "global"
			case strings.HasPrefix(line, "Runas and Command-specific defaults"):
				section = "runas"
			default:
				section = ""
			}
			continue
		}
		switch section {
		case "global":
			apply(line)
		case "runas":
			runas = append(runas, strings.TrimSpace(line))
		}
	}
	// Runas-specific defaults apply after the global ones, as in sudoers.
	for _, l := range runas {
		rest, ok := strings.CutPrefix(l, "Defaults>")
		if !ok {
			continue
		}
		targets, opts, _ := strings.Cut(rest, " ")
		for _, t := range strings.Split(strings.Trim(targets, "()"), ",") {
			if t == agent || t == "ALL" {
				apply(opts)
				break
			}
		}
	}
	return on
}
