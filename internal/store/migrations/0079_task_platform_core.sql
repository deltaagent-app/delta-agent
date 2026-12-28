-- A task's Platform core and its compaction window.
--
-- Additive, in-place upgrade: two new columns with defaults that keep every
-- existing task as it ran before.
--
-- platform_core is the static part of Platform's instructions (the reply-block
-- protocols and the API pointer) rendered once at creation, like context. A
-- task with one keeps only its own text in context; a Claude run gets the
-- core as part of its system prompt, where compaction cannot summarise it
-- away, and other agents get it at the head of the brief. '' : the protocols
-- are in context, as before.
--
-- autocompact_tokens is the task's compaction window: its agent compacts
-- before its context reaches it (Claude --autocompact, Codex
-- model_auto_compact_token_limit, OpenCode the model's limit.input). 0: the
-- run gets [agents] autocompact_tokens as it starts.
ALTER TABLE task ADD COLUMN platform_core TEXT NOT NULL DEFAULT '';
ALTER TABLE task ADD COLUMN autocompact_tokens INTEGER NOT NULL DEFAULT 0;
