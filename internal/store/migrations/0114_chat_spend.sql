-- What Agent chat spent, for the spend limits.
--
-- Additive. Each turn, report job and scheduled run that reported a cost
-- leaves one row when it ends, unless a subscription paid for it. started_at
-- decides the day and month it counts in, as a run's start does. account is
-- the agent account that paid ('default' or a claude_account id for Claude);
-- billing is the mode it was billed under, NULL while the account has none: the
-- row then follows the account's current mode, as run.billing does. automated
-- marks a run a schedule started by itself.
--
-- The rows name no owner, thread, title or text, and refer to none, on
-- purpose: deleting a private thread must not lower what was spent, and what
-- is left of it must say nothing about it. They are dropped once no limit
-- can count them any more. Chats from before this migration are not counted.
CREATE TABLE IF NOT EXISTS chat_spend (
  id         INTEGER PRIMARY KEY,
  started_at INTEGER NOT NULL,
  agent_kind TEXT NOT NULL,
  account    TEXT NOT NULL,
  billing    TEXT,
  cost_usd   REAL NOT NULL,
  automated  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_chat_spend_started ON chat_spend(started_at);
