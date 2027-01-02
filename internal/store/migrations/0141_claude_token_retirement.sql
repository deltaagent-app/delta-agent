-- The end of stored tokens from `claude setup-token`.
--
-- Additive, in-place upgrade. Delta Agent no longer takes such a token and
-- deletes the ones it still holds. retires_at is when it deletes an account's
-- token (Unix milliseconds); removed_at is set once it did, so the account can
-- say why its runs need another sign-in. The server fills the table at boot for
-- the tokens it finds (RetireClaudeTokens).
CREATE TABLE claude_token_retirement (
  account    TEXT PRIMARY KEY,
  retires_at INTEGER NOT NULL,
  removed_at INTEGER
);

-- Whether a runner is a machine of the person whose Claude account is stored
-- here. Only such a runner gets a stored token; 0 is no, also for the runners
-- registered before this.
ALTER TABLE runner ADD COLUMN own_machine INTEGER NOT NULL DEFAULT 0;
