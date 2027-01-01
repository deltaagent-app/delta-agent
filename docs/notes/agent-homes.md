# Where the agent CLIs keep their sign-in

In a project with the sandbox on, a task has a home folder of its own, and no
other agent's sign-in in it (`internal/taskhome`). Whether that works depends
on how each CLI stores and renews its sign-in. This note records what was
found and how. Check it again when a CLI changes where or how it writes its
sign-in.

Tested in January 2027 on Linux, with stand-in sign-ins against a local stand-in
for the token server. No real account was used. Versions: Codex 0.180.0,
Antigravity CLI 1.6.7, Claude Code 2.1.358, OpenCode 2.7.0.

## Findings

| | Codex | Antigravity CLI | Claude Code | OpenCode |
| --- | --- | --- | --- | --- |
| Sign-in | `$CODEX_HOME/auth.json` (`~/.codex`) | `~/.gemini/antigravity-cli/antigravity-oauth-token` | `~/.claude/.credentials.json` | rows in `~/.local/share/opencode/opencode.db`; older versions `auth.json` beside it |
| Beside it | sessions, databases, `config.toml`, hooks, skills | settings, conversations; hooks, skills and MCP in `~/.gemini/config/` | settings, hooks, sessions; account state in `~/.claude.json` | sessions, in the same database |
| Renewal | writes the file in place, through a link | writes a new file and renames it over the old one, which replaces a link | the same | updates its row |
| Refresh token | single use: a second use is answered `refresh_token_reused` | stays valid (inferred: both homes kept working; Google's documentation does not say) | single use | per provider |
| One folder for several tasks | yes, writable | yes, read-only | no | no: the folder would hold the sessions too |
| In the sandbox | own home, sign-in folder writable | own home, sign-in folder read-only | own home with a sign-in Delta Agent holds, else the shared home | own home on a provider key Delta Agent holds, else the shared home |

What each line rests on:

- **Codex.** Two processes in two homes, whose `auth.json` and `auth.lock` were
  links into one folder, renewed at once. One got the new token, the other was
  refused, and the folder ended with the renewed token and both links intact.
  The folder held only `auth.json`, `auth.json.lock` and `auth.lock`. Codex's
  source says that the refused process reads the file again and goes on with
  the new token; that last step was read, not seen. Two Codex processes in one
  home behave the same way. `codex login --with-api-key` writes through the
  links, `codex logout` removes the link only.
- **Antigravity CLI.** Two processes in two homes with a link to one read-only
  file renewed at once. Each wrote its renewed token in its own home, both went
  on, and the shared file did not change. `agy login` was not seen to finish
  against the stand-in server, so the name of the file it writes comes from what
  it reads and renews.
- **Claude Code.** After a renewal through a link both homes had a file of
  their own and the shared one still held the used refresh token. A task that
  starts later would be signed out.
- **OpenCode.** Read in its source: the credentials and the sessions are tables
  of one database.

A custom agent keeps the shared home: where it keeps its sign-in is not known.

## What Delta Agent does with it

```
<data dir>/task-homes/<task>/home        the task's $HOME, as long as the task
<data dir>/task-homes/<task>/etc         its passwd and group files
<data dir>/task-homes/<task>/personal    the person's instructions and skills, read-only
<data dir>/agent-signins/<agent>/default one agent's sign-in, nothing else
```

- The sign-in folder is mounted only for that agent's tasks. The links into it
  are made again at every start, and files that do not belong in it are removed.
- **Codex tasks share their sign-in folder.** It is writable, because a used
  refresh token is refused. So one Codex task can change or remove the sign-in
  of the others. It finds nothing else of them there.
- `delta-agent container login codex --sandbox` (or `agy`) signs in, in a home
  made for it alone. On a Linux server without containers it runs the machine's
  own CLI, which bubblewrap starts for the tasks as well. Without a sign-in the
  start fails and names the command.
- The server opens every path in a task's home below that home only
  (`internal/homefs`, on `os.Root`): a link an agent plants leads nowhere.
  The slash menu reads the task's checkout the same way, and takes a Claude
  plugin only from the task's own home. What an agent can make endless has a
  limit: a file's size, a log's line, the folders of a skill scan, a query on
  a CLI's database.
  SQLite opens its files by name, so an OpenCode or Codex database is checked
  before and after it is opened.
- A fresh home starts without caches, so a task downloads its packages again.

## Claude Code's warning about skipping permission checks

Claude Code shows it once per home and stores the answer as
`skipDangerousModePermissionPrompt` in `~/.claude/settings.json`. It takes the
same key from `--settings <file>`, and ignores it in a project's own
`.claude/settings.json`. The question whether a folder is trusted is another
one. Once an admin accepted the warning for the server (`agent_notice`,
`PUT /api/agent-notices/{id}`), a sandboxed run gets the key in its settings.

## Try it with real accounts

Only a person can do this. Use a test project.

1. Switch on **Run new tasks in Delta Agent's sandbox** in the project's
   settings, with `[container]` on.
2. Run `delta-agent container login codex --sandbox` and sign in. Then
   `delta-agent container login agy --sandbox`.
3. `delta-agent doctor` says that both are signed in for their sandboxed tasks.
4. Start two Codex tasks at once. Both answer. In `agent-signins/codex/default`
   there is `auth.json`, and no `sessions`.
5. Leave them for longer than the token lasts, at least an hour, and send both
   a message at the same moment. Both answer without asking for a sign-in. The
   time of `auth.json` has changed.
6. Do steps 4 and 5 with two Antigravity CLI tasks. The time of its file stays
   the same.
7. Stop a task and choose **Retry**. It goes on with the conversation.
8. Store a Claude sign-in under **Settings › Subscriptions › Advanced**, accept
   the warning under **Agent warnings** there, and start a Claude task in Full
   auto. It starts without a question.
9. Delete one of the tasks. Its folder in `task-homes` is gone; the others stay.
