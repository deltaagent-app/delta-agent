# Privacy and offline mode

Delta Agent collects **no telemetry**. Its release check is opt-in and off by
default: nothing contacts the release host until an admin enables **Settings ›
Updates** or clicks **Check now**, or someone runs `delta-agent update`. A
loopback listener limits who can reach the server. It does not prevent the
server from contacting other services.

## Turn off outbound integrations

An admin can turn on **Settings › Server › Offline mode**. This applies to
every project and survives a restart. To require it from the first start,
put this in `config.toml` before starting Delta Agent.

```toml
[network]
offline = true
```

The default is false. A file value of true cannot be relaxed through the
API. Change the file and restart, then reset any saved override in Settings.
Run `delta-agent doctor` or open **Settings › Health** to check the effective
policy. The network facts use local configuration and stored records.
“On” means configured or allowed, without a connectivity test.

Offline mode stops new requests, including manual tests. Requests and
commands already running can finish. Pending deliveries and holds wait,
new outbound notifications are skipped, and tracker changes may sync when
you go online again. Local desktop alerts still work. Limits no longer
hold up the queue. Costs use cached or built-in prices. To stop only the
daily catalogue download, turn off **Refresh model prices** or set
`[pricing]` to `refresh = false`.

Before switching, make sure you can sign in without your identity provider.
Runner connections close and their agents keep running independently.
The server refuses incompatible settings at startup or on a live change.
Use a local runtime, certificate files or proxy TLS instead of ACME, and
disable task containers first. Delta Agent never silently removes TLS or
switches isolated tasks to host execution.

## What goes out

The table describes normal online operation. Some hosts depend on the
connected accounts, project, Git configuration or service you choose.
The same operations on a runner use that machine's credentials and network.

| Feature and destination | When | What leaves the machine |
| --- | --- | --- |
| **Updates** · release manifest URL (`[updates] url`, or the address the binary was released with) and the release's install script and files | Only when **Settings › Updates** is on (at most once a day), when an admin clicks **Check now**, or when `delta-agent update` runs. Off by default. | GET of the static release manifest (`latest.json`) with standard HTTP headers and no identifier, then for `delta-agent update` the install script and the release archive, `SHA256SUMS` and its signature when `cosign` is installed. The installer downloads the release files as a normal install does. Offline mode refuses every request. |
| **Pricing** · `https://models.dev/api.json` or `pricing.url` | On startup if the cache is missing or stale, then daily. A failed fetch retries after an hour. | GET for the full catalogue with standard HTTP headers. No model selection, usage, credentials or project data added by Delta Agent. |
| **Models** · `https://opencode.ai/inference/go/v1/models` | Claude's or Codex's model menu, and a Codex start on an OpenCode Go model, while Delta Agent holds an OpenCode Go key; the menu only with Other models on for that agent. Cached for five minutes. | A GET for OpenCode Go's public model list with standard HTTP headers. No key, prompt or project data. The agents' own model calls go to the model APIs, not through Delta Agent. |
| **Limits** · `api.anthropic.com`, the Codex provider via `codex app-server`, and the OpenCode service in `service.json` | Panel polls, manual refresh, queue and account checks. Healthy readings are cached for five minutes for Claude and a minute for the others. A reset requires a separate action. | Claude sends the OAuth bearer, beta and client version headers to `/api/oauth/usage`. A stored sign-in Delta Agent holds is used directly: its OAuth token is sent to the usage and reset endpoints without reading local files or refreshing Claude Code, and a stored API key has no plan usage. Usage reported by a run on a stored token is read from a local file and sends nothing. Without a held sign-in, Claude Code's `.credentials.json` or Keychain credential is read and its CLI may refresh the sign-in. Reset also reads `/api/oauth/profile` and posts the organization, program, grant and request IDs. Codex receives rate-limit RPCs over stdio, including a credit ID and idempotency key for redemption. It can fall back to local logs. OpenCode receives Basic auth and a GET for `/api/experimental/usage/limits` and can query its provider. No prompts are needed. |
| **Sign-ins** · `api.anthropic.com` | Storing a Claude account's held token or API key, reading its plan usage or reset, and starting a run of an account that has one, to check that the credential belongs to that account. The answer is cached per credential. | The credential in the `Authorization` (OAuth token) or `x-api-key` (API key) header on a POST to `/v1/messages` with an empty JSON body, which Anthropic rejects before running a model; Delta Agent reads the `anthropic-organization-id` response header. Usage and reset requests send the stored bearer token directly. Offline mode refuses the check, and storing or starting continues without it. |
| **Webhooks** · configured HTTP(S) URL, including Slack, Teams, Discord and ntfy | Matching events, digests, quiet hours releases, retries, redelivery and tests | URL credentials or topic and a formatted message or JSON. Depending on the event, this can include task IDs, titles, status, repository paths, errors, profile, question excerpts, schedule or budget details, timestamps and links. A scheduled Agent run sends the thread's ID and the outcome, and its answer only when its owner opted in. |
| **Email** · configured SMTP or SMTPS server | Same routing as webhooks | SMTP authentication if configured, sender, recipients, subject and notification text. |
| **Push** · browser-selected push service at the subscription endpoint | Device registration or renewal by the browser, then matching events, tests and retries | Browser subscription and application public key. Delta Agent sends VAPID authorization, delivery metadata and an encrypted message with notification text, links and actions. The service worker posts replies and subscription data back to Delta Agent. |
| **Voice** · the endpoint in Settings › Server › Dictation or `[voice] transcribe_url`: on this machine (such as whisper.cpp's server) or a hosted speech API | Only after an admin sets the endpoint, and then each time a person stops a dictation recording in the Agent chat, an admin presses **Test**, or `delta-agent doctor` runs. Off by default. | The recording (16 kHz mono WAV, at most three minutes; one second of silence for a test or doctor) as a multipart upload with the configured model and language, plus a key as a bearer token when one is set: the one sealed in Settings for that endpoint's host, else `api_key_file`. Nothing about the person, thread or project. Redirects are refused. Offline mode refuses an endpoint on another machine and allows one on loopback. See [Voice](#voice). |
| **Research** · public web pages, and the web search of the default Claude Code account's provider | Only in an Agent thread whose owner turned on **Web research**, for each message sent and each scheduled run started while it is on. Off by default. | The search runs at Claude's provider, inside a Claude Code call that gets the newest messages of the thread (about 32 KiB), never its attached files or Work sources, and sends short queries the model writes. A thread on Codex does not search: only the pages the person named are read. The server then reads up to six pages, those the person named and those the search returned: a GET with a generic user agent, no cookie, credential or referrer, and no proxy. Addresses on this machine or a private network are refused, redirects included. See [Web research](#web-research). |
| **Replies** · Anthropic through Claude Code, or OpenAI (`chatgpt.com`) through `codex app-server` where a person chose Codex | A message, report or scheduled run of the Agent chat. | What the turn is sent: the messages of the thread, its files, Work sources and web pages, the agent's instructions, and the answers of the tools the model calls. The CLI runs in a jail without the host's files and sends it with the account's access token. Codex also asks for its model list, account status and installed plugins. Its jail never holds the refresh token: an attempt to renew the sign-in goes to Delta Agent itself, which refuses it. |
| **Trackers** · `api.github.com`, `gitlab.com/api/v4`, `api.linear.app/graphql`, configured Jira Cloud site (`*.atlassian.net/rest/api/3`) or configured GitHub/GitLab host | Test, link, import, export, issue or comment changes, manual sync and enabled sync roughly every five minutes | Token or API key (Jira uses email and API token), repository/project or team, filters and cursors. Writes can send titles, descriptions, labels, status, comments and references. GitHub and GitLab can use the local CLI login. |
| **Git** · project remote and its configured credential or SSH helpers | Clone, fetch, pull, push for a request, also when an agent in Agent mode [pushes a branch](user/concepts/agent-mode.md#let-an-agent-push-a-branch); comparing the branch of a task with the remote when such an agent reads that task. Optional auto-fetch checks a visible file pane every five minutes when stale. | Repository path, authentication, refs and object negotiation. Push uploads branch commits including their files and history. |
| **Skills** · `github.com/owner/repo.git` | Scan, import or update GitHub skills | Shallow Git clone or fetch with the requested repository and ref. Git configuration can rewrite the host or supply credentials. |
| **Packs** · configured git repository URL (or GitHub shorthand `owner/repo`) | Preview or import a portable pack from a git URL (UI or CLI) | Shallow Git clone or fetch with the requested repository and ref. Git configuration can rewrite the host or supply credentials. |
| **Requests** · GitHub, GitLab or Azure DevOps via `gh`, `glab` or `az`; configured Gitea/Forgejo host or Bitbucket Cloud API | Create a pull or merge request, look for the open one of a branch, look up an external request after a task settles or during listing, read reviews and CI, or check CLI sign-in | CLI authentication or project connection credentials, organization/repository, branch names, request IDs and queries. Creation also sends title, body and options after Git push. |
| **OIDC** · configured issuer and its advertised authorization, token and signing-key endpoints | Provider check, single sign-on and account linking | Discovery and key GETs. Browser sends client ID, callback, scopes, state, nonce and PKCE challenge. Code exchange includes the code, verifier, callback and configured client credentials. |
| **ACME** · Let's Encrypt or the configured CA | Automatic certificate issue and renewal | Account public key, contact email if set, public hostname, challenge data and certificate request. Certificate files need no CA calls. |
| **Images** · Docker or Podman engine, image registries, build sources and package mirrors | Task image preparation, CLI container commands, relay setup and doctor probes | Engine commands, image names, build context and arguments, registry credentials where configured. Builds may use npm, apt and arbitrary destinations in a project's build instructions. |
| **Features** · devcontainer OCI registries, token realms and HTTPS tarball hosts | Preparing a project image with features | Registry, repository, tag or digest, blob and archive paths, auth scope and applicable registry credentials or tokens. |
| **Gateway** · model APIs and sign-in hosts plus configured allowlist | Container and project sandbox proxy requests and network probes | DNS names and ports, forwarded HTTP requests or CONNECT tunnels carrying agent traffic. Full or host networking lets processes connect directly. See [container networking](user/guides/container-isolation.md#container-isolation). |
| **Runners** · operator-selected Delta Agent URL | A separately launched runner connects and reconnects. Server calls use that inbound tunnel. Container API forwarding uses the server address. | Runner token, machine and CLI facts, commands, task context, credentials needed for execution, worktree transfers, files, usage, events and logs. A server in offline mode refuses runners. Stop the separate runner to stop its own connection attempts. |
| **Runtime** · local host or herdr socket, the local socket of a Codex run over structured messages (on the machine the run is on), optionally herdr's remote target | Session startup, control, attach and reconcile | Terminal input and output, prompts, launch environment, session and pane data. Local sockets remain available offline. |
| **Connections** · the address of an MCP connection | A task in the project sandbox lists or calls a connection's tools, or an admin clicks **Read the tools**. Other tasks' agents contact the server themselves. | The connection's headers, tokens included, and the tool's name and input as the agent wrote them. Redirects are not followed. Offline mode refuses these calls. An MCP server that is a program runs in a sandbox of its own and makes its own requests. |
| **OpenCode** · loopback only | Inspect a running OpenCode agent's MCP list | Local service authorization and working directory. Proxying and redirects are disabled. This is separate from allowance polling. |
| **Doctor** · configured listener and forge CLIs | Local port conflict check and full health checks | GET of `/api/health` without a token to identify a listener. Forge sign-in checks can use CLI credentials. Offline skips forge probes and only checks a loopback listener. Agent CLI checks run locally. |
| **Controls** · Delta Agent address from a flag, environment or listener | Explicit `delta-agent pause`, `resume`, `stop-all`, `task`, `issue`, `project` and `mcp` commands | Operator or task token, project selection, action, task/issue text and artifact fetches. Offline clients require a loopback target and refuse redirects. |
| **Panel** · Delta Agent origin | Browser UI, event stream, API and service worker | Session cookie or sign-in credentials and the data you view, upload or download, including ZIP exports. Fonts and UI assets ship locally. Access from another machine still crosses the network. |
| **Transport** · DNS resolver, configured proxies, redirects | Establishing the connections above | Hostnames, IP and protocol metadata. Proxies may receive authentication and unencrypted HTTP content. Redirects can change destinations. |

## Voice

Dictation and Read aloud in the Agent chat do nothing until a person uses
them, and dictation stays hidden until an admin sets an endpoint under
Settings › Server › Dictation or `[voice] transcribe_url` (see the
[configuration reference](configuration.md#voice)).

- **Dictation.** Before a person's first recording, the chat says where
  audio goes: the `[voice] provider` name, the endpoint's host, and
  whether that is this machine. It asks again when an admin points
  dictation somewhere else, and Delta Agent refuses a recording made for
  the earlier destination without passing it on. The browser records into
  memory until the person stops, then sends the recording to Delta Agent,
  which passes it to the endpoint and returns the text to that person's
  composer. They edit or discard it there; nothing reaches the Agent until
  they press Send. Neither the browser nor Delta Agent stores the audio,
  and the server log records only a recording's length and the endpoint's
  host. An endpoint on loopback keeps audio on this machine. A hosted one
  receives every recording under its own retention terms, and the chat
  says that it leaves the machine.
- **Read aloud** uses the browser's speech synthesis with voices the
  device runs itself. Network voices, such as Chrome's Google voices, are
  never used, so no reply text leaves the device. Without an on-device
  voice the button does not appear.
- Browsers allow the microphone only on a secure page: `https://` or
  `localhost`. On a phone, open Delta Agent through
  [remote access](guides/remote.md) over HTTPS.

## Web research

Web research in the Agent chat is a switch on one thread, off until its
owner turns it on, with a sign above the composer while it is on. Schedules in
that thread use it as well, without anyone pressing Send; their form says so.

- A search query is written by the model from the thread's messages, so
  words from the conversation can reach the search provider. The model is
  told to leave out personal data, credentials and internal names. Attached
  files and Work data are not part of what it gets, but an earlier message
  or reply that quotes them is.
- A site that is read sees this server's IP address and the page asked for.
- Delta Agent reads only pages the person named or the search returned, and
  only on the public internet. A refused address is logged with its host and
  the reason, never its path or content.
- Page text is used for that one reply and then dropped. The thread keeps
  the queries, the page addresses and whether each was read.
- Offline mode refuses Agent turns altogether, so nothing is searched or
  read.

## Scope

Offline mode governs Delta Agent's integrations. Agent CLIs still use their
providers and can send prompts, context, files and tool results. A private
Agent turn sends its thread's messages to Claude's provider and, when the
owner attached [Work sources](contracts/api.md#work-sources), summaries of
those projects' issues, tasks, status changes, cost and waiting items read
at send time. An agent can also look up Work itself while it answers, in the
projects its owner can open and the agent is linked to: an issue with its description and comments, a
task's brief, its last reply and why it failed, and usage. A task it starts
sends its brief to that task's own provider, as any task does. Files, transcripts, secrets and
connections are never sent. With
[Web research](#web-research) on, it also sends the text of the pages read. The CLIs
also control their own login, updates, telemetry and MCP connections. API
connections supply credentials to a task. Delta Agent does not test arbitrary
API endpoints when you save them. A tool, project check, Git hook, filter,
credential helper or other command can make requests of its own. Use
operating-system network controls if those processes must be restricted.

Agent mode never loads an image a reply names, online or offline: the image
shows as a link with its host, followed only when the person clicks it. A
reply can repeat text that someone else wrote, such as Work data or a file
attached to the thread, and a fetched image would send whatever was put in
its address. A Mermaid diagram that could load an image shows its source until
the person clicks Draw. The description of a Work issue filed from an Agent
thread follows the same rules.

A tracker that receives such an issue after a person accepts it would load
the images by its own rules, for everyone who opens the issue. Delta Agent
therefore sends the description to GitHub, GitLab and Linear with each image
as a link and each diagram (Mermaid, PlantUML and the like) as its source.
HTML media tags are sent as plain text. Code samples that contain an image
change in the tracker's copy too. Jira gets plain text, which loads nothing.
The description in Delta Agent stays as it was filed. Issues from any other
source are sent as written, and so is an issue sent before this rule until
its description changes.

The switch does not close inbound listeners, prevent a browser following a
link or control independent programs. Reload open tabs after changing the policy. Pages served offline block
external subresources, including linked images in Markdown and resources
in HTML artifacts. Previously opened pages retain their original browser
policy. Browsers can maintain existing push subscriptions independently. Build and maintenance commands such
as `make pricing`, npm installs and compatibility checks have their own
downloads. No server setting applies to a separate checkout building Delta Agent.

## Private Agent threads, files and reports

An Agent thread's messages, the CSV or plain-text files attached to it (a
workbook is kept only as the CSV of the sheet picked, never as the
workbook) and the reports made from it (every revision) stay in the
database in the data directory, bound to the thread's owner. A report is
never an artifact, a project record or a search entry; copying or
downloading it as Markdown happens in the browser. Filing one of its
recommended actions into Work sends only that action's title and brief,
and nobody reading the issue can open the report.
When an agent changes an issue from a thread, the issue's timeline names the
agent and the person it did it for. The agent's name is all of the thread that
the project gets to see: not its title, the agent's instructions or the
conversation. An issue or comment holds only the text shown under the reply.
The value a changed field had before stays on the timeline until the issue is
deleted.
What an agent did for a person is listed for that person alone, from the
records of their threads: there is no second copy, and a line goes when its
thread or the agent is deleted. Of a project they cannot open any more it shows
the time and the kind of action only. The limits a person sets for an agent, and
whether they paused it, are theirs alone too, also for a shared agent, and go
with the agent or the account. None of this goes to a model provider.
A plan an agent drafts is private to the thread's owner like the conversation, and
is erased with it. Until it is approved its text goes to Claude's provider with each
turn of the thread. Approving puts the titles, descriptions, priorities and labels
into the project's issues, for everyone who can open it, and into an external tracker
when the outline said so. How hard an item is and why goes to the task that does it.
The agents a person makes for Agent mode (name, instructions and linked
projects) and their groups are stored and deleted like threads. A group's
name goes to no model provider, and the browser keeps only the IDs of the
groups that are closed. An agent's name, instructions and the
names of the linked projects the person can open go to the model provider
with each turn and report of their threads.
**Set up agents** for a project keeps a person's answers, the current proposal
and the change they last asked for, for them alone, until they start over or
the project or their account is deleted. A proposal sends these to Claude's
provider with the project's name and description and the names and purposes of
the agents already there. With **Look at the repository** on, it also sends up
to 200 names at the top of the last commit and the start of at most eight files
there (README, agent instructions, package manifests; 32 KiB together). Files
whose name looks like a secret are left out and stored secrets are masked. The
screen lists what was read.
An agent that creates a project from a thread is told the names of the
connections that can sign in to the repository's host, the folder and why it
failed: never a token and never git's output. Cloning contacts that host as
**New project** does.
Sharing an agent shows its name, its instructions and its owner's name to the
members of its projects, each with only the projects they can open, and sends
its instructions along with their turns. It shows nobody a thread, and does not
tell the owner who uses the agent. An issue it changes still names the person
it did it for, as above, to everyone who can open the project, the owner
included. When a shared agent is deleted, its
instructions, projects and levels are erased; the threads others have with it
keep only its name.
A thread keeps the Claude account, model and effort chosen for it and what each
reply ran on: the account's label, the exact model and the effort, never a
credential. The person whose thread it is sees them, nobody else. The default
its owner gives a shared agent, with that account's label, is visible to those
who can use the agent. A copied or downloaded report names no account or model.
What a reply, report or scheduled run cost is also kept apart from the thread,
for the spend limits: the time, the account, its billing mode, the amount and
whether a schedule started it, never whose thread it was or what it said. It
stays 60 days, also when the thread is deleted. Admins see only the totals.
What an agent remembers for a person between threads (its notes: short texts of
decisions and preferences, with the project each is about and the thread it was
made in) is stored in the same database, bound to that person and that agent.
Nobody else sees a note or learns that there are any, the owner of a shared
agent and an admin included: no count, event or error tells. The notes that fit
(at most 8 KiB) go to the model provider with each reply, report and scheduled run of
that person's threads with that agent. While the person has switched notes off,
none are saved or sent. A note about a project is sent only while the agent is
linked to it and the person can open it. No search index holds their words, and
the log never does. Values Delta Agent recognises as secrets are masked before
a note is stored. A note reaches Work only when the person copies it to a
project's memories, where everyone in the project can read the copy.
An upload is read in memory and stored in the database only: no temporary
file, no log line, no search index, and never a project, task, artifact,
issue or Work repository. Filing a recommendation into Work never takes a
file along.

File contents leave the machine one way: each turn of the thread sends the
files' profiles and numbered rows or lines to the model provider, through the
Claude account the thread runs on, as data in the turn's input. That part is at
most 128 KiB as sent over all files, profiles and escaping included, and
the whole input at most 512 KiB. Offline mode refuses those turns.

Writing or refining a report sends the same input as a turn (the
conversation, Work sources and files) with the report instruction.

A schedule in a thread sends that input again at each run, without anyone
pressing Send: its question, the Work sources its owner can open then, the
files and, for a reply, the conversation. With [web research](#web-research)
on in the thread, the run searches and reads the web too; for a report the
search gets the schedule's question only. Its notification says only that a
run ended or was skipped. With **Put the answer in the notification** on, the
answer (at most 1,500 bytes) goes to every webhook, email address and push
device that takes `agent_schedule`, and stays in the delivery log until that
is pruned.

When a task that an agent started from a thread is ready for review, fails or
needs someone, the thread sends the model one message without anyone pressing
Send: the conversation, what the agent changed in Work, its notes, and of each
such task the title, status, model, time, number of changed files and how many
checks passed or failed. Files, Work sources and web research do not go with it.
Its notification, `agent_waiting`, names no thread, task or project.

Removing a file, deleting a note, a report or a schedule, deleting its thread or deleting the
account erases the content: once the request returns, no copy is left in the database file or
its write-ahead log ([Deletion erases](runtime-model.md#private-agent-turns)).
Notes made in a deleted thread go with it unless the person keeps them. An
agent's notes go when it is deleted, everyone's, and a person's with their
account.
**Backups contain the database**: every manual, scheduled or pre-migration
backup taken while a thread, file, report or note existed holds it, for
every owner and in plain text, until that backup rotates out or is deleted,
and restoring one brings it back. Protect backups like the live database.

When adding a client, update this table and the registrations in
`cmd/delta-agent/network_inventory_test.go`. Run
`go test ./cmd/delta-agent -run TestOutboundInventory` and exercise the offline
path with a local test endpoint.
