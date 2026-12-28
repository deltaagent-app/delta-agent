-- The Work projects linked to a person's agent in Agent mode: several, one
-- or none, and its owner can change them. No link means no access to any
-- project; the built-in Agent has no row here and is not limited.
--
-- project_id is no foreign key on purpose: the link of a deleted project
-- stays, matches nothing and shows as deleted until the owner removes it.
-- Nothing may read an agent without links as one that reaches everything.
CREATE TABLE thread_agent_project (
    agent_id TEXT NOT NULL REFERENCES thread_agent(id) ON DELETE CASCADE,
    project_id TEXT NOT NULL CHECK (project_id <> ''),
    PRIMARY KEY (agent_id, project_id)
);

-- A bound agent keeps its project as its one link, also when that project no
-- longer exists. thread_agent.project_id is not read or written from here on.
INSERT INTO thread_agent_project(agent_id, project_id)
SELECT id, project_id FROM thread_agent WHERE project_id IS NOT NULL;

-- Agents that reached every project until now and reach none from here on.
-- Their owner sees a notice until they dismiss it or link a project. Only
-- this migration adds rows. It is a table, not a column of thread_agent,
-- because setting a column would rewrite rows that hold private text without
-- secure_delete.
CREATE TABLE thread_agent_notice (
    agent_id TEXT PRIMARY KEY NOT NULL REFERENCES thread_agent(id) ON DELETE CASCADE
);
INSERT INTO thread_agent_notice(agent_id)
SELECT id FROM thread_agent WHERE project_id IS NULL;
