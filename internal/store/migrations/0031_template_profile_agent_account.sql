-- Claude account defaults on templates and profiles.
--
-- A template or profile may pin the Claude account its new tasks use. The
-- default is resolved at task creation (explicit > template > profile >
-- same-kind parent) and validated against claude_account; the implicit
-- "default" account is stored as NULL/empty. Like agent_model and
-- account_failover, a non-empty value only belongs with agent_kind 'claude'.
-- Existing rows keep the default account. Additive and safe on an existing
-- database.

ALTER TABLE template ADD COLUMN agent_account TEXT;
ALTER TABLE agent_profile ADD COLUMN agent_account TEXT;
