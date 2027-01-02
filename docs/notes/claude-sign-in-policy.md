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
| Reading plan usage and using resets | **Only through Claude Code**, never with a request of Delta Agent's own | Claude Code's status line reports the 5-hour and weekly windows; use a reset in Claude |
| The published container image | **Keeps Claude Code, Codex, OpenCode and Antigravity CLI**, each from its maker's own package or installer, unmodified ([why, and what is open](#the-container-images)) | An image without them: `--build-arg AGENTS=` |
| The image built on the person's own machine | **Keeps all four**: nothing is published | |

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

**Usage.** Anthropic refuses plan usage to a setup token, so the reading really
comes from Claude Code's own session token, taken from its sign-in folder or
the macOS Keychain. Delta Agent sends it to an undocumented endpoint with
Claude Code's user agent, and the Help Center prohibits tools that misrepresent
their identity. The status line gives the same two windows through a documented
route.

What that costs: a reading is as old as the account's last answer in Delta
Agent, there are no separate windows per model, and resets are not listed.

## The container images

Two images hold the agent CLIs, and they are different cases:

| Image | Who installs the CLIs | Who passes a copy on |
| --- | --- | --- |
| `ghcr.io/deltaagent-app/delta-agent` (`Dockerfile`) | The project's release workflow, when it builds | The project: whoever pulls the image gets the installed files from ghcr.io, not from their maker |
| `delta-agent:<hash>` (`internal/container/agent.Dockerfile`) | The person's own container engine, on their machine | Nobody: Delta Agent ships only the recipe. The same goes for `deploy/compose.build.yaml` |

What the makers' pages say, read on 2 January 2027:

| CLI | Terms | On passing on a copy |
| --- | --- | --- |
| Claude Code | [Legal and compliance](https://code.claude.com/docs/en/legal-and-compliance); the package's `LICENSE.md` names the [Commercial Terms](https://www.anthropic.com/legal/commercial-terms) | "preinstalling or running Claude Code in your products or services" requires agreeing to the Commercial Terms, an unmodified binary with every sign-in method left in, and end users who each use their own credential. Neither page mentions public images or redistribution |
| Codex | [Apache-2.0](https://github.com/openai/codex/blob/main/LICENSE) | Allowed, with a copy of the licence and the notices |
| OpenCode | [MIT](https://github.com/anomalyco/opencode/blob/dev/LICENSE) | Allowed, with the copyright and permission notice |
| Antigravity CLI | [Its additional terms](https://antigravity.google/terms), on top of [Google's terms](https://policies.google.com/terms) (version for the Netherlands) | "You may not copy, modify, distribute, sell, or lease any part of our services or software." No exception for the CLI was found |

**Why all four stay.** The project's maintainer decided this on 2 January 2027.
Their reasoning: the build runs each maker's own installer and changes nothing,
so it should not count as copying or modifying the software. Whether a public
image distributes it can be argued, but this is the regular way to install the
CLIs and many other tools do the same. Images already published stay.

**What the decision does not settle.**

- Google's text has no exception for an unmodified copy or for its own
  installer. If Google objects, take `agy` out of the image: the entrypoint
  installs it at start with `DELTA_AGENT_AGENTS=agy`.
- The maintainer confirmed on 2 January 2027 that the project has agreed to
  Anthropic's Commercial Terms, which the preinstall condition asks for. Neither
  those terms nor the page above mention a public image, and Anthropic has not
  been asked. Its page sends questions to
  [sales](https://claude.com/contact-sales).
- The npm packages of Codex and OpenCode do not carry their licence texts, and
  the image does not add them yet.

**What keeps the image within Anthropic's conditions.** Install Claude Code
from its npm package and do not patch it. Put no credential in the image, and
no managed setting that removes a sign-in method.

## What the code still does

| Gap | Where |
| --- | --- |
| Settings still takes a setup token, and runs still get a stored one | `internal/orchestrator/agent_logins.go`, `web/src/components/AgentLoginSettings.tsx` |
| A runner gets the stored token of its task's account, and with each usage reading every stored Claude credential, API keys included | `readRunnerLimits` in `internal/orchestrator/runner_pool.go` |
| Usage and resets are requested directly, as `claude-cli` | `internal/limits/claude.go`, `claude_resets.go` |
| Which organization a stored token belongs to is asked directly | `internal/orchestrator/claude_login_identity.go` |
| The status line is read only for runs on a stored token | `internal/orchestrator/claude_run_usage.go` |
| A Claude account has no owner | `claude_account`, `internal/orchestrator/project_cost.go` |

Check Anthropic's pages again before building on this note: they carry no
version date.
