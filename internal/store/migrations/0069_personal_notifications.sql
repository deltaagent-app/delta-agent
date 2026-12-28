-- Each person's own notifications.
--
-- Additive, in-place upgrade: one column and two tables. Nothing existing
-- changes meaning: a database upgraded from an older version has no
-- preferences (everyone gets the defaults), no watches, and every push
-- device stays shared, receiving what its routing asks for as before.
--
--   * push_device.user_id is the account that registered the device; ''
--     for a device registered before accounts, or with the operator token.
--     A device with an owner receives only the alerts that reach its owner
--     (their tasks, the tasks they watch, and what their preferences add);
--     a shared one keeps receiving everything its routing asks for.
--     Subscribing the same browser again while signed in as someone else
--     moves the device to them.
--   * notify_pref is one person's notification preferences; a person
--     without a row has the defaults.
--       - tasks is whose task alerts reach them: 'mine' (the tasks they
--         briefed and the ones they watch), 'unowned' (those plus tasks no
--         person briefed: a schedule's, a trigger's, an older task) or
--         'all'.
--       - events is a JSON list of the events they want at all; each push
--         device narrows it further with its own list.
--       - push and desktop switch their push devices and their open
--         Platform tabs' browser alerts on or off.
--       - quiet_hours is their own quiet hours as JSON, or '' to follow the
--         server's.
--   * task_watch is a person watching a task: its needs-input, review and
--     failure alerts reach them as they reach the person who briefed it,
--     and it is in their "waiting on me" list.
--
-- No foreign keys, like the other tables: deleting a user removes their
-- devices, preferences and watches in the store, and deleting a task its
-- watches.

ALTER TABLE push_device ADD COLUMN user_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_push_device_user ON push_device(user_id);

CREATE TABLE IF NOT EXISTS notify_pref (
  user_id     TEXT PRIMARY KEY,
  tasks       TEXT NOT NULL DEFAULT 'unowned',  -- mine|unowned|all
  events      TEXT NOT NULL DEFAULT '[]',
  push        INTEGER NOT NULL DEFAULT 1,
  desktop     INTEGER NOT NULL DEFAULT 1,
  quiet_hours TEXT NOT NULL DEFAULT '',
  updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS task_watch (
  task_id    TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (task_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_task_watch_user ON task_watch(user_id);
