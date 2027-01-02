# Everyone brings their own subscription

Status: **decided on 2 January 2027**. Nothing here is built yet.
It works out one decision of [claude-sign-in-policy.md](claude-sign-in-policy.md):
on a server with several people, nobody's subscription runs work for somebody
else. This is the project's own reading of public pages, not legal advice.

## In short

1. Every account is **personal** (one owner) or **shared** (an API key only).
2. A personal account runs only its owner's tasks, and only the owner talks to
   the agent there. One check in front of every run and every message holds
   this, whatever route the request came by.
3. A member signs in from the browser, with Claude Code's own sign-in, in a
   sandbox home that only the tasks of that account get.
4. A shared API key has a list of people and a monthly limit for each.
5. The same rule holds for ChatGPT, OpenCode Go, Antigravity and Mistral.

With one person on the server [nothing changes](#one-person-on-the-server).
"Several people" below means a second enabled user account.

## What was decided

| | Question | Decision |
| --- | --- | --- |
| A | May an admin of the machine technically be able to reach a member's sign-in? | **Yes, and the sign-in page says so.** No page or route of Delta Agent shows it, but whoever controls the server's system account can read its files, also through a task on the host. A member who does not accept that uses their own machine as a runner |
| B | Who may run tasks on the host? | **Only an admin**, once a personal account of somebody else is signed in on that machine. A task on the host can read every sign-in there |
| C | May a colleague reply to a task that runs on my subscription? | **No.** They can read, review, merge, stop and mark it done. To go on with it they take it over on an account of their own |
| D | May a schedule or trigger use a subscription? | **Yes, that of the person who set it up**, or a shared API key |
| E | Do existing accounts get a transition period? | **No, on a server with several people**: a subscription without an owner starts nothing until its owner claims it. Running turns finish, and queued tasks wait. **A server with one person notices nothing** |
| F | Does the rule hold for the other subscriptions? | **Yes, for all.** Their terms say much the same ([below](#other-subscriptions)) |

## One person on the server

This is how most people run Delta Agent, and an upgrade must not touch it.

One person means at most one enabled user account: sign-in off, only the operator
token, or one account with the operator token beside it. Then everything without
an owner is that person's: accounts, tasks, schedules, triggers and what the
operator token does. So for them:

- no question, notice, claim or new sign-in, and no owner in the interface;
- `~/.claude` and every other account folder stay where they are;
- tasks run on the host as now, and each menu shows what it showed;
- schedules and triggers keep running on the account they have;
- an API key needs no list of people and no confirmation.

The upgrade only adds empty columns. Owners are written when a **second** person
is added, in the same transaction: all that has no owner goes to the first
person, running tasks, schedules and triggers included, so their work goes on.
The form for the second person says what changes. From then on the operator token
is nobody, and uses a shared key.

The first account should be the person's own; the form says so. Delta Agent
cannot see that somebody made it for a colleague and goes on with the operator
token themselves.

An account that *has* an owner is never used for somebody else, also when the
owner is disabled and one person is left.

## Who owns an account

An account gets `owner_user_id`. Its kind follows from how its runs sign in, not
from the billing mode, which a person types in and can get wrong:

| Signed in with | Kind | Who may use it |
| --- | --- | --- |
| Claude Code's own sign-in, whatever plan (Pro, Max, Ultra, a Team or Enterprise seat) | Personal, always | The owner |
| An API key that a member stored for themselves | Personal | The owner |
| An API key that an admin stored as shared | Shared | The people on its list |
| Not known | Personal without an owner | Nobody |

A sign-in with Anthropic Console inside Claude Code looks like the first row and
is treated so. Anthropic's pages do not say whether several people may use one
Team or Enterprise seat; a seat belongs to one member, so it is personal too.

An admin sees that a personal account exists and whose it is, and can remove it.
They cannot use it, give it away, or see its plan usage. Others see "Anna's
Claude plan" on a task, never an email address. The project's
`allowed_claude_accounts` stays as a further limit on shared keys. A project can
also refuse personal accounts altogether.

## Who a task belongs to

Today `taskOwner` walks from a task to the person who briefed it. Schedules and
triggers have no person, so their tasks have none.

| Work | Owner |
| --- | --- |
| A task, bake-off or issue a person starts | That person |
| A subtask, or a task an agent makes | The owner of the agent's task |
| A task from Agent mode, also with an agent somebody shared | The person in the chat |
| A schedule's or trigger's task | The owner of the schedule or trigger |
| Work of the operator token, with several people | Nobody: a shared key that is open to work without an owner |

`task.owner_user_id` is stored when the task is made and `taskOwner` reads it.
Only taking a task over changes it. Personal secrets follow the same owner, so
after a take-over the agent has the new person's and no longer the first one's.

**Schedules and triggers.** The owner is who set it up. Somebody else who changes
its brief, agent, account or secret, or switches it on again, becomes the owner,
and it moves to an account of theirs or a shared key; the form says so before
saving. They cannot press **Run now** on one that uses your subscription.

A call with a trigger's secret counts as its owner's own work, because they chose
what it does and who gets the secret. Delta Agent cannot see who calls. The form
therefore says: whoever has the secret starts work on your plan, so give it to
your own systems only; for a trigger that other people set off, use a shared key.

**Taking over.** "Continue on my account" on the task makes the colleague the
owner, and always starts a new session with the conversation as its brief, as a
switch does. The old session stays in the first person's home: a switch that keeps
the session is only for two accounts of the same person.

## The check

`mayUseAccount(account, owner, actor)` is pure and fails closed: an unknown
account, a missing owner or a read error is a no. Only with one person does a
missing owner mean that person.

- A **run** needs `task owner = account owner`, or a shared key whose list has
  the task's owner. Work without an owner needs a key that is open to it.
- **Anything that makes the agent go on** also needs the actor to be that owner:
  a message, an answer to a question or a permission request, a key press, a
  retry, a start from the queue by hand. Without an actor the server itself goes
  on with the owner's work, such as a subtask's outcome or a due schedule.
- **Stop, review, merge and mark done** stay open to the project, as now.

It runs at four places. The first three decide; the last is the net:

| Where | Covers |
| --- | --- |
| `startCreateRun` (`run.go`), the only caller of `CreateRunStarting` | Every new run: start, queue, retry, resume, switch, move |
| `deliverPrompt`, `AnswerDialog`, `SendKeys` | Every message, answer and key to a live agent |
| The admission of a chat turn, `claudeChat` and its Codex twin | Agent mode: replies, reports, scheduled chats, news of tasks |
| `runAgentLogin` and the sandbox home | No sign-in is opened or mounted for anybody else |

Create, edit, switch and automatic choice check too, only to refuse early with a
clear text. A refusal is `403 account_not_yours`. A queued task gets the hold
`account_not_yours` and says what to do.

Automatic choice, the account menus and `GET /api/limits` contain only what the
person may use. A shared agent's default account counts only when it is a shared
key; else the chat uses the person's own account for the same model. The
fallback to the server's default account (`workAccounts`) goes away with several
people.

## The test

`TestNoRouteStartsOnAnotherPersonsSubscription`: Anna owns a subscription. Ben (a
member), an admin, the operator token and the run tokens of Ben's tasks try every
route below. Each must leave no run, no delivered text and no opened sign-in.
The same table run as Anna must succeed, so the test cannot pass by refusing all.
A call with the secret of Anna's trigger runs as Anna; once Ben has changed that
trigger it no longer does.

`TestOnePersonNoticesNothing` runs the same table on an upgraded database with
nothing but rows without an owner, for each kind of single use: sign-in off, the
operator token only, one account, and one account with the operator token. Every
route must work as before, without a notice. It then adds a second person and
expects the first one's tasks, schedules and triggers to go on.

| Group | Routes |
| --- | --- |
| New work | task, subtask block, sub-issue, issue start, bake-off, automatic choice, template, kept settings |
| Going on | start, queue, retry, resume after a restart, message, answer, permission, keys, auto-answer rule |
| Changing | edit, switch, move to a runner, take over, a project's allowed accounts |
| Automation | schedule and trigger (due or called, **Run now**, edited, switched on, new secret), missed run, automation follow-up |
| Agent mode | reply, report, scheduled chat, shared agent, plan step, retry or message by an agent, news of tasks |
| Elsewhere | remote runner, runner pool, plan usage reading, OpenCode on Claude Agent |

Two more tests keep the table complete. One walks the server's routes: each that
changes something is in the table or in a list of routes that start nothing, so a
new route fails until somebody places it. The other reads the source and fails on
a new caller of what reaches an agent: `CreateRunStarting`, `AgentPrompt`,
`AgentSendKeys`, `PaneSendText`, a turn of a structured session (Codex and
Claude Code) and the chat jail.

## How a member signs in

**In the browser.** Settings › Subscriptions › **Connect my Claude plan**:

```mermaid
sequenceDiagram
    actor M as Member
    participant D as Delta Agent
    participant C as Claude Code, in the sandbox
    participant A as claude.ai
    M->>D: Connect my Claude plan
    D->>C: claude auth login, in this account's new home
    C-->>M: Anthropic's link, in a terminal on the page
    M->>A: signs in, in their own browser
    A-->>M: code
    M->>C: pastes the code in the terminal
    C->>A: exchanges it, keeps the sign-in in its home
    D->>C: claude auth status
    D-->>M: connected
```

Claude Code is unmodified, and no sign-in method is taken away. Delta Agent
passes the terminal through. It does not read, log or keep what goes over it, and
only the member's own browser session can open it: no admin, no run token.

Tried on 2 January 2027 with Claude Code 2.1.358 in an empty home: it prints the
link and waits for the code, without a browser on the machine. A wrong code is
asked for again. A complete sign-in was not tried; that needs a real account.

**Where it is kept.** The project sandbox already gives Claude a home that no
other agent's tasks see, `<data dir>/sandbox-homes/claude`. All Claude tasks
share it, so today everyone's would. It becomes one home per account:

```
<data dir>/sandbox-homes/claude/<account id>/home
```

A run mounts the home of its own account and no other. Tasks of one person still
see each other's sessions there. They cannot each have a home: Claude Code renews
its sign-in with a token that works once.

| Who | Can they reach Anna's sign-in? |
| --- | --- |
| Ben's task or check in the sandbox | No, it is not mounted |
| Ben's task on the host | Yes, so these are refused (B) |
| An admin, through Delta Agent | No route shows it. New: a project folder inside a sign-in home is refused. Today `refuseStateExposure` refuses only a folder that *contains* the data directory |
| An admin's task on the host, or anyone with the server's system account | Yes (A) |
| Anna's own task | Yes, as on her own computer |
| A backup | No, it holds the database only |

So a personal Claude sign-in on a server with several people runs **only in
projects in the sandbox**. A start on the host is refused with that reason,
except for an admin on their own account.

**Agent chat** does not fit yet. `chatLogin` reads the access token from Claude
Code's folder and passes it on, which is close to what Anthropic forbids
("collect, store, or intermediate"). Its jail should get the account's home
instead, so that Claude Code reads its own sign-in. For one person the chat keeps
working on the sign-in they have, without a new one.

## A shared API key

- **Adding one** is an admin's. They confirm that it belongs to an organization
  under Anthropic's Commercial Terms and not to a personal account. Who confirmed
  it and when is stored. Delta Agent cannot check it: the key does not say.
- **Who.** An admin picks projects and people, and whether work without an owner may
  use it. A new key is open to nobody.
- **Spend.** A monthly limit per person and key, with one default. Every run
  stores whom it was for (`run.owner_user_id`), so chat and subtasks count and a
  take-over does not move earlier spend. At the limit new runs and messages wait
  with `person_budget_reached`; the server's and project's limits still apply.
- **The limit is not a wall.** Each task gets the key as a variable, so its agent
  can read it. Until the gateway adds the key outside the sandbox, people on the
  list are people trusted with the key. A spend limit on the workspace in
  Anthropic's Console is the hard stop, and the form says so.
- A company may share a key with its own people. Paying for outsiders' use is what
  Anthropic calls intermediating, and is not allowed.

## Existing accounts, and a member who leaves

**Upgrade, one person, and adding a second:** see
[One person on the server](#one-person-on-the-server).

**Upgrade, several people already:**

| | What happens |
| --- | --- |
| An account with an API key | Shared, open to the projects and people that could use it, and to work without an owner. An admin is asked to confirm the organization; it works meanwhile |
| A subscription | No owner, and it starts nothing. An admin may claim it as **their own**, never assign it to somebody else |
| Its folder is on the host, such as `~/.claude` | Works for an admin who owns it. A member signs in again in the sandbox |
| A schedule or trigger on an API key | Goes on |
| A schedule or trigger on a subscription | Off, with a reason, until somebody takes it |

Nothing is deleted. The upgrade notes and a notice for admins say what waits.

**Disabled:** running agents on their accounts stop, queued tasks wait, schedules
go off. Enabling them again restores it.

**Deleted:** the same, then Claude Code signs out (`claude auth logout`) and the
home goes. Conversations stay in Delta Agent, and a colleague can take tasks over.
They are told to end the session in their Claude account too, in case signing out
failed. Somebody removed at the identity provider must end up here as well; that is
separate work.

## Remote runners

A runner gets an owner or is shared, which replaces the yes-or-no `own_machine`
that comes with the removal of setup tokens.

- On a runner with an owner, only that person's tasks run, on their own accounts
  or a shared key. They sign in on that machine themselves.
- On a shared runner only shared keys work.
- A member may add a runner for themselves; today that is an admin's.
- The server sends a runner only the key of the run it starts, as it does now.

This is also the way out of (A): the sign-in never leaves the member's machine.

## Other subscriptions

Read on 2 January 2027.

| | What the terms say | Sign-in that fits |
| --- | --- | --- |
| [ChatGPT](https://openai.com/policies/terms-of-use/) | "You may not share your account credentials or make your account available to anyone else" | `codex login --device-auth` in the account's home |
| [OpenCode Go](https://opencode.ai/legal/terms-of-service) | No use "on behalf of or for the benefit of any third party". The plan covers the member who subscribed | Their own key, stored as personal |
| [Antigravity](https://antigravity.google/terms) | No "sharing, pooling, or reselling individual entitlements across multiple users" | `agy login` in the account's home |
| [Mistral](https://legal.mistral.ai/terms/row-consumer-terms), outside Europe | "you may not share your account with any other person". The European text could not be read | Their own key, stored as personal |

Delta Agent knows one ChatGPT account per server now, so each of these first needs
accounts as Claude has them. Until that is built, the one sign-in has one owner on
a server with several people: whoever claims it.

## What Anthropic asks besides

Read again on 2 January 2027, on the
[legal page](https://code.claude.com/docs/en/legal-and-compliance):

- Running Claude Code for end users "requires agreeing to our Commercial Terms of
  Service". Whether that covers a company that hosts Delta Agent for its own staff
  is not said. The user documentation should name it. What was decided for the
  published image is in
  [the policy note](claude-sign-in-policy.md#the-container-images).
- Each end user signs in with "their own" key or plan. This design does that.
- It does not say whether the file Claude Code itself writes on a server counts as
  the host storing it. The design takes it that it does not, because the page
  allows a person to sign in where "a platform hosts Claude Code".
- The European consumer terms allow Free, Pro, Max and Ultra for non-commercial use
  only. A company's people need Team or Enterprise seats, or an API key.

Only Anthropic can settle these. Ask them before advertising this to companies.

## Building it

Each step can be released by itself. After the first, no route uses somebody
else's subscription.

| | Step | Needs |
| --- | --- | --- |
| 1 | Owners, also of the one sign-in each other agent has; the check at the four places; both tests; claiming, taking over, disabled and deleted people | The removal of setup tokens |
| 2 | A home per Claude account that no project folder can point into, sign-in from the browser, host starts for admins only, Agent chat in that home | The project sandbox, and sandbox or host as a project's choice |
| 3 | Shared keys with limits per person. Step 1 has the list of people | 1 |
| 4 | Runners with an owner | 1 |
| 5 | The other subscriptions | 1 and 2 |

Between 1 and 2 a member has no subscription on the server yet: they use a shared
key. A general **Connect** button for agent apps can use the terminal of step 2.
