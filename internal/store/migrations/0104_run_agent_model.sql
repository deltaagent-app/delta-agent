-- The model a run was started with.
--
-- Additive, in-place upgrade. A task's agent_model may now be a model family
-- ("claude-opus,newest") instead of one version. The family stays on the
-- task; a start turns it into a version. agent_model is that exact id, or the
-- task's own model when it names one, and agent_model_choice the family it
-- came from. Both are empty on earlier runs: which model they ran is in the
-- model column, as their agent reported it.
ALTER TABLE run ADD COLUMN agent_model TEXT NOT NULL DEFAULT '';
ALTER TABLE run ADD COLUMN agent_model_choice TEXT NOT NULL DEFAULT '';
