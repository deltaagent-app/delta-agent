# Sign-ins

## Which Claude sign-in to use

| Where | Use |
| --- | --- |
| Your own machine or server | Claude Code's own sign-in, with a config directory per account, or an Anthropic API key |
| A server with several people | An Anthropic API key. Never let others run tasks on your Claude subscription |
| A remote runner that is your own machine | Claude Code's own sign-in on that machine, or an API key |
| A remote runner that others use or manage | An API key |

To add a second subscription, sign it in to a folder of its own with
`CLAUDE_CONFIG_DIR=~/.claude-work claude`, then add the account with that
folder.

Delta Agent does not store a token from `claude setup-token`. Anthropic says
that developers may not store Claude sign-ins, and does not say whether software
you host yourself is an exception. If an older version stored one for you, see
[A stored token from an older version](#a-stored-token-from-an-older-version).

Delta Agent does not yet tie a Claude account to one person. On a shared
server, limit which Claude accounts a project may use in the project's
settings.

## Signing Claude Code in

Claude Code signs in itself, once per account in each place its tasks run. Run
the command in a terminal on that machine, sign in to the account in the
browser, then leave Claude Code with `/exit`:

| Tasks run | Default account | An added account |
| --- | --- | --- |
| On this machine | `claude` | `CLAUDE_CONFIG_DIR=~/.claude-work claude` |
| In a [container](../guides/container-isolation.md) | `delta-agent container login claude` | `delta-agent container login claude --account Work` |
| As the [agent user](../guides/agent-user.md) | `delta-agent agent-user login` | `delta-agent agent-user login --account Work` |
| In a project with [the sandbox](permissions.md#the-sandbox-of-a-project) on | `delta-agent container login claude --sandbox` | `delta-agent container login claude --sandbox --account Work` |
| On a [remote runner](../guides/remote-runners.md) | `claude` on the runner | `CLAUDE_CONFIG_DIR=~/.claude-work claude` on the runner |

`Work` is the account's name or id. On a runner whose tasks run in a container
or as the agent user, run that command on the runner with the account's id. For
the sandbox there, add `--data-dir` with the runner's data directory.

A container and the agent user have one home for every account. An added account
that you sign in there with `--account` gets a folder of its own in that home,
`~/.claude-accounts/<id>`. Conversations stay in the home's `~/.claude`, so a
task goes on where it was. An added account without such a folder uses the
home's own sign-in.

The sandbox has one home for Claude's tasks too, apart from the container home,
with the same folders. There an added account always needs a folder of its own or
an API key: without one its tasks do not start, and the error has the command.

Add an account under **Settings → Subscriptions**, with its config directory or
with an Anthropic API key. An account without a config directory runs only on
its API key: without one its tasks do not start, and never fall back to
`~/.claude`. Choose **Set its folder** on its row to give it a folder that
Claude Code is signed in to. Its tasks use that folder from their next start,
with their conversations.

## A stored token from an older version

Older versions could store a token from `claude setup-token`. Delta Agent takes
no new one and deletes a stored one **30 days** after the first start of a
version that says so. Until then tasks run on it as before. The account, its
tasks and their conversations stay.

**Settings → Subscriptions → Advanced → Sign-ins** shows each account that still
has one, the day it goes and what to do. `delta-agent doctor` and **Settings →
Health** say so too. For each account:

1. Sign Claude Code in where its tasks run ([the commands](#signing-claude-code-in)),
   or choose **Replace** and store an Anthropic API key. An account without a
   config directory needs a folder first: **Set its folder**.
2. Choose **Remove the token now** once the row says that Claude Code is signed
   in itself. Until the token is gone, tasks keep using it.

If you do nothing, the account's tasks run on Claude Code's own sign-in once the
token is gone. Where there is none, a task stops at Claude Code's sign-in screen
or does not start, and the account's row says how to sign in. In a container or
as the agent user an added account does not start then, rather than use the
home's sign-in, which may be another account's.

A stored token goes to a remote runner only when an admin marked that runner as
**This is my own machine** under **Settings → Remote runners**. No runner is marked
after an upgrade.

Backups made before the token was deleted still contain it, sealed. Delete those
you no longer need, and revoke the token in your Claude account if you want it
to stop working at once.

## Sign-ins Delta Agent holds

Delta Agent can hold an **Anthropic API key** for a Claude account and give it
to every run of that account, on this machine, in a container, as the agent user
or on a runner. It is billed per use: mark the account as billed by API key
under Billing, so spend limits count its work. Store or replace it under
**Settings → Subscriptions → Advanced → Sign-ins**. Several accounts can share
one config directory when each has its own key.

The value is stored sealed with the secrets key, like a connection value,
and is never shown again, exported, logged or put on the timeline. A run
gets it in its environment by name only: through herdr's or the built-in
host's `workspace.create` on this machine, as `--env NAME` in a container,
through sudo's keep list for the agent user. It is never on a command line
or typed into the terminal. It is passed as `DELTA_AGENT_CLAUDE_API_KEY`, which
an `apiKeyHelper` in the run's `--settings` prints, so Claude Code does not stop
to ask about it. Delta Agent also marks Claude's first-run screens done in the
run's `.claude.json`, so a fresh container home starts straight away.

A held key comes before the runtime's own sign-in. If it cannot be opened (the
secrets key is locked, or another instance's key sealed it), the run fails with
the reason rather than start on another account's files. An account with a key
has no plan usage, and Delta Agent never asks Anthropic for usage with a stored
sign-in (see [Claude usage](usage-limits.md#claude-usage)). Removing the account removes its key.

The list shows, per account and runtime, which sign-in a run would use and
whether it is there. `delta-agent doctor` does not warn that Claude is not
signed in inside the container while Delta Agent holds a key for one of its
accounts, and only the accounts without one need `delta-agent container login`.
Codex, OpenCode's own account (OpenCode Go) and Antigravity CLI sign in
per runtime: a ChatGPT plan's refresh token rotates, Codex's TUI ignores
an API key in its environment, and Delta Agent does not read or hold
Antigravity CLI's credential store. Its host sign-in row is probed with
`agy login --status`, while container and agent-user rows stay unprobed
(source `files`, not signed in). Delta Agent can also hold a Mistral or Gemini
key for OpenCode and an OpenCode Go key for Claude Code and Codex. A held
Anthropic key also serves an OpenCode task on Claude Agent (below).

## Mistral for OpenCode

A Mistral Pro or Team plan ([mistral.ai/pricing](https://mistral.ai/pricing/))
includes a monthly API allowance beside Vibe's, and Mistral counts work from
third-party coding tools such as OpenCode against that API allowance, then
against pay-as-you-go credits if the plan allows them. To run OpenCode on it
without signing OpenCode in on each runtime:

1. In [Mistral Studio](https://console.mistral.ai/), signed in to the
   organization of your plan, create an API key (profile menu → API keys).
2. Under **Settings → Subscriptions → Advanced → Sign-ins**, choose **Store a sign-in**
   on **OpenCode · Mistral** and paste the key.
3. Pick a `mistral/<model>` model for a task (the model menu lists Mistral's
   models while Delta Agent holds the key), or set one as OpenCode's default.

Every OpenCode run then gets the key as `MISTRAL_API_KEY`, the variable
OpenCode's built-in Mistral provider reads, the same way an Anthropic key
travels: sealed at rest, in the environment by name only, masked in what
Delta Agent stores. OpenCode uses a Mistral credential it stores itself
(`opencode auth login`) before that variable, so the list marks a runtime
whose OpenCode has one, and a task on a Mistral model does not start there
until it is removed with `opencode auth logout mistral` (or Delta Agent's key
is). Delta Agent does not imitate Mistral's Vibe client, so this uses the API
allowance, not the Vibe allowance. On the `allowlist` container network
`api.mistral.ai` is reachable for OpenCode.

## Gemini for OpenCode (Google AI Pro and Ultra)

A Google AI Pro or Ultra plan includes monthly Gemini API credits
([aistudio.google.com/docs/google-ai-plans](https://aistudio.google.com/docs/google-ai-plans)):
$10 a month on Pro, $40 on Ultra 5x and $100 on Ultra 20x, each grant usable
for 12 months. Google spends them on the plan holder's paid Gemini API keys
in any application. They go to the plan's primary subscriber only, apply to
one Cloud Billing account, and a prepaid billing account needs a balance
above zero before they apply. Google Workspace plans and Google AI Plus get
none. To run OpenCode on them:

1. In [Google AI Studio](https://aistudio.google.com/), signed in to the
   plan's Google account, create an API key (**Get API key**) in a project on
   the billing account that receives the credits.
2. Under **Settings → Subscriptions → Advanced → Sign-ins**, choose **Store a sign-in**
   on **OpenCode · Google Gemini** and paste the key.
3. Pick a `google/<model>` model for a task (the model menu lists Gemini's
   models while Delta Agent holds the key), or set one as OpenCode's default.

Every OpenCode run then gets the key as `GOOGLE_GENERATIVE_AI_API_KEY`, the
variable OpenCode's built-in Google provider reads, and it travels as a
Mistral key does. A Google credential OpenCode stores itself comes first in
the same way: the list marks the runtime, and a task on a Gemini model does
not start there until `opencode auth logout google` removes it (or Delta Agent's
key is removed). On a Gemini model OpenCode's own small calls, such as the
session title, go to a small Gemini model on the key too. Past the month's
credits Google bills the key per token. On the `allowlist` container network
`generativelanguage.googleapis.com` is reachable for OpenCode.

Without a held key, a `google/<model>` task runs on OpenCode's own Google
sign-in in its runtime. Google's pilot lets a personal Ultra plan sign in to
a few listed apps, OpenCode among them, until 9 January 2027
([aistudio.google.com/docs/google-ai-plan-in-other-apps](https://aistudio.google.com/docs/google-ai-plan-in-other-apps));
where an OpenCode release offers that sign-in, it is OpenCode's, per runtime,
as its ChatGPT sign-in is. OpenCode 2.3.0 does not offer it.

## OpenCode Go in Claude Code and Codex

An account and an agent platform are two choices: the **OpenCode Go** account
can run on OpenCode, Claude Code or Codex and use OpenCode Go's models
(DeepSeek, GLM, Kimi, Qwen, GPT Luna and the rest of Go's list) on the Go
plan. OpenCode Go names Claude Code and Codex among the clients it supports,
and serves every model through Anthropic's Messages API and OpenAI's Responses
API.

1. In the [OpenCode console](https://opencode.ai), in the workspace that
   subscribes to Go, create an API key.
2. Under **Settings → Subscriptions → Advanced → Other models**, turn on the
   switch for Claude Code, Codex or both, and paste the key when asked.
3. Pick the **OpenCode Go** account, then Claude Code, Codex or OpenCode as its
   agent platform, and an `opencode-go/<model>` model. Go's chat models
   stand in a group of their own, **Other models, paid by OpenCode Go**, with the
   effort levels each model takes (for Claude Code, those `--effort` has).

**Other models** is off on a new install: Claude Code and Codex then list only
their own plan's models. An install that already held an OpenCode Go key starts
with both switches on. Turning a switch off takes the models out of the menus
and out of automatic choice; the key stays stored, and tasks, schedules and
templates that already name such a model keep running on it. Remove the key
under **Sign-ins and API keys** to stop that too. The setting is
`[agents] other_models` in `config.toml`.

- **Claude Code** gets `ANTHROPIC_BASE_URL` pointed at Go's Anthropic
  endpoint, the key as `ANTHROPIC_AUTH_TOKEN`, `--model <model>`, and the
  model behind every alias and subagent (`ANTHROPIC_DEFAULT_*_MODEL`,
  `CLAUDE_CODE_SUBAGENT_MODEL`), so no call asks Go for a Claude model. No
  Anthropic credential goes with it: the run blanks `CLAUDE_CODE_OAUTH_TOKEN`
  and `ANTHROPIC_API_KEY` and its `--settings` sets an empty `apiKeyHelper`,
  since Claude Code would otherwise send such a key to Go beside the token.
  A held Claude sign-in for the task's account is not used. The account's
  config directory still supplies settings, hooks and history.
- **Codex** gets Go defined as its provider on the command line
  (`-c model_providers.platform-opencode-go={…}`, `wire_api = "responses"`),
  the key in `DELTA_AGENT_OPENCODE_GO_KEY`, which the provider names, the
  model's context window from Go's list, and no ChatGPT sign-in.
- The key is sealed, travels by name only and is masked, like every held
  sign-in. Without it a task on a Go model does not start; it never falls
  back to the agent's own sign-in. Go's model list is read without the key
  from `opencode.ai`, which the `allowlist` container network reaches for
  Claude and Codex.
- The work counts against the Go plan: the queue holds such a task while
  OpenCode Go's usage is exhausted (not its Claude account's, and it does not
  switch Claude accounts), and it bills under OpenCode Go in Billing.
- Its calls are priced from models.dev's `opencode-go` entries (see Usage
  cost), also on a remote runner.
- OpenCode's own runs never get this key: OpenCode keeps its own Go sign-in.

## ChatGPT models in OpenCode

OpenCode signs in to a ChatGPT plan itself (`opencode auth login`, then
OpenAI and ChatGPT Plus/Pro), in each runtime. Where it is signed in, an
OpenCode task can pick an `openai/<model>` model, and OpenCode's model menu
lists them. Delta Agent cannot hold that sign-in, as it cannot hold Codex's: its
refresh token rotates. The queue holds such a task on ChatGPT's usage and it
bills under ChatGPT. An OpenCode task on a `mistral/<model>` or `google/<model>`
model is held on and bills under that OpenCode provider plan.

## A Claude plan in OpenCode (Claude Agent)

OpenCode's Claude Agent provider (OpenCode 2.3 or later) runs the Claude Code
installed beside it, 2.1.248 or later, so every request still comes from
Claude Code on the account it is signed in to. An OpenCode task can pick a
`claude-agent/<model>` model (`opus`, `fable`, `sonnet`, `haiku`, with the
efforts `low` to `max`), and runs on a Claude account like a Claude Code task:

1. Connect OpenCode to Claude Agent once in each runtime it runs in:
   `opencode auth login` (or `/connect` in OpenCode), then **Claude Agent**.
   The connection holds no secret; OpenCode lists the models only while it
   has one. In a container that is `delta-agent container login opencode`,
   and for a project that runs in the sandbox the same with `--sandbox`.
2. Pick a Claude account (the default or an added one), then **OpenCode** as
   its agent platform, and a `claude-agent/<model>` model. Templates and named
   agents pin the Claude account on their OpenCode platform, as they do for
   Claude Code; issues and bake-off contenders (including rival rows) pick the
   account and platform like New task.

- **Sign-in.** OpenCode starts `claude` with its own environment, so Claude
  Code reads the task's account like a Claude Code task: it signs in from the
  account's config directory, `CLAUDE_CONFIG_DIR`. An Anthropic API key that
  Delta Agent holds for the account goes to it as `ANTHROPIC_API_KEY`, which
  Claude Code uses before the folder's sign-in. An account with neither does not
  start. A task whose OpenCode has no Claude Agent connection does not
  start either: Delta Agent checks the connection on this machine and on
  runners that support it (`opencode-credential-1`, returning only whether a
  row exists, never a credential value); older runners fall back to OpenCode
  failing `session.create` itself.
- **Tools and permissions are OpenCode's.** Claude Code's own tools are off:
  OpenCode lends it its tools and lets it call only those, so the task's
  permission mode applies through OpenCode's rules as for any OpenCode model,
  and an "ask" is OpenCode's own permission dialog.
- **Usage counts against the Claude account.** The queue holds the task
  while that account's plan is exhausted, and it bills under the Claude
  account in Billing. OpenCode records no cost for it; Delta Agent prices its
  tokens at the list price of the model the alias stands for, as it does a
  Claude Code task's. Automatic account failover is no longer offered for
  any agent kind (the legacy `account_failover` request fields and stored
  columns are ignored), so a Claude Agent task waits on an exhausted account
  like a Claude Code task; a task that hits its usage limit is marked
  `usage_limited` and can be switched manually to another subscription and
  model.
- **Containers keep the one-time login step.** Each container home still
  needs `delta-agent container login opencode` › **Claude Agent** once (with
  `--sandbox` for projects that run in the sandbox) before a
  Claude Agent task can start there. OpenCode stores that connection as a
  secret-free row in its own SQLite database (`opencode.db`), and Delta Agent
  treats `opencode.db` as read-only rather than writing undocumented schema
  rows directly or racing OpenCode's migrations and locks (legacy `auth.json`
  is imported only once, before `opencode.db` exists).
- Claude Code also keeps its own session in the account's `projects`
  folder. On the `allowlist` container network Claude's sign-in hosts are
  reachable for OpenCode.

## What does not cross

- **A Claude plan runs in Claude Code only.** Anthropic permits a Claude
  plan's sign-in only in Claude Code itself, so Delta Agent gives Codex none and
  proxies none. OpenCode reaches it only through Claude Agent, which runs
  Claude Code itself (above).
- **A ChatGPT plan runs in Codex and OpenCode's own sign-in.** Claude Code
  could reach it only through a proxy that imitates Codex, which Delta Agent
  does not build. OpenCode Go's GPT models run in Claude Code instead.
- **A Google AI plan runs in Google's own tools and OpenCode.** Since 18 June
  2026 Gemini CLI no longer serves Google AI Pro or Ultra (only the Code
  Assist Standard and Enterprise plans Google has stopped selling); Google's
  Antigravity CLI took that sign-in over, and Antigravity's terms bar its
  sign-in tokens in other tools. Claude Code and Codex are not among the apps
  Google's pilot lists, and the Gemini API offers neither Anthropic's Messages
  API nor OpenAI's Responses API, only Chat Completions, so a Gemini key does
  not reach them without a proxy, which Delta Agent does not build. The plan's
  API credits run in OpenCode (above).
- **Mistral** offers neither Anthropic's nor OpenAI's Responses API, so it
  stays OpenCode's.
