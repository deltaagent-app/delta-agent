-- How each agent account is billed.
--
-- Additive, in-place upgrade. Platform prices every run at list rates, but
-- work on a subscription (a Claude or ChatGPT plan) costs nothing per token.
-- Spend limits count only the runs of accounts billed by API key.
--
--   * agent_billing holds the billing mode a person chose for one agent
--     account: 'subscription' or 'api_key'. agent_kind is the agent (claude,
--     codex, opencode); account is 'default' or a claude_account id for
--     Claude, and '' for the agents that have one account. An account with
--     no row has no mode yet and counts like an API key, as every run did
--     until now. A row outlives a removed Claude account, so that account's
--     earlier runs keep counting the way they did.
--   * run.billing is the mode the run's account had when the attempt
--     started, so a later change does not rewrite spend already recorded.
--     NULL when the account had no mode yet, and on runs from before this
--     migration: those follow the account's current mode, so choosing one
--     also settles the account's earlier work.

CREATE TABLE IF NOT EXISTS agent_billing (
  agent_kind TEXT NOT NULL,
  account    TEXT NOT NULL DEFAULT '',
  billing    TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (agent_kind, account)
);

ALTER TABLE run ADD COLUMN billing TEXT;
