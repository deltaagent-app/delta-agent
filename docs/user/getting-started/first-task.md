# Your first project and first task

This walkthrough takes you from a running Delta Agent to a task you have
reviewed and marked done. If Delta Agent is not installed yet, start with
[Install](/docs/user/getting-started/install.md) and
[Quickstart](/docs/user/getting-started/quickstart.md).

## 1. Open Delta Agent and sign in

Start the server (`delta-agent` or your login service) and open
<http://127.0.0.1:8789>. The first start opens a one-time sign-in link in your
browser, and prints it too. Keep the operator token it shows in a password manager; Delta Agent
stores only its SHA-256. If you lose the link, run `delta-agent token url` as
the user that owns the data directory.

The setup wizard opens by itself on the first run. If you closed it, open
**Settings → Run setup** to bring it back. The wizard checks the pieces that
must work before an agent can run:

1. **Agent CLIs.** Tick at least one of Claude Code, Codex, OpenCode or
   Antigravity CLI that is installed and signed in. The wizard shows each
   CLI's version and the exact install or sign-in command when something is
   missing. Nothing installed? Use the **demo** from the sign-in screen, or
   create the **sample project** in the project step.
2. **Where agents run.** Keep the built-in terminal host, which needs nothing
   else, or choose herdr if you use it. You can change this later under
   **Settings → Runtime** while no task is active.
3. **Access and permissions.** Confirm sign-in is on, choose the project's
   default permission mode, and choose whether new tasks get their own git
   worktree. The defaults are **Agent's own settings** and **Own worktree**
   ticked.
4. **Modules.** Every feature is on. Untick what you do not want in the rail. You can turn modules
   on or off later under **Settings → Modules**, which also holds Named
   agents (reusable roles and subtasks) that setup does not offer.

## 2. Create or choose a project

A project is a working directory. You can point Delta Agent at:

- an existing folder on this machine,
- a repository URL it clones for you (GitHub, GitLab or any git URL), or
- the throwaway **sample project**, which has a failing test and a TODO for
  practice.

The selected project owns its tasks, issues, library and automations. Pick a project from the project switcher or **Manage…** in the
project menu. A project outside git can run tasks, but work arrives directly
in the folder; a git checkout gives each task its own worktree by default so
two agents never edit the same files.

## 3. Brief a task

Press **New task** (`N`) on the dashboard, or type a brief into the
composer and press **Start**. The quick form asks for:

- **Brief**: what should get done, and how to verify it. Be concrete about
  the outcome; the agent does not see your screen or your conversation.
- **All options**, in the full form: title, account and agent platform, model
  and effort, permission mode, template, worktree, skills,
  memories, rubric, the task it waits for, and autostart.

For a first task, a small, verifiable change is ideal, for example "Add a
CONTRIBUTING.md that explains how to run the tests; do not change any code."
If the project has a sample brief or you are using the sample project, pick
one of its practice briefs instead.

Press **Start** (or `Ctrl/Cmd+Enter`). The task enters the queue. With a free
slot it starts immediately; otherwise it waits, shows its position, and
starts on its own. The queue order is issue priority first, then any manual
order, then age.

## 4. Watch it run

The task page is the whole story of one attempt:

- **Conversation** shows the agent's messages, tool calls and final reply as
  they happen, live over SSE.
- **Changes** shows what the task changed against its base commit (worktree
  tasks), or the snapshot it started from (shared-checkout tasks).
- **Terminal** opens the real CLI pane in a drawer.
- **Run** shows the agent version, the exact model, effort, permission mode and
  usage.
- **Timeline** records status changes, approvals, checks, commits and other
  events.
- **Checks** and **Rubric** appear when the project defines them.

A task moves from `queued` to `starting` to `running`. While the agent is
working the composer is locked. When its turn settles, the task moves to
`review` — or to `waiting` if it left background work or open subtasks
running, and back to `review` once those finish. If the process exits or
crashes, the task becomes `failed`; **Retry** resumes the agent's session
where it can.

## 5. Answer a dialog

Some commands, edits or questions need your decision. Delta Agent parses the
agent's terminal dialog and shows it in the task bar, moving the task to
`needs_input`.

- Read the request. For an approval, choose **Yes** / **Allow once**,
  **No**, or an option such as **Always allow**. For a multiple-choice
  question, pick the options and confirm.
- Or type your own answer when the dialog offers a free-text response, then
  submit it. Codex ends its questions with **None of the above**: choose it,
  type a note that says what you want instead, and press **Send**. The note is
  optional: **Send without a note** gives just that answer. If the note is
  already open in the terminal, finish the answer there.
- If you want Delta Agent to answer that exact request (or a safe class of
  requests) for this project in future, use **Always allow in this project…**
  and review the pattern before saving the
  [approval rule](/docs/user/concepts/permissions.md#approval-rules).
- If Delta Agent shows **Not recognised**, it could not parse the CLI's
  screen. Use the screen text and raw keys (Esc, Enter, arrows, digits or a
  named key) shown in the bar, or press **Capture screen** to download the
  screen with the CLI version for a bug report. See
  [Troubleshooting](/docs/user/troubleshooting.md#a-dialog-is-not-recognised).

An answer only lands if the same dialog is still on screen; if the agent
moved on, Delta Agent reports `409 dialog_changed` and refreshes the task for
you to answer again.

## 6. Review the result

When the task is in `review`, nothing is finished yet. Read the final reply
in the conversation, then check:

1. **Changes**: the diff against the base. For a worktree task the changes
   live on the task's branch until merged.
2. **Checks** and **Rubric**, if present. Project checks show pass/fail and
   their output; the rubric is your definition of done and each criterion
   must be confirmed by you.
3. **Artifacts**, if the agent published a report, page or image.
4. **Conversation details** such as a used skill, a subagent or a learning
   proposal waiting in the Library inbox.

Use the **Changes** tab to leave review comments on lines and **Send
review** to deliver them as one message. A reply in the composer sends the
agent back to work (`running`, then `review` again). You can also stop the
task, retry a failed one, or rename a started task from **More**.

## 7. Merge and mark done

A task in its own worktree has a **Worktree** panel. When you are happy with
the work, press **Merge** to merge its branch into the project's base branch,
or **Open PR / Open MR** to push the branch and open a pull request. If the
work does not belong in the base, use **Clean up** to remove the worktree
(keeping or deleting the branch) before deleting the task.

Press **Mark done** to close the task. A person does this, unless you let
[an agent on Autopilot](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks)
finish its own tasks, or let an agent
[close the tasks it judges done](/docs/user/concepts/agent-mode.md#let-an-agent-close-tasks-it-judges-done), or the task is an
[automation task](/docs/user/concepts/automations.md#automation-tasks-close-themselves)
or a [question about the code](/docs/user/concepts/agent-mode.md#ask-about-the-code):

- If a rubric has open criteria, **Mark done** returns `409 rubric_incomplete`
  until you confirm them. You can still force it with an explicit
  confirmation; the force is recorded on the task.
- Marking done on a task that is `waiting` asks first, because closing the
  workspace ends its background work.
- If the project's review checks failed or are unfinished, **Mark done** asks
  first and records their state. The check results are visible on the task.
- When a task linked to an issue is marked done, Delta Agent appends the
  agent's final reply and changed files to the issue. The issue itself stays in
  review until you close it.

The first-task guide above the composer follows these stages and hides when
you finish or dismiss it. After that, press **New task** for the next one.

## If something blocks you

Each blocker names the fix where it stops you:

- no agent CLI installed or enabled → [Install](/docs/user/getting-started/install.md)
  and **Settings → Subscriptions**;
- CLI not signed in → sign in with that CLI, or use a held
  [sign-in](/docs/user/concepts/sign-ins.md);
- runtime missing or too old → switch under **Settings → Runtime** or update
  herdr ([Troubleshooting](/docs/user/troubleshooting.md#herdr-is-missing-or-too-old));
- task waiting on a plan limit or memory pressure → see
  [Usage limits](/docs/user/concepts/usage-limits.md#limit-aware-queue);
- task held at a locked secrets key → sign in or open the key
  ([Troubleshooting](/docs/user/troubleshooting.md#the-secrets-key-is-locked));
- queue paused → press **Resume** or run `delta-agent resume`.
