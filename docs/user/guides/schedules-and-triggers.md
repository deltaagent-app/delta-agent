# Schedules and triggers

Automations repeat a prompt on a schedule or start a task when an external
service calls Delta Agent. Both are created on the **Automations** page
(part of the Automations module), or by
[asking an agent in Agent mode](/docs/user/concepts/agent-mode.md#schedules-and-triggers-from-a-thread),
which shows you a card to approve, signed in. Both create tasks through the normal
queue path, so concurrency limits, context composition and worktrees apply.
Tasks that an automation starts close themselves under the rules in
[Automation tasks close themselves](/docs/user/concepts/automations.md#automation-tasks-close-themselves).

## Schedules

A schedule repeats a prompt, on its own or from a template. It is created with `POST /api/schedules` or the **Automations** page.

- **Interval**: `{"kind": "interval", "every_minutes": 60}` runs every N
  minutes. The first run is one interval after creation; nothing fires on
  creation.
- **Calendar**: `{"kind": "calendar", "times": ["09:00", "17:30"],
  "weekdays": ["mon","tue","wed","thu","fri"], "timezone": "Europe/Amsterdam"}`
  runs at those local times on those days. The zone defaults to the server's.
  Calendar times follow their zone through daylight saving: a time the clocks
  skip runs at the change, and a repeated hour runs once.
- The scheduler ticks every 30 seconds. Interval runs step from the previous
  due time without drift.

An occurrence is skipped while the previous task is still queued or active.
Skips in a row behind the same task are counted on the schedule
(`skipped_count`, `skipped_since`, `blocked_by_task_id`), and its card shows
**Held** with the blocking task and its current status until a task is
created again. Delta Agent never stops or overlaps the task on its own: stop
it, or press **Run now**. After `[notifications] schedule_blocked_after`
skips (default 2, `0` turns it off) Delta Agent raises one desktop
notification and one `schedule_blocked` webhook for that task.

Runs missed while the server was down or busy follow `missed_run`:
`skip` (the default) waits for the next occurrence, and `run_once` runs one
catch-up task, never a burst. Both are recorded on the timeline. Schedules
created before this option existed keep `run_once`, their old behaviour.

The editor previews the next three runs from
`POST /api/schedules/preview`, which uses the scheduler's own rule, and cards
show the next run in your local time. **Run now** creates a task without
moving `next_run_at`. **Pause**/**Resume** and
`PATCH {"enabled": ...}` control the cadence. While a pause is active
([Pause and stop everything](/docs/user/concepts/tasks.md#pause-and-stop-everything)),
due runs are skipped as `paused` and **Run now** is refused.

## Triggers

Triggers (`/api/triggers`) are the inbound counterpart: a CI job, git hook or
script starts a task with one call. Create one on the **Automations** page
with a name, prompt, optional template and agent platform, and guards. Delta Agent
shows its secret once, with a ready `curl` command, and keeps only a hash.
**Rotate** replaces the secret.

```sh
curl --fail http://127.0.0.1:8789/api/triggers/trg_…/fire \
  -H 'X-Platform-Trigger-Secret: ptrg_…' \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: $CI_PIPELINE_ID" \
  --data-binary '{"ref":"main","pipeline":{"id":1234}}'
```

- `POST /api/triggers/{id}/fire` needs the trigger's secret
  (`X-Platform-Trigger-Secret` or `Authorization: Bearer`), not the Delta
  Agent token; host, origin and path checks still apply. A wrong secret and
  an unknown id get the same `401`.
- The request body (JSON or text, at most 64 KiB, larger is `413`) fills
  `{{payload.path.to.field}}` placeholders in the prompt, and is appended
  under a `## Trigger payload` heading as fenced data, marked as not
  instructions. It reaches the agent only through the normal prompt, never a
  shell.
- `201 {status: "created", task_id, task_url}` when a task was created.
  `200 {status: "skipped", reason, message}` when the trigger is disabled
  (`disabled`), its last task is still queued or active (`active`, with
  `active_task_id`), or the minimum interval has not passed (`min_interval`,
  with `retry_after_seconds` and a `Retry-After` header). `200 {status:
  "duplicate"}` when the same `Idempotency-Key` already created a task in the
  last 24 hours.
- A trigger's action is **Start a task** (default) or **File an issue**: the
  latter files the rendered prompt as a `triage` issue (first line as the
  title) and returns `issue_id`; `active` then means its last issue is still
  in triage.
- **Fire now** on the card runs the same path, guards included. Tasks show
  "Created by the … trigger" in their header. HMAC-signed provider webhooks
  are not supported; the caller sends the secret itself.

## Guarding automations

- Give automation agents the mode that never asks (the default for new triggers
  and schedules): **Unattended** in a project that runs in
  [the sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project),
  **Sandboxed** in any other.
- A schedule or trigger that used a named agent shows
  [the settings kept from it](/docs/user/concepts/agents.md#settings-kept-from-an-agent).
  One that says **Paused by the upgrade** needs a look before you turn it on.
- A rubric keeps an automation task in `review` for you: its criteria are
  your sign-off. A task you reply to or take over also stays yours to close.
- Plan usage limits and spend limits apply to automation work. See
  [Usage limits](/docs/user/concepts/usage-limits.md) and
  [Pause and stop everything](/docs/user/concepts/tasks.md#pause-and-stop-everything).
