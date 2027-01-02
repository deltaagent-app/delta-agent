# Connections and secrets

A **connection** links Delta Agent to a third-party service, the way an MCP
server or API connection works in other agent tools. Connections are
instance-wide: add them under **Settings → Connections** or on the
**Connections** page (`/api/connections`), and share each one with **all
projects** (the default, which includes projects added later) or **only the
projects you pick**. A project a connection is shared with can still switch it
off for itself on its Connections page; one it is not shared with shows it
dimmed and cannot switch it on.

An agent in Agent mode can
[propose a connection or a secret](/docs/user/concepts/agent-mode.md#add-a-secret-or-connection);
an admin types the values on its card.

- **MCP server**: a `stdio` command with arguments and environment, or an
  `http`/`sse` URL with headers. Each agent run loads it at launch: Claude
  through `--mcp-config`, OpenCode through `OPENCODE_CONFIG` (both an
  owner-only file under `<data dir>/connections/<project>/`), Codex through
  `-c mcp_servers.<name>.…` overrides whose values stay in the environment,
  not on the command line. Codex has no SSE transport and skips those. A
  remote server without headers uses the CLI's own sign-in (Claude's `/mcp`).
  A [custom agent over ACP](/docs/user/concepts/agents.md#custom-agent-kinds)
  gets them in the message that opens its session, without those whose
  transport it does not support. Antigravity CLI and custom agents in a
  terminal app do not load MCP servers (API connections still reach them).
- **Auto-approve tools** (MCP only, off by default): each CLI otherwise asks
  before every call to the server's tools, and the question waits for you in
  the task. Switch it on in the connection form for a server you trust and
  the agent calls its tools without asking (Claude `--allowedTools=mcp__<name>`,
  Codex `default_tools_approval_mode = "approve"`, OpenCode a
  `"<name>_*": "allow"` permission). The run's timeline says which
  connections started with auto-approved tools. It has no effect on a custom
  agent: its own configuration says when it asks.
- **In a project whose tasks run in the sandbox**, an MCP server's values stay with
  Delta Agent, which passes the calls on and holds each tool to its setting.
  Antigravity CLI gets MCP servers there too. An API connection is handed out when
  its setting and the task's permission mode allow it. See
  [Connections in the sandbox](/docs/user/concepts/permissions.md#connections-in-the-sandbox).
- **API**: a base URL plus credentials that land in the agent's shell
  environment (for example `STRIPE_API_KEY`). The task context names the
  variables, never their values.

**Add connection** opens a catalogue of standard services with a guided
setup, much like Claude's connector directory: pick a service, choose how to
connect when it offers more than one way, follow the numbered steps (with
links to the page that issues the token), fill in the values, then name and
share it and check a review before it is added. The server turns the choice
into an ordinary connection you can edit like any other, and the connection
row shows the service it came from. **Custom connection** at the end of the
list opens the full form for any other MCP server or API.

| Category | Services (setup methods) |
| --- | --- |
| Code & deploys | GitHub (MCP server with a token; `gh` token), GitLab (`glab` token, gitlab.com or self-managed; GitLab MCP server, beta), Vercel (MCP server, sign-in; CLI token) |
| Cloud & hosting | AWS (access keys), Cloudflare (`cf`/Wrangler API token; Cloudflare MCP server), Hetzner Cloud (`hcloud` token) |
| Data | PostgreSQL (Postgres MCP Pro, read-only by default; connection string for `psql` as `AGENT_DATABASE_URL`), Supabase (MCP server, project and read-only options) |
| Planning & docs | Notion (MCP server, sign-in; integration token), Jira & Confluence (Atlassian Rovo MCP, sign-in), Linear (MCP server, API key or sign-in) |
| Monitoring & analytics | Sentry (MCP server, sign-in; auth token, also self-hosted), Plausible Analytics (Stats API key, hosted or self-hosted) |
| Payments | Stripe (MCP server, restricted key or sign-in; CLI key), Mollie (API key) |
| Web & research | Playwright (headless, or attached to a running browser), Brave Search, Context7 |
| Communication | Slack (bot token for the Web API) |
| Home & self-hosted | Home Assistant (MCP Server integration with a long-lived token) |

A method marked "sign in through the agent" stores no credential when you
leave the token empty; the agent CLI then signs in with OAuth the first time
(in a Claude task, `/mcp`). Secret values only ever go into headers or
environment variables, so they stay sealed and off the command line. The
built-in catalogue lives in `internal/connectors/catalog.go`; entries are
grouped by category and ordered within each category from broadest to most
specialised, not by anyone's personal tool choices.

**Your own catalogue entries.** A JSON file configured as
`[connections] catalog_file` adds services of your own to **Add connection**,
shown after the built-in services. It is read at start-up; a missing or
invalid file stops the server with the reason rather than silently hiding the
entries. The file holds either `{"templates": [...]}` or a bare array of
templates, each with the same fields as
[`ConnectorTemplate`](/docs/contracts/api.md#connection-catalogue); its texts
are English (custom entries have no `_msg` translations), and unknown fields
are refused. An optional `"categories": [...]` list adds category names after
the built-in ones; a template using a new category adds it in template order.
Template ids may not reuse a built-in id. For example:

```json
{
  "categories": ["Internal tools"],
  "templates": [
    {
      "id": "company-wiki",
      "name": "Company wiki",
      "mark": "CW",
      "category": "Internal tools",
      "summary": "Search and read pages in the company wiki.",
      "about": "Our wiki's MCP server, signed in with a personal token.",
      "connection_name": "company-wiki",
      "docs_url": "https://wiki.example.com/help/mcp",
      "methods": [
        {
          "id": "mcp",
          "label": "MCP server with a token",
          "summary": "The hosted MCP server, signed in with a personal token.",
          "recommended": true,
          "kind": "mcp",
          "transport": "http",
          "url": "https://wiki.example.com/mcp",
          "headers": [{ "name": "Authorization", "value": "Bearer {token}" }],
          "description": "Search and read the company wiki through its MCP server.",
          "fields": [
            {
              "key": "token",
              "type": "secret",
              "required": true,
              "label": "Personal access token",
              "hint": "Sent as the Authorization header.",
              "placeholder": "wiki_pat_…"
            }
          ],
          "steps": [
            {
              "text": "Create a token under Profile → Access tokens.",
              "url": "https://wiki.example.com/profile/tokens"
            }
          ]
        }
      ]
    }
  ]
}
```

The same rules as the built-in catalogue apply: `docs_url` is `https:`,
`{field}` placeholders work in URLs, headers, environment variables, arguments,
the description and step links, and a secret field may appear only in an env
or header value so it stays sealed and off the command line.

A **secret** is a credential with a name and a description. A **project
secret** is kept on the **Connections** page under the current project
(`/api/secrets`). A **shared secret** is kept once under **Settings → Secrets**
(`POST /api/secrets` with `shared: true`) and shared, like a connection, with
all projects or only the ones you pick. Inside a project, its own secret wins
over a shared one of the same name, so a project can override a shared token;
the Connections page lists the shared secrets a project gets below its own.
A **personal secret** is kept by one person under **Settings → Your account**
once [user accounts](/docs/user/concepts/accounts.md#user-accounts-and-roles) exist; see
[Personal secrets](/docs/user/concepts/accounts.md#personal-secrets). Every task gets a `## Secrets` context
section listing the names and descriptions of the secrets it can read. The
agent decides when one is needed and reads it, without asking you, inside the
command that uses it:

```bash
curl -s -H "Authorization: Bearer $DELTA_AGENT_TOKEN" \
  "$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID/secrets/NPM_TOKEN"
```

- **New credentials**: when the work needs a credential that is not stored, or
  sets one up, the agent is told to ask you to add it here, with a name and a
  description, and never to suggest a project file such as `.env`. It can read
  the secret as soon as you save it, also in a task that is already running.
- **Your agent's own approvals still apply**: in a permission mode that asks
  before commands, the command that reads a secret can stop for approval like
  any other, and **Sandboxed** has no network to read one over.
- **Always ask**: such a secret is refused (`403 consent_required`) until the
  agent files a request with a reason and you approve it in the task view.
  The agent ends its turn while it waits and is told in the conversation when
  you approve or deny. An approval holds for that task only, until you revoke
  it. Narrowing a shared secret so it no longer reaches a project revokes
  that project's pending and approved requests for it.
- **Unfiled tasks** (no project) get the connections and shared secrets
  shared with all projects, and nothing shared with a list of projects.
- **Write-only values**: values are sealed with an instance key
  (`<data dir>/secrets.key`) and never shown again, exported or written to the
  timeline. Editing keeps a value unless you enter a new one. Each first read
  of a secret in a run is on the timeline by name (`secret.used`).
- **Locked key**: agents run as your OS user, so they can read every file in
  the data directory. With `[server] token_sha256` the key file is stored
  locked with your token, which is not on disk, and opens on your first
  signed-in request after each server start, or when an admin signs in with
  their password or a passkey that opens it (see
  [Secrets key](/docs/user/guides/secrets-key.md#secrets-key)). Until then tasks that need a secret or a
  connection wait in the queue. With user accounts and no `token_sha256`,
  the key is locked with admins' passwords and passkeys alone. With a
  plaintext `token`, or no token, and no accounts, the Connections page says
  the values are not protected from agents.
- **Masked wherever it is stored or sent**: if an agent prints a value, the
  stored message (and so search and exports) shows `[secret NAME]` or
  `[connection NAME]` instead, and so does the terminal view. The same
  masking applies to artifact HTML (a file the agent publishes too), issue
  titles, descriptions and comments, memories, check output, dialog answers,
  webhook payloads and what the issue tracker sync sends and reads back,
  whoever wrote the text. A message you send reaches the agent as typed;
  only Delta Agent's stored copy is masked. Exact matches of at least 4 characters of the
  project's secrets, the shared secrets it gets and its loaded connections'
  variables and headers are masked, also when HTML- or JSON-escaped. Text
  shaped like a well-known credential is masked even if Delta Agent never
  stored it: `sk-…`, `ghp_…`, `github_pat_…`, `glpat-…`, `xoxb-…`, AWS access
  keys (`AKIA…`), Stripe, Google, Linear, Hugging Face and npm tokens,
  private-key blocks, `Authorization:` and API-key headers, a URL's password
  or `?api_key=`, and `*_TOKEN=` / `password:` style assignments whose value
  mixes letters and digits; they show as `[token github]`, `[token]`,
  `[password]` or `[private key]`. A value the agent encodes or slices, and a
  credential of an unknown shape, are not recognised. Saving a secret or
  connection value masks it, in the background, in the text already stored
  for the projects it reaches; copies already sent to an issue tracker or a
  webhook, and backups made before, keep it. Text stored before masking
  existed is masked by `delta-agent secrets scrub` (see Operations).
- Changes reach runs started afterwards; a live agent keeps what it was
  launched with. Each run's timeline lists the connections it loaded and any
  it skipped, with the reason.
