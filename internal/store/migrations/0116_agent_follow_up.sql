-- Agent mode hears what became of the tasks it started.
--
-- agent_follow_up holds one row for each time such a task came to rest: it
-- reached review, failed or asked something. event names which one within the
-- task's run, so that finding the same one again, after a restart too, adds
-- nothing. A row is
--
--   pending  until a turn of the thread tells the agent about it. held says
--            what keeps it waiting, '' when that is only a moment;
--   sent     with the turn that did. One that a restart cut off, or a limit
--            refused, makes it pending again; tries counts those turns;
--   dropped  when nobody had to hear it any more.
--
-- task_id, run_id and action_id have no foreign key on purpose, as
-- agent_action has none for its task: the task may be deleted in Work.
CREATE TABLE agent_follow_up (
    task_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    event TEXT NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    action_id TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'sent', 'dropped')),
    held TEXT NOT NULL DEFAULT '',
    turn INTEGER NOT NULL DEFAULT 0,
    tries INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (task_id, run_id, event)
);
CREATE INDEX agent_follow_up_thread ON agent_follow_up(thread_id, turn);
CREATE INDEX agent_follow_up_open ON agent_follow_up(created_at) WHERE state = 'pending';

-- What makes a turn an automatic one, beside its opener in agent_message. The
-- limits count these rows; again is set for a turn that was cut off and is
-- done over, which does not count. announced is set once its notification was
-- handed over, as for agent_turn_schedule.
CREATE TABLE agent_turn_follow_up (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    again INTEGER NOT NULL DEFAULT 0,
    announced INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (thread_id, turn)
);
CREATE INDEX agent_turn_follow_up_open ON agent_turn_follow_up(thread_id, turn) WHERE announced = 0;

-- What came to rest before this migration is no news: without these rows
-- every old review would start a turn. The keys are those of the
-- follow-up loop (followUpEvent).
INSERT OR IGNORE INTO agent_follow_up(task_id, run_id, event, thread_id, action_id, state, created_at, updated_at)
SELECT k.id, coalesce((SELECT r.id FROM run r WHERE r.task_id = k.id ORDER BY r.attempt DESC, r.started_at DESC, r.id DESC LIMIT 1), ''),
    CASE k.status WHEN 'failed' THEN 'failed' ELSE 'review:' || coalesce(
        (SELECT max(e.id) FROM event e WHERE e.task_id = k.id AND e.type = 'task.status'), 0) END,
    c.thread_id, c.id, 'dropped', k.updated_at, k.updated_at
FROM task k JOIN agent_action c ON c.task_id = k.id
WHERE k.status IN ('review', 'failed') AND c.name IN ('start_issue', 'start_task', 'retry_task')
    AND c.state = 'done';

-- The new notification event joins every push device and every person's
-- open-tab alerts that include review, as agent_schedule did (0099).
-- Webhook destinations keep the list their owner wrote.
UPDATE push_device
SET events = json_insert(events, '$[#]', 'agent_waiting')
WHERE EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(push_device.events) THEN push_device.events ELSE '[]' END)
    WHERE value = 'review')
  AND NOT EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(push_device.events) THEN push_device.events ELSE '[]' END)
    WHERE value = 'agent_waiting');

UPDATE notify_pref
SET events = json_insert(events, '$[#]', 'agent_waiting')
WHERE EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(notify_pref.events) THEN notify_pref.events ELSE '[]' END)
    WHERE value = 'review')
  AND NOT EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(notify_pref.events) THEN notify_pref.events ELSE '[]' END)
    WHERE value = 'agent_waiting');
