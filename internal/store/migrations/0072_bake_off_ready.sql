-- A bake-off that is ready to compare.
--
-- Additive, in-place upgrade: one column, one index, and the new notification
-- event for whoever already hears about reviews.
--
--   * bake_off.ready_at is when every contender had first left the active
--     states (queued, starting, running, needs_input, waiting) and the one
--     "ready to compare" notification went out. NULL until then. It is
--     written once: a contender that works again later does not clear it, so
--     a bake-off is announced at most once. Whether it is ready now is
--     always read from its contenders' statuses.
--   * An undecided bake-off whose contenders had all settled before this
--     version counts as announced, so an upgrade does not send a
--     notification about old work. It is still listed as ready to compare.
--   * bake_off_ready joins the events of every push device and every
--     person's open-tab alerts that include review: a stored list names its
--     events, and the person who started a bake-off must hear about it
--     without subscribing again. Webhook destinations keep the list their
--     owner wrote.

ALTER TABLE bake_off ADD COLUMN ready_at INTEGER;

CREATE INDEX IF NOT EXISTS idx_bake_off_open ON bake_off(project_id, created_at) WHERE decision IS NULL;

UPDATE bake_off
SET ready_at = COALESCE((SELECT MAX(task.updated_at) FROM task WHERE task.bake_off_id = bake_off.id), updated_at)
WHERE decision IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM task
    WHERE task.bake_off_id = bake_off.id
      AND task.status IN ('queued', 'starting', 'running', 'needs_input', 'waiting'));

UPDATE push_device
SET events = json_insert(events, '$[#]', 'bake_off_ready')
WHERE EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(push_device.events) THEN push_device.events ELSE '[]' END)
    WHERE value = 'review')
  AND NOT EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(push_device.events) THEN push_device.events ELSE '[]' END)
    WHERE value = 'bake_off_ready');

UPDATE notify_pref
SET events = json_insert(events, '$[#]', 'bake_off_ready')
WHERE EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(notify_pref.events) THEN notify_pref.events ELSE '[]' END)
    WHERE value = 'review')
  AND NOT EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(notify_pref.events) THEN notify_pref.events ELSE '[]' END)
    WHERE value = 'bake_off_ready');
