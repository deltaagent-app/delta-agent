-- Sharing an agent of Agent mode with the members of its linked projects.
-- Threads stay private to each person.
--
-- shared is the owner's switch, off for every agent there is; the store turns
-- it off with the last link. instructions_version goes up each time the
-- instructions change, so a choice made for the older text can be told apart.
ALTER TABLE thread_agent ADD COLUMN shared INTEGER NOT NULL DEFAULT 0 CHECK (shared IN (0, 1));
ALTER TABLE thread_agent ADD COLUMN instructions_version INTEGER NOT NULL DEFAULT 1;

-- What another person than the owner has with a shared agent: how far it goes
-- for them (NULL while they chose nothing) and the version of the instructions
-- they last saw when they chose or started a chat. A NULL user_id is the
-- operator token. Private: the owner never learns of a row here.
CREATE TABLE thread_agent_choice (
    agent_id TEXT NOT NULL REFERENCES thread_agent(id) ON DELETE CASCADE,
    user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    autonomy TEXT CHECK (autonomy IN ('ask', 'manage', 'autopilot')),
    instructions_version INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX thread_agent_choice_person ON thread_agent_choice(agent_id, coalesce(user_id, ''));

-- A thread with someone else's agent outlives that agent. Before the agent is
-- deleted the store moves agent_id to former_agent_id: agent_id cascades, and
-- a thread with neither is one of the built-in Agent, which reaches every
-- project its person can open. agent_name is the name the thread's person last
-- used the agent under, '' for a thread with an agent of their own.
ALTER TABLE agent_thread ADD COLUMN former_agent_id TEXT;
ALTER TABLE agent_thread ADD COLUMN agent_name TEXT NOT NULL DEFAULT '';
