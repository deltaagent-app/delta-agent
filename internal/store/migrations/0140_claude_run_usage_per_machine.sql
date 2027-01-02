-- Claude Code reports plan usage for every sign-in now, not only for a held
-- token, so a reading belongs to a machine and the sign-in it was made with:
-- a runner's ~/.claude may be another account than the server's, and a config
-- directory can be signed in to another account later. runner_id is '' for
-- this machine, and for a held token, which is the same account everywhere.
-- sign_in is 'token' for a held OAuth token, else a hash of the account the
-- config directory recorded. The primary key changes, so the table is rebuilt;
-- every reading so far came from a held token.
CREATE TABLE claude_run_usage_new (
    runner_id TEXT NOT NULL,
    account TEXT NOT NULL,
    sign_in TEXT NOT NULL,
    run_started_at INTEGER NOT NULL,
    read_at INTEGER NOT NULL,
    windows_json TEXT NOT NULL,
    PRIMARY KEY (runner_id, account, sign_in)
);

INSERT INTO claude_run_usage_new (runner_id, account, sign_in, run_started_at, read_at, windows_json)
  SELECT '', account, 'token', run_started_at, read_at, windows_json FROM claude_run_usage;

DROP TABLE claude_run_usage;
ALTER TABLE claude_run_usage_new RENAME TO claude_run_usage;
