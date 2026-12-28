-- Per-task model and effort selection.
--
-- agent_model and agent_effort sit next to agent_kind wherever a kind can be
-- chosen. NULL (or '') means "let the agent CLI use its own default", so rows
-- written before this migration keep their behavior. A template, profile or
-- schedule only stores them together with a concrete agent_kind: a model id is
-- meaningless for another agent.

ALTER TABLE task ADD COLUMN agent_model TEXT;
ALTER TABLE task ADD COLUMN agent_effort TEXT;

ALTER TABLE template ADD COLUMN agent_model TEXT;
ALTER TABLE template ADD COLUMN agent_effort TEXT;

ALTER TABLE agent_profile ADD COLUMN agent_model TEXT;
ALTER TABLE agent_profile ADD COLUMN agent_effort TEXT;

ALTER TABLE schedule ADD COLUMN agent_model TEXT;
ALTER TABLE schedule ADD COLUMN agent_effort TEXT;
