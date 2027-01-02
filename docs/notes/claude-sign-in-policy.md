# Claude sign-ins and Anthropic's rules

Status: **decided on 2 January 2027**. The code does not follow every decision
yet; [What the code still does](#what-the-code-still-does) lists the gaps.
This is the project's own reading of public pages, not legal advice and not an
answer from Anthropic.

## Decisions

| Case | Decision | Use instead |
| --- | --- | --- |
| One person, own server: a stored `claude setup-token` token | **Stop offering it** | An Anthropic API key, or a config directory per account that Claude Code itself signed in |
| A server with several people | **Everyone brings their own subscription**, used for their own tasks only. Nobody's subscription runs work for somebody else | An API key may be shared by the key owner's authorized users |
| Remote runners | **A subscription only on your own machines**, for your own tasks | On a runner others use or manage: an API key |
| Reading plan usage and using resets | **Only through Claude Code**, never with a request of Delta Agent's own | Claude Code's status line reports the 5-hour and weekly windows, and its `/usage` command answers for a run without one; use a reset in Claude |

With the stored token gone, a subscription on a runner is signed in by Claude
Code on that runner. Until then, a token that is still stored goes only to
runners that are its owner's own machines.

## What Anthropic says

Read on 2 January 2027. The consumer terms were the version for the European
Economic Area.

| Source | Text | Bears on |
| --- | --- | --- |
| [Legal and compliance](https://code.claude.com/docs/en/legal-and-compliance) | "developers may not collect, store, or intermediate Claude.ai credentials or session tokens — sign-in to a Claude account must complete through Anthropic's own flow" | Storing a token |
| Same page | Developers may not "route requests through Free, Pro, Max, or Ultra plan credentials on behalf of their users" | Several people |
| Same page | This does not "prevent an end user from signing in to the unmodified Claude Code binary with their own Claude subscription, including where a platform hosts Claude Code" | Claude Code's own sign-in |
| Same page | Customers may keep an API key in a "secrets manager, or machine image for use by the customer's own authorized users", billed to the key owner and not resold | API keys |
| [Authentication](https://code.claude.com/docs/en/authentication) | Set the setup token "wherever you want to authenticate"; a folder per account through `CLAUDE_CONFIG_DIR` | One person |
| [Consumer terms](https://www.anthropic.com/legal/consumer-terms), section 2 | "You may not share your Account login information, Anthropic API key, or Account credentials with anyone else or make your Account available to anyone else" | Several people |
| [Help Center](https://support.claude.com/en/articles/13189465-logging-in-to-your-claude-account) | Tools that "misrepresent their identity to Anthropic’s servers" are prohibited | Reading usage |
| [Status line](https://code.claude.com/docs/en/statusline) | Documents `rate_limits.five_hour` and `rate_limits.seven_day` for Pro, Max and Ultra | Reading usage |

## Why

**The stored token.** The text does not settle this case. The person makes the
token with Anthropic's command, keeps it on their own server, and only the
unmodified Claude Code runs on it. The project receives nothing. But the rule
against storing names no exception for self-hosted software, and Anthropic may
enforce it without notice, against the person's account. An API key and Claude
Code's own sign-in are both named as allowed, so the doubt is not worth it.

**Several people.** A Claude account in Delta Agent has no owner: a member can
run tasks on any account their project allows. With a subscription that makes
one person's account available to others. An API key may serve a company's own
authorized users. The consumer terms still forbid sharing a key that belongs to
a personal account.

**Runners.** Anthropic's text does not mention them. A runner on your own
machine is the one-person case; one that others use or manage is the
several-people case.

**Usage.** Delta Agent used to take Claude Code's own session token from its
sign-in folder or the macOS Keychain and send it to an undocumented endpoint
with Claude Code's user agent. The Help Center prohibits tools that
misrepresent their identity, so that is gone. The status line gives the same
two windows through a documented route. A run without one (`disableAllHooks`,
Windows, OpenCode's Claude Agent) has the unmodified Claude Code asked with
`claude -p /usage`, which makes its own request and calls no model. Anthropic
documents that command for the Agent SDK, not for `claude -p`, so it can change.

What that costs: a reading is as old as the account's last answer in Delta
Agent, windows per model show only through `/usage`, and resets are not listed.

## What the code still does

| Gap | Where |
| --- | --- |
| Settings still takes a setup token, and runs still get a stored one | `internal/orchestrator/agent_logins.go`, `web/src/components/AgentLoginSettings.tsx` |
| A runner gets the stored token of its task's account | `internal/orchestrator/agent_logins.go` |
| Which organization a stored token belongs to is asked directly | `internal/orchestrator/claude_login_identity.go` |
| A Claude account has no owner | `claude_account`, `internal/orchestrator/project_cost.go` |

Check Anthropic's pages again before building on this note: they carry no
version date.
