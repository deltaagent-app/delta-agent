-- How much an agent of Agent mode may do by itself for one person, whether
-- they paused it, and what they put back.
--
-- A row belongs to a person and an agent, as agent_note does: a NULL owner is
-- the operator token and a NULL agent the built-in Agent. Everyone who uses a
-- shared agent has limits of their own, which its owner never learns of. No
-- row, or NULL in a column, is the default of the agent's level
-- (model.DefaultAgentLimits). A row goes with the agent and with the account.
--
-- paused_at is when the person paused the agent; NULL is not paused.
CREATE TABLE agent_limit (
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    agent_id TEXT REFERENCES thread_agent(id) ON DELETE CASCADE,
    tasks_before_asking INTEGER CHECK (tasks_before_asking BETWEEN 0 AND 50),
    tasks_per_day INTEGER CHECK (tasks_per_day BETWEEN 0 AND 500),
    spend_per_day_cents INTEGER CHECK (spend_per_day_cents >= 0),
    turns_per_day INTEGER CHECK (turns_per_day BETWEEN 0 AND 500),
    kept_free_percent INTEGER CHECK (kept_free_percent BETWEEN 0 AND 90),
    paused_at INTEGER,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX agent_limit_person ON agent_limit(coalesce(owner_user_id, ''), coalesce(agent_id, ''));

-- tasks_before_asking of migration 0113 moves here, and its three columns are
-- retired: nothing reads or writes them any more. They held one number for
-- every level and had no effect on Autopilot, so only one that somebody chose
-- and that had an effect is kept.
INSERT INTO agent_limit(owner_user_id, agent_id, tasks_before_asking, updated_at)
SELECT owner_user_id, id, tasks_before_asking, updated_at FROM thread_agent
WHERE tasks_before_asking <> 3 AND autonomy <> 'autopilot';
INSERT INTO agent_limit(owner_user_id, agent_id, tasks_before_asking, updated_at)
SELECT owner_user_id, NULL, tasks_before_asking, updated_at FROM agent_builtin
WHERE tasks_before_asking <> 3 AND autonomy <> 'autopilot';
INSERT INTO agent_limit(owner_user_id, agent_id, tasks_before_asking, updated_at)
SELECT user_id, agent_id, tasks_before_asking, updated_at FROM thread_agent_choice
WHERE tasks_before_asking IS NOT NULL AND autonomy IS NOT 'autopilot';

-- at_limit is the limit a start had reached when it was put to the person,
-- also when it waits for another reason (approval); '' for none.
ALTER TABLE agent_action ADD COLUMN at_limit TEXT NOT NULL DEFAULT '';
-- event_id is the event on the issue's timeline that holds what the change
-- replaced: what undoing it puts back. NULL where nothing recorded that. No
-- foreign key on purpose, and no copy here of what the event says.
ALTER TABLE agent_action ADD COLUMN event_id INTEGER;
-- undone_at is when the person put it back.
ALTER TABLE agent_action ADD COLUMN undone_at INTEGER;
