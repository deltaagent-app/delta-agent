-- A recurring question its owner puts to one of their private Agent
-- threads. Like the thread's messages it belongs to the owner through the
-- thread: deleting the thread or the account deletes it. It has no
-- project, creates no task and never reaches the shared timeline, search or
-- a log; its Work sources are the thread's, re-checked at every run.
--
-- output is reply (an ordinary turn) or report (a revision of report_id,
-- the schedule's own report). failures counts the runs that failed in a
-- row: the store switches enabled off at the limit. next_run_at is the due
-- occurrence, moved in the transaction that starts or skips it.
CREATE TABLE agent_schedule (
    id TEXT PRIMARY KEY NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    question TEXT NOT NULL,
    output TEXT NOT NULL CHECK (output IN ('reply', 'report')),
    weekdays_json TEXT NOT NULL,
    times_json TEXT NOT NULL,
    timezone TEXT NOT NULL,
    missed_run TEXT NOT NULL CHECK (missed_run IN ('skip', 'run_once')),
    enabled INTEGER NOT NULL DEFAULT 1,
    notify INTEGER NOT NULL DEFAULT 1,
    notify_text INTEGER NOT NULL DEFAULT 0,
    failures INTEGER NOT NULL DEFAULT 0,
    report_id TEXT NOT NULL DEFAULT '',
    next_run_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX agent_schedule_thread ON agent_schedule(thread_id, created_at);
CREATE INDEX agent_schedule_due ON agent_schedule(next_run_at) WHERE enabled = 1;

-- What makes a turn a scheduled one, beside its opener in agent_message. It
-- outlives its schedule: the thread still says where the turn came from.
-- due_at is 0 for a run the person started by hand. missed counts the
-- occurrences it stands for beside its own. announced is set once its
-- notification was handed over, so a restart neither loses nor repeats it.
CREATE TABLE agent_turn_schedule (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    schedule_id TEXT NOT NULL,
    due_at INTEGER NOT NULL DEFAULT 0,
    missed INTEGER NOT NULL DEFAULT 0,
    report_id TEXT NOT NULL DEFAULT '',
    revision INTEGER NOT NULL DEFAULT 0,
    announced INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (thread_id, turn)
);
CREATE INDEX agent_turn_schedule_runs ON agent_turn_schedule(schedule_id, turn);
CREATE INDEX agent_turn_schedule_open ON agent_turn_schedule(thread_id, turn) WHERE announced = 0;

-- The new notification event joins every push device and every person's
-- open-tab alerts that include review, as bake_off_ready did (0072).
-- Webhook destinations keep the list their owner wrote.
UPDATE push_device
SET events = json_insert(events, '$[#]', 'agent_schedule')
WHERE EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(push_device.events) THEN push_device.events ELSE '[]' END)
    WHERE value = 'review')
  AND NOT EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(push_device.events) THEN push_device.events ELSE '[]' END)
    WHERE value = 'agent_schedule');

UPDATE notify_pref
SET events = json_insert(events, '$[#]', 'agent_schedule')
WHERE EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(notify_pref.events) THEN notify_pref.events ELSE '[]' END)
    WHERE value = 'review')
  AND NOT EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(notify_pref.events) THEN notify_pref.events ELSE '[]' END)
    WHERE value = 'agent_schedule');
