-- Each agent account's default agent platform.
--
-- Additive, in-place upgrade: one new table.
--
--   * agent_account_default holds the default agent platform a person chose
--     for one agent account. Accounts are keyed like agent_billing:
--     agent_kind is the account's kind (claude, codex, opencode, agy or a
--     custom agent), and account is 'default' or a claude_account id for
--     Claude, a provider id (mistral, google) for OpenCode's provider plans,
--     and '' for the accounts that have one. default_agent_kind is one of the
--     platforms that account can run on.
--   * An account with no row has no explicit default; the orchestrator uses
--     the first platform the account can run on that is enabled. A stored
--     default that is no longer enabled is ignored the same way, and a row
--     for a removed Claude account is deleted with the account.

CREATE TABLE IF NOT EXISTS agent_account_default (
  agent_kind         TEXT NOT NULL,
  account            TEXT NOT NULL DEFAULT '',
  default_agent_kind TEXT NOT NULL,
  updated_at         INTEGER NOT NULL,
  PRIMARY KEY (agent_kind, account)
);
