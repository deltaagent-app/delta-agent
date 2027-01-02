package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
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

// claudeAccountRef resolves --account, a Claude account's id or label, to its
// id. On a runner, whose database does not have the server's accounts, an id is
// taken as it is.
func claudeAccountRef(ctx context.Context, cfg config.Config, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, orchestrator.DefaultClaudeAccountID) {
		return "", nil
	}
	var match []string
	if st, err := store.OpenReadOnly(ctx, cfg.Server.DB); err == nil {
		defer st.Close()
		rows, err := st.ListClaudeAccounts(ctx)
		if err != nil {
			return "", fmt.Errorf("read the Claude accounts: %w", err)
		}
		for _, a := range rows {
			if a.ID == ref {
				return a.ID, nil
			}
			if strings.EqualFold(a.Label, ref) {
				match = append(match, a.ID)
			}
		}
	}
	switch {
	case len(match) == 1:
		return match[0], nil
	case len(match) > 1:
		return "", fmt.Errorf("%d Claude accounts are named %q; use an id: %s", len(match), ref, strings.Join(match, ", "))
	case claudeAccountIDRE.MatchString(ref):
		return ref, nil
	}
	return "", fmt.Errorf("no Claude account %q (Settings › Subscriptions)", ref)
}

var claudeAccountIDRE = regexp.MustCompile(`^cacct_[A-Za-z0-9_-]{1,60}$`)

// claudeTokenChecks warns about the tokens from `claude setup-token` Delta
// Agent still holds and deletes soon. It reads the database beside the server.
func claudeTokenChecks(ctx context.Context, cfg config.Config) []health.Check {
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		return nil
	}
	defer st.Close()
	logins, err := st.ListAgentLogins(ctx)
	if err != nil {
		return nil
	}
	labels := map[string]string{orchestrator.DefaultClaudeAccountID: "Default"}
	if rows, err := st.ListClaudeAccounts(ctx); err == nil {
		for _, a := range rows {
			labels[a.ID] = a.Label
		}
	}
	// A database from before the table has no end yet: the next start sets it.
	ends, _ := st.ListClaudeTokenRetirements(ctx)
	var out []health.Check
	for _, l := range logins {
		if l.Kind != agentcheck.Claude || l.Method != model.LoginOAuthToken {
			continue
		}
		args := i18n.Args{"account": labels[l.Account]}
		c := health.Check{ID: "agent.claude.token." + l.Account, Group: health.GroupAgents, Status: health.Warn}
		c.Title, c.TitleMsg = msgTokenTitle.Say(nil)
		c.Summary, c.SummaryMsg = msgTokenSoon.Say(args)
		if end, ok := ends[l.Account]; ok {
			args["date"] = end.RetiresAt.Local().Format("2006-01-02")
			c.Summary, c.SummaryMsg = msgTokenEnds.Say(args)
		}
		c.Explain, c.ExplainMsg = msgTokenExplain.Say(nil)
		c.Fix = health.NewFix(msgTokenFix, nil).WithLink(signInsLink, placeAgents)
		out = append(out, c)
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
	msgTokenTitle = i18n.Define("server.health.agent.token.title", "Stored Claude token",
		"Settings › Health: the title of a check about a token from Claude Code's setup-token command that Delta Agent still stores.")
	msgTokenEnds = i18n.Define("server.health.agent.token.ends",
		"Claude account {account} runs on a stored token that Delta Agent deletes on {date}",
		"Settings › Health: a stored Claude token is deleted soon. {account} is the account's name; {date} is a date such as 2027-02-01.")
	msgTokenSoon = i18n.Define("server.health.agent.token.soon",
		"Claude account {account} runs on a stored token that Delta Agent stops supporting",
		"Settings › Health: a stored Claude token is deleted later, on a date not set yet. {account} is the account's name.")
	msgTokenExplain = i18n.Define("server.health.agent.token.explain",
		"Delta Agent no longer stores tokens from claude setup-token. After that day the account's tasks need another sign-in; no account or task is lost.",
		"Settings › Health: what a stored Claude token's end means. claude setup-token is a command: keep it.")
	msgTokenFix = i18n.Define("server.health.agent.token.fix",
		"Sign Claude Code in for the account, or store an API key; Settings shows the steps",
		"Settings › Health: the fix for a stored Claude token that is deleted soon. A link to the settings follows.")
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
