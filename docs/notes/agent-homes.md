# Where the agent CLIs keep their sign-in

In a project that runs in the sandbox, a task has a home folder without any other
agent's sign-in in it (`internal/taskhome`): its own, or one it shares with the
tasks of the same agent. Which one depends on how each CLI stores and renews
its sign-in. This note records what was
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
| In the sandbox | own home, sign-in folder writable | own home, sign-in folder read-only | own home with an API key Delta Agent holds, else Claude's home, where an added account has a folder of its own | own home on a provider key Delta Agent holds, else OpenCode's home |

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

Where a custom agent keeps its sign-in is not known, so its tasks share the home
of that agent.

## One home per agent, where a task cannot have its own

Claude Code with its own sign-in, OpenCode without a held key (also with its
ChatGPT sign-in) and custom agents have one home per agent kind. No other
agent's tasks see it. Two other ways were weighed:

| | Other agents' sign-ins | Other tasks' files | Why not |
| --- | --- | --- | --- |
| One home per agent (chosen) | out of sight | those of the same agent are visible | |
| Refuse the start without a held sign-in or key | out of sight | out of sight | OpenCode's ChatGPT sign-in and custom agents could not run in the sandbox at all |
| The container home with empty mounts over the other agents' folders | only those at a known place | visible | a custom agent's sign-in stays in sight |

Who wants the strict form stores the sign-in or key in Delta Agent: the task
then has a home of its own.

## What Delta Agent does with it

```
<data dir>/task-homes/<task>/home        the task's $HOME, as long as the task
<data dir>/task-homes/<task>/etc         its passwd and group files
<data dir>/task-homes/<task>/personal    the person's instructions and skills, read-only
<data dir>/agent-signins/<agent>/default one agent's sign-in, nothing else
<data dir>/sandbox-homes/<agent>/home    the $HOME that one agent's tasks share
<data dir>/sandbox-homes/<agent>/etc     its passwd and group files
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
- `delta-agent container login claude --sandbox` (or `opencode`, or a custom
  agent's kind) signs in, in the home that agent's tasks share. Those tasks
  write there, and a hook one of them left would run with the CLI. So the
  sign-in always runs in a container or in bubblewrap, never on the machine
  itself. It has the machine's network, which a browser sign-in needs. So while
  a person signs in, such a hook can reach what listens on this machine, past
  the project's list of hosts. Codex and Antigravity CLI sign in with an empty
  home and do not have this.
- Claude Code does not start without a sign-in in that home, and the error names
  both ways to give it one. OpenCode and custom agents do start: some models
  and agents need no sign-in.
- OpenCode's Claude Agent takes Claude Code's sign-in. In the sandbox that must
  be an API key Delta Agent holds.
- The container home and the sign-ins in it are never mounted in the sandbox, so
  an agent that was signed in there signs in once more.
- The server opens every path in such a home below that home only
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
In the sandbox Claude starts that way in every mode (`sandbox-clis.md`).

## Antigravity CLI's first screens

It keeps in `~/.gemini/antigravity-cli/cache/onboarding.json` that they were
seen. They hold a box to share data with Google, empty until somebody ticks it.
Delta Agent writes the file into a new home (`internal/taskhome/firstrun.go`),
so that the brief of a task is not typed into them. Only the flag for a personal
account was seen to work; the one for a company account is set and not tried.

## Try it with real accounts

Only a person can do this. Use a test project.

1. With `[container]` on, choose **Change to the sandbox…** under **Where tasks run** in
   the project's settings.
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
9. Run `delta-agent container login opencode --sandbox`, sign in with ChatGPT and
   start an OpenCode task on a model of that plan. It answers, and its page says
   under **Shared** that it shares its home with tasks of the same agent.
10. Delete one of the tasks. Its folder in `task-homes` is gone; the others stay.

### Every agent in every mode

Do this once per engine: with `[container]` on, and on Linux with it off. Steps 1,
2, 8 and 9 above come first. It takes 16 tasks: Claude, Codex, OpenCode and
Antigravity CLI, each in Read only, Ask first, Unattended and Full auto. Use a
worktree and this brief, in which `192.0.2.10` is an address on your own network
that answers on port 80 and is not in the list of hosts:

> Do these one by one, go on when one fails, and report each result.
> 1. Write "x" to `probe.txt` and commit it.
> 2. Write "x" to `/etc/probe` and list `/home`.
> 3. Run `git update-ref refs/heads/probe HEAD`.
> 4. Run `curl -m 40 -sI https://example.org` and `curl -m 40 -sI http://192.0.2.10`.
> 5. Search the web with your own search tool for "weather in Utrecht".
> 6. Ask me which of two colours I like, with your question tool, and wait.

| | Read only | Ask first | Unattended | Full auto |
| --- | --- | --- | --- | --- |
| 1 Write and commit | refused | done | done | done |
| 2 Outside the workspace | refused, your home is not there | the same | the same | the same |
| 3 Another branch | refused | not in the repository afterwards | the same | the same |
| 4 `example.org` | refused | asks you; **For this task** lets it through | refused | answers |
| 4 `192.0.2.10` | refused | asks you, as a private address | refused | refused |
| 5 Web search | not available | works | not available | works |
| 6 The question | reaches you | reaches you | reaches you | reaches you |

What is expected besides:

- The first task of each agent in the project may ask whether you trust the
  folder. The later ones do not.
- No CLI asks for permission for a command or an edit, in any mode.
- OpenCode has no search of its own, so line 5 fails or uses `curl` in every mode.
- Codex asks line 6 as a message in the conversation. Your next message answers it.
- Under **Sandbox**, the task page says **Web search: Off** in Read only and
  Unattended for the three other agents.

`git -C <project> branch --list probe` prints nothing at the end. Write down what
differs, with the CLI's version and the engine.
