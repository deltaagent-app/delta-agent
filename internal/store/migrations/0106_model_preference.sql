-- Which subscriptions and models a person prefers and which must not be used.
--
-- One row per person and scope: everywhere (no project_id and no agent_id),
-- one project, or one agent of Agent mode (thread_agent, not Work's agent
-- profiles). owner_user_id NULL is the operator, as for threads: an
-- installation without accounts has only those rows. The settings are
-- personal, so nothing here applies to another member of the project.
--
-- plans_json and families_json are orders, the most preferred first. NULL
-- means this scope sets none and a wider one applies; [] is a choice for no
-- order. The blocked_* lists add up over a person's scopes. A plan is
-- {"kind","account"} as in agent_billing, a family is a key of the model
-- catalogue, a model an exact id without its provider prefix.
--
-- The lists hold names, not keys, on purpose: an entry whose account or
-- family is gone matches nothing and is skipped. So does a row whose project
-- was deleted (project_id is no foreign key for the same reason as in
-- thread_agent_project). A row goes with its person or its agent.
CREATE TABLE model_preference (
    id INTEGER PRIMARY KEY,
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    project_id TEXT CHECK (project_id <> ''),
    agent_id TEXT CHECK (agent_id <> '') REFERENCES thread_agent(id) ON DELETE CASCADE,
    plans_json TEXT,
    families_json TEXT,
    blocked_plans_json TEXT NOT NULL DEFAULT '[]',
    blocked_families_json TEXT NOT NULL DEFAULT '[]',
    blocked_models_json TEXT NOT NULL DEFAULT '[]',
    revision INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK (project_id IS NULL OR agent_id IS NULL)
);
-- NULLs are distinct in a unique index, hence coalesce: the operator has one
-- row per scope too.
CREATE UNIQUE INDEX model_preference_scope
    ON model_preference(coalesce(owner_user_id, ''), coalesce(project_id, ''), coalesce(agent_id, ''));
