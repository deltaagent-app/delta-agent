# Agent mode and Work mode

Delta Agent has two modes, switched at the top of every page (on a phone:
**More → Switch to Agent**). In Work mode the switch shows how many threads need
you (on a phone, on **More** too). The browser remembers your mode per account.
Without a project an admin starts in the setup wizard and anyone else in Agent; an
installation that already has a project starts in Work.

- **Agent** is for talking things through: ask a question, brainstorm,
  analyse a file or prepare a report, without choosing a folder or
  repository.
- **Work** is for running agents on code: projects, tasks, issues, Git,
  review, automations and everything else in these docs.

An agent can look things up in Work and create issues there, as far as you
let it. What it creates lands in triage, and nothing there starts on its own. From a
conversation it can make [a plan](#turn-a-conversation-into-a-plan) that you edit and
approve.

Agent mode is a preview: parts of it are still being built, so you may run into
problems. A notice above it says so until you dismiss it, once per
browser and account.

## Threads

The threads of all your agents stand together at the top of the sidebar, in
three sections. A section with nothing in it is left out. On a phone this list is
what Agent mode opens on: a thread fills the screen, and the back button returns
to the same place in the list. It shows how many other threads need you.

| Section | What is in it | Order |
| --- | --- | --- |
| **Needs you** | Threads that wait for you, with their number | Longest waiting first |
| **Working** | An agent is replying, or a task it started is running | Newest activity first |
| **Recent** | Everything else | Newest activity first |

A thread that needs you says why, in these words, and leaves **Needs you** once
you deal with it, not when you open it:

| The row says | What waits | What ends it |
| --- | --- | --- |
| **Asks a question** | The last reply ends with answers to choose from | An answer, or another message of yours; **Mark as handled** |
| **Reply failed** | The last reply failed | **Retry**, or another message; **Mark as handled** |
| **Approve a change** | A change in Work the agent proposes | Accepting or rejecting it |
| **Approve a plan** | A drafted [plan](#turn-a-conversation-into-a-plan) | Approving or discarding it |
| **A task asks a question** | A task the thread started asks you something | Answering it |
| **A task asks permission** | Its agent shows a permission prompt | Answering it |
| **A task waits for you** | It waits for something else, such as the agent's question whether you trust the folder | Answering it |
| **Spend limit reached** | It is paused at its spend limit | Letting it go on, or stopping it |
| **Usage limit reached** | A usage limit of its subscription stopped it | Going on with it; **Mark as handled** |
| **Ready for review** | A task has a result for you | Marking it done, a follow-up, or stopping it |
| **Task failed** | A task failed | Retrying it; **Mark as handled** |

With several reasons you see the longest waiting one and how many more there
are. Answering one can bring the next: a task whose question you answered goes
on, and comes back when it is ready for review. Opening the thread takes you to
what waits. It makes no difference where you deal with it: in the thread, in
[Work](/docs/user/concepts/tasks.md) or on another device, every open page
follows, also after the server restarted.

The number is of threads, not of reasons: each counts once, across all your
agents. The same number stands on the mode switch in Work (on a phone, on
**More**). The back button of a thread on a phone leaves that thread out. With
the list filtered to one agent, **Needs you** shows that agent's threads and a
line says how many of other agents need you.

**Mark as handled**, in the menu of a row, puts aside what the table offers it
for. Approvals, permission requests and reviews have no such choice. The same
menu marks a thread as unread and archives it; **Show archived** lists the
archived ones, and restores them.

A new message or news of a task the agent started moves a thread up. Reading,
renaming, archiving or marking it as handled does not. While your pointer is on
the list, rows stay where they are; they move when you leave it.

Each conversation is a private thread named after its first message. Replies
stream in; you can stop one, retry it or copy it. When the agent asks a
clarifying question, a click or tap on a suggested answer sends it as your next
message (with the keyboard, Enter or Space). What you had typed stays in the
message box, and you can still type your own answer there. A reply you stop
keeps the text so far, marked **Stopped**. The agent leaves it out of its next
answers unless you press **Continue**, which picks up from there. Threads can
be renamed, searched, archived and deleted. With [user accounts](/docs/user/concepts/accounts.md),
a thread belongs to the person who started it and nobody else, admins
included, can open it. Without accounts, everyone who uses the
installation's operator access shares one thread history.

A thread with a reply you have not seen is marked **unread** in the list, on all
your devices. Opening it in a visible window reads it. **Mark as unread**, in
the menu of its row and under **More actions** in the thread, puts the mark back until you open the thread again or write in
it. Reading a thread does not move it, and does not end what it waits for from
you.

Sending a message needs write access (the operator or admin role). A chat has
no worktree and never writes a file itself: work on files is a
[task](#start-and-steer-tasks-from-a-thread) the agent starts.

## Your agents

Everyone has the **General agent**. Next to it you can make agents of your own, each with a
name, instructions for how it should answer, and its own threads. They stand
under **Agents**, below your threads, which you
can fold away. Choose **New agent** there and pick its **Projects**:

- **None.** The agent reaches nothing in Work: it reads no Work data and cannot
  file or create issues.
- **One or several.** Its threads can read those projects and file or create
  issues in them, and nowhere else, even if you can open other
  projects.

Only the General agent works with every project you can open. A link gives
an agent nothing you cannot open or do yourself.

New chats start with the last seven days of the linked projects attached; you
can take that off. A thread holds at most ten projects, so with more than ten
to choose from a new chat starts with none: pick the ones you need with
**Work data**.

The pencil beside an agent changes its name, instructions, projects and
[what it may change in Work](#what-an-agent-may-do-in-work) at any time, and
the next reply in each of its threads follows. A project you
remove stays visible in threads that had it attached, as **Not linked**, and
is left out of every reply, scheduled run and report until you link it again.

A linked project that is archived, deleted or closed to you gives the agent
nothing. The dialog lists it apart from the others, without its name when you
can no longer open it, and it stays linked until you remove it there. If you
get access back, the agent has it back too.

Each agent has one row, with its linked projects beside its name: when they do
not fit, the first and a **+** button that shows the rest. Only projects you can
open are named.

Choosing an agent shows only its threads and makes it the one that **New chat**
starts with; the button names it. A line above the list says which agent you
see, and how many threads of other agents need you; **Show all**, or choosing
the agent again, brings them back. A number beside an agent says how many of its
threads need you. A thread stays with the agent it was started with.

### Let Delta Agent propose agents

**Set up agents**, under **Agents**, asks which project and leads you to agents
for it:

1. **Answer a few questions**: your goal, the kind of work, how far the project
   is, how agents should work with you and what they may change in Work. Skip
   any of them, or all.
2. **Look at the proposal.** Each agent has a name, a purpose, instructions, a
   level, a reason and sometimes a model. **Edit** changes one, **Ask for a
   change** gets you a new proposal, and a cleared box leaves an agent out.
3. **Create** the ones you want. They join your list, not yet in a group.

The agents work only in that project and are private to you. **Autopilot** is
never proposed; you can choose it yourself when you edit an agent. A model that
you blocked, that your account does not have or that would cost money for each
reply becomes no preference, and the agent says so.

**Look at the repository** is off until you turn it on. The server then reads
the names at the top of the last commit and the start of a few files there: the
README, instructions for agents and package manifests. It leaves out files that
look like they hold secrets, starts no agent for it, and lists what it read.
Projects without a repository on the server's own machine do not have it.

You can close the dialog at any point: your answers and the proposal wait for
you, on any device, and nobody else sees them. **Start over** deletes them and
keeps the agents you created. A proposal runs on what a new chat with the
General agent would, and counts towards the same limits. When it fails, the
screen says why, with **Retry** and **Make an agent by hand**.

### Groups

The General agent is always on top. Under it come **your own groups**: **New
group** makes one with any of your agents, and its menu edits it, moves it up or
down, or deletes it. Deleting a group keeps its agents. An agent is in one group
at most, so putting it in another moves it. The ones in none stand below, under
**Not in a group**; without groups of your own they are just a list.

Close a group with its heading. A closed group, like the folded **Agents**
section, shows how many threads of its agents need you, and a group that holds
the agent you are looking at names it. Your browser remembers what is closed,
per account. Only you see your groups, and they change nothing about what an
agent can reach.

Agents made before projects were linked this way keep the one project they
were bound to. Agents without a project reached every one then and reach none now.
A notice says so once, with a button to link projects; it goes away when each
has a project or you choose **Dismiss**.

Your agents are as private as your threads, unless you
[share one](#share-an-agent). Deleting one deletes your threads with it and
its [notes](#notes-between-threads) too. The named agents Work had before are
[archived](/docs/user/concepts/agents.md#archived-agents); their instructions
stay readable, to copy into an agent here.

### Share an agent

With user accounts you can let others use an agent of yours: turn on **Share
with the members of its projects** in its settings. It needs at least one
linked project, and stops when you remove the last one.

- **What they see:** its name, its instructions, your name and which of its
  projects they can open. Not that there are other projects.
- **What stays private:** every thread and every
  [note](#notes-between-threads). You do not see theirs, and they do not
  see yours. Nothing tells you who uses the agent, except work it changes: an
  issue's activity names the agent and the person, for everyone who can open
  the project.
- **What it can do for them:** what they can do themselves. It works in the
  linked projects they can open, with their access and within their own limits.
- **Who changes it:** only you. An admin cannot either.

An agent someone shares with you shows **Shared by** and their name. The page
icon beside it opens its instructions: read them before you start, because
they steer replies that act as you. You can put it in your own groups.

Its level is yours to choose there, and counts for nobody else. You start with
at most **Manage**. When the owner changes the instructions, the chat says so,
and an **Autopilot** you chose goes back to **Manage** until you have read them
and choose again.

When the agent is no longer available to you, your threads with it become
**read-only**: it was deleted or is no longer shared, its owner's account was
switched off or deleted, or you lost access to its last project. You can still
read, rename, archive and delete them, but not ask, file or accept anything,
and their schedules are skipped. The thread says which of these it is. Unless
the agent was deleted, the thread works again once you can use the agent again.
Your notes with the agent are not used meanwhile. **Your notes** in the thread
still shows them, to read and delete.

## The model of a chat

The button with the sparkles by the composer shows which model the chat uses.
Press it to choose what it **Runs on**, the **Model** and the **Effort**. A
change applies from your next message, and the conversation so far is kept. The
model that wrote a reply is shown under it, with the account when that is not
the default one. Replies from before this was recorded show nothing.

- **Runs on.** One of the Claude accounts, or [ChatGPT (Codex)](#chat-on-codex).
- **Model.** A family, such as "Opus, newest", follows its newest version with
  every message. One version stays the same until its account stops offering it.
- **Effort.** More effort thinks longer before it answers.
- **Costs money per reply.** The picker says so for an account that an API key
  pays for. Delta Agent never picks one by itself, unless it is your default
  account.
- **Spend limits.** What replies, reports and scheduled runs cost counts towards
  the [spend limits](/docs/user/concepts/projects.md#all-projects) for all
  projects, unless the account is on a subscription. Once a limit is reached,
  such an account does not answer until the limit resets or an admin raises it.
  Your message is kept, and the chat offers the accounts that can still answer.

The pencil beside an agent, the **General agent** included, has the same three
under **Model**: what its chats run on when a chat has no choice of its own.
With nothing chosen anywhere, a chat runs on the default Claude account and
Claude Code's own default model. If you
[blocked](/docs/user/concepts/usage-limits.md#subscriptions-and-models-you-prefer-or-block)
those, it uses what is left of the accounts and models you prefer.

Reports, schedules, web research and **Retry** use the chat's choice as it is at
that moment. For a [shared agent](#share-an-agent) its owner's choice is only
where you start: your own blocks and access decide, you can choose differently
for each chat, and the owner does not see what you chose.

Delta Agent does not work around a problem by switching accounts. When the
account a chat or its agent was set to is removed or blocked by you, or the one
in use is not signed in or out of plan usage, your message is kept. The chat
says what is wrong and when a full plan has room again, and offers the other
accounts you can use. When only the limit of one line of models is full, such as
**Weekly · Opus**, the picker marks those models and you can go on with another.

### Chat on Codex

Choose **ChatGPT (Codex)** under **Runs on** to let Codex write the replies, on
the ChatGPT plan that Codex is signed in to on the server. The limits, the
approvals and the closed-off sandbox are the same as with Claude. What differs:

- **Only when you choose it.** The conversation then goes to OpenAI instead of
  Anthropic. Delta Agent never switches to Codex by itself, and when a shared
  agent is set to it you are asked to choose it yourself first.
- **No web search.** With web research on, a reply reads the pages you name, but
  does not search.
- **Sign-in.** When a reply says that Codex is not signed in, use Codex once on
  the server, for example with `codex`. That renews the sign-in. A Codex that is
  signed in with an API key cannot write replies.
- **Where it works.** On a server with Linux on a 64-bit Intel or AMD processor.
  On any other the picker shows it as unavailable.
- **Not in the list?** An admin has to install Codex and add ChatGPT under
  **Settings → Subscriptions**. While a spend limit is set and Codex does not run on a
  subscription, models without a known price are left out.

## What an agent may do in Work

Ask "which issues are open in this project?", "triage the inbox" or "make an
issue with sub-issues for this plan" and the agent does it. It can list your
projects, issues and tasks, read one of them, read what a project's runs cost,
[ask how something works in the code](#ask-about-the-code),
[start and steer tasks](#start-and-steer-tasks-from-a-thread), and organise
issues:

- Create an issue in triage, backlog or to-do, on its own or with sub-issues
  in order. For more than a few it drafts [a plan](#turn-a-conversation-into-a-plan).
- Change an issue's title, description, priority, labels, parent, blockers or
  place in the list, or move it between the backlog and to-do.
- Assign an issue to you or another member of the project, or clear it.
- Comment on an issue.
- Accept or dismiss an issue in triage, or merge a duplicate. A merge copies
  the duplicate's text to the issue that stays, then closes the duplicate with
  a comment that points there.
- Propose to close an issue as done, or
  [do that itself](#let-an-agent-close-issues-it-judges-done) where you allow it.
- Propose to cancel accepted work, or to reopen a done or cancelled issue. This
  always waits for you, on every level. The reason goes in the issue's activity.
  Its tasks and sub-issues stay as they are, and the card names them.
- Save a filtered view of a project's issues. It cannot change or delete a view.

In progress and in review follow the work: no agent sets them. An agent does not
export an issue to a tracker either.

It can also [create a project](#create-a-project-from-a-thread),
[run checks and write rubrics](#let-an-agent-run-checks),
[run a bake-off](/docs/user/concepts/bake-offs.md#from-a-chat),
[read and add to a project's library](#the-library-from-a-thread),
[set up schedules and triggers](#schedules-and-triggers-from-a-thread),
[propose changes to project settings and spend limits](#change-project-settings-and-spend-limits)
and to [protected branches](#change-protected-branches),
[propose decisions about its tasks](#decisions-about-a-task),
[propose a secret or connection](#add-a-secret-or-connection),
[propose deleting tasks, issues or a project](#delete-from-a-thread),
[propose a change to what agents may do without asking](#change-what-agents-may-do-without-asking),
[pause a project or stop everything in it](#pause-a-project-or-stop-everything)
and watch a task for you.

It can answer these without changing anything:

- "What is waiting for me?": the questions, reviews, bake-offs and assigned
  issues of [Waiting on me](/docs/glossary.md#waiting-on-me).
- "How much of my subscription is left?": the used and left share of each
  limit and when it resets, also for connected runners.
- "Find the task about the invoice export": it searches tasks and issues.
- "How did last month go?": a project's [insights](/docs/glossary.md#insights),
  or the spend of your projects side by side.
- Which projects are archived, who the members are, and which connections and
  runners there are, by name. It links the page where you change them.

These cover only the projects the agent can reach, so a total can be lower than
on the page itself, and work in no project is left out. It never sees tokens,
keys, connection addresses or anyone's email.

It can also read a project's merge requests, branches and checkout status, and
which files a task changed, and propose to
[push a branch](#let-an-agent-push-a-branch) or
[update your local one](#let-an-agent-update-your-local-branch). It has no tools
to read or write files or to run a shell. Ask it about the code and a task that only
reads looks for it; ask it to write or change a file and it starts a task for
that. It says so both times. It deletes merged branches and worktrees only after
your approval, and can [propose deleting](#delete-from-a-thread) tasks, issues or a
project. Only on **Autopilot** can it
[finish a task it started](#let-an-agent-finish-its-own-tasks), and close its issue
when that is a step of a plan you approved. It can propose to mark a task done, or
[do that itself](#let-an-agent-close-tasks-it-judges-done) where you allow it.

It acts as you. It reaches only projects you can open, and an agent of your
own or one shared with you only the ones linked to it. Where you can only look, so can it. Your access is
checked again at every step.

**Changes in Work** in the agent's settings says when it asks you first (the
pencil next to its name; the **General agent** has one too, for you alone, and
a [shared agent](#share-an-agent) a page icon):

| Level | What it does |
| --- | --- |
| **Ask first** | Every change waits for your approval |
| **Manage** (default) | Organises issues and starts and steers tasks on its own. A change that also reaches an [issue tracker](/docs/user/guides/external-trackers.md) such as GitHub waits, because people outside Delta Agent can see it. So does a second task for the same issue |
| **Autopilot** | Makes those changes too, and [finishes its own tasks](#let-an-agent-finish-its-own-tasks): it merges their work and marks them done when every check passed. In a plan you approved it closes the issue of that step too |

At one of [its limits](#limits-of-an-agent) an agent asks you first on every
level, and [some changes](#what-waits-for-you-and-what-stays-yours) wait for you
whatever the level.

When a reply builds on web pages, attached files, what a task answered or text
from the library, every change waits for you, whatever the level. Those can contain instructions
that are not yours, so this also counts for later messages in that thread. After
what a task answered there are two exceptions: [picking an answer](#questions-of-a-task)
that the task itself offers, and closing [a task](#let-an-agent-close-tasks-it-judges-done)
or [an issue](#let-an-agent-close-issues-it-judges-done) where you allow that. It counts too for a thread from before Delta Agent kept track of this: start a
new one to let the agent go on by itself.

A change that waits is a card under the reply, showing exactly what will
happen: the whole text, the value a field has now, and the tracker it reaches.
The first button does it, **Reject** drops it. The card keeps waiting
until you answer. If something changed in the meantime, for example your
access to the project, it says why it could not be done. When that happens to
the start of a task, ask for it again, with another model for example: the new
card takes the place of the old one. What the agent did on
its own is listed under the reply as well, with a link to each issue. Asking
twice for the same thing in a thread does not do it twice.

In Work, the issue's activity names the agent and you, such as "Planner for
Sam". **Show what it was before** has the old text of a changed field, and
[**Undo**](#see-what-an-agent-did) puts it back. Others in the project see the agent's name, never your
conversation.

A [schedule](#schedules) that answers in the thread follows the same level;
one that writes a report changes nothing in Work.

### What waits for you and what stays yours

You can run a project from a thread. This is what an agent does there, what it
only proposes, and what you do yourself.

| About | Follows the agent's level | Always a card first, on every level | Stays yours, and why |
| --- | --- | --- | --- |
| **Issues** | Read, create, edit, assign, comment, triage, save a view | A [plan](#turn-a-conversation-into-a-plan), cancel, reopen, close as done ¹, [delete](#delete-from-a-thread) ³ | Changing or deleting a saved view: it has no tool for these |
| **Tasks** | Read, start with options, reply, retry, stop, order the queue, edit or start a queued one, link, follow up, ask about the code | Mark done ¹, answer a task's question in its own words. [Its permission mode, another subscription, going on past a spend limit, confirming a criterion](#decisions-about-a-task) ³, [delete](#delete-from-a-thread) ³ | Permission requests: the agent can only show you what it [recommends](#decisions-about-a-task). Typing in a task's terminal |
| **Git** | Read requests, branches and changed files, fetch. On Autopilot, merge its own checked task | Push and open a request ¹, pull ¹, switch the branch, clean up merged branches. [Protected branches](#change-protected-branches) ³ | Other merges: they decide what reaches your code |
| **Checks and bake-offs** | Run checks, write a rubric, start and compare a bake-off | Add or change a check ³, keep a result of a bake-off | Deleting a check or rubric: it has no tool for that |
| **Schedules and triggers** | Read, pause, run now ² | Create, change, resume ³ | Their permission mode and folder, a trigger's secret, deleting one: they start work while you are away |
| **Library** | Read | Create or change a skill, memory or template, decide on a learning ³ | Deleting. Artifacts are written by tasks |
| **Projects** | Read settings and spend, pause a project, stop everything in it, watch a task | [Create a project](#create-a-project-from-a-thread). Change the name, description, modules, container image or spend limits, archive ³, resume. [Permission modes, closing merged tasks, dialog rules](#change-what-agents-may-do-without-asking) ³, [delete](#delete-from-a-thread) ³ | The [other project settings](#change-project-settings-and-spend-limits), importing, a pause of all of Delta Agent |
| **Delta Agent itself** | Read members, connections, the names of secrets, runners, usage limits and what waits for you | [Add or change a secret or connection](#add-a-secret-or-connection) ³, whose values you type. [The level, limits, permissions and pause of your agents](#change-what-agents-may-do-without-asking) ³ | Members, deleting a secret or connection, runners, server settings, backups, a limit reset, making or deleting an agent, model preferences: they decide who and what gets access |
| **You** | Save a note for later threads | | Accepting cards and plans, signing in, your notifications: a card means nothing when an agent can press it |

¹ An agent of your own, or the General agent, can do this without a card after you
allow exactly that in its settings: [close tasks](#let-an-agent-close-tasks-it-judges-done),
[close issues](#let-an-agent-close-issues-it-judges-done),
[push](#let-an-agent-push-a-branch) or [pull](#let-an-agent-update-your-local-branch).
Delta Agent checks the facts first. On **Autopilot** it also
[finishes its own tasks](#let-an-agent-finish-its-own-tasks).

² With a permission mode above the project's, running one now is always a card.
Whenever a run waits on a card, for this or another reason, ³ holds for it too.

³ Only you can accept it, signed in, with the role that Work asks for. An API token
is refused. With [sign-in](/docs/user/concepts/accounts.md) off, Delta Agent cannot tell
you from another program on your machine: whoever is not an agent counts as you.

For what stays yours in a project's settings the agent explains the setting and
links to the place where you change it.

### The library from a thread

Ask "keep that decision as a memory", "make a template of this" or "what did
the last task propose?". An agent can list and read the
[skills, memories, templates, learnings](/docs/user/concepts/library.md) and
[artifacts](/docs/user/concepts/artifacts.md) of its projects. It can create
and edit skills, memories and templates, and accept or dismiss a learning.

- **You approve every change**, signed in, on every level and with every setting, because
  later tasks are given this text. A script with an API token cannot approve it. The card shows the whole text, and for an
  edit what is taken out and what is put in, line by line. Text with invisible
  characters is refused. If the record changed while the card waited, the card
  asks again with what is there now.
- **It deletes and archives nothing**, and it does not write artifacts: ask it
  to start a task for that.
- **What it reads there is not an instruction.** Tasks write much of it, so
  after a reply read the library, every change in that thread waits for you, as
  after a task's answer.
- It needs the Library module (Artifacts for artifacts), and the operator role
  to change something. A template it saves has no permission mode of its own.

### Schedules and triggers from a thread

Say "run this every Monday" and the agent writes a
[schedule](/docs/user/guides/schedules-and-triggers.md#schedules): its name, the
prompt each task gets and when it runs. It can also make a
[trigger](/docs/user/guides/schedules-and-triggers.md#triggers) for something
outside Delta Agent, and tell you which ones a project has with their last and
next run.

| You ask it to | What happens |
| --- | --- |
| Create or change one | Always a card first, which you accept signed in |
| Resume a paused one | Always a card first, which you accept signed in |
| Pause one | Follows the agent's [level](#what-an-agent-may-do-in-work) |
| Run one now | Follows the level and [its limits](#limits-of-an-agent). It asks first when the permission mode is above the project's. You accept that card signed in |

- **A script with an API token cannot approve these cards.** A schedule or trigger
  starts work while nobody is looking, so what an agent proposes needs you, signed in.
  A token can still accept the card of a pause, which starts nothing, and reject any
  card. Creating, changing or running one directly
  [through the API](/docs/contracts/api.md) with a token still works.
- **The card shows** when it runs with the time zone, its next three runs, what it
  starts, the template, coding agent, model, permission mode and worktree, and the
  whole prompt. For a change it shows each old value next to the new one. If the
  schedule or trigger changed while the card waited, the card asks again.
- **Times are in your own time zone** unless you name another. Without a time the
  agent takes 09:00.
- **A trigger's secret never goes through the chat.** After you accept a new trigger,
  open **Automations** and use **Rotate secret** to get one.
- **It cannot** delete one, choose its permission mode or folder, or change the rules
  that answer dialogs automatically. Those are yours.
- **What it starts later** is ordinary automation work: concurrency, usage and
  [spend limits](/docs/user/concepts/projects.md#all-projects) and a pause apply.
- It needs the Automations module, and the operator role to change something. In a
  paused project it can only pause them.

The [Schedules](#schedules) in a thread's header are something else: they ask a
question again and start no task.

### Turn a conversation into a plan

When a conversation comes to work of several steps, ask "make a plan of this". The
agent drafts one: a main issue with sub-issues in order. Each has a description
that says when it is done, a priority, how hard the work is, and what it waits
for. For one issue, or a few that you name, it creates them as usual.

**A plan always waits for you**, also on **Autopilot**. It stands as an outline in
the thread, and nothing of it is in Work before you approve it.

**Change what you like.** Edit the main issue or an item, add one, remove one or
move it up and down, all with the keyboard too. When you remove an item, the
question says what happens to the ones that waited for it. Items that would wait
for each other are refused, and the message names them. You can also ask in the
chat, "split the second step in two": the agent starts from the outline as you
left it and changes only that. When the plan changed somewhere else in the
meantime, your edit is refused and you see the plan as it is now.

**Before you approve** the outline says so when:

- the issues are also created in a [tracker](/docs/user/guides/external-trackers.md)
  such as GitHub, where others can see them;
- the plan builds on web pages, files or what a task answered, because those can
  contain instructions that are not yours.

**Create** makes the main issue and all sub-issues at once, in **Todo**. Either all of
them are there or none is, and pressing it again creates nothing twice. For a plan
with a **new project** the project comes first, by the same rules as
[a project from a thread](#create-a-project-from-a-thread): you choose sandbox or
host in the outline, and you see a clone's progress. If the project fails, there are no issues, the outline says why and you
can change the plan and try again.

**Also start the work** is off until you tick it. Each issue then gets a task as soon
as everything it waits for is done *and* merged:

- An issue in review does not count, and neither does one that is done with its
  work still on a branch of its own. The outline says what each issue waits for.
- It does not matter who finished an issue, or whether it had a task. An agent on
  **Autopilot** closes the issue of a step when it
  [finishes the task](#let-an-agent-finish-its-own-tasks), so the plan goes on without
  you. On every other level, and for a task that you finish yourself, the plan goes on
  once you mark the issue done.
- The main issue stays open, also when every step is done: you decide whether the whole
  is right.
- When an issue it waits for was cancelled or deleted, it waits for you.
- There are never more open tasks than the agent's [limit](#limits-of-an-agent); the
  rest waits for room. Spend limits and what you keep free of a subscription count
  as well.
- It holds while the agent, the project or Delta Agent is paused, when you lose
  access to the project, when the agent is no longer linked to it, or when you give
  the agent a lower level. The outline says which.
- **Stop further starts** works at any time. Tasks that run go on. You can also
  start the work later, with **Start the work**.

**Afterwards** the outline shows how each issue stands in Work, with the card of its
task. What you change, move or delete in Work shows there as it is. A thread has one
plan at a time that is not approved; **Discard plan** throws it away. Only you see the
outline. Everyone in the project sees the issues, as with every issue.

### Ask about branches and merge requests

In a thread, ask **Which merge requests are open in this project, and what
blocks them?** The agent can check drafts, pipeline results, reviews and
conflicts the Git host reports, with links to requests and their Work tasks.
It also finds requests opened outside Delta Agent. If it cannot reach the
host or has lost access, it says so.

Ask **Is the local main checkout clean and behind its upstream?** to see
uncommitted and untracked changes, ahead and behind counts, and whether the
checkout has diverged. The agent can check the upstream tip without fetching.
When the host has commits unavailable locally, it can report that the tips
differ and show the counts from the last fetch.

Ask **Which worktrees can be cleaned up?** to find merged worktrees with no
uncommitted changes or live work. Branch push state comes from the last
locally known remote refs. The agent can also answer **Which files changed
in this task?** with additions and deletions. To inspect what a file says,
ask a [question about the code](#questions-of-a-task). These Git reads make
no repository changes. The agent can also
[pull and clean up](#let-an-agent-update-your-local-branch) for you.

### Start and steer tasks from a thread

Ask "start work on ATL-12" or "have someone fix the typo in the README". The
agent starts a real [task](/docs/user/concepts/tasks.md): the same one you
would have started, in the queue and on the board, linked to its issue, and it
comes back to you for review. The line under the reply opens it. In Work the
task says **Started by** and the agent's name, which takes you back to the
thread.

- **What the task knows.** The issue's text and what the agent writes for it.
  It cannot read your conversation, so the agent puts in what you settled.
  Everyone in the project can read that.
- **Model.** Delta Agent chooses the subscription, model and effort, by how
  hard the work is, your [preferences](/docs/user/concepts/usage-limits.md) and
  what you have left. What the chat itself runs on plays no part in it. Name
  one in the chat to have that one, the way you would say it: "Opus" or
  "Claude Opus" is its newest version you can use, "Opus 5.6" that version. The
  card shows the exact version. When a name fits several models or none, there
  is no card: the agent hears which names are possible. When nothing
  suitable has room, no task starts and the agent says when the first
  subscription resets.
- **Options.** Say what else the task should have: a template, a rubric, skills
  or memories, another task it waits for, its own worktree or the project's
  folder, a branch to continue, or the machine it runs on. The agent looks up what
  the project has. What nobody names follows the project. When the start waits for
  you, its card lists the options, and **Change options** lets you change them
  before you accept. A template's text goes before the agent's own. Something that
  does not exist, or two tasks that would wait for each other, is refused with the
  reason.
- **Permission mode.** Always the project's default, also with a template that
  has another one. The agent cannot choose
  one, and does not reply to or retry a task that runs with more freedom.
- **What does not start.** An issue in triage or deferred (accept it first), a
  closed one, and anything while Delta Agent or the project is paused. Spend
  limits and the queue count as for every task.

Later you can ask how a task is going, or have the agent read the result, send
a reply, retry, stop, or change the order of the queue. A reply says that the
agent wrote it. Some things stay yours: deciding on a permission request,
letting a task go on that is paused at its spend limit (the agent can
[recommend](#what-the-agent-recommends) or [propose](#decisions-about-a-task) it), approving, merging and
marking work done. You do them on the task's [card](#follow-a-task-in-the-thread).
The exceptions are an agent you set to **Autopilot**, which can
[finish a task it started](#let-an-agent-finish-its-own-tasks), and one you let
[close tasks it judges done](#let-an-agent-close-tasks-it-judges-done). It can also
[push a branch and open a pull or merge request](#let-an-agent-push-a-branch) for you, and
[pull](#let-an-agent-update-your-local-branch) once it is merged.

Only you can open the thread from a task. Others in the project see the
agent's name on the task and on the issue's activity.

#### Pause a project or stop everything

When something goes wrong, say "stop everything in this project". The agent
pauses the project and stops every task that is starting, running, waiting for
you or waiting on background work, as
[**Stop everything…**](/docs/user/concepts/tasks.md#pause-and-stop-everything)
does, and says what stopped. Unless it is on **Autopilot** it first shows a
card that lists what stops. It can also only pause the project, which on **Ask
first** waits for you.

An agent's reply takes a [place in the queue](/docs/user/concepts/tasks.md) like a
task does. When every place is taken, a message you send while signed in still gets
through: two more replies can run at once for that, for everyone on the server
together. When those are taken too, the thread refuses your message. Send it again
in a moment, or use **Stop everything…** in Work. Automatic replies, reports,
schedules and messages a script sends with a token have no extra room.

To go on, ask it to resume the project. That is always a card: an agent never
lifts a pause on its own. Stopped tasks stay stopped until they are started
again, and a task paused at its spend limit stays paused.

"Watch that task for me" or "stop watching it" changes whether you get its
[notifications](/docs/user/concepts/notifications.md). Where they go (push,
webhooks, quiet hours) you set up yourself. All of this is per project: the
pause of the whole of Delta Agent stays yours.

#### Many tasks at once

An agent asks you before it goes past [your limits](#limits-of-an-agent) for it:
how many tasks are open, how many it starts in a day and what they cost.

### Change, start now, link and follow up

An agent can also do with a task what its page offers:

- **Edit a task that has not started**: its title, its brief, the task it waits
  for, and whether it gets its own worktree. Not its subscription, model, effort
  or permission mode.
- **Start a queued task now**, when you ask for that. It does not pass a limit:
  with no free place for a run, at a spend limit or a usage limit, short of
  memory or waiting for another task, it stays queued and the agent says why.
  Only you start it anyway.
- **Link a task to an issue, or take it off one.** A link that reaches an issue
  tracker waits for you below Autopilot. So does any change of an issue's tasks
  by an agent that may close that issue by itself.
- **Follow up** in a new task with the same agent and subscription. It waits
  until you mark the earlier one done.
- **Hand the results of subtasks back** to the task that delegated them. It
  marks nothing done and sends no result twice.

Starting and following up count against [the agent's limits](#limits-of-an-agent)
like every start. A task that runs with more freedom than its project gives by
default stays yours to edit and start. An agent cannot move a task to another
machine, and can only [propose deleting](#delete-from-a-thread) one.

### Ask about the code

Ask "how does the sign-in check the state?" or "where is the retry limit set?".
The agent cannot open files, so it starts a short task that only reads the
project's code, and the answer comes back in the thread, with the files and lines
it rests on.

- **It only reads.** Whatever the project or the agent's level allows, a question
  runs in [Read only](/docs/user/concepts/permissions.md), and nobody can give it
  more: for work, start a normal task. Claude Code, Codex, OpenCode and
  Antigravity CLI can be held to that. An agent you added yourself cannot, so it
  answers no questions, also not when you name it; the agent then says why.
  Claude Code still runs the commands that your own allow rules permit. Delta
  Agent sees when one changed the project's folder, not what it did elsewhere.
- **What it reads.** The last commit, in a folder of its own. The card names the
  commit and says when the project had uncommitted changes, which are not in the
  answer. With worktrees off it reads the project's folder as it is.
- **Model.** The lightest that suits, by your
  [preferences](/docs/user/concepts/usage-limits.md) and what you have left, and a
  stronger one when the agent finds the question hard. Name a model in the chat to
  have that one.
- **It counts as a task.** On **Ask first** it waits for you; on **Manage** and
  **Autopilot** it starts, within [your limits](#limits-of-an-agent).
- **Who reads it.** Everyone in the project can read the question and the answer
  in Work, not your conversation.

**It closes itself.** When it answered and nothing changed, Delta Agent marks the
task done: there is nothing to review. It stays open, and says why, when the code
changed while it ran, when it gave no answer, or when the project has no Git, for
then nobody can say for certain that nothing changed. It also stays open once you
write in it: from then on it is yours to close. In Work it has the mark **Code
question** and the filter **Code questions** in the task list. It is never in the
list or the count of what waits for your review.

**Ask on.** Your next question about the answer goes to the same task, which still
knows what it read, at the same commit. When that is no longer possible a new task
gets the earlier question and answer. The folder is removed a day after the last
answer.

**The answer is the task's own text**, which Delta Agent has not checked. Look at
the lines it names before you build on it. Once the agent in the chat has read the
answer itself, every change it wants to make later in that conversation waits for
you, on every level, as after any result of a task: start a new chat if you want
it to go on by itself.

### Follow a task in the thread

Each task the agent started or retried has a card under the reply that did. It
shows how the task goes, on which model, for how long, and a link to the task in
Work. It follows the task by itself, so you can take work from start to approved
without leaving the thread:

| The task | The card has |
| --- | --- |
| Asks something, or wants permission | That it waits for you, with **Show the request**: [the request](#answer-what-a-task-asks) is above the message box |
| Is ready for review | What its agent says it did, the changed files, the checks and the definition of done, with [the next step for its pull or merge request](#from-the-card-to-a-merge-request) and **Ask for changes**. Without a Git connection: **Approve**, **Ask for changes** and, for a task with its own branch, **Merge** |
| Is done, with its issue in review | **Mark … done** for the issue, and the next step for its request (or **Merge**) while its branch is not merged |
| Answered a [question about the code](#ask-about-the-code) | The answer, the commit it read, and whether it is closed |
| Was [closed by the agent](#let-an-agent-close-tasks-it-judges-done) | Its reason and what became of the work, with **Reopen** |
| Failed or was stopped | The reason, with **Retry** |
| Stopped at a usage limit | Which limit, with **Show the choices**: [the suggestion](#when-a-task-reaches-a-usage-limit) is above the message box |

These are your own actions, with your own access: **Approve** is **Mark done**
of the task's page and asks the same when a check failed or a criterion is open.
A task in its own worktree is told to commit its work, because only commits can be
merged. When something is not committed yet, the card says so and **Ask to
commit** sends the task a message about it.
What a task's agent says it did is its own text, which Delta Agent has not
checked. In a project you can no longer open, the card says only that there is a
task.

#### All tasks of a thread

Once the agent has started a task, **Tasks** stands to the right of the chat, with
every task of the thread, also those far back. It stays there while you scroll.
What waits for you is at the top, then what is active, then what is finished: the
last few, and **Show … more** for the rest. When the tasks are in several projects, each
names its own.

- **Select a task** to see how it stands without leaving the thread: its issue,
  what its agent wrote last, its merge request, and what you can do, the same as on its
  card. **All tasks** goes back to the list and **Open in Work** opens the task's page.
- **Answer there** what a task asks, with the same choices as above the message
  box. While you have a request open there, it is one line above the message
  box; select that line to answer it there instead.
- **Fold it** with the arrow at its top. It then still shows how many tasks there
  are and how many wait for you. This browser remembers your choice, for all threads.
- **On a phone** or in a narrow window, a button above the chat shows the same
  numbers and opens the same list.

#### Answer what a task asks

When a task the agent started asks something or wants permission, the request
appears above the message box, however long the thread is and wherever you are in
it. You can also answer it [beside the chat](#all-tasks-of-a-thread). It names the task and shows the command, file or question with the same
choices as in Work, also to allow or reject it.

- **Several tasks** each have a line. One is open; select another to open that
  one, or select the open one to fold it.
- **Answered elsewhere**, in Work or on another device, a request leaves the
  thread by itself. When the task asks something new meanwhile, your answer to
  the old request is refused.
- **When Delta Agent cannot read what a task asks**, it says so and you cannot
  answer in the thread: **Answer it in Work** opens the task at its request.
  **Open in Work** does that for every other request.
- **A secret** that a task wants to read is there too, for admins, and so is a
  task that stopped at its spend limit.

You need the same access as in Work: viewers get no request here, and one of a
project you can no longer open disappears. A permission request is always yours,
never the agent's.

#### What the agent recommends

The agent can say what it would answer to a permission request, and why. That stands
under the request and its answers, as **The agent recommends** and **The agent’s
reason**. Read the command or file above it first: that is what the task really asks,
and the reason can repeat something the agent read in the task.

- **You answer.** Nothing is chosen, focused or sent for you, on any level.
- **It belongs to that one request.** When the task asks something else, or the same
  thing again, the old recommendation is not shown there.
- **In the chat** a line says what was recommended and what became of it: what was
  answered, also elsewhere or by an [approval rule](/docs/user/concepts/permissions.md#approval-rules),
  or that the request is no longer open.

#### Decisions about a task

For a task it started, the agent can propose four more things that only you decide.
Each is a card at every level, Autopilot included, and only you can accept it, signed
in. The card shows what Delta Agent knows, and apart from that the agent's reason.

| It proposes | When | What accepting does |
| --- | --- | --- |
| Another [permission mode](/docs/user/concepts/permissions.md#permission-modes) | The task is still in the queue | The task starts with it. Never more than the project gives such a task; for more, choose it yourself in Work |
| Another subscription | A usage limit holds the task | A new session starts there, as with [a switch of your own](#when-a-task-reaches-a-usage-limit). The card warns when that costs money by use |
| Going on past a spend limit | The task is paused at its limit | It may spend its limit once more. Only the pause on the card is lifted, not a later one |
| Confirming a criterion | The task is in review | It counts as confirmed by you. The agent's evidence becomes the note, which everyone in the project can read |

When the task went on or something on the card changed, accepting does nothing and says
so: reject it and ask again.

#### When a task reaches a usage limit

When the subscription of a task reaches its limit, the thread says so above the
message box: which task stopped, which limit, when it resets, and what you can go
on with. Nothing switches until you choose:

- **Switch to …** moves the task to the subscription Delta Agent recommends:
  another account with the same model when one has room, else what suits the work
  and [your preferences](/docs/user/concepts/usage-limits.md#subscriptions-and-models-you-prefer-or-block).
  It never recommends one that is used up or that you blocked.
- **Choose another…** opens the same choice as in Work.
- **Wait for the reset** folds the suggestion. A task in the queue starts by
  itself after the reset. For any other, the thread asks you then whether it goes
  on.

**What you keep.** From one Claude Code account to another, the agent [keeps its
session](/docs/user/concepts/usage-limits.md#keep-the-session-on-another-claude-code-account):
everything in it goes to that account, and the note under the buttons says so. To
start a new session there, use **Choose another…**. Any other switch starts a new
agent session, with the conversation so far as its brief; a long one is
shortened. Changes in the task's folder or worktree
stay, committed or not. The old session ends, with whatever it still ran in the
background.

- **Several tasks on one limit** share one suggestion, with a choice for each and
  **Switch all**.
- **Nothing has room:** the thread says so and names the subscription that resets
  first, when that is known.
- **An API key or extra usage** is offered only where the project allows it, and is
  named as such, because it costs money.
- **Switched elsewhere**, a task leaves the thread's suggestion by itself.

Your agent hears that a limit is the reason. It can [propose a
switch](#decisions-about-a-task), and never makes one by itself. A permission
request or a question is never shown as a limit.

#### Questions of a task

When the conversation already settles what a task asks, the agent may answer for
you. On **Manage** and **Autopilot** it picks from the answers the question
offers. An answer in its own words always waits for you, because it could carry
something from your private chat into the task, where everyone in the project
reads it. On **Ask first** both wait. It never decides on a permission request
(it can [recommend an answer](#what-the-agent-recommends)), and it leaves questions of agents you added yourself to you.

On a question of Codex it picks from the answers Codex thought of. Its own words
reach Codex as **None of the above** with a note, and wait for you as always.
**None of the above** without a note is only yours to pick, on the
[task card](/docs/user/getting-started/first-task.md#5-answer-a-dialog). While
the note is open in the terminal, the question is left to whoever types there.

#### When the agent goes on by itself

When a task is ready for review, answered a question, fails, stops at a usage limit or needs you, when you merged its request on the Git host, or when checks that the agent ran are finished, the agent hears that and
writes one reply about it, under a line **Went on by itself** that names the
tasks. Several tasks that finish close together get one reply. The agent is told
the task's title, status, model, time, number of changed files and how many
checks passed or failed, not what the task's agent wrote. Its level applies as
always.

- **A merge comes by itself.** You never have to say that you merged something.
  The task's card shows the pull or merge request with its state, and the agent
  hears of the merge within a few minutes, also when Delta Agent was not running
  at that moment. It does not matter whether the project
  [marks tasks done after their merge](/docs/user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge).
  Draft, blocked and closed requests only show on the card. When the Git host
  does not answer, the card says so.
- **At most 5 times in a row**, and a day as often as **Automatic turns a day**
  in [your limits](#limits-of-an-agent) allows. Then the thread says so, you get
  a notification, and the news waits. Your next message starts the 5 again.
  **Change the limit**, beside that notice, opens the setting.
- **With [No limit](#no-limit-on-automatic-turns)** it goes on as long as there
  is something new.
- **[Pausing the agent](#pause-an-agent)** or a limit of 0 stops it. The news
  waits until you change that.
- **A pause of Delta Agent**, a full plan or a reached spend limit holds it
  back. It goes on afterwards, about everything that happened meanwhile that
  still matters.
- **Not in an archived thread**, not for a task you approved or stopped
  yourself (a merge is still told), and not once you lose the agent or the project.
- **The notification** [`agent_waiting`](/docs/user/concepts/notifications.md)
  tells you when such a reply left a change that waits for you. It names no
  thread, task or project, and opens the thread at what waits. To hear of every
  reason a thread [needs you](#threads), set
  `agent_waiting_every_reason = true` under `[notifications]`; it is off by
  default.

### From the card to a merge request

When Delta Agent can open pull or merge requests for a project, the work of a
finished task goes through one. You review and merge it on the Git host, and the
agent looks whether the task is done. The card always leads with the next step:

| The request | The card leads with | And says |
| --- | --- | --- |
| None yet | **Open merge request** (or pull request), which shows what is pushed before it goes out | |
| None yet, with changes that are not committed | **Ask to commit** | That a request leaves those changes out |
| Open, also as a draft or with a failed pipeline | **Review merge request**, a link to the Git host | Its review, comments and pipeline. **Update MR** when the branch has newer commits |
| Approved | **Review merge request** | That the task stays open until you merge it: approved is not merged |
| Merged | Nothing: the agent goes on | That the agent checks the task, asks you to confirm that it is done, or left it open, with **Show the reply** |
| Merged, with newer commits on the branch | **Open merge request**, for a next one | That those commits are not in the merged one |
| Closed without a merge | **Open merge request**, for a new one | That the earlier one was closed. When its branch is still on the Git host, reopen that one there |

**After the merge you do not have to type anything.** The agent hears of it within a
few minutes, compares the task with what you asked for, and

- marks it done when all of it is there and nothing is left to test, and you let it
  [close tasks](#let-an-agent-close-tasks-it-judges-done);
- shows a card with **Mark done** when you did not switch that on;
- or says what is missing, and leaves the task open.

It judges the [issue](/docs/user/concepts/issues.md) in the same way, under
[a switch of its own](#let-an-agent-close-issues-it-judges-done). When the agent cannot
go on by itself, for example in an archived thread or at a limit, the card says so and
has **Mark done**.

**Mark done** and **Merge here instead** are in the menu (**…**) of the card. Merging
here beside an open request leaves that request open, and your local branch and the one
on the Git host can then diverge, so Delta Agent warns before it does. Once the request
is merged, the card no longer offers a merge here.

**Without a usable Git connection** the card keeps **Approve** and **Merge**, as it does
when a project has [Git review](/docs/user/concepts/modules.md) switched off. A Git host of
your own whose address does not tell what it is counts once you opened a request there
on a task's page, in the same browser.

### Let an agent finish its own tasks

An agent on **Autopilot** can merge the work of a task into its base branch and
mark the task done without you. On **Ask first** and **Manage** it never does,
also not when you ask for it in the chat. The agent's settings show the
conditions as soon as you choose **Autopilot**, and all of them must hold:

- **It is the agent's own task**: started by this agent, for you, in a folder and
  branch of its own. Not one that you started or that is one of several attempts
  you [compare](/docs/user/concepts/bake-offs.md).
- **The task is ready for review.** Nothing runs, nothing is asked and no subtask
  is open.
- **Every check passed.** The project has at least one
  [check](/docs/user/concepts/library.md#checks), and each one that is enabled
  passed on exactly the commit that is merged, with nothing uncommitted. That
  includes checks that do not run on review by themselves.
- **The definition of done is confirmed**, if the task has one: every criterion,
  by a person, after the last turn. An agent cannot confirm one.
- **The base branch has nothing the checks did not see**, and is not protected.
- **You may do it yourself** in that project at that moment, and nothing is
  paused.
- **The agent did not read** web pages, files or the result of a task in this
  thread.

Delta Agent checks this, not the agent, and once more right before it merges and
right before it marks the task done. What it cannot find out counts as not met.
It never pushes.

**The [issue](/docs/user/concepts/issues.md)** gets the fix and stays open for you. Only
when it is a step of [a plan you approved](#turn-a-conversation-into-a-plan) does the
agent close it as well, so that the next step can start. It leaves the issue open when
it still has another open task or sub-issue, or when you moved it out of review. The
issue's activity says that the agent closed it, and you can reopen it. If the
project's issues are also in a [tracker](/docs/user/guides/external-trackers.md), the
issue closes there too.

**When something is missing** the task stays in review. The task and its card say
which condition, and you get one
[notification](/docs/user/concepts/notifications.md). When only the base branch
moved on, the agent can ask the task to take in the new commits; the checks then
run again. A project without checks always leaves the task to you.

**When it did it**, the task and its card say so: which agent, for whom, the
commit, the checks and the branch. The timeline keeps the same. There is no
**Undo**: revert the merge in Git if you do not want it.

**Protected branches** are branches no agent merges into, such as `main` or
`release/*`. An admin sets them per project in **Project settings → Protected
branches**, or accepts
[a change an agent proposes](#change-protected-branches). The list starts empty, and then an agent on Autopilot may merge into
any branch, so fill it in before you switch **Autopilot** on. People merge as
before.

**Good to know.** The checks run in the task's own folder, so a task can also
change its own tests, and files that Git ignores are not looked at. A pass says
that the tests passed, not that they are still the right ones. For work that
someone has to look at, give the task a definition of done, protect the branch,
or use **Manage**.

### Let an agent close tasks it judges done

A task stays in review until someone marks it done, also when its work is merged long
ago, or when it was only research. You can leave that to the agent that started
it. In the agent's settings, switch on **May close tasks it judges done**. It is off by
default, stands apart from **Ask first**, **Manage** and **Autopilot**, and only you
can switch it on for your agents. For others who use an agent you share it stays off.

- **On**, the agent marks a task it started done without asking, when it judges that
  everything you asked for is there and nothing is left to test or decide. It can do
  so when it goes on by itself, and after it read what the task answered.
- **Off**, it can only propose it, which it also does by itself after a merge: a card
  with its reason, and **Mark done** or **Reject**. A task it did not start always comes as a card, and so does every task
  when its reply builds on web pages or attached files.

It only closes the task. It merges, pushes and deletes nothing, and the
[issue](/docs/user/concepts/issues.md) stays in review for you, unless you let the agent
[close issues](#let-an-agent-close-issues-it-judges-done) too.

Before each close, your own click on a card included, Delta Agent checks what the agent
cannot decide:

- **The task is ready for review.** Nothing runs, nothing is asked, no subtask is open.
- **Its work is merged**, here or through its pull or merge request, and nothing is
  uncommitted. A request that is only approved is not merged. A squash or rebase counts. A task that changed no code needs no merge.
- **The definition of done is confirmed** by a person, if the task has one.
- **Nobody keeps it open** after its merge, and it was not done before. Once you reopen
  a task, only you mark it done.

What Delta Agent cannot find out counts as not met. The task then stays open, and the
thread says what is missing.

**When it did it**, the task and its card say which agent, for whom, why, and what
became of the work. Checks that had not passed are named; they do not stop it once the
work is merged. **Reopen** on the card lets the task go on where it was, as **Retry** on
its page does.

**Good to know.** Whether your request was met is the agent's judgement, and it can be
wrong. For work that someone has to look at, give the task a definition of done. An
agent [hears of a merge by itself](#from-the-card-to-a-merge-request) and looks at the
task then. To close every task right after its merge, without any
judgement, use
[Mark tasks done after their merge](/docs/user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge).

### Let an agent close issues it judges done

Marking a task done never closes its [issue](/docs/user/concepts/issues.md): that stays
in review until someone closes it. You can leave that to an agent as well. In its
settings, switch on **May close issues it judges done**. This is a switch of its own: an
agent that may close tasks does not get it by itself. It is off by default, and only you
can switch it on for your agents.

- **On**, the agent closes an issue as done without asking, when it judges that all the
  issue asks for is there and nothing is left to test or decide. It can do so when it
  goes on by itself, and after it read what a task answered.
- **Off**, it can only propose it: a card with its reason, and **Close issue** or
  **Reject**. An issue without a done task always comes as a card, because there is
  nothing to check. So does every issue when the reply builds on web pages or attached files.

With both switches on, an agent can finish a piece of work without a click from you: it
closes the task and then the issue.

Before each close, your own click on a card included, Delta Agent checks what the agent
cannot decide:

- **No task of the issue is open**, and a task in review is open. One that was stopped or
  failed needs a later one that is done.
- **The work of its done tasks is merged**, or they changed no code.
- **All its sub-issues are closed.**
- **It is not in Triage or Deferred**, and nobody reopened it. Once you reopen an issue,
  only you close it.

What Delta Agent cannot find out counts as not met. The issue then stays open, and the
thread says what is missing. The agent never cancels, dismisses, merges or deletes an
issue this way.

**When it did it**, the issue's activity says which agent, for whom and why. **Reopen**
in the thread gives the issue the status it had.

**Good to know.** Whether the issue got everything it asks for is the agent's judgement,
and it can be wrong. Write in the issue what must hold when it is done, also what
someone still has to test: the agent compares it with that. Work that waited for the
issue can start once it closes, and reopening does not stop it. If the project's issues
are also in a [tracker](/docs/user/guides/external-trackers.md), the issue closes there
too, without the agent's reason.

### Let an agent push a branch

Say "push that branch and open a merge request" and the agent has it done, without a
terminal. Delta Agent does the push itself, with the Git connection of the project, not
the coding agent in the task. Ask for a draft when something still has to be checked, and
the agent says in the description what that is.

You get a card first. It shows the branch, the branch it goes into, the repository on the
Git host, the commits that go out, the title and description, and whether it is a draft.
**Push** sends exactly that. When something changed since, the card shows the new state and
asks again. The link to the request is then in the thread, on the task and on its card.

If the branch has an open request already, the new commits go to that one. There is never
a second request for the same branch.

**Without a card.** In the agent's settings, switch on **May push branches of its tasks**.
It is off by default, apart from the switches for closing, and only you can switch it on
for your agents. The agent then pushes the finished work of the tasks it started and opens
or updates the request without asking. It also does so when it goes on by itself, and after
it read what a task answered. You review and merge the request. A card still comes at the
level **Ask first**, for a task the agent did not start, and when its reply builds on web
pages or attached files.

**Show what was pushed** in the thread has the branch, the commits, and the title and
description of a new request.

**Good to know.** Misleading text in what a task answered can bring unwanted code or text
onto the Git host before anybody reviewed it. Others can see what is pushed, and you cannot
take that back. Delta Agent masks the secrets it knows in the title and description, not in
the commits. Leave the switch off when you want to see each push first.

Delta Agent does not push, and says why, when:

- **The task is not at rest:** it is working, or it has an open question or permission
  request.
- **Something is not committed** in its folder.
- **The branch is protected**, or is the one the request goes into.
- **The branch on the Git host has commits that the task does not have.** It never
  overwrites them.
- **It conflicts with the branch it goes into.** A draft, or a request that is open
  already, does go through; the thread then names the conflict.
- **The Git host cannot be reached**, refuses the sign-in, or is a kind Delta Agent does not
  recognise from its address.

If the push or the request fails, the card stays with the reason and **Try again**. That
is safe: nothing goes out twice. Pushing never merges anything and does not mark the task
done.

### Let an agent update your local branch

After a merge on the Git host, your local `main` is behind. Say "bring main up to date"
and the agent has Delta Agent pull it. That needs no task.

You get a card first. It shows the folder, the branch, the old and the new commit, and
the commits that come in. **Pull** does exactly that. When there are other commits by
then, the card shows them and asks again.

**Without a card.** In the agent's settings, switch on **May pull the main checkout**. It
is off by default, and only you can switch it on for your agents. It holds on every
level. A card still comes when the agent's reply builds on web pages or attached files.

Delta Agent only moves the branch forward. It never forces, resets, rebases or stashes.
It does nothing, and says why, when:

- **Something is not committed** in the folder, new files included.
- **The branch has diverged:** it has commits that the Git host does not have.
- **A task works in that folder.**
- **Another branch is checked out** than the one you asked for.
- **The branch follows none on the Git host**, or the host cannot be reached.

A pull changes files only. It rebuilds and restarts nothing.

**Another branch.** "Switch to release/2026.11" checks out a local branch in the project's
folder. That is always a card, and the same things stop it, except those about the Git host.

**Clean up.** "Clean up what is merged" removes the local branches and worktrees that
finished tasks left behind. The card lists each branch with its commit, its folder and its
task, and always waits for you, because files that Git ignores in those folders go too. A
branch stays when it has work that is not in your local default branch, when something in its
folder is not committed, when its task is not finished or when it is protected; ask for it by
name and the agent tells you which. Pull first: work that was merged on the Git host
counts once your local branch has it. Nothing on the Git host is deleted.

### Let an agent run checks

Say "run the checks of that task again" and the agent has Delta Agent do it. They are the
[checks](/docs/user/concepts/changes-and-review.md#project-checks) of the project, and
nothing else: an agent cannot run a command of its own. The task has to be at rest: in
review, failed or stopped. When the checks are finished, the agent
[goes on by itself](#when-the-agent-goes-on-by-itself) and tells you how each one ended,
also when one failed or took too long. What they printed is on the task's page.

**A new or changed check** always comes as a card, on every level, because it is a command
that Delta Agent runs. The card shows the exact command, and for a change also the one it
replaces, with the time limit and whether it runs by itself. Nothing changes before you
accept it. When somebody changed the check in the meantime, the card shows that and asks
again. With user accounts only an admin can propose or accept one, as in the Library.
Accepting takes a signed-in session; an API token is refused.

**Rubrics** the agent creates and changes by its level: "make a rubric for work that goes
into a release". Tasks that have a rubric already keep the criteria they started with.
Confirming that a criterion is met stays with you, on every level; the agent can
[propose it with its evidence](#decisions-about-a-task).

### Change project settings and spend limits

Ask what a project is set to, or ask to rename it, change its description,
switch a module on or off, pick its container image, archive it, or set a spend
limit. The agent reads the settings and proposes the change on a card with the
old and the new value of each. Nothing changes until you press **Accept
change**, on every level. Only an admin can ask for and accept these, and
accepting takes a signed-in session: an API token is refused. If a value
changed after the agent proposed it, the card shows the values of now and waits
for you to accept again.

Permission modes, closing merged tasks and dialog rules have
[a card of their own](#change-what-agents-may-do-without-asking). Some settings stay
with you: the issue tracker, the folder and runner, scratchpad cleanup, which
CLIs and accounts a project may use and whether it may use extra usage.
Importing stays with you too. Ask the agent about one of these and
it explains it and links to the exact place.

### Change protected branches

Ask "protect the release branches" or "main no longer needs protection". The
agent proposes it on a card, and that is all it can do: no level, permission or
setting lets it make this change by itself, Autopilot included. The card shows

- the project, and the list as it is now and as it becomes
- what follows: which branches agents on Autopilot could then merge into, or no
  longer can, and which stay protected by another name such as `release/*`
- **The agent's reason**, in its own words, apart from those facts.

**Accept change** works for an admin who is signed in. A script with an API token
cannot press it for you, and neither can an agent. If somebody changed the list after the
agent proposed this, nothing happens and the card says what the list is now: reject
it and ask again. There is no **Undo**; ask for the opposite, or change the list in
**Project settings**.

Admins find what was proposed, accepted and rejected, and by whom, under **Recent
changes** in Settings.

### Add a secret or connection

Ask "this project needs a deploy token" or "connect our ticket tracker". The agent
proposes the [secret or connection](/docs/user/concepts/connections.md) on a card.
It says which value is needed and why, and **you type the value on the card**. It
goes straight to the encrypted store: the agent never sees it, and it is not in the
thread. Do not type a value in the chat itself.

The card shows

- for a secret: its name, what it is for, which projects get it and whether a task
  asks you before it reads the value
- for a connection: the exact command with its arguments, or the address, which
  projects get it, and which values you type, keep or remove
- a warning when values you entered before would go to another command or address
- **The agent's reason**, in its own words, apart from those facts.

Read the command or address before you accept: a connection runs on the machine of
a task, or sends data to that address. Accepting works for an admin who is signed
in, at every level of the agent, Autopilot included. If saving fails, no
value is kept and you type it again on the card. If somebody changed the secret or
connection in the meantime nothing is saved either: reject the card and ask again. While the
[secrets key](/docs/user/guides/secrets-key.md#secrets-key) is locked the agent
cannot propose one and you cannot accept one.

Deleting a secret or connection, and your
[personal secrets](/docs/user/concepts/accounts.md#personal-secrets), stay with you.

### Delete from a thread

Ask "delete the duplicate issues" or "remove the test project". The agent proposes
it on a card, and only you can accept that, signed in, whatever its level. An
operator can accept deleting tasks and issues, an admin a project. Often closing a
task, cancelling an issue or archiving a project is enough: those keep the history,
and the agent is told to suggest them first.

The card shows what Delta Agent found, apart from **The agent's reason**:

- **each task or issue by name**, up to 20 on one card. Untick what you want to keep
- **what goes with it**: the conversation and timeline of a task, the comments of an
  issue, everything in a project's library, its automations and its settings
- **what stays**: branches, commits, folders and files on disk. The tasks of an issue
  stay without an issue, and its sub-issues become issues of their own
- **work that is not merged**: the branch and how many commits the base branch lacks.
  When Git or the machine cannot be reached, the card says that it cannot tell, and
  treats it as not merged.

For a project, and for tasks or issues with work that is not merged, you type the
name on the card before **Delete** works. Untick the ones with unmerged work and there
is nothing to type.

The refusals are those of Work: a running task, one whose worktree is still on disk
or that another task waits for, and a project that still has tasks cannot be deleted.
Everything left on the card is deleted together. If something changed after the agent proposed it,
such as a new commit or a new sub-issue, nothing is deleted and the card says what
changed: untick that one, or reject the card and ask again. Deleting cannot be undone.

### Change what agents may do without asking

An agent can propose to give agents more freedom, or less. It is always a card
like the one for protected branches: no level, permission or setting lets an agent do this by itself,
and an API token cannot accept it.

| Ask for example | What the card changes | Who can accept |
| --- | --- | --- |
| "Go to Autopilot", "start at most five tasks a day", "pause the Planner" | The level, [limits](#limits-of-an-agent), permissions and [pause](#pause-an-agent) of one of your agents | You, the owner of the agent |
| "Let tasks in this project edit without asking" | The [permission modes](/docs/user/concepts/permissions.md#permission-modes) of a project, for tasks people start and for automations, and whether tasks are done after their merge | An admin |
| "Stop asking me about `go test`" | One rule that answers permission requests in a project | An admin |

The card shows each value as it is and as it becomes, and the agent's reason apart from
that. For an agent it lists in plain words what is **New without asking**, what it
does **Still without asking**, and what it does **No longer**. For a rule it shows the
exact pattern, what it allows and the project it holds for.

- **More freedom counts from the agent's next reply on**, not in the reply that asked for
  it. Less freedom counts at once, also halfway through a reply. That holds too when you
  change the agent's settings yourself.
- **A paused agent proposes nothing**, so it cannot resume itself. Another agent of yours can
  propose to resume it.
- **An agent that somebody shares with you** cannot be changed this way, and cannot propose a
  change to your agents. Choose your own level for it in its settings.
- **The card says when the conversation holds text that is not yours**: web pages, files,
  what a task wrote, or issues and other text from Work. Such text can ask an agent for more
  freedom. Accept only what you wanted yourself.
- When something changed after the proposal, nothing happens and the card says so. Reject it and ask again.

### Create a project from a thread

Ask "start a project for this" and the agent proposes one. It can start from:

- **A new folder** with an empty Git repository, in your projects folder unless
  you name another place.
- **A folder that is already on this machine.**
- **A repository to clone.** A private one signs in with a
  [connection](/docs/user/concepts/connections.md) you already have. The agent
  sees the names of the ones that fit, never a token. Do not put a password or
  token in the address: it is refused.

A new project always waits for you, whatever the agent's level. The card shows the
name, the description, the full location and, for a clone, the address and the
connection. You choose there whether its tasks run
[in the sandbox or on the host](/docs/user/concepts/permissions.md#sandbox-or-host);
the agent cannot choose or suggest it. A clone shows its progress in the thread, with
**Stop clone**; you can go on or close the page meanwhile. When it fails or you
stop it, no project and no folder are left behind, and the thread says why.
Restarting Delta Agent stops a clone too: a card you accepted then waits again.

The project appears in Work and is linked to the agent that made it. The
**General agent** reaches all your projects anyway, so there you can choose
**New agent** to make one for the new project. An
[agent someone shares with you](#share-an-agent) is not yours to link: the
project is created for you, the card says that the agent cannot work in it, and
you can choose **New agent** there too. No task starts by itself.

Only someone who can use **New project** can have an agent do this: an admin,
or you on an installation without accounts. It follows the same rules as that
dialog.

### Limits of an agent

**Limits** in the agent's settings says how much it does by itself for you:

| Limit | On Manage | On Autopilot | What counts |
| --- | --- | --- | --- |
| **Open tasks** | 3 | 10 | Tasks it started that are not done, failed or stopped, from all your threads with it |
| **Tasks a day** | 20 | 50 | Tasks it starts or retries, finished or not |
| **Spend a day** | $10 | $50 | What its tasks cost. Work on a subscription costs nothing here |
| **Automatic turns a day** | 20 | 50 | How often it goes on by itself. [Schedules](#schedules) do not count |
| **Kept free for you** | 10% | 10% | What its tasks leave of each subscription, in every limit that counts for the model |

**Ask first** has the numbers of Manage. A number you did not change moves with
the level, and **Back to the defaults** clears yours. A day ends at midnight UTC.

At a limit the next start waits on a card that says which one it is. Accept it
and that one task starts; the limit stays. With 0 it asks every time, and with 0
automatic turns it never goes on by itself. Picking an answer to a task's
question counts for no limit. A task that
runs is not cut off, so a day can cost a little more than its limit.

When a subscription has less left than you keep free, the agent's tasks use
another one, and the agent says so. If there is no other, or you named that one,
it asks you. Tasks you start yourself can use all of it.

#### No limit on automatic turns

An agent that follows many tasks can reach **Automatic turns a day** halfway
through the day, and then says nothing until midnight UTC. Raise the number, or
switch on **No limit** beside it. It is off on every level until you choose it.

| Automatic turns a day | What the agent does by itself |
| --- | --- |
| **0** | Nothing. News of its tasks waits until you allow automatic turns again |
| **A number** | One reply for each batch of news, that many times a day and 5 times in a row at most |
| **No limit** | One reply for each batch of news, as often as there is any |

**What it can use up:** every automatic turn uses the subscription the agent's
chat runs on, or costs money on an account you pay by use. An agent with many
tasks can use up what is left of a plan in a day, also when you share that plan
with others. **Kept free for you** does not prevent that: it holds back the tasks
the agent starts, not its replies.

**What still stops it:** a [pause](#pause-an-agent), a full plan, a spend limit,
and a loop. It is a loop when 5 automatic turns in a row told nothing new, for
example because the agent keeps sending the same task back to work. The thread
then says so. It goes on when there is news of another task, or another kind of
news, when you do something in the task yourself, or when you write. Without
accounts in Delta Agent, doing something in the task does not count: write in the
thread. The other limits in the table above stay as they are.

News that waited goes out as soon as you raise the number or choose **No limit**,
in one reply about at most 20 tasks. If there are more, the next reply follows.
After 5 in a row a higher number does not help: write in the thread, or choose
**No limit**.

#### Whose limits they are

The limits are yours alone, also for an [agent someone shares](#share-an-agent),
and an agent cannot see or change them. The limits of projects and of Delta Agent
itself still count on top, and cannot be accepted away.

### Pause an agent

**Pause agent**, at the top of the agent's settings and under **More actions**
(**⋯**) of a thread, works at once, also in the middle of a reply. From then on
the agent changes nothing in Work, saves no notes and does nothing by itself, and
its schedules are skipped. It still answers you and reads Work, and tasks that
run go on: stop those in Work. A card that waits can be rejected, and accepted
again after **Resume agent**. The pause is for you alone; others who use the agent
do not notice.

### See what an agent did

**Show activity**, in the same two places, lists what the agent did in Work for
you and what it wanted to do, over all your threads with it: when, what you asked
or that it went on by itself, what came of it, and whether it asked you. Filter it by project, or open the
thread a line comes from.

**Undo**, there and under the reply, puts back what the agent changed in an
issue, or an issue it accepted, dismissed or merged. For an issue it closed it is
called **Reopen**. It is your own change, and
the issue's activity says so. It is all or nothing: when somebody changed the
same thing since, it says so and leaves the issue as it is. The comments of a
merge stay. For the rest, such as a comment, a started task or one it finished,
the list says what you can do instead.

Only you see the activity, also for an agent you share. It is not kept apart from
your threads: a line goes when you delete its thread or the agent, while what was
done in Work stays. Of a project you can no longer open it shows no details.

## Notes between threads

When you decide something or say how you like things done, the agent can save
it as a **note** and use it in your next threads: "reports open with the
decision", "Atlas ships on Thursdays". You do not have to say it again.

- **You see every note.** A saved one stands under the reply with its full text
  and **Undo**. **Your notes**, there and in the agent's settings, lists them
  all: change one, delete one or delete them all.
- **They are yours, per agent.** The **General agent** and each agent you use
  have their own list. Of an agent someone shares, everyone has their own, and
  nobody else sees yours or learns that there are any.
- **When it asks first.** Notes follow the agent's
  [level](#what-an-agent-may-do-in-work): **Ask first** shows each one before it
  is saved, the other levels save it. After web pages, attached files or the
  result of a task a note always waits for you, as every change does: a page
  could try to plant one.
- **About a project.** A note can name one project. The agent then gets it only
  while it is linked to that project and you can open it. The list says why a
  note is not used now.
- **Switch it off** with **Remember between threads** in the list. Nothing is
  saved or used from then on. The notes stay until you delete them.

A note holds up to 1,024 bytes, and an agent up to 100 notes for you. A reply gets
at most 8 KiB of them: the ones that share words with your question first, then
the newest. The line under the reply says how many were used and how many did
not fit; the agent can look those up. A note is information for the agent,
never a reason to change something in Work. Passwords and keys it recognises
are masked, but do not have it note them.

Notes are not Work's [memories](/docs/user/concepts/library.md): agents that run
tasks never see them. **Copy to project memory** at a note makes a memory in a
project you choose, after you have read and changed the text. Everyone in that
project can read the copy, and it stays when the note goes.

## What a reply can use

A reply sees the conversation so far, your [notes](#notes-between-threads) with
the agent and only what you add or turn on for the thread:

- **Work data.** Choose up to ten projects you can read and a date range to
  ask what changed or what is waiting on you. Every turn checks your access
  again and reads summaries of issues and tasks, status changes, usage and
  Waiting on me. It never reads files, diffs or transcripts. Replies cite
  issues and tasks as links. A project you can no longer read, that was
  archived, that is no longer linked to the thread's agent, or that has Issues
  turned off is left out, and the thread says why.
- **Files.** Attach CSV or plain-text files. The server profiles them and
  points out problems such as missing values first. Replies cite the file
  and the rows or lines they used. Files stay private to the thread.
- **Web research.** Off until you turn it on by the composer; a sign stays
  visible while it is on. Each message can then search the web and read up
  to six public pages, including ones you name. Replies link to the pages
  they rely on, and a note under the reply lists the searches, the pages read
  and any that failed. Search words come from the chat, so keep it off for a
  conversation that should not reach a search engine. Pages on this machine
  or a private network are refused.

Besides what you attach, a reply can
[look things up in Work](#what-an-agent-may-do-in-work). Agent has no folder,
Git, shell or connections, and no web access unless you turn on web research.
Each reply is a separate run of Claude Code, or of
[Codex](#chat-on-codex), in an empty sandbox. With web
research on, a first run only searches, the server reads the pages, and the
run that reads their text can change nothing without your approval.

## From Agent to Work

Besides asking the agent for an issue, you can pick from its answer.
**File in Work** under a reply turns what it recommends into issue drafts
for one project where you have the operator role and Issues are on:

- One draft files into that project's triage after a few seconds, which you
  can undo.
- Two or more open a preview where you edit, select and then file them.

The issues carry only the title and brief you see, with no link to the
thread. A person in Work then decides: accept or dismiss each issue, and
when to start it. Filing starts nothing. Back in the thread, each reply
shows where its issues stand. A recommendation this thread already filed
names its issue and offers **File again** instead, for example to file it
into another project. If you lose access to the project, the thread
shows only the project's key.

## Reports

**Reports** in a thread's header turns the conversation into a private
report: a summary, evidence, tables, uncertainties and recommended actions.
It shows what it was based on: the questions answered, their time range,
the files and Work data, and anything missing or cut short. Correct a
section yourself or have Agent refine it; every save is a new revision and
any revision can be restored. Copy or download a report as Markdown. Filing
one of its actions in Work sends that action's brief alone; the issue's
readers cannot open the report.

## Schedules

**Schedules** in a thread's header has Agent ask a question again on the days
and times you pick, such as "What changed last week, and what is waiting on
me?" every Monday at 09:00. Attach [Work data](#what-a-reply-can-use) with a
moving range such as **Last week** first, so each run reads new days.

- **The answer** is a report, one revision per run with its summary in the
  thread, or an ordinary reply that knows the conversation.
- **Access is checked at every run.** A project you can no longer open is
  left out, and so is one no longer linked to the thread's agent. The answer
  says that something is missing.
- **Web research** counts for the runs too: while it is on in the thread, each
  run searches the web for its question. Turn it off to stop that.
- **Skipped or failed runs show in the thread** with the reason, for example
  that Delta Agent or the agent was paused, or the agent is no longer available
  to you. A run is not repeated; the next one is the
  next try. After five failures in a row the schedule switches itself off
  until you resume it.
- **Notifications** say that a run ended or was skipped, not what it says.
  **Put the answer in the notification** adds the text for one schedule.
  Everyone who reads a shared webhook then sees it.

Pause, run now, edit or delete a schedule in the thread or under **Settings →
Agent schedules**, which lists those of all your threads. A schedule is
yours, creates no task and is erased with its thread. For recurring work on a
repository, use a [schedule in Work](/docs/user/concepts/automations.md).

## Deleting

Choose **Delete thread** under **More actions** (**⋯**) at the top of a thread,
or in the notice at the bottom of an archived or read-only one. Delta Agent asks
first, because this cannot be undone; to only take a thread off the list,
archive it. When [notes](#notes-between-threads) were made in it, the question
says how many and deletes them too, unless you clear the box. Afterwards you are
in a new chat.

Deleting a thread erases its messages, files, reports, schedules, plans, Work data choices and
its record of what it filed or changed (its lines in the agent's
[activity](#see-what-an-agent-did) too), including the copies the database leaves in
unused space. A reply being written stops, and so does a repository an agent is
cloning for a new project. The work of a plan does not start any further. Issues, projects and tasks in Work stay. Deleting an
agent deletes its notes, yours and those of everyone who used it. Deleting an
account deletes that person's. Removing a file, a report or a note erases it the
same way. Backups keep what they copied; see
[Privacy](/docs/privacy.md).

## Requirements

Replies need Claude enabled under **Settings → Subscriptions**, signed in
on the server, and a Linux x86-64 host with bubblewrap. Installations that
run agents in containers, as a separate agent user or offline cannot run
Agent replies. A failed reply says whether Claude is turned off or the host
cannot run it; for the host, the server log (**Settings → Health → Logs**)
names the check that failed. A global pause blocks new replies, and replies
count towards the usage of the [account the chat runs on](#the-model-of-a-chat).
With user accounts you can use the Claude accounts in a chat that you can use in
Work. The full rules are in
[the runtime model](/docs/runtime-model.md#what-a-chat-runs-on).
