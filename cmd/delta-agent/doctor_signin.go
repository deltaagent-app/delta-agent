package main

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Whether Git's sign-in to the hosts of the projects answers. A credential
// helper that hangs, on a locked keyring for one, stops every push and read of
// a host, and nothing but time tells it from a slow host.

// remotesWait bounds reading the remotes of all projects, which is local.
var remotesWait = 10 * time.Second

// The Git sign-in checks. {host} is a Git host such as gitlab.com.
var (
	msgGitSignInTitle = i18n.Define("server.health.signIn.title", "Git sign-in",
		"Settings › Health: the title of the check that Git's saved sign-in to the projects' Git hosts answers. Git is a program: keep its name.")
	msgGitSignInHostTitle = i18n.Define("server.health.signIn.host.title", "Git sign-in to {host}",
		"Settings › Health: the title of a check about one Git host. {host} is a host name such as gitlab.com.")
	msgGitSignInOK = i18n.Define("server.health.signIn.ok", "Git sign-in answers for {hosts}",
		"Settings › Health: a check's finding: Git has a saved sign-in for these hosts. {hosts} is a list of host names.")
	msgGitSignInMissing = i18n.Define("server.health.signIn.missing", "Git has no saved sign-in for {hosts}",
		"Settings › Health: a check's finding. {hosts} is a list of host names.")
	msgGitSignInMissingExplain = i18n.Define("server.health.signIn.missing.explain",
		"Reading a public repository works without one; a push over HTTPS needs one.",
		"Settings › Health: what a missing Git sign-in means.")
	msgGitSignInNoAnswer = i18n.Define("server.health.signIn.noAnswer", "Git sign-in to {host} did not answer in time",
		"Settings › Health: a check's finding: the program that keeps the sign-in hangs. {host} is a host name.")
	msgGitSignInNoAnswerExplain = i18n.Define("server.health.signIn.noAnswer.explain",
		"Pushes, pull and merge requests and news about merges for {host} do not work until it does. A locked keyring is the usual cause.",
		"Settings › Health: what a Git sign-in that does not answer means. {host} is a host name. The keyring is where the desktop keeps passwords.")
	msgGitSignInNoAnswerFix = i18n.Define("server.health.signIn.noAnswer.fix",
		"On the machine Delta Agent runs on, unlock the keyring or sign in to {host} again. On a shared server, ask whoever manages it",
		"Settings › Health: a fix. {host} is a host name. The keyring is where the desktop keeps passwords.")
)

// projectHosts reads the Git hosts of the projects whose folder is on this
// machine. An unreadable database is the storage checks' to report.
func projectHosts(ctx context.Context, env checkEnv) worktree.RemoteHosts {
	projects, err := storedProjects(ctx, env.cfg)
	if err != nil {
		return worktree.RemoteHosts{}
	}
	return remoteHosts(ctx, projects)
}

func remoteHosts(ctx context.Context, projects []model.Project) worktree.RemoteHosts {
	ctx, cancel := context.WithTimeout(ctx, remotesWait)
	defer cancel()
	var dirs []string
	for _, p := range projects {
		if p.Path != "" {
			dirs = append(dirs, p.Path)
		}
	}
	return worktree.ReadRemoteHosts(ctx, dirs)
}

// checkSignIns asks Git's sign-in to every host at the same time, so that one
// that hangs costs its own bound and no more.
func checkSignIns(ctx context.Context, env checkEnv, rep health.Reporter) {
	if env.cfg.Network.Offline {
		return
	}
	if _, err := exec.LookPath("git"); err != nil {
		return // checkGit says so
	}
	for _, c := range signInChecks(ctx, projectHosts(ctx, env).SignIns) {
		rep.Check(c)
	}
}

// signInChecks warns about each host whose sign-in does not answer and sums up
// the others. What a helper answers is never read.
func signInChecks(ctx context.Context, signIns []worktree.SignIn) []health.Check {
	answers := make([]worktree.SignInAnswer, len(signIns))
	var wg sync.WaitGroup
	for i, s := range signIns {
		wg.Go(func() { answers[i] = s.Ask(ctx) })
	}
	wg.Wait()
	var out []health.Check
	hosts := map[worktree.SignInAnswer][]string{}
	for i, s := range signIns {
		hosts[answers[i]] = append(hosts[answers[i]], s.Host)
		if answers[i] != worktree.SignInHung {
			continue
		}
		args := i18n.Args{"host": s.Host}
		c := health.Check{ID: "tools.git_sign_in." + s.Host, Group: health.GroupTools, Status: health.Warn}
		c.Title, c.TitleMsg = msgGitSignInHostTitle.Say(args)
		c.Summary, c.SummaryMsg = msgGitSignInNoAnswer.Say(args)
		c.Explain, c.ExplainMsg = msgGitSignInNoAnswerExplain.Say(args)
		c.Fix = health.NewFix(msgGitSignInNoAnswerFix, args)
		out = append(out, c)
	}
	if ok := hosts[worktree.SignInAnswered]; len(ok) > 0 {
		c := health.Check{ID: "tools.git_sign_in", Group: health.GroupTools, Status: health.OK}
		c.Title, c.TitleMsg = msgGitSignInTitle.Say(nil)
		c.Summary, c.SummaryMsg = msgGitSignInOK.Say(i18n.Args{"hosts": strings.Join(ok, ", ")})
		out = append(out, c)
	}
	if none := hosts[worktree.SignInMissing]; len(none) > 0 {
		c := health.Check{ID: "tools.git_sign_in_missing", Group: health.GroupTools, Status: health.Info}
		c.Title, c.TitleMsg = msgGitSignInTitle.Say(nil)
		c.Summary, c.SummaryMsg = msgGitSignInMissing.Say(i18n.Args{"hosts": strings.Join(none, ", ")})
		c.Explain, c.ExplainMsg = msgGitSignInMissingExplain.Say(nil)
		out = append(out, c)
	}
	return out
}
