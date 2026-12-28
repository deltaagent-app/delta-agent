-- Auto-answer rules for agent approval dialogs.
--
-- Additive, in-place upgrade. A dialog rule answers a permission dialog of a
-- project's tasks without a person: Platform reads the dialog's request (a
-- shell command, or edits to files) off the screen, and when an enabled rule
-- of the task's project matches all of it, picks the dialog's allow-once
-- option and records the answer as the rule's on the timeline.
--
--   * kind is command or edit. match is exact or prefix for a command rule
--     (prefix allows arguments without shell operators after the pattern),
--     path for an edit rule (pattern is a glob relative to the task's
--     working directory).
--   * uses and last_used_at count the dialogs a rule answered.
--   * Only the human creates, changes or deletes rules: the API refuses an
--     agent's run token on every write.
--
-- No foreign key, like project_check: a project's rules are deleted with it.

CREATE TABLE IF NOT EXISTS dialog_rule (
  id           TEXT PRIMARY KEY,
  project_id   TEXT NOT NULL,
  kind         TEXT NOT NULL,
  match        TEXT NOT NULL,
  pattern      TEXT NOT NULL,
  note         TEXT NOT NULL DEFAULT '',
  enabled      INTEGER NOT NULL DEFAULT 1,
  uses         INTEGER NOT NULL DEFAULT 0,
  last_used_at INTEGER,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_dialog_rule_project ON dialog_rule(project_id, created_at);
