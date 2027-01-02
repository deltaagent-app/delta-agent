# Usage limits

## Usage limits

A **floating bar below the top bar** carries the plan readings for Claude Code, Codex, OpenCode
and Antigravity CLI when added under Settings → Subscriptions (or listed in
config.toml's `[agents] allowed`). Every configured platform with a reading
shows in the bar on desktop and tablet (and the tightest one in the phone More
sheet), with a
lamp that turns yellow near the cap and red when it is exhausted. A platform
that is installed but not added is never read, and with no platform added the
cluster is hidden.
Click the cluster
for every window, plan and scheduled reset time. The same view lists one-time
resets reported by Claude and Codex, including their expiry when available.
Select **Use reset** and confirm to redeem one and refresh that account's usage.

A later version will read Claude's usage only from what Claude Code itself
reports during a run, and leave Claude's resets to Claude. The text below
describes this version.

- **Claude** uses Claude Code's OAuth usage endpoint for the 5-hour and
  weekly windows. A sign-in Delta Agent holds for the account (the token
  from `claude setup-token` or an API key, see
  [Sign-ins Delta Agent holds](sign-ins.md)) is authoritative: a stored token
  is sent to Anthropic directly, even when the config directory has no
  sign-in or another account's, and a stored API key shows no plan usage
  (it uses no plan). A stored token that cannot be opened says so instead of
  reading another sign-in. Anthropic does not let a token from
  `claude setup-token` read plan usage (it can only run Claude): the row then
  reads usage with Claude Code's own sign-in in the account's config
  directory, but only when that directory is signed in to the organization
  Anthropic names for the token, and it does not ask with the token again for
  6 hours. Without such a sign-in the row says how to get one, or why the
  directory's sign-in is not used (for example, the stored token belongs to
  another account), until the account's next Claude Code run: every run on a
  stored token reports the 5-hour and weekly usage Anthropic sends with each
  answer, and the row shows the newest report when nothing more current can be
  read. Those rows say so, and have no model limits or resets; use outside
  Delta Agent shows after the next run. Without a stored sign-in, on macOS Delta Agent
  asks the login Keychain for the selected account. If the item is missing,
  it reads `.credentials.json` in that account's folder, as on Linux. If
  macOS denies access, check Keychain permissions and refresh usage.
  Additional Claude accounts added in Settings → Subscriptions are reported
  in their own rows; several accounts can share one config directory, each
  reporting the plan of its own stored token. An account added with a stored
  sign-in only has no config directory: its stored token is used directly, a
  stored API key shows no plan usage, and with no stored sign-in its row is
  unavailable with a reason and never reads `~/.claude`.
- **Codex** reads live account limits through the local Codex app server. It
  falls back to the last `token_count` reading in a recent rollout when the
  live read fails.
- **OpenCode Go** asks the local OpenCode background service
  (`~/.local/state/opencode/service.json`) for the rolling, weekly and monthly
  Go allowances.
- **Antigravity CLI** runs `agy usage --json`: two model groups (Gemini, and
  Claude and GPT), each with a weekly and a 5-hour window, with reset times
  where the CLI reports them. Its configured default model is read from
  `~/.gemini/antigravity-cli/settings.json` so tasks with no explicit model
  wait on the right group.

The snapshot is exposed as `GET /api/limits`. Codex, OpenCode and Antigravity
CLI are re-read every minute. Anthropic rate limits its usage endpoint, so
every Claude account is asked at most every 5 minutes. After a 429 an account
backs off for 10 minutes, then longer, up to an hour or the server's
`Retry-After`. It keeps
showing its last reading, with a note, until a read succeeds. **Refresh**
re-reads everything but never asks a Claude account twice within 30 seconds or
during a back-off. Claude reset support depends on the account and the
installed Claude Code version.
Claude Code's access token lasts about 8 hours. When an idle account's token
has expired but its refresh token has not, Delta Agent runs
`claude auth status` with that account's `CLAUDE_CONFIG_DIR` (at most once per
15 minutes per account); Claude Code refreshes the sign-in itself, and Delta Agent
never writes the credential. If that does not help, the row keeps its last
reading with a note naming the config directory to open Claude Code with.
This local refresh applies only to an account with a config directory and
without a stored sign-in, or whose stored token cannot read usage: a stored
token is used as it is, never refreshed from Claude Code's files, and
Anthropic rejecting it gives a reason naming the stored token. Recent Claude
Code versions may not refresh on `claude auth status`; an expired local
sign-in then needs Claude Code opened in that directory, unless the account
has a stored token, whose runs report usage themselves. To do that, Delta
Agent sets the run's Claude Code status line to a command that saves the
reading and then shows the status line you or the project configured. It
reports nothing on Windows, when your settings turn off all hooks
(`disableAllHooks`), and for OpenCode's Claude Agent runs. An account with no config directory is never
refreshed locally and never reads `~/.claude`.
A signed-out agent, an expired token or a stopped OpenCode service shows a
one-line reason in its details.

### Limit-aware queue

The queue reads the same usage before it admits a task. When the account a
queued task would run on is exhausted, which means one of its windows is
limited or at 100%, the task stays queued with a dashed **Waiting for reset at
14:00** chip, in local time. The chip appears in the Tasks list, the task
header, search results and the Dashboard queue. Tasks behind it still start, so
a task held on Codex does not block a Claude one. The task is admitted on its
own once the reset time passes or a fresh reading shows headroom. The
timeline records one *held* and one *released* entry.

- The account is the plan that pays for the task's model: Claude's own models
  use the task's Claude account, Codex's own models ChatGPT, and Claude Code or
  Codex on an OpenCode Go model OpenCode Go. OpenCode's `opencode-go/`,
  `mistral/` and `google/` models wait on those OpenCode plans, and its
  `openai/` models on ChatGPT. Antigravity CLI's Gemini models wait only on
  its Gemini windows and its Claude and GPT models only on its third-party
  windows; a task without a model uses the CLI's configured default model.
- A Claude plan can have a weekly limit for one line of models beside its
  5-hour and weekly limits. When **Weekly · Opus** is full, only Opus tasks
  wait; Sonnet and Haiku tasks still start. A full 5-hour or weekly limit
  holds every Claude task, and a task without a model, or on a model Delta
  Agent does not know, waits for any full limit. The task page names the
  limit under **Full limit**. The same limits stop an Agent chat.
- Usage is read through a one-minute cache, and only while a task is waiting
  to start.
- Unknown, unavailable or stale usage (older than 15 minutes) never holds a
  task.
- **Extra usage.** To keep a project working past a plan's limits on paid
  credits, go to **All projects → Project cost controls**, pick the project and
  tick the plan (such as OpenCode Go) under **Use extra usage**. Its tasks on
  that plan then start at 100%, held ones included; other projects and plans
  still wait. Extra usage must also be on with the provider: Delta Agent
  does not turn it on or see the credits left, and if the provider refuses,
  the task stops with the usage-limit notice. Spend limits do not count
  credits spent on a plan whose billing is **Subscription**. A pooled task
  goes to a runner with plan usage left first. Private Agent threads belong to
  no project, so they still stop at the limit.
- **Start anyway** on a held task asks for confirmation, then starts it
  despite the hold. The API answers `409 usage_exhausted` unless the request
  sends `{"force": true}`. Retry and follow-up messages are not gated.
- **Memory pressure.** With `[queue] hold_above_memory_pressure = 20`, say
  (off by default), the queue starts nothing new on a machine while some
  process there has waited for memory more than 20% of the last ten seconds
  (`/proc/pressure/memory`, `some avg10`). Each connected runner reports its
  own reading, so this covers this server and its runners alike; a runner's
  hold names the runner. The task that would have started shows **Waiting for
  memory pressure to ease** and starts once it eases; tasks waiting for a slot
  anyway show no chip. A pooled task skips runners under pressure and is held
  only when no runner is left that could take it (every candidate is under
  pressure or out of usage); a runner of an older build or a kernel without
  pressure information never holds. **Start anyway** goes ahead without a hold
  to override.
- **Usage-limit notice and switching.** When a task's account runs out of plan
  usage, the task is marked `usage_limited` as soon as Delta Agent can tell: a
  queue hold, a trusted usage reading, the agent's screen or log, a refused
  manual start, or the reading the limits panel cached. The task page shows a
  **Usage limit reached** notice unless the task is done, and offers **Switch
  subscription…** (also in the task's More menu) unless it is starting or the
  viewer cannot act on the task. The picker lists the built-in subscriptions
  available on the task's machine (the configured agents installed there, plus
  each Claude account the project policy allows), their plan and usage state,
  and any model and effort the chosen subscription offers; the task's current
  subscription is marked and can also be chosen for a fresh session. The usage
  state is that of the model a switch starts with there: the account's default
  model, else the task's own on the same agent.
  Antigravity CLI is listed when configured and installed, like the others. Switching
  stops the current run, keeps the checkout, records `task.usage_limited`
  cleared and `task.switched` on the timeline, resets the task's spend limit,
  and starts a new agent session whose brief carries the conversation so far.
  Between accounts of Claude Code you can [keep the
  session](#keep-the-session-on-another-claude-code-account) instead.
  Only a person can switch; a task in `done`, `starting`, being admitted, moved
  or switched is refused (`409`). The queue no longer switches accounts
  automatically, and the old **Switch account when out of usage** option and
  stored failover columns are ignored.
- **Recommended subscription.** When a limit is what stopped the task, the picker
  starts on the subscription and model Delta Agent recommends. A task that an
  agent of yours started shows the same suggestion [in its
  thread](/docs/user/concepts/agent-mode.md#when-a-task-reaches-a-usage-limit),
  for several tasks at once if need be. Antigravity CLI does not record that it
  reached a limit. Delta Agent concludes it when a turn ended without a reply and
  a reading made after it shows the plan used up, so that can take a few minutes.
- **Pinned account and platform.** A template can pin its agent platform,
  model and effort; a template whose platform is Claude Code, or OpenCode on a
  `claude-agent/<model>` model, can also name the Claude account its tasks run
  on. Schedules and triggers have no account setting of their own and use their
  template's pin, or the one in the [settings kept from a named
  agent](/docs/user/concepts/agents.md#settings-kept-from-an-agent). A choice
  made for the task itself wins; otherwise the template's pins apply, then the
  kept settings', then (for a Claude account only) a same-kind
  parent task's account; without a stage default, the platform is the
  configured default (`[agents] default`, else the first enabled platform).
  **No pin** defers to the next source, while **Default** is an explicit pin:
  a Default template overrides a named account in kept settings, and Default
  there overrides a named parent account. If a pinned named account is removed,
  new tasks that use that pin are refused, never moved to other credentials,
  until the pin is changed or removed.
- **Wrong-account warning.** An added account reaches Claude as
  `CLAUDE_CONFIG_DIR` in the pane's shell (the default account runs without it,
  so Claude keeps reading `~/.claude.json`), so a `claude` shell function or alias could drop it.
  (An account whose sign-in Delta Agent holds is passed by its token instead, which
  a wrapper cannot swap for another account's files; an account added with no
  config directory does not start without its stored sign-in.)
  Delta Agent clears such an override in the task pane (bash, zsh, POSIX `sh`
  family, fish) before herdr types `claude`, so your own wrappers stay in place
  for your own terminals. As a fallback, when
  a run's log turns up under another account (or its log names another signed-in
  account), the conversation and timeline show a warning naming the account
  that really ran, and the conversation is read from that log. With a stored
  sign-in the token decides which account's plan a run spends, so that
  mismatch warning is skipped (the log is still read from where it is).
  `delta-agent doctor` notes when `claude` is a shell function or alias.

### Keep the session on another Claude Code account

When you switch a task from one Claude Code account to another, **Switch
subscription…** asks what happens to the session:

| Choice | What the agent knows afterwards |
| --- | --- |
| **Keep the session** | Everything it read, ran and said. It picks the work up where it stopped |
| **Start a new session** | A brief with the conversation so far; a long one is shortened |

Before you keep it:

- **It is shared.** Everything in the session, also what the agent read from files,
  goes to the other account. Who manages that account may be able to read it.
- **Claude Code can ask you to confirm.** The task then waits for you with "This
  session belongs to another account". Choose **Copy to … and continue**, then
  **Continue**. If you would rather not, choose **Exit Claude Code**; **Retry** then
  starts a new session.
- **Background work ends.** Commands and subagents that still ran stop, as with any
  switch. The agent is told to check where the work stands.

When the session cannot go on, a new one starts by itself and the conversation says
so. Other agents, and a switch to another agent, always start a new session.

## Subscriptions and models you prefer or block

Under **Settings → Subscriptions → Your order and blocks** you say which
subscriptions and model families you like best, in order, and which must never be used for your
work. The settings are yours alone: other people in a project keep their own.

Each subscription shows how much of it is used. **Usage unknown** means there
is no reading, or only an old one: it says nothing about what is left.

**Settings for** picks what you are setting:

| | Applies to |
| --- | --- |
| **All your work** | Every project and agent of yours |
| **A project** | Your work in that project |
| **An agent** | Chats with that [agent of yours](/docs/user/concepts/agent-mode.md#your-agents) |

- **Order.** The most specific one counts: an agent's own order, else the
  project's, else the one for all your work. Subscriptions and families are
  separate, so a project can change only one of them. It counts when
  [Delta Agent chooses](#when-delta-agent-chooses).
- **Never use.** Blocks add up. A project or an agent can block more, and
  cannot allow what you blocked for all your work. Each block says where you
  set it.
- **A family or one version.** Blocking Opus covers every version, on every
  platform and provider. Blocking one version leaves the family on the newest
  one that is left. A model without a family is blocked by its exact id.

What a block does:

- **You pick it yourself:** the task starts. The picker marks the choice and
  says that you blocked it. Tasks, schedules, templates and triggers that
  already use it keep working.
- **An agent names it**, for a subtask or over the API: refused, and the agent
  is told why. A subtask that names no model takes its parent's.
- **Agent chat** never runs on what you blocked, for all your work or for that
  agent, and its picker leaves it out. Where you chose nothing, it moves to
  what is left of the accounts and models you prefer. A chat with a choice you
  blocked later refuses the message, skips a scheduled question and asks you to
  [pick another](/docs/user/concepts/agent-mode.md#the-model-of-a-chat).

A project's own limits on accounts and platforms always apply on top. A block
covers the model a task starts with, not one that the agent's CLI picks by
itself, for example for its own subagents. With
[user accounts](/docs/user/concepts/accounts.md), a task that a schedule or
trigger starts follows nobody's blocks.

## When Delta Agent chooses

An agent that creates a task can leave the subscription, model and effort to
Delta Agent. It says how hard the work is (small, normal, hard or very hard)
and why. Delta Agent then takes what suits the work, passes over a
subscription that is almost used up, and follows your order of families and
subscriptions, and after that the most room.

- **Not costlier than needed.** Small work does not go to Opus because Opus
  happens to have room.
- **Running tasks count.** Several tasks started together spread over your
  subscriptions instead of all landing on one that is nearly full.
- **Unknown usage** is never read as empty: a subscription with a known 5%
  left goes first.
- **What you named stays.** Ask for Opus or for one subscription and the rest
  is chosen around it. If you blocked it, the agent is told so.
- **API keys** are used only in a project with a monthly limit, **extra
  usage** only where the project allows it.
- **Nothing left:** no task is created, and the agent hears when the first
  suitable subscription resets.

The task shows it under **Why this model**, for example "Opus 5.6, high: hard
task, 62% of the weekly limit left", with the agent's reason. Everyone in the
project can read that; it does not say what you prefer or block. The choice
is made once. If the subscription fills up later, the task waits in the
[queue](#limit-aware-queue) like any other.

## Usage cost

A run's cost is what the same work costs at API list prices. Claude Code
reports that figure itself, but only as its agent exits. Codex reports tokens
only, and OpenCode reports zero for a model it reaches through a subscription
(OpenCode Go, a ChatGPT or Claude login), so Delta Agent prices their tokens from
the [models.dev](https://models.dev) catalog, the one OpenCode prices from.
Antigravity CLI reports tokens only, so its runs show a cost of zero:

- **Claude**: each API call at the model that answered it (a subagent's own),
  tiered by its prompt size, with a write to the one-hour cache at twice the
  input rate, as Claude Code bills it. A running task's cost rises with its
  calls; when the agent exits, Claude Code's own figure replaces the estimate.
  A resumed attempt starts from the cost of the exit it resumed and adds the
  list price of its own calls. An agent that was killed writes no figure, so
  its run keeps the estimate. The estimate leaves out the calls Claude Code
  never logs (session titles, summaries), so it runs a few percent below the
  figure the agent reports as it exits. A Claude Code task on an
  `opencode-go/<model>` model is priced from models.dev's `opencode-go` entries
  instead, including the per-model tokens of its exit record.
- **Codex**: each model call (one `token_count` record) at the model its turn
  names in `turn_context`, tiered by that call's prompt size, so a model switch
  or a long-context call is priced as billed. Cached input and reasoning are
  split out of Codex's input and output counters first. A Codex task on an
  `opencode-go/<model>` model is priced from models.dev's `opencode-go` entries
  too, never from OpenAI's list when Go lists no price.
- **OpenCode**: OpenCode's own cost where it records one, plus each assistant
  message it recorded at zero, priced at that message's model and prompt.
  When a session reports no cost at all, the tokens its messages do not
  account for (compaction summaries) are priced at the session's model.

A subscription does not bill these amounts; they show what the plan's usage
is worth and compare across agents. The binary carries a snapshot of the
catalog (`make pricing` refreshes it), and the server fetches the catalog at
most once a day into `<data dir>/pricing.json` so new models are priced
between releases. `[pricing] refresh = false` makes no request and prices
from that file if it exists, else from the snapshot. A model the catalog
does not list keeps a cost of zero.

Before Claude usage was summed over every API call, a Claude run stored only
its newest call's tokens. Live runs recount themselves, but ended runs keep
the undercount until you recount them from their session logs:

```bash
delta-agent doctor --fix-usage --dry-run   # list what would change; writes nothing
delta-agent doctor --fix-usage             # back up to backup_dir, then rewrite
```

Each attempt is counted up to its own end, so a resumed attempt keeps the
session total as of that moment and Insights still counts only its increase.
Where Claude Code wrote its exit record by then, the attempt also gets that
record's totals and cost, plus the list price of any call logged after it; a
run whose agent was killed before it wrote one, stored at $0 or at the cost
of the exit it resumed, gets the list price of its calls
(`FIX ... cost $0.0000 -> $1.2345`).
A run whose log is gone, or whose recount is lower than what is stored, is
left alone, with one exception. Before the boot-time recovery counted a run
up to its own end, it could store the whole session log on an earlier
attempt, so that attempt held a later one's usage and Insights gave the later
attempt none. When an earlier attempt's stored tokens and cost equal exactly
the shared log as it stood when a later attempt started, or the whole log,
and that count already includes a later attempt's usage, the recount lowers
it to its own figures (`FIX ... (held later attempts' usage: ...)`). Its cost
then comes from its own exit record and calls, because the stored cost was a
later attempt's.
Running it again changes nothing, and neither does a restart:
the boot-time transcript recovery and the `pane_lost` reconcile count a
Claude run the same way and never lower what is stored. The recount needs no
herdr and is safe while the server runs. Restore the backup it names to undo it.
It reads only this machine's logs, so a run on a remote runner is listed as
`SKIP` (the log is on a remote runner); runners came after the undercount it
repairs, and the server recounts a runner's ended Claude run on its runner
when it recovers or reconciles it.

The same command prices the ended Codex and OpenCode runs stored before
Delta Agent priced them (`FIX ... cost $0.0000 -> $1.2345`): each from its log up
to its own end, the way a live run is priced, so a resumed attempt keeps the
session's cost as of its end. It uses the cached catalog, or the snapshot, and
fetches nothing. A run that already has a cost keeps it, its tokens never
change, and a Codex run also gets the model its log names. A run whose model
has no list price is listed as `SKIP` and left alone.

It also counts the [context use](/docs/user/concepts/projects.md#insights) of ended Claude, Codex and
OpenCode runs stored before Delta Agent recorded it (`FIX ... context: start 31200, peak
287400, 3 compaction(s), 4 cache rewrite(s)`), from each run's log up to its
end, and from its own start when it resumed a session. A run whose log is
gone, or on a remote runner, is listed as `SKIP`.


