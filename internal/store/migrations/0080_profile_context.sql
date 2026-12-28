-- A named agent's default Platform core and compaction window.
--
-- Additive, in-place upgrade: two new columns with defaults that keep every
-- existing profile as it was.
--
-- platform_core opts the profile's new tasks into the Platform core (its
-- reply-block protocols go in the agent's system prompt or at the head of
-- the brief, and the task's context keeps only its own text). 0: the
-- profile leaves the task to its parent's core, else [agents] platform_core.
--
-- autocompact_tokens is the profile's default compaction window (100000 to
-- 300000): its tasks compact before their context reaches it unless the
-- request, parent task or [agents] autocompact_tokens says otherwise. 0:
-- no profile default.
ALTER TABLE agent_profile ADD COLUMN platform_core INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_profile ADD COLUMN autocompact_tokens INTEGER NOT NULL DEFAULT 0;
