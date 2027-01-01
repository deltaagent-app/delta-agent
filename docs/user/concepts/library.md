# Library

The **Library** holds what a project's agents know before they start: reusable
methods (**skills**), standing facts (**memories**), definitions of done
(**rubrics** and **checks**) and proposals agents make at the end of a run
(**learnings**). Everything is project-local. A task's context is rendered
from the library once, when the task is created; later edits do not rewrite an existing task's context.

A task picks library items in **New task → All options** and **Edit task**. The API exposes them as
`/api/skills`, `/api/memories`, `/api/rubrics`, `/api/checks` and
`/api/learnings`.

An agent of [Agent mode](/docs/user/concepts/agent-mode.md#the-library-from-a-thread)
can read the library and, on a card you approve, add to it.

## Skills

A **skill** is a reusable method: instructions an agent follows for one kind
of work. Each skill has a name, a description, when to use it, instructions,
tags and an optional group. Pick skills for each task.

- **Built-in skills.** Every project starts with thirteen built-in skills:
  six Delta Agent guides (`Delta Agent task protocol`, `Delta Agent workspace
  protocol`, `Delta Agent knowledge protocol`, `Delta Agent learning capture`,
  `Delta Agent API and automation`, `Delta Agent work tracking`), `Delta Agent
  artifacts`, and six artifact-authoring guides (`Artifact: HTML page`,
  `Artifact: document`, `Artifact: slide deck`, `Artifact: design board`,
  `Artifact: whiteboard`, `Artifact: image`). They are ordinary skills: edit,
  archive or attach them, or archive one to opt a project out. The Library
  marks them `delta-agent` and hides hard delete. Edits and archive decisions
  survive a restart; an unedited built-in is refreshed when Delta Agent ships
  a newer version.
- **Groups.** A skill may name one group (the built-ins sit under `Delta
  Agent` and `Artifacts`; a skill without one is `Ungrouped`). **Library →
  Skills** and the skill pickers show each group as a collapsible heading and
  remember which groups you closed.
- **Import from another project.** **Import** copies skills from another
  project; importing one again reuses the existing copy.
- **Load skills from GitHub.** **Library → Skills → Load skills from GitHub**
  takes a repository URL (or a `/tree/<branch>/<folder>` link), clones it
  shallowly with your local git credentials and lists every folder holding a
  `SKILL.md`. Pick the ones you want; they are imported under a group named
  `owner/repo` and marked `github`. That group's heading shows the commit they
  came from, **Add** and **Update**. **Update** pulls the latest commit and
  replaces each skill's name, description, when to use and instructions while
  keeping its tags, group, archive state and agents. Scripts and reference
  files beside `SKILL.md` come along (up to 200 files, 1 MiB each and 4 MiB per
  skill); a task that uses the skill gets them in
  `.delta-agent-artifacts/skill-files/<skill id>/`. Agents cannot import or
  update GitHub skills (`403 human_gate`).

### Skills in the conversation

Type `/` in a task's composer to name a skill, as in Claude Code or Codex. The
menu fuzzy-matches what follows the slash against everything the task's agent
could use (`GET /api/tasks/{id}/skills`):

- **Agent CLIs' own skills and commands**, project and global: Claude Code
  (`.claude/skills`, `.claude/commands`, the account's `~/.claude/skills` and
  `commands`, enabled plugins as `plugin:name`), Codex (`.agents/skills`,
  `$CODEX_HOME/skills` with its `.system` bundle, `~/.agents/skills`; project
  `.codex/skills` is read by file), OpenCode (`.opencode/skill(s)`,
  `.opencode/command(s)`, `~/.config/opencode/…`, plus the Claude and
  `.agents` folders it also reads) and Antigravity CLI (`.agents/skills`,
  `~/.gemini/config/skills`, `~/.gemini/skills` and `~/.agents/skills`;
  skills only). Project folders are searched from the
  working directory up to the repository root. For a task in a container or
  under the agent user, only the task's folder and the agent's home are
  searched, and a link that leads out of them is not followed.
- **The project's library skills**, by a slug of their name.

`↑`/`↓` choose, `Enter` or `Tab` inserts `/name`, `Esc` closes. Each row says
where the entry lives and marks the ones the task's agent does not load itself
("by file").

On send, Delta Agent rewrites each known `/name` for the agent: it stays `/name`
when the agent runs it from a leading slash itself (Claude's own skills and
commands, OpenCode's own commands); everything else, including library
skills, every Codex skill and every Antigravity CLI skill, becomes `$name`
(Codex's explicit skill mention; Antigravity CLI's slash support for skills
is not confirmed), so no CLI rejects it as an unknown command. A `## Requested skills` list naming each skill's file follows the
message, so every agent can load it; library skills are written to
`.delta-agent-artifacts/library/`. The conversation shows the names as chips.

## Memories

A **memory** is a standing fact Delta Agent puts in a task's context: a
convention, a known pitfall, a preference, a command that works in this
repository. Each memory has content, a category, a description of when to use
it, tags and an importance from 1 to 5.

- **Scope.** A memory is `global` (the project's tasks) or `repo` (tasks whose
  working folder is that repository). Either reaches only its own project's
  tasks. A `profile` memory belonged to a named agent: only schedules,
  triggers and tasks with
  [settings kept from it](/docs/user/concepts/agents.md#settings-kept-from-an-agent)
  still read it. Edit it to move it to the project or a repository; nothing
  moves by itself, and it cannot move back.
- **Pinned.** A pinned memory always comes first in the context. **Pinned:
  always in context** is also how an agent knows a fact is worth repeating
  without being asked.
- **Source.** Memories are `manual` (you wrote it), `user` (created through the
  API or UI) or `learned` (accepted from a learning proposal).
- **Sharing text with the library.** An agent may not write library text that
  later tasks read without asking when anything in the project runs at a
  higher permission mode than its own task. It proposes a learning instead;
  you accept it from the inbox. See
  [Permissions](/docs/user/concepts/permissions.md).

## Rubrics

A **rubric** is a reusable definition of done: a name, a description and one
to twelve short criteria. You pick one per task, which
snapshots the criteria when it is created and shows them as a review
checklist.

- **Mark done** waits until every criterion is confirmed. An explicit force
  closes the task and records the override.
- A new attempt resets the sign-offs.
- A criterion can name a project [check](#checks); the criterion then shows
  the check's latest result, and ticking it while the check fails asks first.
- Editing or deleting a rubric never rewrites an existing task's review, and
  it does not change what a finished task recorded.

## Checks

A **check** is a project command, such as `make verify` or `npm test`, that
Delta Agent runs in the task's working directory when a turn settles into
review, or on request. Define them in **Library → Rubrics → Checks**
(`/api/checks`): a name, the command, a timeout (default 600 s), whether it is
enabled, and whether it runs on review. Results appear beside the definition of
done; they inform review and never mark a task done themselves. An agent in Agent
mode can [run them, propose one and write rubrics](/docs/user/concepts/agent-mode.md#let-an-agent-run-checks). An agent on
**Autopilot** can [finish its own task](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks)
only when every enabled check passed. How checks
run, their process isolation and memory limits, and remote runners are
described under
[Project checks](/docs/user/concepts/changes-and-review.md#project-checks).

## Learnings

A **learning** is a memory or skill an agent proposes at the end of a run, by
ending its reply with one `delta-agent:learnings` fenced JSON block. Tasks that
run with [settings kept from a named
agent](/docs/user/concepts/agents.md#settings-kept-from-an-agent) are asked
for it; any other task can still propose. Delta Agent strips the block from the conversation and stores it
as a reviewable proposal (`/api/learnings`). It shows on the task page and in
the **Library → Learnings** inbox. Nothing enters the library until you
accept it.

- **Accept** adds it to the library, or opens it for editing before accepting.
  You choose whether a memory is for the whole project or one repository. An
  accepted skill joins the Library, to pick for a task.
- **Dismiss** is permanent for that proposal. Another task can propose the
  same fact again.
- A skill proposal may suggest a library group. The agent is shown the
  project's existing groups, and the inbox lets you keep, change or clear the
  group before accepting.
- `[agents] learnings = false` turns off the instruction that asks for
  learnings; it does not affect explicit proposals.

## How a task's context is composed

A task's context is assembled from the library, and from the settings kept from
an archived agent when it has them, stored once in `task.context`, and delivered ahead of the person's brief in the first
turn. It is capped at 16 KiB. A kept role, the definition of done,
skills, memories and learning capture come first; Delta Agent's own sections
(subtasks, work tracking, API and artifact guide pointers) follow and are
left out first when the context is trimmed. Delta Agent's guides are listed by
their file in `.delta-agent-artifacts/skills/`, not inlined. The conversation
says what was trimmed, and editing a queued task's skills, memories or rubric
renders its context again.
