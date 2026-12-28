-- Project insights (GET /api/projects/{id}/insights).
--
-- Waiting on the human is rebuilt from the timeline, and a human's message is
-- the only record of a task leaving review for more work. Finding those
-- messages through idx_message_run_seq reads every message of every run, so
-- this partial index holds just the user messages, keyed like the lookup.
-- Additive and safe on an existing database.

CREATE INDEX IF NOT EXISTS idx_message_user_run ON message(run_id, created_at) WHERE role = 'user';
