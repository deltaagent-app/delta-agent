# Safety

## Privacy and offline mode

Delta Agent collects no telemetry. Its release check is opt-in and off by
default: nothing contacts the release host until an admin turns on **Settings
› Updates** or clicks **Check now**, or you run `delta-agent update`. That
check is a single GET of the public release manifest with standard HTTP headers
and no identifier, at most once a day when enabled, and offline mode refuses
it. Turn on **Settings › Server › Offline mode** or set `offline = true` under
`[network]` before the first start. Agent CLIs and task commands keep their own
network access. Run `delta-agent doctor` to see which outbound features are
enabled. [Privacy](/docs/privacy.md) lists the destinations, triggers, data
sent and requirements for offline operation.

## Safety

- Binds to `127.0.0.1` by default, and **asks for a sign-in by default**, on
  loopback too (see [Signing in](/docs/user/concepts/accounts.md#signing-in)). `[server] auth = "off"`
  switches that off on loopback only: the server refuses to listen on another
  address, or with a `public_url`, without a sign-in. The token is one shared
  secret; for a team, add
  [user accounts](/docs/user/concepts/accounts.md#user-accounts-and-roles). HTTPS and network isolation
  still matter. See `docs/guides/remote.md`.
- Mutating requests with an `Origin` header are checked against the request
  host and `allowed_origins` (`403 origin_forbidden` otherwise). API requests
  with an unknown `Host` are refused (`403 host_forbidden`), which closes DNS
  rebinding; `public_url`'s host is accepted, and other names go in
  `allowed_hosts`.
- Non-canonical request paths and encoded separators are rejected with
  `400 invalid_path` before auth/origin/routing decisions.
- Agent names and workspace labels are generated and validated; user text is sent through `agent.prompt`, never a shell.
- Agent dialogs (permissions, folder trust, plan approval, the agent's own questions, single or multiple choice) are parsed off the screen and shown in the conversation with the agent's own options. Clicking one answers it: the server re-checks that the same dialog is still up (`409 dialog_changed` otherwise), moves the highlight and verifies it landed before pressing Enter, and reports success only once the dialog closed or the next one appeared. Each answer is recorded in the conversation and the task timeline; raw keys remain as a fallback for unrecognised dialogs.
- The platform never stops the herdr server; it is a client.
- **A check runs a command as you, unless agents are isolated.** Defining a
  project check makes the server run that command with `sh -c`, as the user
  running Delta Agent, in a task's working directory, with Delta Agent's environment
  except `DELTA_AGENT_TOKEN`. With `[container]` on it runs in a container like
  the task's instead, and with `[agent_user]` set it runs as the agent account
  with only the terminal and locale variables; in both a check that cannot
  start that way fails and never runs as you, so a Makefile or test script the
  agent wrote does not get your rights. Anyone who can call the API as the
  operator can define one, which is one more reason to keep sign-in on. The
  built-in automation guide keeps check definitions with the human.
- **Connections and secrets reach agents.** An agent can use every connection
  its project did not switch off and read every secret that does not ask
  first. Approving a request, and adding or changing a secret or connection,
  are the human's: each run has its own token and the server refuses those
  calls to it. With a plaintext `[server] token` an agent can still read your
  token from config.toml, so prefer `token_sha256`. With `token_sha256` the
  key in `secrets.key` is locked with your token and opens only in the
  server's memory, so an agent that reads the data directory cannot open a
  value; without it, anyone who can read the data directory can. An agent can
  still open `delta-agent.db` directly and read or change non-secret rows,
  bypassing the API's human gates, unless it runs as a separate
  [agent user](/docs/user/guides/agent-user.md#agent-user).
