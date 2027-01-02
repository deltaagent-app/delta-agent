# Conventions

Detailed rules for changing this codebase. The short version is in
[AGENTS.md](../AGENTS.md).

## Product principles

These decide feature questions, not just visual ones:

1. **Attention first.** `needs_input` and `review` outrank running work.
2. **The human closes the loop.** Never auto-mark done; rubrics and learnings
   need explicit sign-off. There are six exceptions. `automation_done.go`: an
   unattended schedule or trigger task (no person replied, no rubric) is
   closed when its turn settles, and its follow-ups go to triage as issues.
   `thread_finish_action.go`: an agent its person set to Autopilot merges and
   marks done a task it started, when every check passed on exactly that commit,
   and closes its issue when that is a step of a plan they approved
   (docs/runtime-model.md, Finishing a task). `question_done.go`: a task that an
   agent started only to answer a question about the code closes when it answered
   in `read_only` and changed nothing. `merged_done.go`: a task whose request a
   person merged on the Git host closes when the merge holds its last commit and
   nothing is left open, in a project where a person switched that on
   (docs/runtime-model.md, Tasks after their merge). `thread_close_action.go`: an
   agent marks a task it started done when it judges that it is, where its owner
   allows that, the work is merged or there is none, and nothing is open
   (docs/runtime-model.md, Closing a task on judgement). `thread_close_issue.go`:
   the same for an issue, under a permission of its own, when a linked task is
   done, all work is merged, no task or sub-issue is open and nobody reopened it
   (docs/runtime-model.md, Closing an issue on judgement). Each is a rule of its own: widen none to
   cover another case.
3. **Glanceable from the side.** Small payloads, short labels, no chat-app
   bloat.
4. **The real thing is one step away.** Link to the terminal, transcript or
   diff rather than re-implementing it.
5. **One project at a time.** The project is the tenant, not a filter.

## Go style

- Go 1.27, stdlib-first. Add a dependency only when the standard library is a
  poor fit; the module already uses TOML, UUID, humanize and pure-Go SQLite.
- `gofmt` is the formatter. No custom formatter or lint config.
- `context.Context` is the first parameter and is passed down, never stored.
- Exported types and packages have doc comments; comments explain *why*, not
  restate the code.
- Logs use `slog` with structured fields and lower-case messages. Never log a
  token, credential, or entire prompt at info level.
- Use the existing sentinels rather than string matching:
  `orchestrator.ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrUnavailable`,
  `ErrDialogChanged`, `ErrRubricIncomplete`; `store.ErrNotFound`;
  `worktree.ErrDirty/ErrConflict/ErrSameBranch/ErrBranchMissing`,
  `ErrNotRepository/ErrSnapshotMissing/ErrInspection`, and the pull-request refusals
  `orchestrator.ErrNoBranch`, `worktree.ErrNoRemote/ErrGHMissing/ErrGHAuth/ErrPushFailed/ErrPRFailed`.
- Wrap with `%w` and add context; the API classifier uses `errors.Is/As`.
- IDs come from `newID(prefix)` (`tsk_`, `run_`, `prj_`, …); workspace labels
  and agent names come from `ids.go` and must stay in the documented format.
- Keep `internal/model` free of I/O and internal imports.

## Concurrency and lifecycle

- The orchestrator owns task state. The API must not write task/run rows or
  call herdr directly.
- Start/stop are concurrent by design. Follow the existing start-intent
  pattern: check the intent before and after every I/O step, and let a stop
  cancel an in-flight start instead of being overwritten by a late failure.
- Never hold locks while calling herdr, git or an HTTP endpoint.
- Background loops (queue, schedules, sweep, retention) take a context and
  exit on cancel. Start them once from `New`/`StartReconcile`, not per request.
- Every state change should publish both:
  - a timeline row (`o.timeline(...)`), and
  - an SSE notification (`o.publish(...)`).
  The UI refetches; the timeline is the audit trail.
- `Close` must be safe more than once and must unblock waiters.
- Queue admission reads plan usage only through the `UsageSource` interface
  and its TTL cache (`usage.go`), never per tick and never under `o.mu`. Usage
  that is unknown, unavailable or stale must not hold a task (fail open); an old
  Claude reading counts only for windows still used up (`trustedProvider`). A
  hold writes timeline rows only on a transition (held, released, account
  switched), never per pass. `queue_hold` lives only while the task is
  `queued`; store writes that change the status clear it.
- Anything that changes a queued task outside the scheduler (edit, delete,
  reorder) writes under `o.mu`, refuses a task in `o.admitted`/`o.starting`,
  and calls `bumpQueueEpochLocked()` so an in-flight drain pass does not admit
  from its stale read. A new mutation of queued tasks must do the same.
- Queue slots are counted once, by `slotsInUseLocked` under `o.mu`: the
  store counts an attempt from the moment its run row exists, and the
  in-flight count (`o.admitted`/`o.starting`) only before that. The hand-over
  is `startAttempt.counted`, which flips with the row write under `o.mu`.
  A start attempt creates or ends its run row only through `startCreateRun`
  and `startUpdateRun`, so the flag follows the row (the resume fallback
  ends one row and creates the next inside one attempt).
- Removing a task goes through `store.deleteTaskRows`, the one cleanup path
  for `DELETE /api/tasks/{id}` and retention. A new table with a `task_id`
  either joins that list or is documented as surviving the task, as artifacts
  and issue events do.

## Persistence

- SQLite uses one connection on purpose. Do not add a concurrent write pool.
- Migrations are additive, numbered (`00NN_name.sql`), commented, and safe on
  an existing database. Never edit a migration that has shipped; add another.
  Work a script cannot log progress on (refilling an index on a large
  database) goes in a step keyed by the migration's number in
  `migrationSteps` (`migrate.go`), which runs in the same transaction after
  the script.
- Store timestamps as Unix milliseconds UTC; JSON exposes RFC 3339 UTC.
- "The newest row" means the one inserted last: order by `rowid DESC`, never
  `created_at DESC`. The wall clock can step backwards between two inserts
  (WSL2 time sync steps it back about 0.1 s every 30 s), and ids are random.
  `created_at` is for display and time windows.
- Multi-statement invariants belong in one store method/transaction (for
  example message sequencing and run creation).
- `project_id` nullable means "unfiled" only for rows predating projects. New
  writes must set it; the first project adopts legacy rows. An unfiled row is
  never shared: a request for a project may not name it in a body, and only an
  unfiled request may (`sameProject` in
  `internal/orchestrator/project_scope.go`).
- Creation-time snapshots (`task.context`, `task.rubric`, `task.artifact_refs`,
  `task.image_refs`) are immutable history. Do not join them live.
- `task_fts` rows are maintained explicitly on create/update/delete and
  `library_fts` by triggers (artifacts by the store); add backfill SQL when
  introducing a new indexed field. `message_fts` is an external-content
  index on `message` (0077): it keeps no text, `snippet()` reads the message
  with the same rowid, and the `message_fts_*` triggers on `message` keep it
  in step, so Go code never writes it. A message's implicit rowid is what
  joins the two: a migration that rebuilds `message` must keep every rowid
  and create the triggers again, and the search table must be filled with
  FTS5's `'rebuild'`, never by inserting rows. Count indexed rows in
  `message_fts_docsize`: a query on `message_fts` itself reads `message`.
- Backups use `VACUUM INTO`, leave out the FTS tables and are zstd-compressed
  (`.db.zst`); restore and `OpenContext` rebuild an omitted index. Export is
  explicit JSON. Add new tables to export when they are durable user data and
  to the search rebuild when they have FTS rows. Credentials are the exception: connection
  and secret values are stored sealed (`internal/secretbox`), never exported,
  never returned by an endpoint other than the task-scoped secret read, and
  never written to the timeline, where payloads name keys only. Text from a
  task, or written for another service, is masked before it is stored or
  sent (`internal/orchestrator/redact.go`): exact matches of the project's
  secret values and loaded connection values become `[secret NAME]` /
  `[connection NAME]`, and credential shapes (`redact_shapes.go`) become
  `[token KIND]`. That covers messages, artifacts, issues and comments,
  memories, check output, dialog answers, webhook payloads and tracker
  pushes. A new path that stores or sends such text must mask it the same
  way (`maskerFor`, or `maskerForWrite` for a write that should refuse while
  the key is locked) and add its table to `store.ScrubTables` (with the
  project and task expressions its page query filters on, and its search
  table if it has one, whose rows the scrub then deletes with FTS5's
  `secure-delete` on) so `delta-agent secrets scrub` and the server's pass
  after a save cover older rows. A new writer of secret or connection values,
  or of where they reach, queues that pass (`queueScrub`). A pass that only
  reclaims space rather than removing secrets may rewrite with
  `ScrubRewriteOrdinary` and purge the search terms with `MergeMessageSearch`
  (image cleanup does); never leave replaced terms in the index.
- Never read another process's live database while writing; the platform is the
  only writer.

## Orchestrator rules

- One run per attempt. Retry may resume, with exactly one fallback to a fresh
  run on `resume_failed`, and resumes only a session that got a turn: a
  session id is recorded before the agent starts, so it alone does not prove
  the CLI has the session.
- The initial prompt delivery is durable (`run.prompt_delivery_id`); a restart
  must not resend or lose it.
- A settled turn is `review`, or `waiting` while background work the agent
  started still runs or a subtask it delegated is still open. Exit/crash is `failed`. `done` only from a human
  (`MarkDone`), optionally gated by a rubric.
- Dialog answers verify the screen before and after navigation. Never send a
  blind Enter when the highlighted option cannot be read; return
  `409 dialog_changed` or `rubric_incomplete`-style explicit refusals instead.
- Never repeat an arrow press because the screen has not caught up. The agent
  may still take the first one, and Claude's lists wrap, so the repeat can
  overshoot onto another option, such as "No, exit" on the folder-trust dialog.
  Give up with a 409 instead.
- herdr's `idle` does not prove the agent is not asking: Claude's external
  imports question reads `idle`. Read the screen with `prompt.Asking` before
  typing any prompt (initial or follow-up) or pressing Enter for a stalled
  one, and after a dialog answer while the agent has not yet taken the
  initial prompt; park on a question it finds (`unreported.go`), and never
  settle a parked one on an
  idle observation without re-reading the screen. It needs an Enter/Esc key
  hint under the options so the input box or a picker is never taken for a
  question.
- Nor does it prove that the turn is over. Every path that settles an idle
  agent's turn asks `parkIfAsking` first (`open_question.go`), which checks the
  screen and the agent's log for an open question. A new question tool of an
  agent goes into `questionTools` in `internal/transcript/open_calls.go`.
- `blocked` does not prove that Codex waits: it titles its window "Action
  Required" for a question it asks in passing. Read a status through
  `agentStatus` or `statusOf`, never straight from `AgentGet`.
- Worktree remove must refuse a dirty checkout; forcing is an explicit,
  logged user decision. A merge into a dirty checkout goes ahead only when
  `git merge-tree` shows it conflicts nowhere and changes no file with
  uncommitted or untracked changes, and nothing is staged; otherwise it is
  refused before git touches the checkout, so `git merge --abort` never runs
  over uncommitted work.
- Any decision that depends on whether a recorded worktree is gone must use
  `worktree.ExistsChecked`, never the fail-open `worktree.Exists`. Only a missing
  path, a non-directory, or `ENOTDIR` (an ancestor is a regular file) proves
  absence; permission and other inspection errors must stop cleanup, diff,
  retention, bake-off discard, PR checks and run reuse without dropping records.
  `Clean` and `Remove` fail closed on those errors. Never run a repo-wide
  `git worktree prune`: git can treat a mode-000 worktree as missing and
  unregister another task's index/HEAD. `Create` may replace and `Remove` may
  clear a stale registration only at its own confirmed-missing target path;
  targeted removal uses `git worktree remove --force` (twice when locked).
  Task cleanup and bake-off discard always route through `Remove`, even when
  the folder is absent, and keep the branch.
- Worktree creation must not inherit caller cancellation: killing git midway can
  leave an unrecorded directory that blocks retries. Creation and path
  persistence use separate bounded contexts; a failed add cleans up the partial
  checkout it created and keeps its branch. Cancellation before persistence
  removes the new checkout and keeps its branch; recovery may adopt only a
  clean, unlocked worktree registered to the same repository on a Delta Agent
  branch with the task's immutable short-id suffix at the deterministic path.
  Shutdown drains in-flight starts before closing the store or exiting.
  `BeginShutdown` cancels them before HTTP shutdown waits, because
  `http.Server.Shutdown` never cancels the request a UI start runs in; a new
  start path must go through `startTask` so it is refused after that.
- A shared-checkout snapshot (`run.base_tree`) is taken once, at the task's
  first run start, with a temporary index (`GIT_INDEX_FILE`); it must never
  touch the real index, `HEAD` or files, never hold the lock or the database
  while git runs, and never fail a start. Later runs carry the first tree, like
  `base_commit`; do not re-snapshot on retry or resume, or the diff loses the
  earlier attempts' work.
- Opening a pull request checks every precondition before it pushes, never
  force-pushes, and passes git/gh/glab/az arguments as exec arguments, not a
  shell string. az also loads any argument value that starts with `@` from
  the file it names, so free text passed to az gets a leading space, branches
  go as `refs/heads/<b>`, and a project or repository starting with `@` is
  refused. It is a human gate (`/pr`).
- Claude account defaults are credentials, not hints. The
  `agent_account` of a template and of kept settings is tri-state: absent or `""` leaves the layer unpinned,
  `"default"` explicitly pins Default, and a named id pins that account. The
  first same-kind layer with a pin wins (template before kept settings); an empty
  layer must defer rather than masquerade as Default. Task-level `agent_account`
  is different: absence
  inherits, while `""` or `"default"` selects Default. A pin that names a
  removed account refuses new tasks until it is cleared or replaced;
  unrelated template edits may preserve the stale pin so maintenance
  and archive still work, while naming `agent_account` or changing `agent_kind`
  revalidates it. A queued kind switch re-resolves model, effort and account
  like `prepareTask` (original template, then kept settings, then same-kind parent),
  and an unchanged-kind edit must preserve the task's resolved account.
  Changing kind or account clears the usage hold and usage-limit marker.
  There is no automatic account failover: hitting a usage limit marks
  `usage_limited`, and a human switches the task through `SwitchTaskAs` (a
  human gate serialized under `usage.holdMu`, suppressing old-run markers and
  carrying a handoff). `task.template_id` records the creation source; a
  deleted template is ignored on a later kind switch.
- A bake-off contender (`task.bake_off_id`) always runs in its own worktree:
  decide worktree use through `taskWantsWorktree`, never by reading
  `[git] worktrees` directly, or a contender falls back to the shared checkout
  its rivals also use. Contenders are admitted independently by the normal
  queue (no special case) and share one immutable brief. Keeping one or closing without a winner is a human gate
  (`POST /api/bake-offs/{id}/keep`): keep requires a non-blank `task_id`, merges
  first when requested (a refusal changes nothing), then stops the contenders
  not kept and removes their worktree folders (branches kept). Close requires
  explicit `close: true` and forbids both `task_id` and `merge`; it applies that
  cleanup to every contender. Validate the input before taking the decision lock
  or touching a contender, so an empty body, null/blank id or misspelled field
  cannot become a destructive close. Record the decision once with
  `decision.decided_at`, never mark a task done or pick a winner automatically.
  `decision IS NULL`, not `kept_task_id`, guards the once-only write because a
  close has no kept task. `store.SetBakeOffDecision` refuses a decision whose
  `Closed` flag disagrees with whether `TaskID` names a kept contender.
- Webhook delivery is asynchronous and must never change task state.
- Schedule times have one rule: `internal/orchestrator/schedule_calendar.go`.
  The scheduler, create/update/resume and `POST /api/schedules/preview` all
  use it, and the UI asks the preview endpoint instead of computing occurrences
  itself (the mock server's stand-in is fixture-grade only). Calendar zones are
  stored as IANA names, never `Local`. Missed occurrences coalesce: `skip`
  never creates a task for them, `run_once` creates at most one, the
  active-task guard still applies, and each outcome writes a timeline row
  (`schedule.missed`, `schedule.caught_up`, `schedule.skipped`). A skip also
  extends the schedule's skip streak (`store.RecordScheduleSkip`, one UPDATE),
  and only `SetScheduleRun` clears it. The `schedule_blocked` alert is claimed
  on the row (`ClaimScheduleSkipAlert`) before it is sent, so it goes out once
  per blocking task; the scheduler never stops or overlaps that task.
- Project checks inform the review and never decide it: a check must not
  change task status, write `rubric_check`, or mark done, and `MarkDone` has no
  check gate (it records the check state in the `task.done` payload). Only
  `finish_task` reads them as a condition, never as a reason to act;
  `close_task` only shows them. Every
  move into `review` starts the run-on-review checks and every other status
  change cancels them, through `transition()` or the explicit
  `cancelChecks`/`startReviewChecks` calls on the paths that bypass it. A new
  status path must do the same. Check commands run in their own process group,
  never hold `o.mu` or the database while running, and never see
  `DELTA_AGENT_TOKEN`.
- Reconciliation keeps only the latest active run per task and recognises
  platform workspaces by the stable `task-` label.
- Retention deletes only terminal tasks and their runs/messages/events/search
  rows, in bounded batches. For each committed deletion it uses
  `recordTaskDeleted`, the same post-delete path as `DELETE /api/tasks/{id}`:
  a task-independent `task.deleted` timeline row, an SSE `task.deleted`, and
  `issue.task_deleted` plus status re-derivation and `issue.updated` for a linked
  issue, and `bake_off.contender_deleted` plus `task.updated` for remaining
  bake-off rivals. Queued/active tasks, terminal tasks with non-terminal
  dependants or unfinished children, and tasks with a worktree directory still
  on disk survive; worktree skips are logged with the task, path and branch.
  Artifacts survive.
- Claude scratchpad cleanup runs only after `done` commits or a retention
  deletion commits, and only for projects that have not opted out. Never hold
  `o.mu` or a DB transaction while scanning `/proc`, reading project files or
  removing the scratchpad. The cleaner skips its own PID (the server is
  non-dumpable) and must fail closed on unreadable process
  state, links in the generated path, literal project references or an
  incomplete reference scan. The sole process-inspection exception is a
  permission-refused same-user process whose readable argv has no match and
  whose `/proc` start, or unbroken non-reaper ancestor chain, predates the
  session's first run. The reference scan
  streams text under 20,000 files / 64 MiB of text; files detected as binary by
  the NUL sniff do not consume those limits. Codex/OpenCode and unfiled tasks are out of scope.
  A cleanup refusal is timeline audit, never a failed MarkDone; block concurrent
  Start/Delete while a done task is being finalized, and skip if it was revived.
  Retention records every deletion audit in a committed batch before any
  scratchpad cleanup and skips cleanup once its context is cancelled.
  An agent user's scratchpad is judged and removed by `platform
  scratchpad-clean` running as that user, never by widening the server's
  access to the agent's tree; the server keeps the reference scan and the
  child refuses a path that differs from the one the server scanned for.
- Issues follow their tasks, one way. Every `task.created`/`task.updated`
  publish marks the task's issue dirty (`noteTaskChanged`, non-blocking because
  `publish` runs under `o.mu`); the issue loop recomputes it under `issueMu`.
  Task activity may move an open issue to `in_progress` or `in_review` and
  nothing else: it never closes, reopens or leaves `triage` or `deferred`. Only a human
  `PATCH` sets `done`/`cancelled` (and `thread_plan_close.go`, for a step of an
  approved plan), and only a human accepts or dismisses
  a triage or deferred issue. Issue writes go through `issueMu`; issue numbers come from
  `issue_project.last_number` and are never reused. Issue timeline rows carry
  `issue_id` and no `task_id`, so task retention keeps them.

## Agent output protocols

Artifacts, learnings, subtasks, issue proposals and dialogs
are parsed from plain text:

- Parsing is forgiving: unknown fields ignored, malformed block yields nothing,
  oversized entries dropped rather than failing the run.
- Cap sizes and counts (for example 3 artifacts per reply, 1.5 MiB HTML,
  16 KiB context) and never truncate silently without a marker.
- Return the visible text with the block removed; never display protocol JSON
  as the agent's reply.
- Parsers are pure (no writes); the orchestrator persists what they return.
- Update the corresponding built-in skill so agents know the format.
- What an agent emits is not delivered to another agent automatically. A
  subtask's outcome reaches its parent only when the human sends it
  (`POST /api/tasks/{id}/handback`, a human gate). The one exception is a
  subtask on a sub-issue of its parent's issue (`deliverSubIssues`): the human
  started that family as a whole, and the send counts as no person's reply.
  The message keeps the
  `## Subtask outcome: <key>` heading (the server prepends it to an edit that
  drops it) so the parent agent and the UI recognise it, and it bypasses
  slash-skill expansion. Composition never fails on a missing diff or reply;
  it says what is missing instead.

## HTTP API

- JSON in/out; errors are `{"error":{"code":"…","message":"…"}}`.
- Codes are stable: `invalid_input`, `not_found`, `queue_full`,
  `usage_exhausted`, `task_in_use`, `worktree_exists`, `worktree_dirty`, `merge_conflict`, `illegal_transition`, `dialog_changed`,
  `rubric_incomplete`, `herdr_unavailable`, `unauthorized`,
  `invalid_path`, `origin_forbidden`, `host_forbidden`, `internal_error`,
  for accounts `role_forbidden`, `no_accounts`, `no_account`,
  `too_many_attempts`,
  and for diffs and pull/merge requests `not_a_repository`, `no_branch`,
  `no_remote`, `provider_unknown`, `gh_missing`, `gh_unauthenticated`,
  `glab_missing`, `glab_unauthenticated`, `az_missing`,
  `az_unauthenticated`, `sign_in_no_answer`, `push_failed`, `pr_failed`, and
  for subtask handback `parent_busy`, `parent_not_live`,
  `already_handed_back`.
- A successful create normally returns `201`; task-returning mutations return a
  full `TaskView` (`web/src/lib/api.ts` relies on it).
- Project scoping comes from the `project_id` query parameter or the body, then
  falls back to the selected project. List endpoints are always scoped.
- Paths must be canonical: no trailing slash, `..`, or encoded separators.
- Auth is applied in `guard`, not per handler. Only health, metrics and auth
  endpoints are public.
- Every route has a role, and the guard checks it before the handler: a read
  needs viewer and any other method operator, unless `internal/api/roles.go`
  lists it. A new route that changes what holds for everyone (settings,
  projects, connections, secrets, checks, accounts) or reads a secret's value
  goes in `adminRoutes`, and every mutating admin route is also a human gate
  in `caller.go` (`TestAdminRoutesAreHumanGates`). A read that leaks
  operational detail goes in `operatorReads`. Do not check a role in a
  handler.
- Every route also has a project scope in `projectScopes`
  (`internal/api/membership.go`), or it is refused to people limited to some
  projects and to every agent. `scopeNone` opens a route to agents of every
  project: use it only for a route that returns no project's rows. A
  `scopeBody` handler calls `projectAllowed`, and a `scopeFiltered` one
  narrows its answer itself; neither may rely on `caller.user`, which an
  agent does not have.
- Attribution comes from the request context, not from parameters: the guard
  sets `model.WithActor` and the store stamps every event and user/system
  message. Work that outlives the request and is not the person's own (a
  background job, a timer) should start from a context without the actor
  (`model.WithoutActor`).
- Mutating requests with an `Origin` are checked; non-browser clients that omit
  `Origin` are unaffected.
- Update `docs/contracts/api.md`, `internal/api/openapi.json`,
  `web/src/lib/api.ts` and `mock.ts` together (`go test ./internal/api`
  fails on route drift).

## Frontend

- React 19 function components, hooks, TypeScript strict mode.
- All HTTP goes through `web/src/lib/api.ts`; no ad-hoc `fetch` in components.
  Mock mode wraps the same boundary.
- The selected project lives in `lib/project.tsx`. Do not invent a second
  project store.
- `useEventStream` drives refreshes; `useApi` owns fetch/poll/abort. Do not add
  per-component timers for data that the stream already covers.
- `useEventRefresh(match)` decides which events a read refetches on: it filters
  by type and task or project id, debounces a burst (250 ms quiet, 1 s max) and
  only then bumps the nonce passed to `useApi`; `resync` always counts. Route
  events by what they change (`lib/eventRouting.ts`): `message.appended` only
  updates that task's conversation (`useTask`), `run.*` and `task.*` update the
  task, dashboard counts and lists, `issue.*` updates the issue lists. Do not
  pass a raw per-event nonce to a fetch: every event would abort the request
  before it.
- Do not filter on a single collapsed `lastEvent`: several SSE frames can land
  in one render, and a filter on the last one drops the others (a turn's final
  `message.appended` went missing that way). Subscribe with `useServerEvents`
  (or `useEventRefresh`) so each event is seen; task notifications and the
  conversation read the hub directly.
- `useApi` compares a response with the data it holds (`sameResponse`, which
  ignores the top-level `generated_at` stamp) and skips `setData` when nothing
  changed, so event-driven refetches of unchanged data do not re-render pages.
- The shell owns the one `/api/dashboard` read. A page that needs dashboard
  data takes it as a prop instead of fetching its own copy: the slice it
  reads (the task page takes its held prompt as a string), so another task's
  change does not render it.
- Renders stop at `memo` boundaries: `ShellBody`, the shell's pages
  (`lazyPage` in `App.tsx`), `Conversation`, `MessageBlock` (compared with
  `sameMessage`), `Markdown` and the task rail's `RunPanel`, `TimelinePanel`,
  `TaskInfoPanel`, `SubtasksPanel` and `RelatedPanel`. The transcript renders
  only when the task, its messages or its loading state change, and
  react-markdown parses only a changed message. Pass these stable callbacks
  (`useCallback`) and values, never inline arrows; keep `Markdown`'s plugin
  arrays at module level and its `renderLink` stable. `useApi` returns one
  result object while its state is unchanged.
- A relative time that has to stay current reads the shared clock where it is
  shown, never a `useNow` at the top of a page: `<Ago iso>` or `<ClockText>`
  (`components/Ago.tsx`), `ClockMetaRow` in the task rail, or `useClock(read)`
  (`hooks/useClock.ts`). One interval ticks every second for all of them, and
  each renders only when the text `read` returns changes, so "3h ago" renders
  once an hour and the page around it not at all. The task page has no clock
  of its own.
- A new `events.Type` constant also goes into `SERVER_EVENT_TYPES` in
  `lib/api.ts`: EventSource drops a named frame nobody listens for, and mock
  mode hides it. `TestServerEventTypesMatchBrowser` (`internal/api`) fails on
  any mismatch in either direction.
- A conversation read pages until a short page: the API returns at most
  `limit` messages per request.
- Astryx (`@astryxdesign/core`) is the component library; layout and
  page-owned classes are plain CSS with tokens from `styles/tokens.css`. No CSS
  framework, no CDN fonts or runtime network requests; fonts are bundled.
  The app shell and the `.page` / `.page__header` frames are plain CSS. Do not
  wrap them in Astryx AppShell or Layout: the shell owns document scroll, the
  files pane as a third column and the phone tab bar, and a page header is not
  a page region. Section is for a genuinely new painted page region, never a
  page header or a transparent wrapper around an existing `.panel` /
  `.settings-panel`; see `docs/notes/astryx-shell.md`.
- Reach for an Astryx component before a raw element (form fields have no raw
  holdouts left but the hidden file pickers behind a Button), and look its
  props up with `npx astryx component <Name>`. `lib/astryx.tsx` is the root
  provider (colour mode, router links) and re-exports TextInput typed with
  `maxLength` and `list` (a sibling `<datalist>` for free text with
  suggestions).
- Astryx inputs write their own `data-autofocus`, so a field asks for focus
  with `hasAutoFocus`; DialogHeader marks its title, which a field's mark
  outranks. `isDisabled` is `aria-disabled`: the control stays focusable.
- Fields side by side go in a `.form-grid` or `.field-row` (`controls.css`):
  labels share one row and boxes the next, so hints of different lengths never
  shift a box. The form sets only its columns and gaps; with a button in the
  row, the row gap is 4px. A button or switch beside a field takes the field's
  size (both 40px, or both `size="sm"`).
- The `signal-box` Astryx theme (`themes/signal-box/signalBoxTheme.ts`)
  mirrors `tokens.css` value for value. Change both, run `npm run theme:build`
  (it regenerates `signal-box.css`/`.js`), and `npm run theme:check` must
  report no drift. `src/astryx-themes.ts` is generated by `astryx theme add`.
- The cascade is `@layer reset, astryx-base, astryx-theme` (`styles/layers.css`,
  imported first). Element resets go in `@layer reset`; every other Delta Agent
  rule stays unlayered, so it wins over Astryx without specificity games.
  Target Astryx by its stable classes (`astryx-button`, `astryx-text-input`)
  and data attributes (`data-variant`, `data-size`, `aria-disabled`), never
  the hashed StyleX classes. TextInput, TextArea, Selector, NumberInput and
  the Checkbox/Radio lists drop a root `className` (with a dev warning):
  `containerClassName` lands on the field box (label, control, status) and
  `controlClassName` on the control box, not the native input. CheckboxInput
  and Button take `className` as usual.
- Form fields map onto Astryx as follows: a `<select>` is a Selector (string
  values, an options array; build conditional options with spreads); radios
  are a RadioList; a checkbox with a plain label is a CheckboxInput, rows with
  avatars, lamps or chips are CheckboxListItems; a number is a NumberInput
  (it commits on blur or Enter); a search box is a TextInput with
  `startIcon`, `hasClear` and `type="text"` (`type="search"` adds the
  browser's own clear button). Nested label markup becomes props: required
  and optional marks are `isRequired`/`isOptional`, a hint is `description`,
  an error is `status`, and `hasAutoFocus` replaces `data-autofocus`. In a
  filter bar, give the search `containerClassName="filter-search"` and each
  picker `"filter-select"` (`lists.css`).
- A choice among a few values is Astryx `SegmentedControl` (a radiogroup:
  one Tab stop, arrows select). SegmentedControlItem takes a string label, so
  a count joins it through `segmentLabel` in `lib/format.ts` ("Open · 3"); a
  row that may outgrow a phone wraps the switch in `.seg-scroll`, which
  scrolls instead of cutting labels short. Tab strips are `PanelTabs`
  (Astryx TabList with `role="tablist"`): every `Tab` gives `panelId`, its
  count goes in `endContent`, and an arrow key, Home or End selects the tab it
  moves to, which TabList alone leaves to Enter.
- Dialogs go through `components/Dialog.tsx`. The body is `children`, which
  the dialog insets and scrolls (stack its parts in a VStack); the actions are
  `footer`, a quiet line about them is `footerNote`, and `bleed` drops the
  inset for a body that scrolls itself (search palette, file viewer). A form
  that spans body and footer keeps `<form id>` in the body and gives its
  submit Button `type="submit"` and `form={id}`. There is no `.dialog__body`
  or `.dialog__footer` any more.
- Data tables are Astryx Table in children mode (`TableHeader`, `TableBody`,
  `TableRow`, `TableHeaderCell`, `TableCell`). The theme gives every table its
  sunken heading strip, soft row seams and 14px cells, and Table scrolls itself
  sideways with a keyboard-reachable region named by `aria-label`; the page's
  CSS keeps only alignment, widths and sticky columns. A sticky column needs
  `border-collapse: separate`, or it paints over its collapsed seams.
  `.sr-only` text in a body cell needs `position: relative` on the table's
  `.astryx-table-scroll-wrapper`: Astryx leaves it unpositioned, so the hidden
  text escapes the scroller and widens the whole page.
  `TableHeaderCell` passes `colSpan`, `rowSpan` and `title` to its `<th>` but
  its types omit them (see `HeadCell` in `pages/Insights.tsx`).
- Every stylesheet is imported globally, so class names share one namespace.
  New page-owned classes must carry the page/feature prefix and keep children
  in that namespace (`.issue-board`, `.issue-board__column`); never introduce a
  generic bare class such as `.board`.
  Shared components may stay unprefixed only with one definition in a shared
  stylesheet. Scope page-specific overrides under `.page--<slug>` or the owning
  component instead of redefining a bare global class.
- Colour is state, not decoration (green running, yellow needs input, lunar
  review, red failed). Follow `DESIGN.md`; do not introduce a new accent.
- UI text in an extracted page comes from `web/src/i18n/messages/en.json`
  through `t()` (a string) or `tRich()` (React content), never a literal; the
  rules and the worked example (`pages/AcrossProjects.tsx`) are in
  `docs/guides/translations.md`. New pages and components are written that
  way from the start. Write keys out whole, never call `t()` at module load,
  and never assemble a sentence or an English plural in code: one message
  per sentence, ICU `plural`/`select` for the variants.
- Text the server words for a person (a note, a hint, a check, a setup step,
  a status line) is defined once with `i18n.Define` (`internal/i18n`: a
  `server.*` key, its English as ICU MessageFormat, a translator's note) and
  sent as the English field plus a `<field>_msg` sibling (`Message.Say`).
  The panel shows it with `serverText(x_msg, x)`. Keep the English what the
  CLI and agents already read; run `make messages` after changing one, and
  never hand-edit a `server.*` entry of en.json. Raw errors, values and text
  written for an agent stay plain English strings
  (`docs/guides/translations.md` lists what stays English and why).
- Dates, numbers, durations, percentages and costs go through `lib/format.ts`,
  which formats in the format locale (the UI's language in the browser's
  region). No `toLocaleString()` and no `Intl.*Format(undefined, …)`. Costs
  are US dollars whatever the locale (`COST_CURRENCY`).
- Keyboard: preserve `n`, `g`-chords, `/`, `?`, Escape/focus behaviour, and
  visible focus rings. Respect `prefers-reduced-motion`.
- Check 1440×900 and 390×844 with no horizontal overflow.
- Keep `web/src/lib/mock.ts` in sync with new endpoints so mock mode remains a
  usable development path.

## Tests

- Go tests live beside the code; use table tests where the cases are uniform.
- Store tests use `t.TempDir()` and a real SQLite file, never a shared one.
- Orchestrator tests clone an empty migrated schema for each test. The
  template (`internal/store/storetest`) is built under the triggering test's
  deadline, not a fixed timeout, and a failed build is not cached: it fails
  that test only, and the next test builds again. Its bytes are cached on
  disk (`os.UserCacheDir()/delta-agent/storetest/<key>.db`, keyed by
  `store.SchemaDigest` and the SQLite driver version), so later test binaries
  and runs skip the build. Bump `storetest.cacheFormat` if the template ever
  depends on more than the migrations; `DELTA_AGENT_STORETEST_CACHE=off` (or a
  directory) disables (or moves) the cache.
- `internal/store`'s own tests migrate one database per test binary and keep
  its bytes after every schema version. `newTestStore` and `writeTestStore`
  start from the newest; an upgrade test starts from the version before its
  migration (`openSchema`), never by replaying the older migrations. A test
  that checks only the schema a migration adds stops there (`migrateSchema`,
  `migrateTo`); one that reads through the Store API needs every later
  migration, so it calls `Open`. Legacy rows from an early schema (v15 or
  older) go into `TestMigrationLegacyUpgradeChain` as a new subtest: it inserts
  each set at its own version on the way up and pays for the long chain once.
  Shrink a test's limits (such as `maxRevisionBytes`) rather than writing
  megabytes under `-race`.
- `store.Open` has no fixed time limit; `store.OpenContext` bounds the ping and
  migrations by its context (`serve` passes its SIGINT/SIGTERM context). Each
  migration is its own transaction, so a cancelled open resumes next time.
- An orchestrator test that waits for work in another goroutine (a launch, a
  turn settle, retention) bounds the wait with `testWaitBound(t)`, the time
  left before the binary's `-timeout`, as `waitTaskStatus` does. A fixed
  bound of a few seconds fails under `-race` on a loaded machine. Short fixed
  waits remain right for checking that something does not happen.
- `StartTask` can return before the first turn has settled. A test that sends
  its own statuses (`onAgentStatus`) to a plain started task begins with
  `startSettledTask`, or that late settle lands on top of them.
- Shorten production waits instead of sleeping through them. A wait that many
  orchestrator tests meet belongs in `timings` (`o.timing`): `TestMain`
  (`main_test.go`) gives every orchestrator `shortTimings`, the holds and
  polls at a fifth of production's. A test that needs another value sets it on
  `o.timing` before it starts a task, since run goroutines read it, or through
  `withTimings` before `New` when a loop reads it. Do not shorten a bound that
  only ends work that hangs: it fails on a loaded machine.
- `TestMain` there also turns password and key hashing down
  (`userauth.SetTestIterations`, `secretbox.SetTestKDFIterations`): the
  production PBKDF2 cost makes every new user and every lock take a tenth of a
  second, and seconds under `-race`. Tests of other packages call these
  themselves. A hash or locked file records its count, so it keeps opening
  after the restore.
- An orchestrator test that needs a Git repository calls `newGitRepo`, a copy
  of one template, and one that lets Delta Agent choose a model or agent puts
  only fakes on the `PATH` (`setFakeAgentsOnPath`): an installed CLI is
  really started.
- A test that starts a server on a unix socket waits until a dial succeeds,
  not until the socket file exists: `net.Listen` creates the file at bind,
  before listen, and a dial in between is refused. `waitHostAccepting` in
  `internal/termhost` does this, bounded by `testWaitBound(t)`.
- API tests use `testServerWithHerdr`/`fakeHerdr` for lifecycle work; assert
  status codes, error codes and `TaskView` shape.
- Transcript and prompt changes need captured fixtures in `testdata`.
- Add a regression test for every bug you fix, especially races (run
  `-race`).
- Concurrency changes: `make race-changed`, the race detector on the packages
  the branch changed. The full `make race` takes tens of minutes; run it only
  when the human asks or when locking or goroutine ownership changes in a
  package others call concurrently (`store`, `events`, `herdr`, `termhost`).
  Both allow 20 minutes per package; `-p 1` keeps race-instrumented packages
  from starving each other's deadlines.
- Unix-only calls (`syscall.Kill`, `Mkfifo`, signals, PTYs) live in a
  `//go:build unix` file with a `!unix` counterpart, in tests too; run
  `make cross` to vet Windows and macOS.
- Frontend: `npm run typecheck`, `npm run build` (which runs
  `npm run i18n:check`) and a headless check for layout and console errors.
  `npm test` runs `web/scripts/*.test.mjs` on Node's own runner; it covers
  the modules that load outside Vite (`i18n/locale.ts`, `i18n/catalogue.ts`).
  There is no component test runner.
- Lifecycle changes should pass `scripts/smoke.sh claude`. Changes to how the
  brief is delivered or how startup dialogs are read should also pass
  `scripts/smoke.sh claude imports`.

## Documentation

- User-visible behaviour: update `docs/user/`.
- Wire changes: `docs/contracts/api.md`.
- Runtime/package changes: `docs/architecture.md` / `docs/codebase.md`.
- Commands/operations: `docs/development.md`.
- New invariants or traps: this file and, when immediate, `AGENTS.md`.

## Do not

- Do not start or stop the herdr server from application code.
- Do not let the API layer reach into SQLite or herdr.
- Do not auto-complete, auto-accept a learning, or auto-answer a dialog.
- Do not build shell strings from user or agent text.
- Do not put a credential value in argv, a log line, an event payload or a
  JSON response; hand it to an agent through an owner-only file, the
  workspace environment or the task-scoped secret read.
- Do not add SSE replay or expect frames to carry state; their ids/seq route
  targeted refetches (and page a task's conversation).
- Do not add unbounded parallel herdr calls (cap is 8 control connections).
- Do not commit `bin/`, `web/node_modules`, `web/dist` or generated
  `internal/api/dist` assets.
- Do not edit a released migration or silently change an API error code.

## Gotchas

- Private thread rows (`privateTables` in `store/thread.go`) are written
  only through `withSecureDelete` (`changeThread` does) and deleted only
  through `erase` (`writeThread(ctx, s.erase, …)` for a change inside a
  thread); a new private table joins `privateTables`. One plain write can
  leave copies of its text on free pages that no later erasure reaches.
- `review` is not done. A task can sit in `review` indefinitely by design.
- `waiting` is not done either, and not `Active()`: it holds no queue slot,
  but schedules, triggers and stats treat it as active. Background jobs are
  live state from the transcript, never stored; a job older than the run's
  start belongs to a dead process and is dropped.
- Open subtasks are read from the store, so count them before taking `o.mu`
  (`transitionIf` passes the answer into `settledStatusLocked`), never under
  it. A follow-up is not a subtask and never holds its parent.
- An agent status that was read and is applied later (a live event, a replay,
  a turn's settle) transitions only if the run's `statusSeq` is still the one
  it was read at. A refused one is dropped or read again, never forced.
- Stop during `starting` must cancel the start; a late failure must not replace
  `stopped`.
- A resumed run keeps its original model/session; only a fallback starts fresh.
- The conversation shows only the agent's native log, never terminal output.
- A dialog whose highlight cannot be read is never answered with a blind Enter.
- A question herdr reports `idle` (Claude's "Allow external CLAUDE.md file
  imports?", and its questions with checkboxes) parks the task like a `blocked`
  one; typing the brief into the first would answer "No".
- A task never goes to `review` while its agent has a question open.
- A question Codex asks in passing (`request_user_input_async`) is no
  `needs_input`: Codex works on without an answer. It shows in the conversation
  and above the composer until the person writes or skips it.
- Context is capped at 16 KiB (`fitTaskContext`): Delta Agent's sections are
  left out whole before the agent's skills are cut, memories last; every trim
  is UTF-8-safe and marked on the last line.
- Artifacts are capped at 1.5 MiB (HTML) or 10 MiB (image) and 3 per reply;
  reuse a key/id to revise. An image artifact is always a file; only Codex
  generates images.
- Artifact history is append-only. Change a body only through
  `store.UpdateArtifact`, which keeps the replaced version in the same
  transaction; stamp the new version's author with `stampArtifactVersion`
  (user, or agent with task and run). Restore makes a new version; never
  rewrite or delete a revision except through the per-artifact cap (50
  versions, 32 MiB). Diffs go through `internal/textdiff` with its limits and
  are shown as escaped text; an old version renders only in the sandboxed
  viewer.
- Images are capped at 10 MiB and 8 per brief or message. Trust the sniffed
  type, never the claimed one, and serve them with `nosniff` and a sandbox CSP.
- `.delta-agent-artifacts/` contains its own `.gitignore` (`*`); never commit it.
- Write files into a task's working directory only through `artifacts.WriteIn`
  or `artifacts.WriteBelow`, which keep to it.
- A shared-checkout diff includes other tasks' and the human's edits since the
  snapshot; `touched` marks only files the task's file tools edited (shell
  commands are not attributed). Snapshot trees are unreferenced, so `git gc`
  can prune old ones; the diff then returns `404`.
- Review comments live in the browser (`localStorage`, `platform.review.v1.<task>`)
  until sent; they are not server data and are not in backups.
- A check is a command the server runs as the operator, or in a container like
  the task's with `[container]` on. Defining one
  (`POST/PATCH/DELETE /api/checks`) is a human gate in the automation skill.
  Kill the whole process group, not just `sh`: `make` and `go test` leave
  children that otherwise outlive a timeout. A check container must be removed
  by name: killing the engine's client leaves the container running. Never
  fall back to the host when a check's container cannot start.
- Never start git on a checkout with `exec.Command`: `gitguard.Command` builds
  the command, and `gitguard.PrepareCLI` prepares gh, glab and az. Add
  variables with `append(cmd.Environ(), …)`; `os.Environ()` would drop the
  ones that name the repository. It refuses a command that writes
  configuration in a folder an isolated agent has: the change would be lost.
  There git, and a hook or filter it starts, can write only in the repository,
  the checkout and `TMPDIR`. A command that writes elsewhere needs its folder in
  `namedFolders` (`gitguard/limits.go`); a test whose planted program leaves a
  mark needs `confine.AllowForTest`, or "nothing ran" proves nothing. A
  test that puts a fake `git` on PATH must not
  count arguments: options go before and after the subcommand.
- Start gh, glab, az and any git that can reach a host through `childproc`
  (`Run`, or `Bound` and `Settle`). Killing only git leaves its credential
  helper holding the output pipe, and `cmd.Wait` then never returns, whatever
  the context says. An Agent turn that is over waits for the call it is in for
  `turnCallGrace` only. A change that has begun (`carryOut`) is not cut off: it
  goes on after the turn has settled and records itself on its card, and
  `Close` waits for it within `ShutdownGrace`.
- A container's run gateway (`internal/egress`) is the only way a container
  on the `allowlist` network reaches anything, and the API way in on `full`.
  Keep it fail-closed: the proxy decides on the name, resolves it itself and
  dials only a vetted address (never loopback, link-local, multicast or an
  own interface address); `ContainerHandler` passes nothing but a live run
  token of its task. Mount the gateway's folder, never the socket file: a
  restarted server replaces the socket, and a mount of the old inode would
  stay dead. A socket path must fit 103 bytes (`egress.SocketPathOK`). On
  the relay transport (an engine in a VM) the gateway listens on
  `127.0.0.1` only (`egress.ListenTCP` refuses anything else) and the task's
  container still gets no network on `allowlist`: only Delta Agent's relay
  container reaches this machine. Never open Delta Agent's main listener to
  containers; a container on `full` that would reach it while it takes no
  token is refused (`refuseOpenListener`), keep that check in every path
  that starts one. A runner's gateway (`internal/runner/container.go`)
  follows the same rules on its machine, with the policy's
  `OpenListener` standing for the server's token; a relay container's
  name starts `platform-gw-`, which no sweep may take for a run's
  container.
- Built-in skills are seeded per project; bumping `builtinSkillVersion`
  refreshes untouched rows but preserves edits and archives.
- Project deletion is refused while tasks exist; empty projects cascade their
  archived named-agent rows and artifacts.
- Retention keeps artifacts that outlive their task, and their history.
- Sign-in is limited (five failed passwords per username and ten different
  wrong operator tokens per client address in 15 minutes, ten
  passkey and single sign-on starts a minute per client address); other routes
  have no general rate limiting. Agents receive a run token of their own as
  `DELTA_AGENT_TOKEN`; never add an endpoint that would
  be unsafe for an agent to call without adding it to `humanGateRoutes` in
  `internal/api/caller.go` and to the automation skill's human gates.
- Remote herdr is experimental; transcript discovery still happens locally.
- Fast turns can outrun herdr status sampling (`agent_prompt_stalled`); the
  prompt is delivered and treated as unconfirmed, never blindly resent. When
  the agent is still idle afterwards (an Enter swallowed while it redrew),
  one Enter is pressed; the text is never retyped. A fresh Claude reads idle
  before its UI exists while its SessionStart hooks run, so an unsent initial
  prompt is watched for up to 90 s and sent once the screen shows it. A Codex
  prompt answered as delivered while its text still sits in Codex's input box
  is recovered the same way. The one exception to "never retyped": a Codex
  brief typed into Codex's folder-trust question (the built-in host reads a
  fresh Codex idle before the question is drawn) that is gone once the
  question is answered, with Codex idle at an empty input box for 3 s and no
  session log holding it, is typed once more (`prompt.retyped`). See
  `docs/notes/herdr.md`.
- Connection and secret values are write-only: never return, log, export or
  put one on the timeline or in argv. They are sealed with
  `<state dir>/secrets.key`; losing that file makes them unreadable. A
  locked key file also holds the admins' key slots: rewrite it only through
  `secretbox` (its writes check the file did not change underneath), and a
  new path that changes an admin's password, passkeys, role or state must
  keep the slots in step (`syncKeySlot`, or `dropKeySlot` in
  `cmd/delta-agent/users.go`). A passkey's PRF output opens the key: treat it
  like a password, never log or store it.
  With user accounts and no `token_sha256` the key file is locked with
  admins' slots alone: nothing else opens it, so never drop its
  last slot or its last way in (`LastKeySlot`; `secretbox.DropSlots` keeps
  the last one), and a path that sets an admin's password calls
  `syncKeySlot`, which also locks a plain key there.
- A personal secret is never returned by the project or shared lookups, and
  a new path that reads secrets for a task resolves its owner with
  `taskOwner`; anything acting for nobody (the tracker sync, a schedule)
  passes no owner.
- `Delta Agent artifacts` is injected into every task; archiving it opts out.
  Artifact HTML is untrusted and always rendered sandboxed.
- Do not kill or restart herdr as part of app lifecycle; agents live there.
  The same goes for the built-in terminal host: `delta-agent host stop` ends
  every agent in it, and the server's own replacement (`replaceStaleHost`)
  must never act on a host with a workspace: keep that check in the host,
  under its lock. A running host keeps the code it started with, so stop
  it (no live tasks) to try a changed `internal/termhost` or `internal/vt`.
- `scripts/*.sh --build` is the full `make build` (SPA + embed + binary);
  `--build-go` is the backend-only fast loop and leaves the embedded SPA
  stale. The scripts warn, and `server.sh status` reports it, but a stale
  bundle still serves the current version string — never trust the version
  alone after changing `web/src`.
