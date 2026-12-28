-- Agents of Agent mode: a person's own, named, with standing instructions.
-- They are private like the threads they hold, and are not Work's agent
-- profiles.
--
-- project_id is the one Work project the agent is bound to; NULL is a general
-- agent, which works with every project its owner can open. It is no foreign
-- key on purpose: an agent whose project is deleted keeps an ID that matches
-- nothing, so it reaches nothing. It must never turn into a general agent.
CREATE TABLE thread_agent (
    id TEXT PRIMARY KEY NOT NULL,
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    instructions TEXT NOT NULL DEFAULT '',
    project_id TEXT CHECK (project_id <> ''),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX thread_agent_list ON thread_agent(owner_user_id, created_at, id);

-- The agent a thread is with, set when it is created and never changed. NULL
-- is the built-in general Agent. Deleting an agent deletes its threads: they
-- may hold its project's data, and without it nothing would confine them.
ALTER TABLE agent_thread ADD COLUMN agent_id TEXT REFERENCES thread_agent(id) ON DELETE CASCADE;
CREATE INDEX agent_thread_agent ON agent_thread(agent_id);
