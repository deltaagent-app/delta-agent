-- Which account, model and effort Agent chat runs on, and what a reply ran on.
--
-- Additive, in-place upgrade. A thread has a choice of its own
-- (agent_thread), an agent a default for its threads (thread_agent), and so
-- has the built-in Agent, per person (agent_builtin). chat_kind is the agent
-- kind that writes the replies, for now only 'claude'; '' is no choice: the
-- thread follows its agent, and an agent without one runs on the default
-- Claude account and Claude Code's own default model, as every turn did
-- before. chat_account is a Claude account ('default' or an id). It is no
-- foreign key on purpose: a removed account has to stay named, so the next
-- turn says so instead of moving to another account. chat_model is an exact
-- id, a family ("claude-opus,newest") or '' for the default, chat_effort a
-- level or ''.
ALTER TABLE agent_thread ADD COLUMN chat_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_thread ADD COLUMN chat_account TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_thread ADD COLUMN chat_model TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_thread ADD COLUMN chat_effort TEXT NOT NULL DEFAULT '';
ALTER TABLE thread_agent ADD COLUMN chat_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE thread_agent ADD COLUMN chat_account TEXT NOT NULL DEFAULT '';
ALTER TABLE thread_agent ADD COLUMN chat_model TEXT NOT NULL DEFAULT '';
ALTER TABLE thread_agent ADD COLUMN chat_effort TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_builtin ADD COLUMN chat_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_builtin ADD COLUMN chat_account TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_builtin ADD COLUMN chat_model TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_builtin ADD COLUMN chat_effort TEXT NOT NULL DEFAULT '';
-- What a turn, a report job and a report's revision ran on (model.ChatRun):
-- the account with the label it had then, the exact model and the effort,
-- never a credential. On a message it is on the turn's opener, beside its
-- usage. NULL on earlier rows, whose account and model are not guessed.
ALTER TABLE agent_message ADD COLUMN run_json TEXT;
ALTER TABLE agent_report ADD COLUMN job_run_json TEXT;
ALTER TABLE agent_report_revision ADD COLUMN run_json TEXT;
