# Help and glossary

Every word the panel uses has one meaning, written down once in
[docs/glossary.md](/docs/glossary.md) and shown in the app under **Help**:

- the **?** beside a page's title opens Help at that page: what it is for,
  then the definition of every term it uses (an issue, agent, artifact or
  bake-off page opens at that concept);
- the help button in the top bar does the same for the page you are on, and
  `?` opens Help on the keyboard shortcuts;
- a link inside a definition moves to that term, **Back** returns, and the
  search field finds a term by its name or its definition;
- a task's status pill says what the status means when you hover it.

The app reads the glossary when it is built, so the document and the panel
never disagree. A translated panel shows the glossary's translation when one
exists (`web/src/i18n/glossary/<locale>.md`), with English for any term it
lacks. Two names are worth knowing: **Settings → Subscriptions** is
where Claude Code, Codex, OpenCode and Antigravity CLI are added and where
each account's default agent platform, model and effort are chosen, while
[agents](/docs/user/concepts/agent-mode.md) are made in Agent mode; **Settings →
Runtime** chooses where agent terminals run (herdr or the built-in terminal
host), and **Settings → Server** holds the queue limits, worktrees, server
alerts and retention.

## System health

**Settings → Health** runs the same checks as `delta-agent doctor`: the runtime
(herdr or the terminal host, its protocol and build), each added agent CLI
(installed, its version against the range Delta Agent was tested with, signed in, as
the CLI itself reports it), each project's AGENTS.md (a warning above 16 KiB
or 300 lines, since agents send it with every request and Codex reads only
its first 32 KiB), git (2.39 or later, with a name and email address
for commits), whether Git's saved sign-in to each project's HTTPS Git host
answers within ten seconds, the programs of Claude's own sandbox, the optional `gh` and
`glab`, `az` when a project is on Azure DevOps, the data directory (writable, free disk, schema, private), the access token,
remote access (HTTPS, the certificate, and Tailscale's operator when
Tailscale is installed), the secrets key, task memory scopes, the agent user
or containers (on macOS, notes on the protections that need Linux), the
listen addresses, the
embedded UI, and the outbound features: each webhook destination's last
delivery, push devices that stopped receiving, and each issue tracker's last
sync. Each problem says what it means and how to fix it: the exact
command with a copy button, a button where Delta Agent can fix it itself (such
as making the data directory owner-only), or a link to the setting. The
server runs the checks shortly after it starts, every 30 minutes and after the
terminal host is replaced or restarted; the rail footer shows how many need a
look and opens the page. The page also
lists the server, terminal host and herdr log files with their paths and a
`tail -F` command, and **Download diagnostics** saves a text file with the
version, paths and every check, without tokens, prompts, secrets or log lines.

## Report a problem

A bug report needs the versions, the checks, the configuration and the log
lines around the problem, without anyone's prompts, code or secrets. One step
writes all of it as a zip:

```bash
delta-agent bug-report                    # delta-agent-bug-report-<time>.zip in this folder
delta-agent bug-report --task tsk_ab12    # with that task's runs and timeline
delta-agent bug-report --task tsk_ab12 --messages   # and its brief and conversation
delta-agent bug-report --lines 5000 --out ~/Desktop # more log, another folder (--out - for stdout)
```

It reads config.toml, the database (read-only) and the log files directly, so
it works while the server is down or will not start. **Report a problem**
(in Help, on Settings → Health, and in a task's menu with that task) builds
the same bundle from the running server. The zip holds:

- `environment.json` and `report.md`: Delta Agent's build, Go, the OS,
  distribution and kernel (WSL or a container), the runtime and its version,
  the isolation in use, and each agent CLI's version against its tested
  range; `report.md` is the same as an issue's text.
- `doctor.txt` and `doctor.json`: every system check.
- `config.toml`: the effective configuration, and `settings.txt`, the names of
  the keys Settings overrides.
- `logs/`: the last 1000 lines (`--lines`) of the server, terminal host and
  herdr logs; with a task, also every line of the last 32 MiB that names it.
- With a task, `task/task.json` (state, settings, runs, usage) and
  `task/events.jsonl` (its timeline). The title and brief are only counted,
  and free text in events (prompts, answers, commands, branch names) is
  replaced by its length. `--messages` keeps them and adds
  `task/messages.jsonl`.

Everything is redacted on the way in: secret values and credential-shaped
strings, URLs (all but a loopback address's host and path), email addresses,
the home folder (`~`), project folders (`[project 1]`), your account name
(`[user]`), and in the logs the values of `agent`, `branch`, `title`, `name`,
`prompt`, `text` and `query`. `README.txt` in the zip lists what was taken
out. Nothing is uploaded: read the files, then attach the zip to an issue.

In an official release, Report a problem and `delta-agent bug-report` lead to
a new issue on
[Delta Agent's public GitHub issues](https://github.com/deltaagent-app/delta-agent/issues)
with the title and the environment filled in. Both say so first: anyone can
read that issue and download what you attach. Nothing is sent until you submit
the form.

A link can carry only a few thousand characters. When your description is
longer, a pasted log for example, the form opens with the title and the
environment only; Report a problem says so and has a button that copies the
description, to paste into the form.

`[support] issue_url` in config.toml changes where they lead; restart the
server after a change:

| `issue_url` | Report a problem and `bug-report` |
| --- | --- |
| left out | open Delta Agent's public issues; a build from source gives the text to paste |
| an issues page (GitHub, GitLab, Gitea or Forgejo) | open that tracker's new-issue form |
| `""` | give only the text to paste |

```bash
delta-agent config set support.issue_url=https://github.com/OWNER/REPO/issues  # your own tracker
delta-agent config set support.issue_url=      # no tracker: text to paste
delta-agent config unset support.issue_url     # the release's default again
```

A config.toml written by a build from before the first release may hold
`issue_url = ""`, which nobody chose; it counts as switched off until you
unset it.

Errors elsewhere in the UI follow the same rule: a raw server error (an
internal error, an unreachable runtime) is shown in plain words, with the
original message behind **Details**.

`delta-agent doctor` is the install checklist: it prints each check with its
explanation and fix below it, for the configuration the server would start
with (config.toml with what Settings stored on top). It ends with **Ready: a
task can run**, or **Not ready** and a numbered list of what to fix first, and
exits 1 in that case. A check fails only for what stands in the way of a first
task, such as no git, no agent CLI that is enabled, installed and signed in, a
runtime that does not answer, a port another program holds or a binary built
without the web UI; everything else is a warning or a note. The Health page
shows the same verdict.
