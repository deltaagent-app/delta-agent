# Automations

An automation starts work without a person watching. There are two kinds,
both created on the **Automations** page (part of the Automations module) and
both creating tasks through the normal queue path, so concurrency limits,
context composition and worktrees apply:

- **Schedules** repeat a prompt, on its own or from a template, every N
  minutes or at set times on set days. An occurrence is skipped while the
  previous task is still queued or active, and after a configured number of
  skips Delta Agent raises a notification.
- **Triggers** are inbound URLs with their own secret that a CI job, git hook
  or script calls to start a task or file an issue in triage. The payload can
  fill placeholders in the prompt, is marked as data rather than instructions,
  and an `Idempotency-Key` makes retries safe for 24 hours.

You can also say "run this every Monday" to an
[agent in Agent mode](/docs/user/concepts/agent-mode.md#schedules-and-triggers-from-a-thread)
and approve the schedule in the thread.

See [Schedules and triggers](/docs/user/guides/schedules-and-triggers.md) for
creating them, payload handling, guards and the API calls.

## Automation tasks close themselves

A schedule or trigger runs with nobody watching, so its tasks do not wait in
review for you. Delta Agent marks such a task done once its turn has settled, and
what the work leaves for a person goes to **Triage** as an issue.

- **Which tasks.** A project task a schedule or trigger created, Run now and
  Fire now included, and any task its agent created (subtasks, or tasks
  through the API). A task a person's agent creates never qualifies, even
  when it names a schedule.
- **When.** The task must sit in `review` (not `waiting` or `needs_input`)
  for 30 seconds with nothing new in its transcript, so the final reply and
  its issue blocks are read first, and its review checks must have finished.
  A task that delegated subtasks also waits until every one of them has
  ended (done, failed or stopped).
  The pass runs every 15 seconds on live runs.
- **What keeps it in review.** Once you take the conversation over (a reply,
  a sent subtask outcome, or a retry that resumed the session) the task is
  yours to close again. A definition of done (rubric) is your sign-off, so a
  rubric keeps the task in review. An automation has one only in the [settings
  kept from a named agent](/docs/user/concepts/agents.md#settings-kept-from-an-agent). Either way the conversation says why.
- **Follow-ups.** The agent is told in its context that it runs unattended:
  it must not end on a question, and it files each follow-up as a
  `delta-agent:issue` block. Delta Agent files one more issue itself, before
  closing, for what the agent could not see: review checks that failed after
  its turn (with their exit codes) and work in the task's own worktree that
  is not merged (commits its base lacks, uncommitted changes, an open pull
  request). Commits that the Git host already has on the base, or on another
  branch with an open request into the base, are not filed: several tasks can
  add their work to one shared request, and you review it there. When the host
  cannot be asked, and for a task on a runner, they are filed. That issue is titled "Follow up on <task>", labelled
  `automation`, links the task, and quotes its final reply. If it cannot be
  filed, the task stays in review rather than lose the follow-up.
- **With the Issues module off.** Triage is then a hidden page, so Delta Agent
  files nothing: a task that left something for you (failed checks, work
  not merged or not committed, or `delta-agent:issue` blocks its agent wrote,
  which stay in its reply) stays in review instead, with a line in the
  conversation naming what it left, and you get the "ready for review"
  notification. It is yours to mark done, even if you switch Issues back on.
  A task that left nothing still closes itself.
- **The record.** The conversation gets a "Marked done by Delta Agent" line naming
  the automation and any issue filed; the `task.done` timeline event carries
  `by: "automation"`. A task that will close itself raises no "ready for
  review" desktop notification; webhooks still send `review` and then `done`.
  The task's worktree and branch stay, so you can still review and merge from
  the done task.
