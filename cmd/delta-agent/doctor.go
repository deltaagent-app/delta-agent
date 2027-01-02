package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/worktree"
)

func runDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	e2e := fs.Bool("e2e", false, "run a real agent end to end")
	agentKind := fs.String("agent", "claude", "agent kind for --e2e")
	fixUsage := fs.Bool("fix-usage", false, "recount the token usage of ended Claude runs and price ended Codex/OpenCode runs stored without a cost, count missing context figures for all three after a backup, and exit")
	maskMessages := fs.Bool("mask-messages", false, "the older spelling of `delta-agent secrets scrub`: mask secret values and credentials in stored text, and exit")
	dryRun := fs.Bool("dry-run", false, "with --fix-usage or --mask-messages, report what would change without writing")
	tokenStdin := fs.Bool("token-stdin", false, "with --mask-messages, read the operator token from stdin to open a locked secrets key")
	user := fs.String("user", "", "with --mask-messages, open a locked secrets key with this admin's password, read from stdin")
	_ = fs.Parse(args)

	fail := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "FAIL  "+format+"\n", a...)
		os.Exit(1)
	}

	shownPath := *cfgPath
	if shownPath == "" {
		shownPath, _ = config.DefaultPath()
	} else {
		shownPath = config.Expand(shownPath)
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		if *maskMessages || *fixUsage {
			fail("config: %v", err)
		}
		out := &health.Printer{W: os.Stdout}
		fmt.Println("delta-agent doctor")
		out.Check(configCheck(shownPath, err))
		fmt.Printf("\n%s", out.Verdict())
		os.Exit(1)
	}
	// Run from a task's pane, PATH starts with that run's wrapper; report
	// the agents the server finds, as serve does.
	orchestrator.ScrubTaskScopePath()
	addAgentInstallDirs(cfg)
	effective, fromSettings, err := effectiveConfig(context.Background(), cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "WARN  %s\n", storedSettingsWarning(context.Background(), cfg, err))
		effective.Network.Offline = true
	}
	if err := effective.CheckNetwork(); err != nil && !*maskMessages && !*fixUsage {
		fail("%v", err)
	}
	if *dryRun && !*fixUsage && !*maskMessages {
		fail("--dry-run only applies to --fix-usage or --mask-messages")
	}
	if *fixUsage && *maskMessages {
		fail("run --fix-usage and --mask-messages separately")
	}
	if (*tokenStdin || *user != "") && !*maskMessages {
		fail("--token-stdin and --user only apply to --mask-messages")
	}
	if *tokenStdin && *user != "" {
		fail("give either --token-stdin or --user, not both")
	}

	// Doctor reads config.toml and what Settings stored on top of it, as the
	// server does at start. Settings › Health runs the same checks against
	// the server's live configuration.
	configIssues, issuesChecked := configIssuesFor(shownPath)
	env := checkEnv{
		cfg: effective, configPath: shownPath, fromSettings: fromSettings,
		opts: health.Options{Full: true, Deep: true}, startHost: *e2e,
		configIssues: configIssues, configIssuesChecked: issuesChecked,
	}
	out := &health.Printer{W: os.Stdout}
	fmt.Println("delta-agent doctor")
	if *maskMessages || *fixUsage {
		reportFacts(context.Background(), env, out)
	}
	if *maskMessages {
		// Like --fix-usage, the pass needs only the database and the
		// secrets key, so it runs without herdr.
		key, err := readOfflineKey(*tokenStdin, *user)
		if err != nil {
			fail("mask messages: %v", err)
		}
		if err := runScrub(cfg, *dryRun, key); err != nil {
			fail("mask messages: %v", err)
		}
		return
	}
	if *fixUsage {
		// The backfill needs only the database, so it runs without herdr.
		if err := runFixUsage(cfg, *dryRun); err != nil {
			fail("fix usage: %v", err)
		}
		return
	}

	client := runChecks(context.Background(), env, out)
	if client != nil {
		defer client.Close()
	}
	counts := out.Summary()
	fmt.Printf("\nDoctor finished: %s.\n%s", doctorVerdict(counts), out.Verdict())
	fmt.Print(startAnyway(out.Failing()))
	if !*e2e {
		if counts.Fail > 0 {
			os.Exit(1)
		}
		fmt.Println("Run with --e2e to start a real agent.")
		return
	}
	if client == nil {
		fail("e2e: %s did not answer", backendName(effective))
	}
	e2eCtx, e2eCancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer e2eCancel()
	if err := doctorE2E(e2eCtx, client, *agentKind); err != nil {
		fail("e2e: %v", err)
	}
	fmt.Println("\nOK    end-to-end check passed")
	if counts.Fail > 0 {
		os.Exit(1)
	}
}

// startAnyway says that the server starts, when all that is missing is an
// agent: its setup is where to add one.
func startAnyway(failing []health.Check) string {
	for _, c := range failing {
		if c.Group != health.GroupAgents {
			return ""
		}
	}
	if len(failing) == 0 {
		return ""
	}
	return "\nDelta Agent itself is ready to start: run `delta-agent`. Its web page walks you through\n" +
		"installing an agent and signing it in.\n"
}

// doctorVerdict sums up a run's counts in words.
func doctorVerdict(c health.Summary) string {
	switch {
	case c.Fail > 0 && c.Warn > 0:
		return fmt.Sprintf("%d %s and %d %s", c.Fail, pluralWord(c.Fail, "failure", "failures"), c.Warn, pluralWord(c.Warn, "warning", "warnings"))
	case c.Fail > 0:
		return fmt.Sprintf("%d %s", c.Fail, pluralWord(c.Fail, "failure", "failures"))
	case c.Warn > 0:
		return fmt.Sprintf("%d %s, nothing failed", c.Warn, pluralWord(c.Warn, "warning", "warnings"))
	default:
		return "everything checked works"
	}
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// checkForgeCLIs reports the optional gh, glab and az. Only Open PR / Open MR
// on a worktree task needs them, and only the one for the task's provider, so
// a missing or signed-out CLI is a note or a warning, never a failure. They are
// asked at the same time: one whose keyring hangs does not hold up the others.
// hosts are the projects' Git hosts, by provider. az is left out while no
// project is on Azure DevOps: many people have it for other work, and WSL finds
// the one of Windows. gh and glab stay, as a self-hosted GitHub or GitLab is not
// always recognised and issue trackers can use their sign-in.
func checkForgeCLIs(ctx context.Context, rep health.Reporter, hosts map[worktree.Provider][]string) {
	var providers []worktree.Provider
	for _, p := range worktree.CLIProviders {
		if p != worktree.ProviderAzureDevOps || len(hosts[p]) > 0 {
			providers = append(providers, p)
		}
	}
	checks := make([]health.Check, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Go(func() { checks[i] = forgeCLICheck(ctx, p, hosts[p]) })
	}
	wg.Wait()
	for _, c := range checks {
		rep.Check(c)
	}
}

// Bounds of one call to a forge CLI. az starts slowly; its extension and
// account reads stay local. Variables only for the tests.
var (
	forgeWait = 10 * time.Second
	azureWait = 30 * time.Second
)

// The forge CLIs' checks. {cli} is the program (gh, glab, az), {forge} the
// service (GitHub, GitLab, Azure DevOps): names that stay. {noun} is
// "mergeRequest" for GitLab's merge requests, else "pullRequest".
var (
	msgForgeMissing = i18n.Define("server.health.forge.missing",
		"{cli} (optional) not found in PATH; opening {forge} {noun, select, mergeRequest {merge requests} other {pull requests}} from worktree tasks needs it",
		"Settings › Health: an optional program is not installed. {cli} is a program, {forge} a service such as GitHub. PATH is the search path: keep it.")
	msgForgeMissingFix = i18n.Define("server.health.forge.missing.fix",
		"Install {cli} if you open {forge} {noun, select, mergeRequest {merge requests} other {pull requests}} from Delta Agent",
		"Settings › Health: a fix. {cli} is a program, {forge} a service such as GitHub.")
	msgForgeSignedOut = i18n.Define("server.health.forge.signedOut", "{cli} (optional) {path} is not signed in",
		"Settings › Health: an optional program is not signed in. {cli} is a program, {path} its path.")
	msgForgeSignedOutExplain = i18n.Define("server.health.forge.signedOut.explain",
		"Open PR and Open MR on a worktree task cannot open {forge} {noun, select, mergeRequest {merge requests} other {pull requests}} until it is.",
		"Settings › Health: what a signed-out forge CLI means. Open PR and Open MR are buttons of a task: use the panel's words for them. {forge} is a service such as GitHub.")
	msgForgeSignIn = i18n.Define("server.health.forge.signIn", "Sign it in",
		"Settings › Health: a fix; the sign-in command is shown beside it.")
	msgForgeOK = i18n.Define("server.health.forge.ok", "{cli} (optional) {path}, signed in",
		"Settings › Health: an optional program is installed and signed in. {cli} is a program, {path} its path.")
	msgForgeNoAnswer = i18n.Define("server.health.forge.noAnswer", "{cli} (optional) {path}: sign-in to {hosts} did not answer in time",
		"Settings › Health: the sign-in of an optional program hangs. {cli} is a program, {path} its path, {hosts} a list of host names or a service such as GitHub.")
	msgForgeNoAnswerExplain = i18n.Define("server.health.forge.noAnswer.explain",
		"Opening {forge} {noun, select, mergeRequest {merge requests} other {pull requests}} and news about their merges do not work until it does. A locked keyring is the usual cause; a slow connection to the host looks the same.",
		"Settings › Health: what a sign-in that does not answer means. {forge} is a service such as GitHub. The keyring is where the desktop keeps passwords.")
	msgForgeNoAnswerFix = i18n.Define("server.health.forge.noAnswer.fix",
		"On the machine Delta Agent runs on, unlock the keyring or sign {cli} in again. On a shared server, ask whoever manages it",
		"Settings › Health: a fix; the sign-in command is shown beside it. {cli} is a program. The keyring is where the desktop keeps passwords.")
	msgAzNoExtension = i18n.Define("server.health.forge.az.noExtension", "az (optional) {path} has no {extension} extension",
		"Settings › Health: the Azure CLI (az) lacks an extension. {path} is its path, {extension} the extension's name.")
	msgAzNoExtensionExplain = i18n.Define("server.health.forge.az.noExtension.explain",
		"Opening {forge} {noun, select, mergeRequest {merge requests} other {pull requests}} needs it.",
		"Settings › Health: why the Azure CLI needs the extension. {forge} is a service (Azure DevOps).")
	msgAzAddExtension = i18n.Define("server.health.forge.az.addExtension", "Add the extension",
		"Settings › Health: a fix; the command is shown beside it.")
	msgAzToken = i18n.Define("server.health.forge.az.token",
		"az (optional) {path}, {extension} extension, token in AZURE_DEVOPS_EXT_PAT",
		"Settings › Health: the Azure CLI is ready, with a token in an environment variable. AZURE_DEVOPS_EXT_PAT is its name: keep it.")
	msgAzSignedOut = i18n.Define("server.health.forge.az.signedOut", "az (optional) {path} is not signed in",
		"Settings › Health: the Azure CLI (az) is not signed in. {path} is its path.")
	msgAzSignedOutExplain = i18n.Define("server.health.forge.az.signedOut.explain",
		"Opening {forge} {noun, select, mergeRequest {merge requests} other {pull requests}} needs az login, or az devops login with a personal access token.",
		"Settings › Health: how to sign the Azure CLI in. az login and az devops login are commands: keep them.")
	msgAzOK = i18n.Define("server.health.forge.az.ok", "az (optional) {path}, {extension} extension, signed in",
		"Settings › Health: the Azure CLI is installed, has its extension and is signed in.")
)

// forgeArgs are the values of a forge CLI's messages.
func forgeArgs(p worktree.Provider, path string) i18n.Args {
	noun := "pullRequest"
	if p.Noun() == "merge request" {
		noun = "mergeRequest"
	}
	return i18n.Args{"cli": p.CLI(), "forge": p.Label(), "noun": noun, "path": path, "extension": worktree.AzureExtension}
}

// forgeNoAnswer is c for a CLI whose sign-in did not answer in time.
func forgeNoAnswer(c health.Check, p worktree.Provider, path string, hosts []string) health.Check {
	args := forgeArgs(p, path)
	args["hosts"] = p.Label()
	if len(hosts) > 0 {
		args["hosts"] = strings.Join(hosts, ", ")
	}
	login := " auth login"
	if p == worktree.ProviderAzureDevOps {
		login = " login"
	}
	c.Status = health.Warn
	c.Summary, c.SummaryMsg = msgForgeNoAnswer.Say(args)
	c.Explain, c.ExplainMsg = msgForgeNoAnswerExplain.Say(args)
	c.Fix = health.NewFix(msgForgeNoAnswerFix, args).WithCommand(p.CLI() + login)
	return c
}

// forgeCLICheck reports one CLI; hosts are the projects' hosts it serves.
func forgeCLICheck(ctx context.Context, p worktree.Provider, hosts []string) health.Check {
	name := p.CLI()
	c := health.Check{ID: "tools." + name, Group: health.GroupTools, Title: name + " (" + p.Label() + ")"}
	path, err := exec.LookPath(name)
	if err != nil {
		c.Status = health.Info
		if p == worktree.ProviderAzureDevOps {
			c.Status = health.Warn // asked only when a project needs it
		}
		args := forgeArgs(p, "")
		c.Summary, c.SummaryMsg = msgForgeMissing.Say(args)
		c.Fix = health.NewFix(msgForgeMissingFix, args)
		return c
	}
	if p == worktree.ProviderAzureDevOps {
		return checkAzureCLI(ctx, path, c, hosts)
	}
	args := forgeArgs(p, path)
	// Outside a repository the CLI checks its default host; a request checks
	// the host of the task's remote again before it pushes.
	switch forgeCommand(ctx, p, path, forgeWait, "auth", "status") {
	case worktree.SignInHung:
		return forgeNoAnswer(c, p, path, hosts)
	case worktree.SignInMissing:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgForgeSignedOut.Say(args)
		c.Explain, c.ExplainMsg = msgForgeSignedOutExplain.Say(args)
		c.Fix = health.NewFix(msgForgeSignIn, nil).WithCommand(name + " auth login")
		return c
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgForgeOK.Say(args)
	return c
}

// checkAzureCLI reports az's azure-devops extension and an az login. az has
// no single sign-in status: a personal access token (az devops login, or
// AZURE_DEVOPS_EXT_PAT) works without az login, and a request checks access
// to the task's repository itself before it pushes.
func checkAzureCLI(ctx context.Context, path string, c health.Check, hosts []string) health.Check {
	p := worktree.ProviderAzureDevOps
	args := forgeArgs(p, path)
	// No answer here says nothing yet: this read needs no sign-in.
	if forgeCommand(ctx, p, path, azureWait, "extension", "show",
		"--name="+worktree.AzureExtension, "--output=none", "--only-show-errors") == worktree.SignInMissing {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgAzNoExtension.Say(args)
		c.Explain, c.ExplainMsg = msgAzNoExtensionExplain.Say(args)
		c.Fix = health.NewFix(msgAzAddExtension, nil).WithCommand("az extension add --name " + worktree.AzureExtension)
		return c
	}
	if os.Getenv("AZURE_DEVOPS_EXT_PAT") != "" {
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgAzToken.Say(args)
		return c
	}
	switch forgeCommand(ctx, p, path, azureWait, "account", "show", "--output=none", "--only-show-errors") {
	case worktree.SignInHung:
		return forgeNoAnswer(c, p, path, hosts)
	case worktree.SignInMissing:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgAzSignedOut.Say(args)
		c.Explain, c.ExplainMsg = msgAzSignedOutExplain.Say(args)
		c.Fix = health.NewFix(msgForgeSignIn, nil).WithCommand("az login")
		return c
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgAzOK.Say(args)
	return c
}

// forgeCommand runs a forge CLI with its quiet environment and reports whether
// it exited 0, refused, or did not answer within timeout.
func forgeCommand(ctx context.Context, p worktree.Provider, path string, timeout time.Duration, args ...string) worktree.SignInAnswer {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, args...)
	cmd.Env = append(os.Environ(), p.Env()...)
	err := childproc.Run(cmd)
	switch {
	case err == nil:
		return worktree.SignInAnswered
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		return worktree.SignInHung
	}
	return worktree.SignInMissing
}

func doctorE2E(base context.Context, client *herdr.Client, kind string) error {
	repo, err := os.MkdirTemp("", "platform-doctor-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(repo)
	if err := runIn(repo, "git", "init", "-q"); err != nil {
		return fmt.Errorf("git init: %w", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# doctor\n"), 0o644); err != nil {
		return err
	}

	suffix := randomHex(4)
	label := "task-doctor-" + suffix
	name := "doctor-" + suffix

	ctx := base
	ws, pane, err := client.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: repo, Label: label})
	if err != nil {
		return fmt.Errorf("workspace.create: %w", err)
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := client.WorkspaceClose(c, ws.WorkspaceID); err != nil {
			fmt.Fprintf(os.Stderr, "WARN  could not close workspace %s: %v\n", ws.WorkspaceID, err)
		} else {
			fmt.Printf("OK    cleaned up workspace %s\n", ws.WorkspaceID)
		}
	}()
	fmt.Printf("OK    workspace %s, pane %s, cwd %s\n", ws.WorkspaceID, pane.PaneID, repo)

	if err := client.Subscribe(ctx, []herdr.Subscription{{Type: "pane.agent_status_changed", PaneID: pane.PaneID}}); err != nil {
		return fmt.Errorf("events.subscribe: %w", err)
	}

	startParams := herdr.AgentStartParams{Name: name, Kind: kind, PaneID: pane.PaneID, TimeoutMS: 90000}
	if _, err := retryAgentStart(ctx, client, startParams); err != nil {
		return fmt.Errorf("agent.start (%s): %w", kind, err)
	}
	status, err := waitAgentStatus(ctx, client, pane.PaneID, 45*time.Second)
	if err != nil {
		return fmt.Errorf("agent did not become ready: %w", err)
	}
	if status == "blocked" {
		text, _ := readPane(ctx, client, pane.PaneID)
		if looksLikeTrust(text) {
			fmt.Println("OK    agent is showing the folder trust prompt; accepting it")
			if err := client.AgentSendKeys(ctx, name, []string{"down", "enter"}); err != nil {
				return fmt.Errorf("answer trust prompt: %w", err)
			}
			status, err = waitUnblocked(ctx, client, pane.PaneID, doctorUnblockedTimeout)
			if err != nil {
				return fmt.Errorf("agent did not become ready after accepting the trust prompt: %w", err)
			}
			if status == "blocked" {
				tail, _ := readPane(ctx, client, pane.PaneID)
				return fmt.Errorf("still blocked after accepting the trust prompt; tail:\n%s", tailLines(tail, 20))
			}
		} else {
			return fmt.Errorf("agent blocked at startup; tail:\n%s", tailLines(text, 20))
		}
	}
	fmt.Printf("OK    agent %q (%s) ready on %s (status %s)\n", name, kind, pane.PaneID, status)

	// Discard lifecycle events from startup so the post-prompt assertion below
	// proves the subscription kept delivering during the turn.
	_ = drainLifecycleEvents(client.Events())

	prompt := "Reply with exactly the two characters OK and nothing else. Do not explain."
	err = promptWhenReady(ctx, client, herdr.AgentPromptParams{
		Target: name,
		Text:   prompt,
		Wait: &herdr.PromptWait{
			Until:     []string{"idle", "done", "blocked"},
			TimeoutMS: int(3 * time.Minute / time.Millisecond),
		},
	}, doctorPromptNotReadyWindow)
	if err != nil {
		var apiErr *herdr.APIError
		switch {
		case errors.As(err, &apiErr) && apiErr.Code == "agent_blocked":
			return fmt.Errorf("agent is waiting for approval; check trust/onboarding settings for %s", kind)
		case herdr.IsCode(err, "agent_prompt_stalled"):
			// A fast turn can finish between herdr's activity samples. The
			// prompt was delivered; verify the output below.
			fmt.Println("WARN  prompt was not observed as active (fast turn); verifying output")
		default:
			return fmt.Errorf("agent.prompt: %w", err)
		}
	}

	info, err := client.AgentGet(ctx, name)
	if err == nil && info.AgentStatus == "blocked" {
		return fmt.Errorf("agent stopped at a permission prompt; approve it once in the TUI and retry")
	}

	read, err := client.AgentRead(ctx, herdr.AgentReadParams{
		Target: name, Source: "recent_unwrapped", Lines: 120,
	})
	if err != nil {
		return fmt.Errorf("agent.read: %w", err)
	}
	if !strings.Contains(strings.ToUpper(read.Text), "OK") {
		return fmt.Errorf("did not find OK in agent output; tail:\n%s", tailLines(read.Text, 20))
	}
	fmt.Printf("OK    agent replied through the pane (%d bytes read)\n", len(read.Text))

	// A subscription that never yields a lifecycle event means the SSE/UI
	// contract is broken even though the prompt itself worked, so require at
	// least one after the prompt instead of reporting zero as success.
	events, err := waitLifecycleEvents(ctx, client.Events(), 2*time.Second)
	if err != nil {
		return err
	}
	fmt.Printf("OK    observed %d lifecycle event(s) after the prompt\n", events)
	return nil
}

// waitLifecycleEvents waits up to timeout for the first
// pane.agent_status_changed event, then counts any that are already buffered.
func waitLifecycleEvents(ctx context.Context, ch <-chan herdr.Event, timeout time.Duration) (int, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-timer.C:
			return 0, fmt.Errorf("no pane.agent_status_changed event observed within %s", timeout)
		case ev, open := <-ch:
			if !open {
				return 0, errors.New("event stream closed before a lifecycle event arrived")
			}
			if ev.Event != "pane.agent_status_changed" {
				continue
			}
			return 1 + drainLifecycleEvents(ch), nil
		}
	}
}

// drainLifecycleEvents counts buffered pane.agent_status_changed events without
// blocking. It is used to discard startup noise before the prompt.
func drainLifecycleEvents(ch <-chan herdr.Event) int {
	n := 0
	for {
		select {
		case ev, open := <-ch:
			if !open {
				return n
			}
			if ev.Event == "pane.agent_status_changed" {
				n++
			}
		default:
			return n
		}
	}
}

func retryAgentStart(ctx context.Context, client *herdr.Client, p herdr.AgentStartParams) (*herdr.Agent, error) {
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		agent, err := client.AgentStart(ctx, p)
		if err == nil {
			return agent, nil
		}
		if !herdr.IsCode(err, "agent_pane_busy") {
			return nil, err
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

func waitAgentStatus(ctx context.Context, client *herdr.Client, paneID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	last := "unknown"
	for {
		if a, err := client.AgentGet(ctx, paneID); err == nil {
			last = a.AgentStatus
			switch last {
			case "idle", "done":
				return last, nil
			case "blocked":
				return last, nil
			}
		}
		if time.Now().After(deadline) {
			return last, fmt.Errorf("timed out while status was %s", last)
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Timing for doctor --e2e readiness waits. Variables so tests can shorten them.
var (
	doctorUnblockedTimeout     = time.Minute
	doctorUnblockedPoll        = 400 * time.Millisecond
	doctorBlockedConfirm       = 3 * time.Second
	doctorPromptNotReadyWindow = 20 * time.Second
	doctorPromptNotReadyPoll   = 500 * time.Millisecond
)

// waitUnblocked waits until the agent reaches a promptable status (idle or
// done) after a startup dialog is answered. "working" is not ready: the
// terminal host reports working while Claude restarts behind the trust dialog
// and refuses agent.prompt with agent_not_ready until the input box is drawn.
// A status that remains blocked for doctorBlockedConfirm is returned so the
// caller can report it instead of waiting out the full timeout.
func waitUnblocked(ctx context.Context, client *herdr.Client, paneID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	last := "unknown"
	var blockedSince time.Time
	for {
		if a, err := client.AgentGet(ctx, paneID); err == nil {
			last = a.AgentStatus
			switch last {
			case "idle", "done":
				return last, nil
			case "blocked":
				if blockedSince.IsZero() {
					blockedSince = time.Now()
				}
				if time.Since(blockedSince) > doctorBlockedConfirm {
					return last, nil
				}
			default:
				blockedSince = time.Time{}
			}
		}
		if time.Now().After(deadline) {
			return last, fmt.Errorf("timed out while status was %s", last)
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(doctorUnblockedPoll):
		}
	}
}

// promptWhenReady sends p, retrying while the runtime answers agent_not_ready.
// Both herdr (launch_pending on the agent name) and the terminal host (input
// not drawn yet) return agent_not_ready before typing any bytes, so retrying
// cannot duplicate the prompt.
func promptWhenReady(ctx context.Context, client *herdr.Client, p herdr.AgentPromptParams, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := client.AgentPrompt(ctx, p)
		if !herdr.IsCode(err, "agent_not_ready") || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(doctorPromptNotReadyPoll):
		}
	}
}

func readPane(ctx context.Context, client *herdr.Client, paneID string) (string, error) {
	r, err := client.AgentRead(ctx, herdr.AgentReadParams{
		Target: paneID, Source: "recent_unwrapped", Lines: 80,
	})
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

func looksLikeTrust(text string) bool {
	l := strings.ToLower(text)
	return strings.Contains(l, "trust this folder") || strings.Contains(l, "quick safety check")
}

func runIn(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "0000"
	}
	return hex.EncodeToString(b)
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
