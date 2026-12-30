# Accounts and roles

## Signing in

Every API call needs a sign-in: the operator token, a
[user account](/docs/user/concepts/accounts.md#user-accounts-and-roles), or a run's own task token. The first
start makes the operator token, writes only its hex SHA-256 to config.toml
(`[server] token_sha256`) and prints a one-time link to the terminal and the
log. The link holds a code, not the token, so a log that agents can read gives
nobody a way in once you used it. If nobody opens it, the next start makes a
new token and link.

| You want to | Do this |
| --- | --- |
| Sign in another browser | Paste the token or a sign-in link, or run `delta-agent token url` |
| Get in without the token | `delta-agent token url`, as the user that owns the data directory: a one-time link, good for 15 minutes |
| Replace a lost or leaked token | Settings › Access › New operator token. It works at once, shows the token once, signs every other browser out and moves the secrets key along |
| The same from a shell | `delta-agent token rotate` (or `token new`), then restart the server; see [Secrets key](/docs/user/guides/secrets-key.md#secrets-key) for a locked key |
| Sign this browser out | Settings › Access › Sign out. It ends the session on the server too |
| Call the API from a script | `Authorization: Bearer <token>` or `X-Platform-Token` |
| Switch sign-in off | `delta-agent config set server.auth=off`, then restart. With stored secrets, first run `delta-agent secrets relock` with an empty second line, which unlocks their key |

With `auth = "off"` any program on this machine, agents included, can start
agents, answer their questions, mark work done and define checks as you, and
the secrets key is stored unlocked. Settings › Health and `delta-agent doctor`
warn about it, and the server refuses to start that way beyond loopback or
with a `public_url`. User accounts still ask for a sign-in.

**An install from before this default** that ran without a token keeps running
without one: its config.toml has no `auth` key. The server's log and Settings ›
Health say so, and **Turn sign-in on** under Settings › Access (or `delta-agent
token new` and a restart) switches it on.

The browser gets an HttpOnly `SameSite=Strict` cookie with a session, never the
token, for 30 days. Ten different wrong tokens from one address within 15
minutes are refused with `429 too_many_attempts` until the window passes;
signed-in browsers and sign-in links go on working. `[server] token` holds the
token in plain text instead of its hash, where every agent can read it. The
token also locks the secrets key; see [Secrets key](/docs/user/guides/secrets-key.md#secrets-key).

Sign-in keeps out what does not run as you. An agent on the host runs as your
OS user, so one that sets out to can still read your files, run `delta-agent
token url` or edit config.toml: give agents [an account of their
own](/docs/user/guides/agent-user.md#agent-user) or [containers](/docs/user/guides/container-isolation.md#container-isolation) to close that.

Cross-origin mutating requests are rejected unless the origin matches the
request host or is listed in `allowed_origins`. API requests are also rejected when the `Host` is
not loopback, the concrete listen address, or listed in `allowed_hosts`
(`403 host_forbidden`); the SPA still loads so a remote user can see the error.
Behind a TLS proxy the cookie is marked `Secure` from `X-Forwarded-Proto:
https`. `/api/health` and `/api/metrics` stay public but require an allowed
host. Encoded or non-canonical paths are rejected with `400 invalid_path`.
Merge refuses while another live task works in the checkout that has the base
branch checked out.

`GET /api/metrics` exposes Prometheus text: uptime, task counts by status,
active runs, SSE subscribers, dropped events, herdr health and per-method/status
HTTP request counts.

## User accounts and roles

One developer on one machine needs nothing here: without accounts everyone
who signs in with the operator token acts as one operator. A small team sharing a
dev box can give each person their own sign-in instead, so the timeline says
who briefed a task, who answered a dialog, who merged and who marked it done.

**Turning accounts on.** Create the first admin under **Settings → Users**
(signed in with the operator token), or on the server:

```bash
delta-agent user add ada --role admin --name "Ada Lovelace"   # asks for a password twice
delta-agent user add bob --role operator
delta-agent user list
```

From then on people sign in as themselves. The sign-in screen asks for a
username and password, and still offers the operator token when one is
set. Admins add, change, disable and delete accounts
under Settings → Users; `delta-agent user passwd|role|disable|enable|remove NAME`
does the same on the server, with the server running or not, which is the way
back in when the last admin's password is lost.

**The secrets key.** Without `[server] token_sha256`, accounts lock the key
that seals connection and secret values with admins' passwords and passkeys
alone: the first admin's password locks it. Once every admin has lost theirs,
every stored value is lost, which a password reset cannot undo. Set `token_sha256`
(`delta-agent token new`) first to keep a way back in; see
[Accounts without token_sha256](/docs/user/guides/secrets-key.md#accounts-without-token_sha256).

**Roles.** The server checks the role on every request (`403 role_forbidden`
otherwise):

| Role | Can |
| --- | --- |
| Viewer | read tasks, conversations, issues, artifacts, project files and history; cannot start, steer or answer an agent, and cannot read a stored secret's value |
| Operator | brief, steer, stop and retry agents, answer their dialogs, merge, open pull requests, mark work done, manage issues, schedules, triggers, skills and artifacts |
| Admin | everything an operator can, plus settings, projects, connections, secrets, checks, dialog rules, agent sign-ins, backups and users |

A viewer still reads most of what a project's files and its agents' output
hold: a transcript shows what an agent printed. Only Delta Agent's stored
secrets and connections are withheld, and the file pane keeps secret-looking
files from anyone below operator in that project: `.env` and `.env.*` (not
`.env.example` and the like), `.envrc`, `.netrc`, `.npmrc`, SSH and other
private keys, keystores, `credentials` files and anything under `.ssh` or
`.gnupg`. The tree says how many it left out; opening one is
`403 secret_file`. The match is by name, so it guards against an accidental
read, not against a secret kept under another name.
The line that holds is the one between viewer and operator. An operator
starts agents, and an agent runs commands as the user that runs Delta Agent (or
the [agent user](/docs/user/guides/agent-user.md#agent-user), or in a [container](/docs/user/guides/container-isolation.md#container-isolation)), so
an operator who wants to can reach what that user can. Treat the
operator/admin split as a separation of duties among people you trust, not
as a security boundary.

**Project membership.** A role applies in every project until an admin
limits it. In the user dialog under Settings → Users, **Only these projects**
gives an operator or viewer a role per project (Viewer or Operator, never
above their own role) and no access to the rest:

- Their project switcher, task and issue lists, search, Waiting on me and
  notifications hold only their projects.
- A task, issue, artifact, file or other row of another project answers
  `404`, as if it did not exist; a request that names another project, or
  none, is `403 project_forbidden`.
- A body cannot reach another project either: skill, memory, rubric,
  template, dependency, parent and checkout names must belong to the request's
  project (an unfiled row belongs to no project and is not shared). A limited
  person's or agent's `repo_path` must be the project's folder, below it, or
  one of its worktrees. A follow-up or subtask may also use the folder of the
  task it comes from.
- Pages that add up every project (Across projects, the platform spend
  policy, the webhook delivery log, usage resets, a pause or stop of
  everything) are closed to them.
- An operator who is a viewer in some project only reads there.

Admins always have every project, making someone an admin gives it to them,
and every account made before this feature keeps every project. Limiting an
operator separates duties: the agents they start still run as the server's
user, which can read other projects' checkouts unless
[containers](/docs/user/guides/container-isolation.md#container-isolation) or the [agent user](/docs/user/guides/agent-user.md#agent-user) keep it
out. For a viewer, membership holds. The token an agent gets for Delta Agent's
API is limited the same way, whoever started it: it reaches the project of
its own task and no other.

On the server, `delta-agent user` does the same. `--projects` names each project
(its name, id or directory) with the role there, when you add an account or
with `role` for one that exists; it replaces the list the account had.
`--all-projects` gives every project back, and `delta-agent user list` shows
each account's projects. A running server follows within 10 seconds.

```bash
delta-agent user add cy --role viewer --projects Atlas:viewer
delta-agent user role bob operator --projects "Atlas:operator,Pulse:viewer"
delta-agent user role bob operator --all-projects
```

**Attribution.** Every action a signed-in person takes is recorded under
their name: task and issue timelines, the messages and status lines they add
to a conversation (shown with their name to everyone else), dialog answers,
merges, rubric sign-offs and marking done. A task records who created it.
The operator token, used beside accounts, is recorded as "Operator token".
Agents, schedules and triggers are recorded as before.

**Time zone.** Under **Settings → Your account → Time zone** each person can
choose the zone Agent Work sources count days in and Insights counts weeks
in. Left empty, the zone of the browser they use decides; the operator token
and an installation without accounts always use the browser's.

**Personal API tokens.** Under **Settings → Your account** each person can
create tokens (`plu_…`) for scripts and the CLI. A token acts as its owner
with their role, is shown once, can expire, and is revoked there; disabling
or deleting the account stops it. Run tokens are unchanged: each agent run
still gets its own, and a run token never reaches the account routes. The
same page changes your password (which signs out your other browsers) and
lists your signed-in browsers.

**Agent subscriptions are per server, not per person.** A task runs on the
The agent CLI sign-ins of wherever it runs, whoever briefed it: your
`~/.claude`, `~/.codex`, OpenCode's and Antigravity CLI's files on this
machine, the container home, or the agent user's home. A team shares those subscriptions by default. To keep
usage apart, an admin adds each person's Claude account under **Settings →
Subscriptions → Advanced**, either with a config directory or with only a stored
sign-in (see [Sign-ins Delta Agent holds](/docs/user/concepts/sign-ins.md)); a person then picks
their own account when they brief a task, or a template pins it. Usage limits, billing and spend are counted per Claude account. Codex,
OpenCode and Antigravity CLI keep one sign-in per runtime, so on one server
they stay shared.

### Passkeys and single sign-on

Beside a password, a person can sign in with a **passkey** (a phone, a
security key, the laptop's own fingerprint or PIN) or through the team's
**identity provider** (OpenID Connect: Google Workspace, Microsoft Entra,
Okta, Keycloak, Authentik, …). All three end in the same signed-in browser.
Starting a passkey or single sign-on ceremony is limited to ten a minute
per client address for each method; more returns `429 too_many_attempts`.

**Passkeys.** Each person adds them under **Settings → Your account →
Sign-in methods**. A passkey signs in on its own ("Sign in with a passkey"
on the sign-in screen), and once an account has one, its password is always
followed by a passkey: a stolen password alone no longer gets in. A passkey
belongs to the address it was made at: Delta Agent at `localhost` and at a
tailnet name hold separate passkeys, and an IP address (`127.0.0.1`,
`100.x.y.z`) cannot hold any, so use a host name. Browsers allow passkeys
only over https, except on `localhost`. An admin's passkey can also
[open the secrets key](/docs/user/guides/secrets-key.md#admins-passkeys-open-the-key) after a restart.

**Single sign-on.** An admin sets the provider under **Settings → Sign-in**,
or in config.toml:

```toml
[auth.oidc]
issuer = "https://accounts.google.com"
client_id = "1234.apps.googleusercontent.com"
label = "Google"                    # the button: "Sign in with Google"
allowed_domains = ["example.com"]   # only verified emails of these domains
# allowed_groups = ["platform"]     # or members of a group (groups claim)
accounts = "link"                   # or "create": a new account on first sign-in
default_role = "viewer"             # the role of an account made that way
```

Register `https://<your Delta Agent address>/api/auth/oidc/callback` at the
provider as a redirect URI (Settings shows the exact value for the address
you are on; add one per address people use). The client secret is entered
in Settings only, never in config.toml: it is sealed with the
[secrets key](/docs/user/guides/secrets-key.md#accounts-without-token_sha256) like a connection value, and
while that key is locked single sign-on waits (the sign-in screen says so)
until an admin signs in with a passkey that opens it, or a password.
A provider that allows public clients needs no secret: PKCE protects the
flow. With `accounts = "link"` single sign-on signs in only people who
already have an account: by an identity they linked under Your account, or
by the account's email matching the provider's verified email. The domain
and group rules are checked at every sign-in, so someone the provider moves
out of the group stops getting in.

**Requiring it.** Under **Settings → Sign-in** an admin can require a
passkey or single sign-on for everyone (`[auth] require = "strong"`): a
password alone is then refused. Add a passkey or link single sign-on to
your own account first; Delta Agent refuses the switch otherwise.

**Getting back in.** A password an admin sets (Settings → Users, or a new
account) or that `delta-agent user add`/`passwd` sets on the server signs in
on its own for 24 hours, past the requirement and the account's own
passkeys: the way back for a lost passkey or a provider that is down, and
how a new account registers its first passkey. Your own password change
closes that window. `delta-agent user passwd NAME` works with the server
stopped, so it also covers a misconfigured provider. An account may have no
password at all (made by single sign-on, or by an admin without one); it
keeps at least one way to sign in, so its last passkey or identity cannot
be removed.

### Personal secrets

A project or shared secret is read by every task of the projects it reaches,
and any admin can change it. A **personal secret** is one person's own:
under **Settings → Your account → Your secrets** an operator or admin keeps
credentials (a personal GitHub or npm token) that only the tasks they own can
read (`/api/me/secrets`).

- **Whose tasks.** A task belongs to the person who briefed it; a task an
  agent created (a subtask, or one made through the API with its run token)
  belongs to whoever owns the agent's task. A task a schedule or trigger
  starts on its own, or one briefed with the operator token, belongs to
  nobody and reads no personal secret.
- **Where.** A personal secret reaches every project, or only the ones you
  pick, like a shared secret. In your tasks it is used instead of a project
  or shared secret of the same name, and the task's `## Secrets` section
  lists it like any other.
- **Nobody else.** Other people, admins included, do not see it in any list,
  cannot change or delete it (`/api/secrets/{id}` answers 404), and their
  tasks cannot read it. Reading it through your task's secret route as
  another person, or with the operator token, answers
  `403 personal_secret`. A viewer keeps none: they start no task. A personal
  secret never asks first, since you would be the one to answer.
- **What it does not stop.** It is a rule the server enforces, not a key
  only you hold: the server opens it with the instance key, so whoever can
  act as the server's OS user can reach it (see the roles above: an operator
  starts agents that run as that user), and anyone who may steer your task
  can ask its agent to use the value. Its value is masked in every project
  it reaches, like any secret.
- Deleting your account deletes your personal secrets.
