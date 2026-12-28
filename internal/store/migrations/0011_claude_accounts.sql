-- Claude Code accounts.
--
-- A task may name the Claude account it runs as. The account is a Claude
-- config directory (CLAUDE_CONFIG_DIR) with its own credentials, settings and
-- project transcripts. agent_config_dir is resolved at task creation and kept
-- on the task so removing an account from the settings list cannot break work
-- that already references it.
--
-- The default account (~/.claude) is synthesised by the server and is not a
-- row here; claude_account stores only the additional accounts a user adds.

ALTER TABLE task ADD COLUMN agent_account TEXT;
ALTER TABLE task ADD COLUMN agent_config_dir TEXT;

CREATE TABLE IF NOT EXISTS claude_account (
  id         TEXT PRIMARY KEY,
  label      TEXT NOT NULL,
  config_dir TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_claude_account_created
  ON claude_account(created_at, label);
