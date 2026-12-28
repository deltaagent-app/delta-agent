-- Sign-ins Platform holds for agent accounts.
--
-- Additive, in-place upgrade: one new table.
--
--   * agent_login holds the credential one agent account signs in with,
--     so a run is signed in the same way whether it runs on the host
--     (herdr or the built-in terminal host), in a container or as the
--     agent user. Keyed like agent_billing: agent_kind is the agent
--     (claude), account is 'default' or a claude_account id for Claude,
--     and '' for the agents that have one account.
--   * method says what the credential is: 'oauth_token' (Claude Code's
--     long-lived token from `claude setup-token`) or 'api_key'.
--   * secret is sealed with the secrets key, like secret.value. It is
--     handed to a run by name in its environment, never in argv, and never
--     returned, logged or put on the timeline.
--
-- An account with no row signs in as before: the operator's own sign-in on
-- the host, the container home's in a container, the agent user's own.

CREATE TABLE IF NOT EXISTS agent_login (
  agent_kind TEXT NOT NULL,
  account    TEXT NOT NULL DEFAULT '',
  method     TEXT NOT NULL,
  secret     TEXT NOT NULL,             -- sealed
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (agent_kind, account)
);
