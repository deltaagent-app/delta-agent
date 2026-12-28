-- Limit-aware queue.
--
-- queue_hold is set while the scheduler holds a queued task because the plan
-- usage of the account it would run on is exhausted. It is JSON
-- ({reason, kind, account, resets_at, since}) and NULL when the task is not
-- held. The store clears it whenever the task leaves queued, so a hold never
-- outlives the queue.
--
-- account_failover opts a queued Claude task into starting on another Claude
-- account with headroom when its own account is exhausted. It never switches
-- the agent kind.

ALTER TABLE task ADD COLUMN queue_hold TEXT;
ALTER TABLE task ADD COLUMN account_failover INTEGER NOT NULL DEFAULT 0;
