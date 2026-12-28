-- Several Claude accounts may share one config directory. With a stored
-- sign-in now authoritative for runs and plan usage, one directory without
-- its own sign-in can serve Default and added accounts alike. Drop the UNIQUE
-- constraint on config_dir by rebuilding the table; existing rows are kept.
CREATE TABLE claude_account_new (
  id         TEXT PRIMARY KEY,
  label      TEXT NOT NULL,
  config_dir TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

INSERT INTO claude_account_new (id, label, config_dir, created_at)
  SELECT id, label, config_dir, created_at FROM claude_account;

DROP TABLE claude_account;
ALTER TABLE claude_account_new RENAME TO claude_account;

CREATE INDEX IF NOT EXISTS idx_claude_account_created
  ON claude_account(created_at, label);
