-- Remember the template a task was created from.
--
-- A queued edit that changes agent_kind re-resolves model, effort, Claude
-- account and account failover with the same precedence as task creation. The
-- template id is needed for that later lookup; existing tasks keep an empty id
-- and continue to resolve from their profile or same-kind parent. Additive and
-- safe on an existing database.

ALTER TABLE task ADD COLUMN template_id TEXT;
