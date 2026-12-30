package main

import (
	"context"
	"fmt"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/store"
)

// signInsLink is where the operator stores a sign-in Delta Agent holds.
const signInsLink = "/settings#sign-ins"

// heldAgentLogins counts, per agent kind, the accounts Delta Agent holds a
// sign-in for (Settings › Subscriptions › Advanced › Sign-ins). It reads the database
// read-only beside a running server; a database that cannot be read (none
// yet, or older than the table) holds none. A model provider's key held for
// OpenCode (an account such as "mistral") does not count: it does not sign
// OpenCode itself in.
func heldAgentLogins(ctx context.Context, cfg config.Config) map[string]int {
	out := map[string]int{}
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		return out
	}
	defer st.Close()
	rows, err := st.ListAgentLogins(ctx)
	if err != nil {
		return out
	}
	for _, r := range rows {
		if r.Kind == "opencode" && r.Account != "" {
			continue
		}
		out[r.Kind]++
	}
	return out
}

// hasClaudeAccounts reports whether Claude accounts were added under
// Settings beside the default one. Each signs in in its own folder, which
// the CLI's own answer about the default account does not cover.
func hasClaudeAccounts(ctx context.Context, cfg config.Config) bool {
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		return false
	}
	defer st.Close()
	rows, err := st.ListClaudeAccounts(ctx)
	return err == nil && len(rows) > 0
}

// The held sign-ins' part of Settings › Health, worded for the
// panel like the checks they join.
var (
	msgHeldContainerHome = i18n.Define("server.health.container.held.homeSignedIn",
		"container: {kind} signs in with the sign-in Delta Agent holds for {accounts, plural, one {# account} other {# accounts}}; an account without one uses the container home's",
		"Settings › Health: Delta Agent holds a sign-in for some of an agent CLI's accounts, and the task containers' home is signed in too. {kind} is the agent's kind (claude, codex, opencode, agy).")
	msgHeldContainerOnly = i18n.Define("server.health.container.held.homeSignedOut",
		"container: {kind} signs in with the sign-in Delta Agent holds for {accounts, plural, one {# account} other {# accounts}}; an account without one is not signed in inside the container",
		"Settings › Health: Delta Agent holds a sign-in for some of an agent CLI's accounts; the task containers' home is not signed in. {kind} is the agent's kind.")
	msgHeldContainerExplain = i18n.Define("server.health.container.held.homeSignedOut.explain",
		"Tasks on an account Delta Agent holds no sign-in for stop at {agent}'s sign-in screen in a container.",
		"Settings › Health: what it means when only some accounts have a sign-in Delta Agent holds. {agent} is a product name.")
	msgHeldContainerFix = i18n.Define("server.health.container.held.homeSignedOut.fix",
		"Store a sign-in for that account under Settings › Subscriptions › Advanced, or sign the container home in",
		"Settings › Health: a fix; the command that signs the container home in is shown beside it.")
	msgClaudeContainerFix = i18n.Define("server.health.container.signedOut.claudeFix",
		"Store a sign-in under Settings › Subscriptions › Advanced (one for every runtime), or sign it in inside a container",
		"Settings › Health: the fix when Claude Code is not signed in inside task containers; the command is shown beside it.")
	msgHeldAfter = i18n.Define("server.health.agent.held.signedIn",
		"{summary}; Delta Agent holds the sign-in for {accounts, plural, one {# account} other {# accounts}}",
		"Settings › Health: an agent CLI's sign-in check, when Delta Agent also holds sign-ins for some of its accounts. {summary} is the check's own summary, worded by its own message.")
	msgHeldBefore = i18n.Define("server.health.agent.held.signedOut",
		"Delta Agent holds the sign-in for {accounts, plural, one {# account} other {# accounts}}; {summary}",
		"Settings › Health: an agent CLI that is not signed in itself, while Delta Agent holds sign-ins for some of its accounts. {summary} is the check's own summary, worded by its own message.")
	msgHeldExplain = i18n.Define("server.health.agent.held.signedOut.explain",
		"Runs of those accounts use it. Tasks on any other account stop at the sign-in screen until it is signed in.",
		"Settings › Health: what it means when Delta Agent holds sign-ins for some of an agent CLI's accounts but the CLI itself is not signed in.")
	msgHeldFix = i18n.Define("server.health.agent.held.signedOut.fix",
		"{fix}, or store a sign-in for the account under Settings › Subscriptions › Advanced",
		"Settings › Health: a fix. {fix} is the check's own fix (such as signing the CLI in, in a terminal), worded by its own message.")
)

// heldAccounts reads "1 account" or "3 accounts".
func heldAccounts(n int) string {
	if n == 1 {
		return "1 account"
	}
	return fmt.Sprintf("%d accounts", n)
}

// containerSignInCheck reports whether kind's runs are signed in inside the
// container: by the sign-in Delta Agent holds for n of its accounts, by the
// container home's own, or not at all. ok is false for an agent Delta Agent
// cannot tell.
func containerSignInCheck(home, kind string, n int) (health.Check, bool) {
	label := agentLabel(kind)
	args := i18n.Args{"kind": kind, "agent": label, "accounts": n}
	c := health.Check{ID: "container." + kind + ".signed_in", Group: health.GroupContainer}
	c.Title, c.TitleMsg = msgInContainersTitle.Say(args)
	in, known := container.SignedIn(home, kind)
	login := "delta-agent container login " + kind
	switch {
	case n > 0 && (in || !known):
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgHeldContainerHome.Say(args)
	case n > 0:
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgHeldContainerOnly.Say(args)
		c.Explain, c.ExplainMsg = msgHeldContainerExplain.Say(args)
		c.Fix = health.NewFix(msgHeldContainerFix, nil).WithCommand(login).WithLink(signInsLink, placeAgents)
	case !known:
		return c, false
	case in:
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgInContainersSignedIn.Say(args)
	default:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgInContainersSignedOut.Say(args)
		c.Explain, c.ExplainMsg = msgInContainersSignedOutExplain.Say(args)
		c.Fix = health.NewFix(msgInContainersFix, nil).WithCommand(login)
		if kind == "claude" {
			c.Fix = health.NewFix(msgClaudeContainerFix, nil).WithCommand(login).WithLink(signInsLink, placeAgents)
		}
	}
	return c, true
}

// withHeldSignIns adds the sign-ins Delta Agent holds for n of kind's accounts
// to the check of the CLI's own sign-in on the host or as the agent user.
// Those accounts' runs do not need the CLI's own, so its absence is no
// longer a warning: only an account without a held sign-in stops. The
// check's own summary and fix go into the longer sentence as messages, so a
// part the server left English (no Msg) leaves the whole sentence English.
func withHeldSignIns(c health.Check, n int) health.Check {
	if n == 0 {
		return c
	}
	if c.Status == health.OK {
		c.Summary, c.SummaryMsg = heldSay(msgHeldAfter, c.SummaryMsg, i18n.Args{"summary": c.Summary, "accounts": n})
		return c
	}
	c.Status = health.Info
	c.Summary, c.SummaryMsg = heldSay(msgHeldBefore, c.SummaryMsg, i18n.Args{"summary": c.Summary, "accounts": n})
	c.Explain, c.ExplainMsg = msgHeldExplain.Say(nil)
	if c.Fix != nil {
		c.Fix.Text, c.Fix.TextMsg = heldSay(msgHeldFix, c.Fix.TextMsg, i18n.Args{"fix": c.Fix.Text})
		c.Fix.Link = signInsLink
		c.Fix.LinkLabel, c.Fix.LinkLabelMsg = placeAgents.Say(nil)
	}
	return c
}

// heldSay is m with args, where the part named by the one string value in
// args is that text's own message, part. Without part the panel gets no
// message and shows the English.
func heldSay(m i18n.Message, part *i18n.Msg, args i18n.Args) (string, *i18n.Msg) {
	text := m.Text(args)
	if part == nil {
		return text, nil
	}
	nested := i18n.Args{}
	for k, v := range args {
		if _, ok := v.(string); ok {
			v = part
		}
		nested[k] = v
	}
	return text, m.Msg(nested)
}
