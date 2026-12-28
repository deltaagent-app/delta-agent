-- Project membership.
--
-- Additive, in-place upgrade: one column and one table. Nothing existing
-- changes meaning: every account upgraded from an older version keeps its
-- role in every project, as before.
--
--   * app_user.all_projects is 1 when the account's role applies in every
--     project (the default, and what every account did before), 0 when it
--     reaches only the projects listed in project_member. An admin always
--     reaches every project, whatever the column says.
--   * project_member grants one account a role in one project: viewer or
--     operator. The account's own role caps it, so an operator account can
--     be a viewer in one project, never the other way round.
--
-- No foreign keys, like the other tables: deleting a project or an account
-- removes its rows here in the store.

ALTER TABLE app_user ADD COLUMN all_projects INTEGER NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS project_member (
  project_id TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  role       TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (project_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_project_member_user ON project_member(user_id);
