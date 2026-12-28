-- A person's own groups for their agents in Agent mode. The groups per Work
-- project are not stored: the list derives them from thread_agent_project.
--
-- owner_user_id is NULL for the operator without user accounts, like
-- thread_agent.owner_user_id. Both tables are private (privateTables): a
-- group goes with its owner's account, a membership also with its agent.
CREATE TABLE thread_agent_group (
    id TEXT PRIMARY KEY NOT NULL,
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    position INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX thread_agent_group_list ON thread_agent_group(owner_user_id, position);

-- An agent can be in any number of groups. The store checks that group and
-- agent have the same owner.
CREATE TABLE thread_agent_group_member (
    group_id TEXT NOT NULL REFERENCES thread_agent_group(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES thread_agent(id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, agent_id)
);
CREATE INDEX thread_agent_group_member_agent ON thread_agent_group_member(agent_id);
