# Glossary

The words Delta Agent uses, one meaning each. The app shows this same text under
**Help**: the **?** button beside a page's title opens it at that page, the
help button in the top bar opens it at the page you are on, and the `?` key
opens it on the keyboard shortcuts.

Each entry is one short definition. The user documentation has the detail;
an entry names its page.

Writing an entry: one `###` heading per term (the app and GitLab both derive
its anchor from the heading, so keep headings to words and spaces), a
definition of one to three sentences, links to other entries as `(#anchor)`,
and the documentation page as `[Docs: Section](user/...#section)`.
Entries under **Pages** say what a page is for; the help button of a page opens
its entry here, with the definitions of every term it links to. A heading's
anchor is also its id in every translation of this glossary
(`web/src/i18n/glossary/<locale>.md`, see
[guides/translations.md](guides/translations.md)), so renaming a heading
means updating the translations' `{#id}` too.

## Pages

### Agent mode

Not finished yet: parts of it are still being built, so you may run into problems.
Ask a question or start a brainstorm, report or analysis in a private
[Agent thread](#agent-thread), without choosing a folder. Replies stream in
as they are written; you can stop one, retry it or copy it. When Agent asks a
clarifying question, choosing a suggested answer sends it. An agent can look
things up in Work, such as what waits on you and how much of a subscription is
left, and create issues there, as far as its
[level](#agent-level) allows; a change to a project's library, or a new, changed
or resumed [schedule](#schedule) or [trigger](#trigger), always waits for you. The threads of
all your agents are on the left, those that [need you](#agent-thread) first,
with search and the archive. On a phone that list is the page you open on; a
thread fills the screen, and its back button counts the others that need you.
Unsent text stays in this tab until you sign out or close it, also across a
switch to Work. You can [dictate](#dictation) a message and have a reply
[read aloud](#read-aloud). Work keeps the queue, terminals, diffs and reviews.
[Docs: Agent mode and Work mode](user/concepts/agent-mode.md)

### Work mode

Open a [project](#project) to manage tasks, issues and Git. Switching to
[Agent mode](#agent-mode) leaves runs active and keeps your place in Work.
[Docs: First project and task](user/getting-started/first-task.md)

### Dashboard

What needs you now: tasks held at a prompt ([needs input](#needs-input)) and
turns waiting for your [review](#review) come first, then what is
[running](#running), [waiting](#waiting) and [queued](#queue). Start work with
**New task** (`n`). See [task](#task) and [pause](#pause).

### Waiting on me

What needs the person signed in, oldest first: questions on their tasks
([needs input](#needs-input)), their turns to [review](#review), the
[bake-offs](#bake-off) they can compare and the open [issues](#issue) assigned
to them. Their tasks are the ones they briefed or
[watch](#watch), plus what their notification settings add. Shown once
[user accounts](#user-account) are on.
[Docs: Each person's notifications](user/concepts/notifications.md#each-persons-notifications)

### Notification tray

What the bell in the top bar opens: everything that waits for you now, in
every [project](#project), with the project's name. Tasks that ask something
([needs input](#needs-input)) come first, then tasks that failed in the last
seven days, [bake-offs](#bake-off) to compare and turns to [review](#review).
The bell counts what you have not read: opening an entry or its page reads it,
and **Mark all as read** reads the rest. An entry leaves the tray once its task
no longer waits; news on it makes it unread again.
[Docs: The notification tray](user/concepts/notifications.md#the-notification-tray)

### Tasks

Every [task](#task) in the [project](#project), grouped by
[status](#task-status), with [subtasks](#subtask) drawn under their parent.
Filter with `/`; a [bake-off](#bake-off)'s contenders are listed like any task,
each with a link to its comparison.

### Bake-offs

Every [bake-off](#bake-off) in the [project](#project): ready to compare,
running, and the ones you kept a contender of or closed. Each row shows a lamp
per contender and opens the comparison; the undecided ones are also in the
rail and on the [dashboard](#dashboard).
[Docs: Bake-offs](user/concepts/bake-offs.md)

### Task page

One [task](#task): its conversation with the agent, the [changes](#changes)
it made, its [checks](#check) and [definition of done](#definition-of-done),
its [runs](#run) and timeline, and any [subtasks](#subtask),
[learnings](#learning) and [artifacts](#artifact) it produced. Reply in the
composer to start another [turn](#turn); **Mark done** is yours, unless an agent
on Autopilot may [finish it by itself](#finished-by-an-agent). **Enlarge** above
a diagram in a reply opens it in a large window at a readable size, where you
can zoom and scroll.

### Issues

The backlog: [issues](#issue) as a ranked list or a board, with the ones agents
and [triggers](#trigger) proposed waiting in [triage](#triage) and the ones you put off in
[Deferred](#deferred). **New issue**
(`c`) writes work down for later; **Start** on an issue briefs a
[task](#task) for it. **Tracker** links the project to GitHub Issues,
GitLab issues, Linear or Jira Cloud for two-way issue and comment sync.
[Docs: External issue trackers](user/guides/external-trackers.md)

### Automations

Work that starts without you: [schedules](#schedule) repeat a brief on a
cadence, and [triggers](#trigger) let a CI job or script start a task or file
an issue with one call. Their tasks are [automation tasks](#automation-task)
and close themselves.

### Insights

The [project](#project)'s recorded history over the last 8, 13 or 26 weeks:
spend per [archived agent](#archived-agent) and [agent platform](#agent-platform),
the runs whose [context use](#context-use) stands out, time spent waiting on
you, outcomes and retries, and what each
[schedule](#schedule) did. Cost shows what was billed by API key apart from
the list-price value of [subscription work](#billing-mode), which is
hatched. Some figures are estimates, and the page says which. Weeks start
Monday 00:00 in your [time zone](#time-zone).
[Docs: Insights](user/concepts/projects.md#insights)

### All projects

Spend and token usage compared across every [project](#project), with the
[spend limits](#spend-limit) that apply to all of them. Tasks that belong to
no project are added up as **Unfiled tasks**. Open it from the **Delta Agent**
mark at the top of the rail.

### Library

What Delta Agent composes into a task's [context](#context):
[skills](#skill), [memories](#memory) and [rubrics](#rubric) (with the
project's [checks](#check)), plus the [learnings](#learning) agents propose
for it. Nothing an agent proposes enters the library until you accept it.

### Artifacts

Every [artifact](#artifact) agents published in this [project](#project):
pages, documents, slide decks, design boards, whiteboards and images, each with
its versions. Reference one in a new task's brief to have an agent read or
revise it.

### Branches

Every local branch and [worktree](#worktree) in the [project](#project)'s
repositories that is not merged into the [base branch](#base-branch), with the
tasks that worked on it. Merge, open a [pull request](#pull-request), start a
task on a branch or clean up from here.
[Docs: Branches](user/guides/worktrees-and-merging.md#branches)

### Pull requests

Every [pull request](#pull-request) opened for this [project](#project)'s
task branches, from Delta Agent or elsewhere, with its review, comments and CI as
the provider reports them, and the [tasks](#task) behind it.
[Docs: Pull requests](user/guides/worktrees-and-merging.md#pull-requests)

### Connections

The [connections](#connection) and [secrets](#secret) this
[project](#project)'s agents can use: MCP servers and APIs, shared ones and the
project's own. Switch a shared one off for this project here; add or share
one under Settings.
[Docs: Connections and secrets](user/concepts/connections.md)

### Settings

What this Delta Agent instance is wired to: [modules](#module), the
[runtime](#runtime), [agent platforms](#agent-platform), their accounts and
default platforms, [connections](#connection) and [secrets](#secret), the
[queue](#queue) limits, backups, notifications and access, and the project's
[templates](#template). Live settings apply at once; the rest come from
`config.toml`.

### Offline mode

A server-wide switch in Settings › Server that stops outbound integrations
and remote runner connections. Agents and task commands keep their own network
access. Price estimates use cached or built-in prices.

## Work

### Project

A working directory and everything Delta Agent keeps for it: its tasks, issues,
library, automations and artifacts. One project never sees
another's. Switch projects at the top of the rail; **Manage…** there archives
one, which takes it out of the menu and keeps everything it holds. A new
project starts from a folder on this machine, from **A new folder** with an
empty Git repository, or from a repository URL with **Clone a repository**:
Delta Agent clones it into the projects folder
(`[git] projects_root`, else your home folder), signing in to a private
repository with a [connection](#connection)'s token, and creates the project
from the clone. An [agent in Agent mode](#agent-level) can create one for an
admin.
[Docs: Projects](user/concepts/projects.md)

### Sample project

A practice [project](#project) Delta Agent makes in its own data folder: a small
Python shop with one failing test and a TODO, with practice
[briefs](#brief) that show an [approval](#approval), a
[review](#review) of [changes](#changes), a [worktree](#worktree) merge and an
[artifact](#artifact). None of your own code is in it. Once it is archived,
**Delete the sample** removes it with its tasks, their worktrees and its
folder.
[Docs: Try it without your own code](user/getting-started/sample-and-demo.md)

### Agent thread

A private conversation saved outside any [project](#project) or [task](#task).
Its first message names it; rename, archive or delete it from its header.
Deleting takes its messages, files, reports and schedules along; what it made
in Work stays. A failed
or stopped reply keeps the question, so **Retry** asks it again in the same
thread. A reply you stop also keeps the text so far, marked **Stopped**; Agent
leaves it out of later answers unless you press **Continue**. People using the
same installation operator identity share its history. Its owner can file a
reply's recommendations from it into a project's [triage](#triage) with
**File in Work**: issues marked Agent that
show nothing of the conversation. The thread then shows each one's status in
Work (in triage, accepted, in progress, done or dismissed) until they lose
access to its project. A recommendation it already filed names that issue
and offers **File again**. It can also read [Work sources](#work-sources) and
become a [report](#report).

Each thread has one state, and the sidebar has a section for each. It is in
**Needs you** when something in it waits for you: an answer to choose, a change
or a plan to approve, a question, permission prompt or [review](#review) of a
task it started, a limit it reached, or something that failed. Otherwise it is
in **Working** or **Recent**. The number of threads that need you counts each
once, across all agents. Opening a thread does not end a
wait; dealing with it does, also in [Work](#work-mode) or on another device. A
failure, or a reply you leave unanswered, can also be marked as **handled**, in
the menu of its row. The list shows the threads of all agents by state: those
that need you first, the longest waiting on top, each with its reason. Opening
one goes to what waits.
[Docs: State of a thread](contracts/api.md#state-of-a-thread)

A thread is **unread** when a reply arrived that you have not seen. Opening it
reads it, on all your devices; **Mark as unread**, in the menu of its row and
under **More actions**, puts the mark back. Reading does not end a wait and does not move the thread.

### Your agents

Agents you make in [Agent mode](#agent-mode), each with a name, instructions
and its own [threads](#agent-thread), beside the [General agent](#general-agent). An
agent reads [Work sources](#work-sources) from, and files issues into, only
the [projects](#project) you link to it: none, one or several, changed at any
time. Without a link it reaches no project; the General agent reaches every
project you can open. A link gives no access you lack. They are as private as
your threads until you share them, and deleting one deletes your threads and
[notes](#agent-notes) with it. They stand in **Agents** below the threads, each
once with its projects, in your [groups](#agent-groups). Choosing one shows only
its threads and starts new chats with it.
[Docs: Your agents](user/concepts/agent-mode.md)

### Shared agent

An [agent](#your-agents) its owner shares with the members of its
[projects](#project). They can read its instructions and use it with their own
access, in the projects they can open and in threads only they see. Only the
owner changes, shares or deletes it. They are not told who uses it, but an
[issue](#issue) it changes names the person in its activity. When it is no
longer available to someone, their threads with it become **read-only**.
[Docs: Share an agent](user/concepts/agent-mode.md)

### Proposed agents

[Agents](#your-agents) the model suggests for one [project](#project), after a
few questions you can all skip. Each comes with a purpose, instructions, a
[level](#agent-level), a reason and sometimes a model. Nothing exists until you
create it: edit them, ask for a change in words, or leave some out. They work
only in that project and are private. Autopilot is never proposed. Your answers
and the proposal are kept for you alone until you start over.
[Docs: Let Delta Agent propose agents](user/concepts/agent-mode.md#let-delta-agent-propose-agents)

### General agent

The [agent in Agent mode](#your-agents) everyone has. It reaches every
[project](#project) you can open, and its level and limits are yours to set.
[Docs: Your agents](user/concepts/agent-mode.md#your-agents)

### Agent groups

Groups of your own for [your agents](#your-agents), made with **New group** and
shown in the order you give them. An agent is in one group at most: putting it
in another moves it. The ones in none stand below, under **Not in a group**.
Only you see your groups, and they change nothing about what an agent reaches;
deleting a group keeps its agents.
[Docs: Groups](user/concepts/agent-mode.md#groups)

### Model of a chat

The Claude [account](#agent-account), model and effort an
[agent thread](#agent-thread) runs on, chosen by the composer and kept until you
change it. Without a choice of its own a thread follows its
[agent](#your-agents)'s default, and without that the default account and Claude
Code's own default model. The model that wrote a reply is shown under it. When
the account cannot be used, the thread says so and offers others; it does not
switch by itself.
[Docs: The model of a chat](user/concepts/agent-mode.md#the-model-of-a-chat)

### Agent notes

What an [agent in Agent mode](#your-agents) remembers for you between
[threads](#agent-thread): decisions and preferences you gave it, each a short
text that can be about one [project](#project). A saved note stands under the
reply with **Undo**; **Your notes** there and in the agent's settings lists
them all, to change, delete or switch off with **Remember between threads**.
The agent's [level](#agent-level) says whether it asks first, and after web
pages, files or the result of a task it always does. Only you see your notes, also with
a [shared agent](#shared-agent). They are not a [memory](#memory) of Work, but
**Copy to project memory** makes one from a note.
[Docs: Notes between threads](user/concepts/agent-mode.md)

### Agent level

What an [agent in Agent mode](#your-agents) may change in Work without asking
you: **Ask first** (every change waits), **Manage** (creates, edits, assigns and
[triages](#triage) [issues](#issue), saves views of them and starts [tasks](#task) on its own, but
asks before a change that reaches an issue tracker such as GitHub and before it
creates a [project](#project); the default) or **Autopilot** (makes
those too, and [finishes its own tasks](#finished-by-an-agent)). Cancelling
accepted work and reopening a closed issue wait on every level. At one of its [limits](#agent-limits) it asks on every level. Set it
with the pencil next to the agent, the [General agent](#general-agent) included. For a
[shared agent](#shared-agent) everyone has a level of their own. A change that
waits is a card under the reply that you accept or reject. After web pages,
attached files or the result of a task every change waits, whatever the level,
except picking an answer that a task's question offers. A new or changed
[check](#check) also waits on every level, as do
[some other changes](user/concepts/agent-mode.md#what-waits-for-you-and-what-stays-yours).
[Docs: What an agent may do in Work](user/concepts/agent-mode.md)

### Task card

A [task](#task) in the [Agent thread](#agent-thread) whose agent started it, live
under the reply: its status, model and time, and at
[review](#review) its agent's own summary, the changed files and checks. There
you **Ask for changes** and take its work to a pull or merge request: **Open merge
request**, then **Review merge request** on the Git host. After the merge it says what
the agent makes of the task. Without a Git connection you **Approve** it and **Merge**
its branch there. You also mark its
[issue](#issue) done or **Retry** it, as you would in Work and with your own access. What it
asks stands above the message box, where you answer it, or in the
[tasks of the thread](#tasks-of-a-thread) beside the chat. In a project you can
no longer open it says only that there is a task.
[Docs: Follow a task in the thread](user/concepts/agent-mode.md#follow-a-task-in-the-thread)

### Tasks of a thread

The list to the right of an [Agent thread](#agent-thread) with every
[task](#task) its agent started: what waits for you first, then what is active,
then what is finished. Select one for its details, to answer what it asks and for the
actions of its [task card](#task-card). It folds to a strip that still shows how many wait for
you; on a phone a button opens it.
[Docs: All tasks of a thread](user/concepts/agent-mode.md#all-tasks-of-a-thread)

### Code question

A [task](#task) that an [agent in Agent mode](#your-agents) started only to answer
a question about the code of a [project](#project). It runs in
[Read only](#permission-mode), its answer appears on its [task card](#task-card)
with files and lines, and Delta Agent marks it [done](#done) when it answered and
nothing changed. It is not in the list or count of what waits for your
[review](#review). When something is not certain, or once you write in it, it
stays open and says why.
[Docs: Ask about the code](user/concepts/agent-mode.md#ask-about-the-code)

### Finished by an agent

A [task](#task) that an agent on Autopilot ([agent level](#agent-level)) started,
merged and marked [done](#done) without you. It may only when every
[check](#check) of the project passed on exactly the commit it merged, the
[definition of done](#definition-of-done) was confirmed by a person, and the base
is not a [protected branch](#protected-branch). The task says which agent did it
and on what grounds. When a condition is not met, the task stays in
[review](#review) and says which one. The [issue](#issue) stays open for you,
unless it is a step of a [plan](#plan) you approved: the agent closes that too.
[Docs: Let an agent finish its own tasks](user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks)

### Closed by an agent

A [task](#task) that an [agent in Agent mode](#your-agents) marked [done](#done)
because it judged that it is. It may do that without asking only for tasks it
started, and only when you switch on **May close tasks it judges done** for it; that
is off by default. Otherwise it proposes it on a card. It looks at a task by itself
once you merged its pull or merge request. The work must be merged, or
there must be none, and nothing may be open. It never merges. The task shows the
agent's reason, and **Reopen** in the thread takes it back.
[Docs: Let an agent close tasks](user/concepts/agent-mode.md#let-an-agent-close-tasks-it-judges-done)

It can close an [issue](#issue) the same way, when you switch on **May close issues
it judges done**, which is off by default too. A task of the issue must be done, all
its work merged, and no task or sub-issue open. The issue's activity shows the reason.
[Docs: Let an agent close issues](user/concepts/agent-mode.md#let-an-agent-close-issues-it-judges-done)

### Pushed by an agent

A [task](#task)'s branch that an [agent in Agent mode](#your-agents) had Delta Agent push
to the Git host, with a [pull or merge request](#pull-request) for it. You approve it on a
card that shows what goes out, unless you switch on **May push branches of its tasks** for
that agent; that is off by default. The agent then pushes finished work without asking, also
after it read what a task wrote. It never merges, never overwrites commits on the host,
and never pushes to a [protected branch](#protected-branch).
[Docs: Let an agent push a branch](user/concepts/agent-mode.md#let-an-agent-push-a-branch)

### Pulled by an agent

The [shared checkout](#shared-checkout) of a project that an
[agent in Agent mode](#your-agents) had Delta Agent bring up to date with the Git host,
for example after a merge. You approve it on a card that shows the branch and its old and new
commit, unless you switch on **May pull the main checkout** for that agent; that is off by
default. It only moves the branch forward, and refuses when something is uncommitted, the
branch has diverged or a task works there. Switching the branch and cleaning up merged
branches always ask you.
[Docs: Let an agent update your local branch](user/concepts/agent-mode.md#let-an-agent-update-your-local-branch)

### Done after its merge

A [task](#task) that Delta Agent marked [done](#done) because you merged its pull
or merge request on GitHub or GitLab. An admin switches this on per
[project](#project), under **Project settings**; it is off by default. The merge
must hold the task's last commit and nothing may be left open; else the task stays
in [review](#review) and says why. **Keep open after its merge**, under **More**
on a task, leaves one task to you.
[Docs: Mark tasks done after their merge](user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge)

### Kept commit

A commit of an agent in the sandbox that does not follow on the [task](#task)'s
branch, because the agent rewrote the branch or committed elsewhere. Delta Agent
keeps it apart and does not merge or push the task until you choose **Use this
commit** or **Drop it** on the task page.
[Docs: Commits of a task in the sandbox](user/concepts/permissions.md#commits-of-a-task-in-the-sandbox)

### Protected branch

A Git branch that no agent merges into by itself, such as `main` or `release/*`.
An admin lists them per [project](#project) under **Project settings**. No agent has one
pushed either. People merge into them as before. With an empty list an agent on Autopilot may merge
into any branch.
[Docs: Let an agent finish its own tasks](user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks)

### Plan

A parent [issue](#issue) with ordered sub-issues that an
[agent in Agent mode](#your-agents) drafted from your conversation. It stands as an
outline in the [thread](#agent-thread), where you change, add, remove and reorder
its items. Nothing of it is in Work before you approve it, whatever the
[agent level](#agent-level). The approval creates all issues at once, together with
a new [project](#project) if the plan has one. With **Also start the work** each
issue gets a [task](#task) once everything it waits for is done and merged, within
the agent's [limits](#agent-limits), until you choose **Stop further starts**. An agent
on Autopilot closes the issue of a step when it [finishes](#finished-by-an-agent) the
task; the parent issue is yours to close.
Afterwards the outline shows how the issues stand.
[Docs: Turn a conversation into a plan](user/concepts/agent-mode.md#turn-a-conversation-into-a-plan)

### Automatic turn

A reply in an [Agent thread](#agent-thread) that nobody asked for with a message:
a [task](#task) its agent started is ready for review, answered a
[question](#code-question), failed or needs you, or its request was merged. The
line **Went on by itself** above it names the tasks. At most 5 in a row without a
message from you, and a day as many as [your limit](#agent-limits) for the agent
allows. With **No limit** both fall away, and it stops only when 5 in a row told
nothing new. A [pause](#pause) or a full plan holds it back until later.
[Docs: When the agent goes on by itself](user/concepts/agent-mode.md#when-the-agent-goes-on-by-itself)

### Agent limits

How much an [agent in Agent mode](#your-agents) does by itself for you, in its
settings under **Limits**: **Open tasks**, **Tasks a day**, **Spend a day**,
**Automatic turns a day** and **Kept free for you**, the part of each
subscription its tasks leave alone. At a limit it asks you first. For automatic
turns, 0 is never and **No limit** is as often as there is news. The numbers
are yours alone, also for a [shared agent](#shared-agent), and an agent cannot
change them. A day ends at midnight UTC.
[Docs: Limits of an agent](user/concepts/agent-mode.md)

### Pause agent

Stops an [agent in Agent mode](#your-agents) from changing anything in Work and
from doing anything by itself, at once and for you alone, until you choose
**Resume agent**. It still answers you and reads Work, and [tasks](#task) that
run go on. In its settings and under **More actions** of a thread.
Not the [pause](#pause) of Delta Agent or a project.
[Docs: Pause an agent](user/concepts/agent-mode.md)

### Agent activity

What an [agent in Agent mode](#your-agents) did in Work for you, and what it
wanted to do: when, why, what came of it and whether you accepted it. **Show
activity** in its settings or under **More actions** of a thread, with a filter
by [project](#project). **Undo** puts an edit of an [issue](#issue) or a
[triage](#triage) decision back. Only you see it, and a line goes with its
thread or the agent.
[Docs: See what an agent did](user/concepts/agent-mode.md)

### Work sources

Read-only Work data an [agent thread](#agent-thread) attaches with **Work
data** by the composer: up to 10 [projects](#project) you can read and a
date range. Each message sends the agent summaries of their
[issues](#issue) and [tasks](#task), status changes, cost and
[Waiting on me](#waiting-on-me), checked again at that moment; never files,
transcripts or secrets. Replies cite records as links, and a project you
lose access to shows **No access** instead. Its days run in your
[time zone](#time-zone).
[Docs: Work sources](contracts/api.md#work-sources)

### Thread file

A CSV or plain-text file (up to five of 1 MiB) you attach to an
[Agent thread](#agent-thread) to ask about it, or one sheet of an .xlsx,
.xls or .ods workbook: you pick the sheet, and it is read as its CSV export would
be, formulas as their saved results and never run; **Inspect** shows what Delta
Agent read, with column totals, missing values, the first rows and problems
such as short rows. Every later message gives Agent the file as data, and
replies name the files and rows they rely on. **Remove** deletes it from the
thread, though backups keep earlier copies until they rotate.
[Docs: Private files in a thread](contracts/api.md#private-files-in-a-thread)

### Web research

A switch by the composer that lets one [Agent thread](#agent-thread) search
and read public web pages, off until you turn it on. **Web research on** stays
above the composer while it is. Each message can then start a web search with
words from the chat; Delta Agent reads the pages it finds, or ones you name,
and the reply links to those it relies on. Under the reply you see what was
searched for, which pages were read and which were not, and why. An address
on this machine or a private network is always refused. What a page says is
used for that reply only and never followed as an instruction. Runs of an
[Agent schedule](#agent-schedule) in the thread use it too while it is on.
[Docs: Web research in a thread](contracts/api.md#web-research-in-a-thread)

### Report

A private write-up of an [Agent thread](#agent-thread) that only its owner
can open, made with **Reports** in the thread's header: a summary,
evidence, tables, uncertainties and recommended actions, citing the
conversation, [thread files](#thread-file) and [Work sources](#work-sources).
**Based on** names the questions and time range it read and any source
that was missing, cut or out of reach. Correct a section by editing it or
asking Agent to refine it; every save is a revision, and **Restore** copies
an older one as the newest. **Copy** and **Download** give Markdown. **File
in Work** files one recommended action into [triage](#triage) with only its
own text. Deleting the report or its thread erases every revision; issues
filed from a deleted report stay in Work and are listed in the thread.
[Docs: Reports from a thread](contracts/api.md#reports-from-a-thread)

### Agent schedule

A question Agent asks again in one of your private
[Agent threads](#agent-thread), on the days and times you pick, added with
**Schedules** in the thread's header. Each run writes a [report](#report)
revision or an ordinary reply from the [Work sources](#work-sources) you can
open at that moment, and notifies you when you want that. It belongs to you,
not to a project, and starts no [task](#task); a [schedule](#schedule) in
Work does. A run that was skipped or failed says why in the thread, and five
failures in a row switch the schedule off. **Pause**, **Run now**, edit and
delete are in the thread and under **Settings → Agent schedules**. Deleting
the thread deletes its schedules.
[Docs: Schedules in a thread](contracts/api.md#schedules-in-a-thread)

### Dictation

Speaking a message to Agent with the microphone beside **Send**. The
recording goes to the speech-to-text endpoint an admin chose (named before
your first recording), and its text joins your message for you to edit; it
is sent only when you press **Send**. Nobody keeps the audio. Esc discards a
recording.
[Docs: Voice in the Agent chat](user/guides/voice.md#dictate-a-message)

### Read aloud

The speaker button on an Agent reply: your device reads it with one of its
own voices, so the text does not leave the device. Select it again or press
Esc to stop.
[Docs: Voice in the Agent chat](user/guides/voice.md#read-a-reply-aloud)

### Task

One [brief](#brief) given to an agent and everything that follows: the
conversation, its [runs](#run), its [changes](#changes) and your
[review](#review). A task is never finished by the agent that works on it: you
mark it [done](#done), or an [agent on Autopilot](#finished-by-an-agent) that
started it. A [code question](#code-question) closes itself, and in a project that
switched it on so does a task [after its merge](#done-after-its-merge).
[Docs: Task lifecycle](user/concepts/tasks.md#task-lifecycle)

### Brief

What you ask the agent to do: the first message of a [task](#task). Delta Agent
delivers it after the task's [context](#context).

### Turn

One round of work: your message (the [brief](#brief) or a reply) and what the
agent does until it stops to wait for you. A settled turn puts the task in
[review](#review), or [waiting](#waiting) while its background work runs.

### Run

One launch of the agent for a [task](#task): its terminal, agent session,
usage and transcript. **Retry** resumes the agent's session in a new run when
the [agent platform](#agent-platform) allows it, and starts afresh otherwise.

### Timeline

A [task](#task)'s record of what happened, in order: every status change,
[run](#run), [approval](#approval), [check](#check) and secret read, on the
[task page](#task-page).

### Trimmed output

A tool result whose middle Delta Agent cut away to save space, keeping its first
and last kilobyte, a set number of days after its [task](#task) finished. It
shows a **Trimmed** tag; the rest of the conversation and the
[timeline](#timeline) stay whole. [Docs: Trimming tool output](user/guides/operations.md#trimming-tool-output)

### Follow-up

A new [task](#task) started from another one, linked to it as its child.
By default it waits in the [queue](#queue) until the first task is marked
[done](#done).

### Open question

Something [Codex](#agent-platform) asked in passing, without waiting for you:
it goes on with an assumption. The question stays above the message box of the
[task](#task) until you answer or skip it, and your answer goes out as an
ordinary message once the [turn](#turn) is over. A question an agent does wait
on puts the task in [needs input](#needs-input) instead.

### Task status

Where a [task](#task) stands: [queued](#queue), starting,
[running](#running), [needs input](#needs-input), [waiting](#waiting),
[review](#review), [done](#done), [failed](#failed) or [stopped](#stopped).
The lamp colours follow it: yellow when it needs you, blue when it waits for
review, green while it runs.

### Running

The agent is working on a [turn](#turn).

### Needs input

The agent stopped on a question or an [approval](#approval): it waits for you
to answer from the [task page](#task-page) (number keys pick an option).

### Waiting

The [turn](#turn) settled, but the agent left background work running (a
shell, a monitor, an async agent) or a [subtask](#subtask) it delegated is
still open. The task moves to [review](#review) once that work ends. Waiting
holds no [queue](#queue) slot.

### Review

The agent finished its [turn](#turn) and the result is yours to look at: read
the reply and [changes](#changes), see the [checks](#check), then reply for
another turn or mark it [done](#done). Review is not finished.

### Done

You marked the [task](#task) done. Only a person does that (a
[definition of done](#definition-of-done) can require its criteria first),
except for [automation tasks](#automation-task) and answered
[code questions](#code-question), which close themselves, tasks
[finished by an agent](#finished-by-an-agent) on Autopilot, tasks
[done after their merge](#done-after-its-merge) and tasks
[closed by an agent](#closed-by-an-agent) that you let do so.

### Failed

The agent exited or crashed, or its terminal was lost. **Retry** starts a new
[run](#run).

### Stopped

You (or **Stop everything**) stopped the [task](#task). Its history stays;
**Retry** starts a new [run](#run).

### Queue

[Tasks](#task) waiting for a free run slot. The queue starts them by issue
priority, then the order you set on the dashboard, then age, within the
limits under Settings → Server (active runs, runs per repository). A task
it holds back shows why on a chip: its account is out of usage, a budget is
reached, or the server's memory is under pressure.
[Docs: Queue order](user/concepts/tasks.md#queue-order)

### Pause

Holds all new agent work, for Delta Agent or for one [project](#project): the
[queue](#queue) starts nothing and [schedules](#schedule) and
[triggers](#trigger) skip. Running agents finish their turn. **Stop
everything** pauses and then stops every active task. An [agent in Agent
mode](#your-agents) can do both for one project when you ask; resuming always
needs your approval.
[Docs: Pause and stop everything](user/concepts/tasks.md#pause-and-stop-everything)

### Approval

A question the agent's CLI asks before it edits a file, runs a command or uses
a tool. It holds the task in [needs input](#needs-input) until you answer, or
until an [approval rule](#approval-rule) answers it for you.

### Not recognised

An agent dialog Delta Agent could not read, usually because the
[agent platform](#agent-platform) is a version it was not
[tested with](#tested-versions). The task page shows the screen text and the
keys to answer it with; **Capture screen** saves it, with the agent's
version, as a file for a bug report.
[Docs: Agent CLI versions](user/concepts/runtime.md#agent-cli-versions)

### Recommendation

What an [agent in Agent mode](#your-agents) would answer to an [approval](#approval)
of a [task](#task) it started, with its reason. It stands under the request, as the
agent's words. Nothing is chosen or sent: you answer.
[Docs: What the agent recommends](user/concepts/agent-mode.md#what-the-agent-recommends)

### Approval rule

A project rule that answers matching [approvals](#approval) for you: this
exact command, commands starting with a prefix, or edits to matching files.
Add one under Project settings → Approval rules, or straight from a waiting
approval.
[Docs: Approval rules](user/concepts/permissions.md#approval-rules)

### Permission mode

What the agent may do before it has to ask. In a project in the
[sandbox](#sandbox) there are four, which the sandbox enforces: Read only, Ask
first, Unattended and Full auto. In any other project there are six: Agent's own
settings, Read only, Ask first, Auto-edit, Sandboxed and Full auto. Delta Agent
passes those to the [agent platform](#agent-platform) at launch and the CLI
enforces them.
[Docs: Permission modes](user/concepts/permissions.md#permission-modes)

### Sandbox

What one task may reach: files, hosts, secrets and memory. A project runs its tasks
here or on the [host](#host), which whoever creates it chooses. The
[permission mode](#permission-mode) decides the rules, and
the task page lists them. The project, and a person for one task, set the hosts
it reaches and its memory and processor limits. A container carries them out, or
bubblewrap on a Linux server without containers. The task commits in a Git
folder of its own, and Delta Agent brings its commits into the repository. It has
a home folder of its own too, without other agents' sign-ins, where its agent
allows that, and no token of an [MCP server](#connection). A rule that Delta
Agent does not enforce is marked.
[Docs: The sandbox of a project](user/concepts/permissions.md#the-sandbox-of-a-project)

### Host

The machine a task runs on, when its project does not use the
[sandbox](#sandbox). Each agent CLI then holds its [permission mode](#permission-mode)
with its own flags. Whoever creates a project chooses sandbox or host, and an admin
can change it later; an agent never can. A project on the host can have a note, such
as why it runs there. Tasks without a project run on the host.
[Docs: Sandbox or host](user/concepts/permissions.md#sandbox-or-host)

### Sandbox question

What a task in the [sandbox](#sandbox) asks a person in Ask first before
something leaves it: a host that is not listed, a push, a
[tool](#tool-setting) nobody allowed, or an API connection. A person answers for
the task, an admin also for the whole project; an agent never can.
[Docs: Questions from the sandbox](user/concepts/permissions.md#questions-from-the-sandbox)

### Tool setting

What the sandboxed tasks of a project may do with one tool of a
[connection](#connection): allow, ask or refuse, and whether it only reads. An
admin decides; what the tool's server says about it is a suggestion. A tool that is
new or that changed counts as not decided.
[Docs: Connections in the sandbox](user/concepts/permissions.md#connections-in-the-sandbox)

### Issue

A piece of work in the backlog, such as `ABC-42`, kept before it is ready to
brief and after its tasks end. Each [task](#task) is one attempt at it; the
issue follows its tasks (in progress, in review) but only you close it, except
for a step of a [plan](#plan) that an agent on Autopilot finished and an issue
[closed by an agent](#closed-by-an-agent) that you let do so. Marking a task done
leaves its issue in review. A task
started on an issue with open sub-issues runs each in a [subtask](#subtask),
in blocker order.
[Docs: Issues and backlog](user/concepts/issues.md)

### Triage

Where proposed [issues](#issue) wait for you: ones an agent filed, a
[trigger](#trigger) filed, an [automation task](#automation-task) left as
follow-up work, or someone filed from an [Agent thread](#agent-thread)
(marked Agent). Accept one into the backlog, [defer](#deferred) it, or dismiss
it. An agent in Agent mode can do that for you, as far as its
[level](#agent-level) allows, and merge a duplicate into the issue that stays.

### Deferred

[Issues](#issue) you put off: kept on their own tab, out of the backlog and the
board. Move one to Todo or the backlog when its time comes, or dismiss it. Tasks
and agents never move an issue out of Deferred; only you do.

### Bake-off

One [brief](#brief) sent to two or three agent configurations (another
[agent account](#agent-account), [agent platform](#agent-platform), model or
effort, or the same one with the [Delta Agent core](#delta-agent-core) or another
[compaction window](#compaction-window)). Each
contender is an ordinary task in its own [worktree](#worktree). Once all have
settled the bake-off is **ready to compare** and you are told once; you keep
one or close without a winner. Tick **Bake-off** in New task.
[Docs: Bake-offs](user/concepts/bake-offs.md)

## Agents

### Subscription

A plan you pay for that tasks run on, added under Settings → Subscriptions.
Each runs in its own [agent platform](#agent-platform) and offers its own
models: Claude in Claude Code, ChatGPT in Codex, Google AI in Antigravity CLI
and OpenCode in OpenCode. Only added subscriptions run tasks and show their
usage in the top bar. **Advanced** on the same screen holds
[other models](#other-models), extra [Claude accounts](#claude-account) and
their config folders, account defaults, [held sign-ins](#held-sign-in) and API
keys, [billing](#billing-mode) and the installed versions.
[Docs: Sign-ins](user/concepts/sign-ins.md)

### Other models

The models of another [subscription](#subscription) in Claude Code or Codex:
those of OpenCode Go. Off by default, with a switch per app under Settings →
Subscriptions → Advanced; switching one on asks for that plan's API key. The
model menu shows them in a group of their own that names the plan that pays.
Switched off, tasks that already use such a model keep it.
[Docs: OpenCode Go in Claude Code and Codex](user/concepts/sign-ins.md#opencode-go-in-claude-code-and-codex)

### Agent account

The subscription or login a [task](#task) runs on: a Claude account, ChatGPT,
OpenCode Go, OpenCode's Mistral or Google Gemini plan, Antigravity CLI or a
configured custom agent. Pick one in New task, Edit task, Start issue or a
[bake-off](#bake-off) contender, and pick its
[agent platform](#agent-platform) to override the account's default platform
from Settings → Subscriptions → Advanced → Account defaults. An account can also have
a default model and effort there, which its new tasks start with.
[Docs: Account and platform](user/concepts/tasks.md#account-and-platform)

### Agent platform

The program that does the work: Claude Code, Codex, OpenCode or Antigravity
CLI, also called the CLI. Add one under Settings → Subscriptions before
tasks can use it; each [agent account](#agent-account) starts new tasks on its
default platform chosen there, which a task may override. The top bar shows
the plan usage of the ones with a reading. Each CLI's conversation is read
from its own session log.

### Tested versions

The versions of an [agent platform](#agent-platform) Delta Agent was tested
with, such as 2.1.0–2.1.x. Settings → Subscriptions, `delta-agent doctor` and
each [run](#run) say when the installed version is outside them: a newer one
usually works, but a changed screen can leave a dialog
[not recognised](#not-recognised).
[Docs: Agent CLI versions](user/concepts/runtime.md#agent-cli-versions)

### Archived agent

A named agent Work had before agents moved to [Agent mode](#agent-mode): a
role with instructions, [skills](#skill), [memories](#memory) and defaults.
All of them are archived. Nothing uses one, but it can still be read under
Settings › Archived agents, and old tasks and [Insights](#insights) still name
it. A [schedule](#schedule), [trigger](#trigger) or queued task that used one
runs with the [settings kept from it](#kept-settings). To make a new agent, go
to Agent mode: **Set up agents** proposes some for the project.
[Docs: Archived agents](user/concepts/agents.md#archived-agents)

### Kept settings

What an [archived agent](#archived-agent) gave to a [schedule](#schedule), a
[trigger](#trigger) or a task: its role, instructions, [skills](#skill),
[memories](#memory), [rubric](#rubric), account and context settings, copied
when the agent was archived. The dialog shows them under **Settings kept from**
the agent; **Remove** there takes them off. They never give a run more
[permissions](#permission-mode) than it had.
[Docs: Settings kept from an agent](user/concepts/agents.md#settings-kept-from-an-agent)

### Subtask

A [task](#task) an agent hands to another run by ending its reply with a
`delta-agent:subtask` block, on its own agent platform. It runs through the
[queue](#queue) like any task and ends in [review](#review); its parent is
[waiting](#waiting) until it ends. Its branch starts from the parent's work
branch and merges back into that one. **Send outcome** passes its result back,
together with every other finished outcome not yet sent: each message wakes
the parent's agent for a turn that reads its whole context again. A subtask
for a sub-issue of the parent's [issue](#issue) sends its outcome by itself.

### Claude account

A Claude Code login (its config folder, or a sign-in Delta Agent holds) that
Claude tasks can run as, and OpenCode tasks on a [Claude Agent](#claude-agent)
model. It is an [agent account](#agent-account): add accounts under Settings →
Subscriptions → Advanced; a task or [template](#template) picks one, and a
task may run it on Claude Code or OpenCode. Accounts with
stored sign-ins can share one config folder, and an account can be added with
only a stored sign-in and no config folder at all; such an account runs only
on that sign-in, never on `~/.claude`. Each account shows the plan usage that
Claude Code reported in its last run. A task that hits a usage limit can be
switched to another subscription and model.

### Claude Agent

OpenCode's provider for a Claude plan: its `claude-agent/…` models run the
Claude Code installed beside OpenCode, so the work still comes from Claude
Code. Such a task runs on a [Claude account](#claude-account) and counts
against its plan. Connect it once per [runtime](#runtime) with
`opencode auth login` and Claude Agent.
[Docs: A Claude plan in OpenCode](user/concepts/sign-ins.md#a-claude-plan-in-opencode-claude-agent)

### Held sign-in

An API key that Delta Agent stores and gives to an agent's runs by itself, on
this machine, in a [container](#container-isolation) or as the agent user: an
Anthropic API key for a [Claude account](#claude-account), a Mistral or Gemini
API key that every OpenCode run gets for that provider's models (a Gemini key
spends a Google AI Pro or Ultra plan's monthly API credits), or an OpenCode Go
API key with which Claude Code and Codex run [other models](#other-models). An
account added with only a key has no config folder. A Claude subscription is not
held: Claude Code signs in to it itself. A `claude setup-token` token that an
older version stored is deleted 30 days after the upgrade. Store one under Settings → Subscriptions → Advanced → Sign-ins;
without one, each [runtime](#runtime) signs in on its own (Codex, OpenCode and
Antigravity CLI only sign in that way; Delta Agent cannot hold their own sign-in).
[Docs: Sign-ins Delta Agent holds](user/concepts/sign-ins.md#sign-ins-delta-agent-holds)

### Model and effort

Which model the [agent platform](#agent-platform) runs, and how hard it
thinks. Set per task, or as a default on a [template](#template). The task's [agent account](#agent-account) and platform
decide which models are offered.

### Model family

A line of models, such as Opus, without a version. Choose "Opus, newest" and
each new agent session starts on the newest version your
[agent account](#agent-account) and [agent platform](#agent-platform) offer at
that moment; choose one version to stay on it. The task shows the choice, and
its [run](#run) the exact version.
[Docs: Newest version or one version](user/concepts/tasks.md#newest-version-or-one-version)

### Preferred and blocked models

Your own order of [agent accounts](#agent-account) and
[model families](#model-family), and what must never be used for your work,
under Settings → Subscriptions → Your order and blocks. Set it for all your work, for one
project or for one of [your agents](user/concepts/agent-mode.md#your-agents). A
block for all your work cannot be lifted for one of them. You can still pick
something blocked by hand; Delta Agent marks it.
[Docs: Subscriptions and models you prefer or block](user/concepts/usage-limits.md#subscriptions-and-models-you-prefer-or-block)

### Why this model

Shown on a task whose subscription, model and effort Delta Agent chose: how
hard the agent that created it said the work is, why, and how much was left of
the plan's tightest limit at that moment. Your
[order and blocks](#preferred-and-blocked-models) count in the choice.
[Docs: When Delta Agent chooses](user/concepts/usage-limits.md#when-delta-agent-chooses)

## Knowledge

### Context

What Delta Agent tells the agent before your [brief](#brief), shown as **Agent
context** in the conversation: [skills](#skill), [memories](#memory), the
[definition of done](#definition-of-done), any [kept settings](#kept-settings),
how to start [subtasks](#subtask) and [secret](#secret) names. It is written once, when the task is created, so
later library edits never change an old task. It holds at most 16 KiB: when
there is more, Delta Agent's own guidance is left out before the agent's, and the
conversation says what was trimmed.

### Delta Agent core

The part of a task's instructions that is the same for every task: how to
shape the reply the human reads (brief what-was-wrong, what-changed and
what-is-left chapters, a summary of at most 10 lines whose bold first line
gives the done/can-be-closed verdict, and a preference for Markdown and
Mermaid visuals over text), how to
write Delta Agent's reply blocks ([subtask](#subtask), [issue](#issue),
learnings, [artifact](#artifact)) and where its API guide is. With the core
on, a Claude, Codex or OpenCode task gets it in its system prompt or
instructions, where compaction cannot summarise it away, and the task's own
context keeps only what is particular to it; a custom agent or Antigravity CLI
task gets it at the head of its brief. A [bake-off](#bake-off) contender can
run with or without it.

### Compaction window

How large an agent's conversation may grow before the agent summarises it
and carries on from the summary. Every Claude, Codex and OpenCode task has
one, 280k tokens unless the task or the configuration names another, and none
is above 300k, so no task's context reaches 300k. Each agent compacts a
little below its window, to leave room for the step that crosses it.

### Context use

How a [run](#run) used its agent's context, from the agent's log: the size of
its first prompt and how much of it came from the prompt cache, its largest
(peak) prompt, each compaction with the size before and after, and its
[cache rewrites](#cache-rewrite). Claude, Codex, OpenCode and Antigravity CLI runs show it on the run panel, in
a [bake-off](#bake-off)'s comparison and on [Insights](#insights), which lists
the runs that peaked above 200k tokens. Antigravity CLI's log has no
compaction records, so only its calls' context figures appear.
[Docs: Insights](user/concepts/projects.md#insights)

### Cache rewrite

A model call whose conversation had been cached, yet more than half of it was
sent uncached again, as when the prompt cache expired while a turn waited. It
costs as much as a fresh start of that context. A run's first call and the
first after a compaction start a new context and never count.

### Skill

A reusable method: instructions an agent follows for one kind of work.
Pick skills per task. Every project also has built-in skills that teach Delta Agent's own protocols.

### Memory

A standing fact Delta Agent puts in a task's [context](#context). A memory is
for the whole project or one repository, and has an importance; pinned ones
always come first. One of an [archived agent](#archived-agent) can be moved to
either.

### Rubric

A reusable [definition of done](#definition-of-done): the criteria a
finished [turn](#turn) is reviewed against. You pick one per task, and a
criterion can name a [check](#check).

### Definition of done

The criteria of a task's [rubric](#rubric), copied onto the task when it is
created. You sign them off in [review](#review); **Mark done** waits until
every one is confirmed, or until you force it, which is recorded.

### Check

A project command, such as `make verify`, that Delta Agent runs in the task's
working folder each time a turn settles into [review](#review), or on request.
Define checks in Library → Rubrics → Checks; results show on the
[task page](#task-page). An [agent in Agent mode](#your-agents) can run them and
propose new ones.
[Docs: Project checks](user/concepts/changes-and-review.md#project-checks)

### Learning

A [memory](#memory) or [skill](#skill) an agent proposes at the end of a
[run](#run). It waits in the Library's Learnings tab and on the task page;
nothing enters the library until you accept it.

### Template

A saved starting point for New task: a [brief](#brief),
[agent platform](#agent-platform), model and other defaults. Manage them
under Settings → Templates; [schedules](#schedule) and
[triggers](#trigger) can start from one, and so can an
[agent in Agent mode](#your-agents), without the template's
[permission mode](#permission-mode).

## Automation

### Schedule

Repeats a [brief](#brief) every N minutes or at set times on set days. Each
occurrence creates a [task](#task) through the [queue](#queue); one is skipped
while the previous task is still active. An agent in
[Agent mode](#agent-thread) can propose one when you say "run this every
Monday". To have a question answered in a
private thread instead, use an [Agent schedule](#agent-schedule).

### Trigger

A URL with its own secret that starts a [task](#task) (or files an
[issue](#issue) in [triage](#triage)) with one call from a CI job, git hook or
script. Delta Agent shows the secret once, with a ready `curl` command.

### Automation task

A [task](#task) a [schedule](#schedule) or [trigger](#trigger) started, or one
an agent created. Nobody is watching it, so Delta Agent marks it
[done](#done) after its turn settles, and files anything left for a person in
[triage](#triage).
[Docs: Automation tasks close themselves](user/concepts/automations.md#automation-tasks-close-themselves)

### Webhook

An outbound notification: Delta Agent posts task events (needs input, review,
done, failed, and others) to a URL you add under Settings → Notifications.
Not to be confused with a [trigger](#trigger), which is inbound.

## Code

### Worktree

A separate git working folder, on its own branch, that one [task](#task)
works in, so agents running at the same time never write to the same files.
New tasks in a git checkout get one by default (**Own worktree**). A task
without one works in the [shared checkout](#shared-checkout).

### Shared checkout

The [project](#project)'s own folder, used by tasks that run without a
[worktree](#worktree). Its [changes](#changes) tab compares the folder with
how it was when the task started, so it also shows other people's edits.

### Changes

The diff a [task](#task) made: its [worktree](#worktree) against its base, or
the [shared checkout](#shared-checkout) against the snapshot taken at start.
Comment on lines and **Send review** to post them to the agent as one message.
[Docs: Changes, review and pull/merge requests](user/concepts/changes-and-review.md)

### Base branch

The branch a [worktree](#worktree) starts from and merges back into: the
repository's default branch unless you pick another.

### Pull request

A pull request (GitHub, Azure DevOps) or merge request (GitLab) for a
task's branch, opened from the [task page](#task-page) or the Branches page, by an
[agent in Agent mode](#pushed-by-an-agent),
or found by branch when someone opened it elsewhere.

## Deliverables

### Artifact

A deliverable an agent publishes for you to open in Delta Agent: an interactive
page, a document, a slide deck, a design board, a whiteboard or an image. It
belongs to the [project](#project), keeps every version, and is always shown
in a sandbox.
[Docs: Artifacts](user/concepts/artifacts.md)

## Connections

### Connection

A third-party service agents can use: an MCP server or an API. Connections are
kept once for the whole installation and shared with every project or only the
ones you pick; a project can switch a shared one off for itself.
[Docs: Connections and secrets](user/concepts/connections.md)

### Secret

A named value, such as an API token, that an agent reads only inside the
command that uses it. A project has its own secrets; a shared secret, kept
under Settings → Secrets, reaches every project or the ones you pick. Values
are write-only: Delta Agent never shows them again.
Agents read one without asking you, when the work needs it.
A secret set to **Always ask** is read only after you approve the agent's
request, on the page of each task that asks.

### Personal secret

A [secret](#secret) one person keeps under Settings → Your account, which
only their own [tasks](#task) can read, in every [project](#project) or the
ones they pick. Inside those tasks it is used instead of a project or shared
secret with the same name; no one else sees it, an admin included, and it is
never **Always ask**.
[Docs: Connections and secrets](user/concepts/connections.md)

### Secrets key

The key that seals every stored [connection](#connection) and
[secret](#secret) value. Locked, it opens with the operator token, an
admin's password or an admin's [passkey](#passkey) that supports it, and
until then tasks that need a value wait. With user accounts and no
`token_sha256`, only admins' passwords and passkeys open it: if every admin
loses theirs, the stored values are lost for good.
[Docs: Secrets key](user/guides/secrets-key.md#secrets-key)

## Delta Agent

### Setup

The guided first run: it checks which [agent platforms](#agent-platform) are
installed and signed in, picks the [runtime](#runtime), sets access and the
[permission mode](#permission-mode), chooses [modules](#module), then creates
the first [project](#project) (or a [sample project](#sample-project)) and a
first [task](#task) to follow through review. The first setup ends in a
[tour of Work](#tour-of-work). Settings → Run setup opens setup again, without
the tour.
[Docs: Quickstart](user/getting-started/quickstart.md)

### Tour of Work

A walk through [Work](#work-mode) after the first [setup](#setup): the page
dims, one part of it stays lit, and a card beside it says what it is for.
Features of a [module](#module) that is off are left out. Skip it at the start
or end it at any stop; it does not come back.
[Docs: Quickstart](user/getting-started/quickstart.md)

### Demo

The panel running on built-in made-up projects in one browser tab, with a
guided tour of the main flows. Nothing in it reaches an agent, a repository
or the server, so it needs no agent CLI. Open it from the sign-in screen, the
first [setup](#setup) step or `?demo=1`; **Leave the demo** returns to the
real panel. To try agents on real but throwaway code, use the
[sample project](#sample-project).
[Docs: Try it without your own code](user/getting-started/sample-and-demo.md)

### System health

The checks `delta-agent doctor` runs, shown under Settings → Health: the
[runtime](#runtime), the [agent platforms](#agent-platform) (installed, their
version, signed in), git and whether its sign-in to the projects' Git hosts
answers, the data directory, access, isolation, the listen
address and the outbound features. Each problem says what it means and how to
fix it, and the verdict says whether this installation is ready for tasks. These
are system checks, about this installation; a project's [checks](#check) are
something else.
[Docs: System health](user/getting-started/help.md#system-health)

### Report a problem

A bug report bundle for Delta Agent's maintainers: a zip with the versions,
the [system health](#system-health) checks, the configuration and the end of
the logs, with secrets, addresses, folders and your account name taken out,
and with a [task](#task) its [timeline](#timeline) but none of its text.
Open it from Help, Settings → Health or a task's menu, or run
`delta-agent bug-report`. Nothing is uploaded: you read it and attach it to an
issue.
[Docs: Report a problem](user/getting-started/help.md#report-a-problem)

### Remote access

Using Delta Agent from another device, such as a phone, while it runs on a
server or another machine. It is on when `[server] public_url`, the address
you browse to, is set: then sign-in cannot be off, and Delta Agent serves HTTPS
itself or behind a reverse proxy or tunnel. Settings → Access shows it, and
`delta-agent token url` prints a [sign-in link](#sign-in-link).
[Guide: Remote access](guides/remote.md)

### User account

One person's sign-in to a shared Delta Agent server: a username, a [role](#role), and
a password, [passkeys](#passkey) or [single sign-on](#single-sign-on). Once
the first account exists everyone must sign in, and what each person does is
recorded under their name on the [timeline](#timeline) and in the
conversation. Admins manage accounts under Settings → Users.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Time zone

The zone your days and weeks are counted in: [Work sources](#work-sources)
ranges in an Agent chat and [Insights](#insights) weeks. Choose one under
Settings → Your account → Time zone to keep it wherever you are; left empty,
it follows the browser you use. Changing it changes the next message's
range without saving the Work sources again.
[Docs: A person's timezone](contracts/api.md#a-persons-timezone)

### Passkey

A sign-in kept by your device, password manager or security key and
unlocked with its screen lock, instead of a password. Add one under
Settings → Your account; it works only at the address it was added at (a
host name over https, or localhost, never an IP address). An account with a
passkey confirms its password with it. An admin's passkey can also open the
[secrets key](#secrets-key) after a restart.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Single sign-on

Signing in through your team's OpenID Connect provider (Okta, Google,
Keycloak and the like): **Sign in with** its name on the sign-in screen. It
reaches the account linked to that provider account, or the one with its
verified email; an admin sets the provider up under Settings → Users and can
let it create accounts.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Strong sign-in

The sign-in policy that refuses a password alone: a [passkey](#passkey),
[single sign-on](#single-sign-on), or a password followed by a passkey. A
password an admin sets (or `delta-agent user passwd`) signs in alone for 24
hours, so a new person or one who lost their passkey can add one. The
[operator token](#operator-token) is never affected. Set it under Settings →
Users → Sign-in methods.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Watch

Getting a [task](#task)'s questions and review alerts though someone else
briefed it: **Watch** on the [task page](#task-page). Alerts about a task
reach the person who briefed it and its watchers, by push and in an open tab;
each person can add tasks nobody briefed, or every task, under Settings →
Notifications → Your notifications.
[Docs: Each person's notifications](user/concepts/notifications.md#each-persons-notifications)

### Role

What a [user account](#user-account) may do. A viewer reads; an operator
also briefs, steers and answers agents, merges and marks work done; an admin
also changes settings, projects, connections, secrets and users. The server
enforces it on every request.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Project membership

Which projects a [user account](#user-account) reaches. Every account has
every project until an admin chooses **Only these projects** in the user
dialog (or runs `delta-agent user role` with `--projects` on the server) and
gives the person a [role](#role) per project, never above their own. Other
projects then stay out of their lists, search and notifications, and anything
in them answers as if it did not exist. An admin always has every project.
An agent reaches only the project of its own task, whoever started it.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Personal API token

A token one person creates under Settings → Your account, for scripts and the
CLI. It acts as that person with their [role](#role), is shown once, and can
expire or be revoked.
[Docs: User accounts and roles](user/concepts/accounts.md#user-accounts-and-roles)

### Operator token

The single shared token that signs in as the operator. The first start makes
it and shows it once, after its [sign-in link](#sign-in-link); config.toml
keeps only its SHA-256. Settings → Access makes a new one. Without
[user accounts](#user-account) it is the only sign-in; beside them it acts as
an admin named "Operator token" on the timeline, and it is the way back in
when every admin password is lost. It also opens the
[secrets key](#secrets-key).
[Docs: Signing in](user/concepts/accounts.md#signing-in)

### Sign-in link

A link that signs one browser in as the operator, once. The first start prints
one that works for 24 hours, and `delta-agent token url`, run where the server
runs, another that works for 15 minutes. It holds a one-time code rather than
the [operator token](#operator-token).
[Docs: Signing in](user/concepts/accounts.md#signing-in)

### Module

An optional group of features, such as Issues, Library or Automations. A module
that is off leaves the rail and the New task dialog, is not taught to agents
and starts no work, but keeps its data. Switch them under Settings → Modules.
[Docs: Modules](user/concepts/modules.md#modules)

### Runtime

Where agent terminals run: [herdr](#herdr), or Delta Agent's own built-in
[terminal host](#terminal-host). A new install on Linux or macOS uses the terminal
host. Choose it under Settings → Runtime; it switches live while no task is
active.
[Docs: Where agents run](user/concepts/runtime.md#where-agents-run)

### herdr

A separate open-source terminal multiplexer that can hold the agents'
terminals instead of the built-in [terminal host](#terminal-host). It adds its
own terminal view of every agent at once, with splits and tabs. Delta Agent needs
herdr 0.9 or later and is only a client: it never stops herdr, so agents
outlive a server restart.
[Docs: herdr](user/concepts/runtime.md#herdr)

### Terminal host

Delta Agent's own built-in [runtime](#runtime) (Linux and macOS): a separate process
that holds the agents' terminals, keeps them running across server restarts
and needs nothing else installed. [herdr](#herdr) is the alternative.

### Login service

What starts Delta Agent's server by itself when you log in, made by `delta-agent
service install`: a systemd user service on Linux, a launchd agent on macOS.
Stopping or restarting it stops the server only; the [runtime](#runtime) keeps
every agent running. [System health](#system-health) says whether it is
installed and runs.
[Docs: Start at login](user/getting-started/install.md#start-at-login)

### Remote runner

Another machine that runs agents for this Delta Agent server: it runs `delta-agent
runner`, connects out to the server with its own token, and keeps its own
[terminal host](#terminal-host) and worktrees. A [project](#project) or a
single [task](#task) chooses which machine it runs on; each machine has its
own [queue](#queue) slots. A runner's task is merged, opened as a pull
request and checked on the runner, and Branches lists the runner's
repositories as rows of their own, named by the runner, where **New task**
continues a branch on that runner. A stopped, failed or done task moves to
another runner or back to this server with **Move to another machine**: its
branch and uncommitted changes are copied there, and its agent starts a new
session with the conversation so far. Add one under Settings → Remote
runners.
[Docs: Remote runners](user/guides/remote-runners.md)

### Runner label

A word an admin puts on a [remote runner](#remote-runner) to say what it
offers, such as `gpu` or `macos`. A [runner pool](#runner-pool) asks for
labels. Set them under Settings → Remote runners.
[Docs: Remote runners](user/guides/remote-runners.md)

### Runner pool

"Any connected [remote runner](#remote-runner) with these
[labels](#runner-label)" (or any runner at all), chosen for a
[project](#project) or a [task](#task) instead of one runner. The
[queue](#queue) puts the task on the runner of the pool with the most free
slots that has its agent, its folder and usage left, and the task stays
there from then on.
[Docs: Remote runners](user/guides/remote-runners.md)

### Container isolation

An option that starts each agent in a Docker or Podman container instead of
on the host, with the task's working folder and its git data mounted and a
home of its own. The image is the
[project](#project)'s devcontainer, an image it names, or Delta Agent's own.
[Docs: Optional hardening: run agents in containers](user/guides/container-isolation.md#container-isolation)

### Usage limits

The plan readings of each [agent platform](#agent-platform) you added that
has one (Claude Code, Codex, OpenCode and Antigravity CLI), in a floating bar
below the top bar (and in the phone More sheet): a
lamp turns yellow near a cap and red when it is reached. The [queue](#queue)
can hold a task until the plan that pays for its model has usage left, unless
the [project](#project) may use that plan's **extra usage** (paid credits beyond
the limits, set under Project cost controls). A task
that hits a usage limit gets a notice on its page and can be switched by a
person to another available subscription and model. When an agent started it, its
thread shows the notice too, with a recommended subscription.
[Docs: Usage limits](user/concepts/usage-limits.md#usage-limits)

### Spend limit

A budget on what agents billed by the token (an API key, not a
subscription) may spend: daily and monthly for all of Delta Agent, monthly for
one [project](#project), a daily limit for [automation tasks](#automation-task),
and a per-task limit that moves a task to [needs input](#needs-input) until
you reply. Replies, reports and scheduled questions in Agent chats count towards
the limits for all of Delta Agent, and a reached one refuses them.

### Billing mode

How a plan that pays for work is paid for, set under Settings →
Subscriptions → Advanced → Billing: **API key** (billed per token) or **Subscription** (a plan, such as
Claude Max or ChatGPT, that costs nothing per token). Each Claude account,
ChatGPT (Codex and OpenCode's OpenAI models), OpenCode Go (also Claude Code
and Codex on its models), OpenCode's Mistral and Google Gemini plans, and
Antigravity CLI has a mode. [Spend limits](#spend-limit) count only API-key work;
[Insights](#insights) and [All projects](#all-projects) show
subscription work apart, at the list price the same work would cost through
the API. A plan left unset counts like an API key.
[Docs: All projects](user/concepts/projects.md#all-projects)
