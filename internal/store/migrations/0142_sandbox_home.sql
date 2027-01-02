-- A project with the sandbox on can bring the instructions and skills of the
-- person Delta Agent runs as into its tasks' homes, read-only. Off until an
-- admin switches it on.
ALTER TABLE project ADD COLUMN sandbox_personal INTEGER NOT NULL DEFAULT 0;

-- A one-time warning of an agent's own that an admin accepted for the whole
-- server, such as Claude Code's about skipping permission checks: who did it
-- and when. Tasks with a home of their own start without that warning.
CREATE TABLE agent_notice (
  id             TEXT PRIMARY KEY,
  accepted_by_id TEXT NOT NULL,
  accepted_by    TEXT NOT NULL,
  accepted_at    INTEGER NOT NULL
);
