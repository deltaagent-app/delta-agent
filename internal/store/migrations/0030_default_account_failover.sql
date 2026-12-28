-- Account failover as a template or profile default.
--
-- account_failover (0022) lets the queue start a queued Claude task on another
-- Claude account with usage left. Until now only the task row carried it, so
-- it had to be chosen at creation. A template or profile may now opt the
-- tasks it creates in; schedules and triggers inherit it through the template
-- or profile they name. Like agent_model it is a default for one agent: it is
-- only stored together with agent_kind 'claude'. 0 keeps existing rows off.
-- Additive and safe on an existing database.

ALTER TABLE template ADD COLUMN account_failover INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_profile ADD COLUMN account_failover INTEGER NOT NULL DEFAULT 0;
