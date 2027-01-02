-- What each person has read in the notification tray of the top bar.
--
-- Additive, in-place upgrade: one table. The tray itself is not stored: it
-- lists the tasks and bake-offs that wait for a person right now, so an entry
-- goes by itself once it is dealt with. A row here says up to when a person
-- has read one of them, and news after that makes it unread again.
--
--   * user_id is the account; '' for the single operator.
--   * item is the entry: 'task:<id>' or 'bake_off:<id>'.
--   * read_at is the time of the news that was read (unix ms), not when it was.
--
-- No foreign keys, like the other tables: deleting a user, a task or a
-- bake-off removes its rows in the store.

CREATE TABLE IF NOT EXISTS notification_read (
  user_id TEXT NOT NULL,
  item    TEXT NOT NULL,
  read_at INTEGER NOT NULL,
  PRIMARY KEY (user_id, item)
);

CREATE INDEX IF NOT EXISTS idx_notification_read_item ON notification_read(item);
