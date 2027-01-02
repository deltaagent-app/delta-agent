# Notifications

Delta Agent tells you when a task reaches `needs_input`, `review`, `done` or
`failed`, when a schedule is held behind a live task (`schedule_blocked`, once
per blocking task), when Delta Agent or a project is paused, resumed or
stopped (`pause`), when a spend limit warns, is reached or pauses a task
(`spend_alert`), once per [bake-off](/docs/user/concepts/bake-offs.md) when its contenders have
all settled (`bake_off_ready`), when a run of your
[Agent schedule](/docs/user/concepts/agent-mode.md#schedules) ended or was skipped
(`agent_schedule`), and when an Agent thread that
[went on by itself](/docs/user/concepts/agent-mode.md#when-the-agent-goes-on-by-itself)
waits for you (`agent_waiting`; with `agent_waiting_every_reason = true` under
`[notifications]`, off by default, for every reason a thread
[needs you](/docs/user/concepts/agent-mode.md#threads)). It can tell you in three ways:

- **On the desktop**: a herdr notification (`[ui] notifications`) and, while
  a Delta Agent tab is open, a browser notification. A browser with push turned
  on gets the push instead, not both. See [Desktop alerts](/docs/user/concepts/notifications.md#desktop-alerts).
- **On a phone or any browser, by Web Push**, even with every tab closed. See
  [Push to a phone](/docs/user/concepts/notifications.md#push-to-a-phone).
- **Through a destination**: a webhook URL, an ntfy topic or an email address
  (`[[notifications.webhooks]]`, or Settings → Notifications).

A destination's `format` decides what is sent:

| Format | URL | Sends |
| --- | --- | --- |
| `slack` (default) | a Slack incoming webhook | `text` and `blocks` |
| `generic` | any https or http endpoint | `{event, task?, profile?, schedule?, spend?, bake_off?, project?, url, at}` JSON |
| `discord` | a Discord channel webhook | one embed coloured by event; mentions disabled |
| `teams` | a Microsoft Teams Workflows webhook ("When a Teams webhook request is received") | an Adaptive Card with an Open button |
| `ntfy` | `https://ntfy.sh/<topic>` or your own server | title, message, priority (4 for needs_input and failed) and a click link. The topic is added when the message is sent and never stored with a delivery |
| `email` | `smtp://user:pass@host:587?to=you@example.com&from=bot@example.com`, or `smtps://` (port 465) | a plain-text email marked `Auto-Submitted`. STARTTLS is required on `smtp://` unless the server is on loopback |

The URL is the credential and is write-only: Settings and the API show its
scheme and host only, and the delivery log, the timeline and exports never
hold it. Links in every message point at `[notifications] public_url`, or at
`http://<server.addr>` when it is empty; set it to the address you reach
Delta Agent under from a phone (for example `https://platform.example.com`).

**Routing.** Each destination and each push device chooses:

- **Events**: which of the seven it receives.
- **Projects**: the projects whose events it receives; empty means every
  project. An instance-wide event (a global pause, an all-projects or automation
  spend alert) reaches it either way.
- **Digest**: empty sends each notification at once; an interval from `5m`
  to `24h` holds them and sends one message per interval, counted from the
  first one held.
- **Ignore quiet hours**: sends during quiet hours too (for a pager).

**One `needs_input` per question.** Every question an agent asks is sent,
not only the first of a run: answer a permission prompt from the lock screen
and the next one arrives as a new notification, on every device and
destination that receives `needs_input`. The same question seen again (herdr
reading the agent blocked, working and blocked on it) is not sent twice, and
the question tabs of one form are one notification. Once a question is
answered, the agent asking it again is a new one. A task held at its spend
limit, or blocked on a screen Delta Agent cannot read as a dialog, is sent once
per turn. A destination that finds this too much can drop `needs_input` from
its events or take a digest.

**Quiet hours** (`[notifications.quiet_hours]`, or Settings → Notifications)
hold notifications back during a daily window (`start` to `end`, which may
cross midnight) and on whole days (`all_day = ["sat", "sun"]`), read in
`timezone` (empty is the server's). What is held goes out as one digest per
destination or device when quiet hours end. Settings → Notifications lists
what is held and when it goes, with **Send now**
(`POST /api/notifications/held/release`). Quiet hours silence the desktop
alerts too, unless the desktop is set to alert during them (see
[Desktop alerts](/docs/user/concepts/notifications.md#desktop-alerts)).

Delivery is asynchronous and never changes task state. A network error, 5xx
or 429 (or an SMTP 4xx) is retried after about 10 s, 1 min and 5 min (a
`Retry-After` header can lengthen the wait, up to 15 min); other errors fail at
once. Every delivery is kept in a log with its attempts, last status code and
error, and pending retries resume after a restart. The log keeps 30 days or
1000 settled rows and never stores a destination's URL, only its name.
Settings → Notifications lists the destinations and devices, sends a test to
each, and shows recent deliveries with Redeliver; the same is available as
`POST /api/webhooks/test`, `POST /api/push/devices/{id}/test`,
`GET /api/webhooks/deliveries` and
`POST /api/webhooks/deliveries/{id}/redeliver`.

## The notification tray

The bell in the top bar, in Agent mode too, opens the notification tray: what
waits for you now in **every project**, each with its project's name. Tasks
whose agent asks something come first, then tasks that failed in the last seven
days, bake-offs you can compare and turns to review. Opening an entry goes to
its project and its page.

A question from [the sandbox](permissions.md#the-sandbox-of-a-project), such as
one for a host, is listed too while its task works on.

The bell counts what you have not read. Opening an entry, or its page by any
other way, reads it; **Mark all as read** reads the rest. News on an entry, such
as the agent's next question, makes it unread again, and an entry leaves the
tray by itself once its task no longer waits. With accounts, the tray holds the
tasks that concern you, as [Waiting on me](#each-persons-notifications) does,
and what you read stays read on your other devices.

The tray needs no permission from the browser, and quiet hours and the choices
below do not change what is in it. Agent threads that wait for you are counted
on the **Agent** switch instead.

## Desktop alerts

The herdr popup and a Delta Agent tab's browser notification share one routing
(`[notifications.desktop]`, or Settings → Notifications → Desktop alerts):

- **Projects**: the projects they alert about; empty means every project. A
  spend alert about every project's or the automations' spend shows either
  way; an unfiled task's alert shows only when no project is chosen.
- **Alert during quiet hours** (`ignore_quiet_hours`): off by default, so a
  `needs_input`, `review`, `failed`, held schedule or spend alert raises no
  popup during quiet hours. Unlike a destination's, a silenced desktop alert
  is dropped, not held for a digest: the dashboard and the Tasks list still
  show what waits for you.

**Server alerts** (`[ui] notifications`, Settings → Server) still switch both
off altogether, and the tab's alert stays this browser's own choice (**Alerts
in this tab**). Before a tab raises one it asks the server
(`GET /api/notifications/desktop?project_id=`), so it follows the same routing
as herdr's popup at that moment.

**One alert per question.** Both desktop alerts follow the rule of
[`needs_input` per question](/docs/user/concepts/notifications.md): answer a permission prompt and
the agent's next question raises the popup and the tab's alert again, with
the question in it, while the same question seen again, or the next tab of
one form, raises neither. A question asked during quiet hours stays silent
once they end.

**One alert per result.** `review` alerts once the turn has settled for three
seconds and the agent has said something since its last review. An agent that
only wakes up for a moment, or work you finished yourself meanwhile, raises
nothing. Push devices and destinations follow the same rule.

## Push to a phone

Delta Agent is an installable web app with Web Push. A push for a task that
needs input opens that task on its approval, so you can answer the agent's
question from the lock screen in two taps.

1. Reach Delta Agent over **HTTPS** from the phone: browsers only allow push on a
   secure origin. The
   [remote access guide](/docs/guides/remote.md) has recipes for Delta Agent's
   own HTTPS, a plain reverse proxy, Cloudflare Tunnel and Tailscale (for
   example, `sudo tailscale serve --bg 8789` gives you
   `https://<machine>.<tailnet>.ts.net`), the container image, and their
   risks. Set `[server] public_url` to that address: it allows the host and
   links notifications there.
2. On **iPhone or iPad** (iOS 16.4 or later), open that address in Safari,
   tap Share → **Add to Home Screen**, and open Delta Agent from the new icon:
   iOS only allows push to an app on the home screen. On **Android**, Chrome
   offers **Install app**; push also works in the browser tab.
3. Open **Settings → Notifications → This device** and turn on push. Allow
   notifications when the browser asks. Name the device and pick its events,
   projects, digest and quiet-hours choice.
4. Press **Test**. The push should arrive within seconds.

**Answer from the notification.** On Android and desktop Chrome, a push for
a simple approval carries its answers as buttons: **Yes** and **No** on a
Claude or Codex permission prompt, **Allow once** and **Reject** on
OpenCode's, both choices of a two-option prompt such as folder trust. Tapping
one answers without opening Delta Agent, and a quiet "Answered: Yes" notice
confirms it and closes itself. The answers in between ("Yes, and don't ask
again …", "Always allow") grant more than this one request and stay in the
app, as do questions, plans and multi-select forms. The answer quotes the
dialog the push showed: if the agent has moved on to another question, or
the phone has to sign in again, nothing is sent and a notice says why; tap it
to open the task. iOS shows no notification buttons, so there a tap opens the
task as before. Anyone who can reach the notification can tap a button, so
keep notification content off the lock screen (the phone's notification
settings) if that matters.

A new device receives `needs_input`, `review` and `failed`. Push messages are
signed with a key Delta Agent creates on first use (VAPID, kept in the database)
and encrypted to the device (RFC 8291), so the push service (Apple, Google,
Mozilla) relays them without reading them. A message about a task carries the
task title and one line: the agent's question, or the failure. One about an
Agent thread carries neither (see
[When an Agent thread waits](/docs/user/concepts/notifications.md#when-an-agent-thread-waits)). A device whose
subscription expired (the push service answers 404 or 410) is removed; turn
push on again on it. Removing a device in Settings stops its pushes at once.

## When an Agent thread waits

`agent_waiting` is about a thread in
[**Needs you**](/docs/user/concepts/agent-mode.md#threads). By default it is sent
only when a thread [went on by itself](/docs/user/concepts/agent-mode.md#when-the-agent-goes-on-by-itself)
and then waits. To be told of every reason, set this in `config.toml` (it takes
effect without a restart):

```toml
[notifications]
agent_waiting_every_reason = true
```

The message reads **An Agent thread waits for you** and a fixed line such as
"Something waits for you. Open the thread." It holds no thread title, question,
task or project, so it is safe on a lock screen. Tapping it opens the thread at
what waits. A later reason in the same thread replaces the message of the
earlier one; it can follow soon after it, as when a task asks a question and the
agent then asks you the same in its own reply.

A task that a thread started also sends its own `needs_input`, `review` and
`failed`, **with** the task title and question. A new device takes both kinds, so
one wait can arrive twice. To keep titles and questions off a phone, leave only
`agent_waiting` in that device's **Events**.

## Each person's notifications

Once [user accounts](/docs/user/concepts/accounts.md#user-accounts-and-roles) are on, each person has their
own notifications instead of one set for the whole server:

- **Push devices are owned.** A device belongs to the person who turned push
  on in that browser. Settings → Notifications lists everyone's devices with
  their owner; a person tests, edits and removes their own, an admin any. A
  device registered before accounts, or with the operator token, is
  **Shared** and keeps getting every alert. Removing a user removes their
  devices.
- **Task alerts go to the task's people.** `needs_input`, `review`, `done`
  and `failed` reach the person who briefed the task (for a subtask, the
  person who briefed the task above it) and the people **watching** it
  (**Watch** on the task page), not everyone. **Your notifications → Tasks**
  widens that per person: *Mine and nobody's* (the default) adds tasks
  nobody briefed, such as a schedule's or a trigger's, and *Every task* is
  the old behaviour. A bake-off that is ready to compare reaches whoever
  started it and whoever watches a contender in the same way. A scheduled
  Agent run reaches only its owner's devices and tabs; shared destinations
  that take `agent_schedule` hear that one ended, without the answer unless
  the owner put it in. `agent_waiting` goes the same way and never says what
  waits. Schedule, pause
  and spend alerts still reach everyone.
- **Your notifications** (Settings → Notifications) also turns your push
  devices off altogether, chooses what your open tabs alert about
  (`needs_input`, `review`, `failed`, `bake_off_ready`, `agent_schedule`, `agent_waiting`) and keeps quiet hours of your own, or
  follows the server's. A signed-in tab asks the server before every alert
  (`GET /api/notifications/desktop?project_id=&task_id=&event=`), which
  answers from these settings; `[notifications.desktop]` still routes herdr's
  popup.
- **Waiting on me** (in the rail) lists the questions on your tasks, your
  turns to review, the bake-offs you can compare and the open issues assigned
  to you (`GET /api/waiting`), in this project or every project.
- **Issues name a person.** An issue's assignee can be any enabled account,
  and "me" is the person asking: assigning to "me" stores your account, and
  the **Mine** view and `?assignee=me` find your issues. Without accounts,
  and for the operator token, "me" stays the one operator.

Webhook destinations stay shared: they are the team's channels, not a
person's. Without accounts nothing changes.
