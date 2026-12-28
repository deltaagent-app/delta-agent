# Issues and backlog

An **issue** is a unit of work in a project, kept before it is ready to brief
and after its tasks end; a **task** is one agent attempt at it. Issues live
under **Issues** in the rail (`/api/issues`), as a ranked list or a board.

- Each issue gets a per-project identifier such as `ABC-42`: a prefix derived
  from the project name (changeable in the Issues settings) and a number that
  is never reused. Titles, Markdown descriptions, priority (urgent, high,
  medium, low or none), labels, an assignee (you or a colleague), a parent
  issue and "blocked by" links are all optional except the title.
- Statuses: `triage → backlog → todo → in_progress → in_review → done`, plus
  `cancelled` and `deferred`. Drag to rank or to move between board columns; saved views keep
  a filter, layout and grouping.
- **Start** turns an issue into a task through the normal queue, briefed from
  the description. As in New task, the start dialog picks the account, the
  agent platform, model and effort. The task's context names the issue, follow-ups and subtasks
  inherit it, and an existing task can be linked or unlinked from the issue
  page. An agent in Agent mode can
  [start one for you](/docs/user/concepts/agent-mode.md#start-and-steer-tasks-from-a-thread).
- The issue follows its tasks: any active task (queued, running, needs input,
  waiting) puts it `in_progress`; otherwise a task in review puts it
  `in_review`. Task activity never closes an issue or moves a closed one: you
  mark it done or cancelled. So when you mark a task done, its issue stays in
  review until you close it. There are two exceptions: a step of a
  [plan you approved](/docs/user/concepts/agent-mode.md#turn-a-conversation-into-a-plan),
  which an agent on **Autopilot** closes when it finishes the task, and an issue
  that an agent [judges done](/docs/user/concepts/agent-mode.md#let-an-agent-close-issues-it-judges-done),
  where you let it close issues.
- Starting an issue that has open sub-issues starts all of it. The task's
  agent runs each sub-issue in its own [subtask](/docs/user/concepts/agents.md#subtasks),
  linked to that sub-issue, so its status follows the work:
  - "Blocked by" links set the order. A sub-issue starts once its blockers are
    closed, or once a blocking sub-issue under the same parent is in review and
    its result has reached the coordinating agent. One blocked by any other
    open issue waits for you, and the agent says so.
  - Results return to the coordinating agent by themselves. It merges each
    subtask's branch into its own and starts what that unblocked. A failed
    sub-issue is tried at most three times; one you stop is left alone.
  - Sub-issues in triage or deferred are skipped until you move them on. Other related
    issues are not started: only sub-issues are.
  - At the end you review the one task. Marking it done also marks its
    sub-issue subtasks in review done (unless a definition of done is still
    open), and marking the parent issue done closes the sub-issues it did.
  - It needs the Subtasks and Issues modules and `[agents] subtasks`.
- **Deferred** stores issues you put off, on their own tab beside Triage and out
  of the backlog and the board. **Defer** a triage issue, or set the status of
  any issue to Deferred; **Move to Todo** (or **Backlog**) brings it back.
  Deferred issues follow the triage rules below and are not exported to an
  external tracker until you move them on.
- Triage is yours to accept. Linking a task to a triage issue, or creating
  one under it, accepts it when you do it; an agent's token is refused
  (`403 human_gate`), and an issue you send back to triage stays there
  whatever its tasks do.
- When a linked task is marked done, by you or by
  [an agent on Autopilot](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks),
  or [after its merge](/docs/user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge),
  Delta Agent appends a **Fix** section to the
  issue's description: the agent's final reply (up to 8 KiB) and the files the
  task changed (on an issue linked to an external tracker it is a comment,
  posted there too). Each run is written once; the issue's activity shows it.
- Queued tasks are admitted by their issue's priority first (urgent, high,
  normal, low), then in the order you set on the Dashboard queue, then by age
  (see [Queue order](/docs/user/concepts/tasks.md#queue-order)).
- Agents file follow-up work they find with a `delta-agent:issue` block
  (title, priority, labels, parent, description; at most 5 per reply). They
  first search the open issues and, when one already covers the work, name
  that identifier in their reply instead of filing a duplicate. Each
  lands in **Triage** with a link to the task that found it; accept it into
  the backlog or to-do, defer it, or dismiss it. A trigger with the **File an issue**
  action files into triage the same way, and so does Delta Agent when it closes
  an automation task that left failed checks or unmerged work (see
  [Automation tasks close themselves](/docs/user/concepts/automations.md#automation-tasks-close-themselves)).
- The built-in **Delta Agent work tracking** skill teaches agents the block, the
  issue their task works on, and the API for grooming the backlog when you ask;
  closing, accepting, dismissing and deleting stay with you. An agent in Agent mode can
  [propose deleting issues](/docs/user/concepts/agent-mode.md#delete-from-a-thread) on a card.
