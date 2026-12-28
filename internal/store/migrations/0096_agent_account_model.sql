-- Each agent account's default model and effort.
--
-- Additive, in-place upgrade: two columns on agent_account_default. Both
-- belong to the row's default_agent_kind, because a model id means something
-- to one platform only. Empty means no default: the agent CLI's own applies,
-- as before.

ALTER TABLE agent_account_default ADD COLUMN default_model TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_account_default ADD COLUMN default_effort TEXT NOT NULL DEFAULT '';
