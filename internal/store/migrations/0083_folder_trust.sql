-- Remembered folder-trust approvals per project, agent CLI and repository path.
--
-- Additive, in-place upgrade. When a human approves an agent's folder-trust
-- dialog (currently Antigravity CLI's) through Platform for a task belonging
-- to a project, Platform remembers trust for that project, agent kind and
-- repository path so later tasks running in fresh worktrees of the same
-- repository do not prompt again. Unfiled tasks (no project_id) never share
-- trust.
--
-- No foreign key, like dialog_rule: deleting a project deletes its rows.

CREATE TABLE IF NOT EXISTS folder_trust (
  project_id  TEXT NOT NULL,
  agent_kind  TEXT NOT NULL,
  repo_path   TEXT NOT NULL,
  granted_at  INTEGER NOT NULL,
  PRIMARY KEY (project_id, agent_kind, repo_path)
);
