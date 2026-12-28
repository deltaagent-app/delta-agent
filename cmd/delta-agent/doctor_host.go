package main

import (
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
)

// The terminal host's build check. {self} and {host} are build versions.
var (
	msgHostBuildTitle = i18n.Define("server.health.runtime.hostBuild.title", "Terminal host build",
		"Settings › Health: the title of the check whether the built-in terminal host runs this server's code.")
	msgHostBuildCurrent = i18n.Define("server.health.runtime.hostBuild.current", "terminal host runs this build ({self})",
		"Settings › Health: a check's finding, in lower case like the other findings. {self} is a build version.")
	msgHostBuildStale = i18n.Define("server.health.runtime.hostBuild.stale",
		"terminal host {state, select, older {is older than this build} other {runs another build than this one}}: "+
			"it runs {host}{hasStart, select, yes {, started {started}} other {}}, this binary is {self}",
		"Settings › Health: the terminal host runs other code than the server. {host} and {self} are build versions; {started} is when the host started (such as 6 Dec 12:24).")
	msgHostBuildExplain = i18n.Define("server.health.runtime.hostBuild.explain",
		"A running host keeps the code it was launched with, so host fixes take effect only once it restarts, "+
			"and stopping it ends {agents, plural, =0 {no agent} one {the # agent} other {the # agents}} in it."+
			"{replace, select, auto { The server also replaces it on its own once it runs no workspace.} "+
			"manual { It predates build reporting, so the server cannot replace it on its own.} other {}}",
		"Settings › Health: what a terminal host on older code means. A workspace is a task's place in the host.")
	msgHostBuildFix = i18n.Define("server.health.runtime.hostBuild.fix",
		"Stop it when no task needs its agents; the server then starts a new one",
		"Settings › Health: a fix for a terminal host on older code; the stop command is shown beside it.")
)

// checkHostBuild says whether the terminal host runs this binary's code. A
// running host keeps the binary it started from, so a fix to it stays
// inactive until the host restarts, and stopping the host ends every agent
// in it. agents is how many it runs.
func checkHostBuild(self buildid.Info, pong *herdr.Pong, agents int) health.Check {
	c := health.Check{ID: "runtime.host_build", Group: health.GroupRuntime}
	c.Title, c.TitleMsg = msgHostBuildTitle.Say(nil)
	host, reported := buildid.FromCapabilities(pong.Version, pong.Capabilities)
	status := buildid.Compare(self, host, reported)
	args := i18n.Args{"self": self.Version, "host": pong.Version, "agents": agents, "state": "other", "replace": "none"}
	if status == buildid.Current {
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgHostBuildCurrent.Say(args)
		return c
	}
	if status == buildid.Older {
		args["state"] = "older"
	}
	args["hasStart"], args["started"] = startArgs(host.Started)
	c.Status = health.Warn
	c.Summary, c.SummaryMsg = msgHostBuildStale.Say(args)
	switch {
	case status != buildid.Older:
	case reported:
		args["replace"] = "auto"
	default:
		args["replace"] = "manual"
	}
	c.Explain, c.ExplainMsg = msgHostBuildExplain.Say(args)
	c.Fix = health.NewFix(msgHostBuildFix, nil).WithCommand("delta-agent host stop")
	return c
}

// startArgs is a host's start time for its message: whether it reported
// one ("yes" or "no"), and the time.
func startArgs(t time.Time) (has, started string) {
	if t.IsZero() {
		return "no", ""
	}
	return "yes", t.Local().Format("2 Jan 15:04")
}

// startedText renders a host's start time, or nothing for a host that does
// not report one.
func startedText(t time.Time) string {
	if has, started := startArgs(t); has == "yes" {
		return ", started " + started
	}
	return ""
}
