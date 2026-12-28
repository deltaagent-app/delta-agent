-- Setting up agents of Agent mode for one project: a person's answers, the
-- agents proposed to them and the change they asked for.
--
-- Additive. One row per person and project. A NULL owner is the operator
-- token. The row is private to the person and goes with their account, with
-- the project, or when they start over. It is erased, not only deleted.
--
-- answers_json holds what they answered, scan whether they let the server
-- read the project's repository, and files_json and listed what it read for
-- the last job. revision counts the proposals, 0 before the first; request is
-- the change that led to the current one. agents_json is that proposal with
-- the person's own edits. Each proposed agent has the id its thread_agent row
-- gets, and made_json names the ones created over all revisions: an id in it
-- is never created again.
--
-- job_state is '' without a job, else pending, failed or cancelled. job_client
-- is the id the browser gave the last job, so a repeated request starts none.
CREATE TABLE thread_agent_setup (
    id TEXT PRIMARY KEY NOT NULL,
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    project_id TEXT NOT NULL CHECK (project_id <> ''),
    answers_json TEXT NOT NULL DEFAULT '{}',
    scan INTEGER NOT NULL DEFAULT 0,
    files_json TEXT NOT NULL DEFAULT '[]',
    listed INTEGER NOT NULL DEFAULT 0,
    revision INTEGER NOT NULL DEFAULT 0,
    request TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    agents_json TEXT NOT NULL DEFAULT '[]',
    made_json TEXT NOT NULL DEFAULT '[]',
    job_id TEXT NOT NULL DEFAULT '',
    job_client TEXT NOT NULL DEFAULT '',
    job_state TEXT NOT NULL DEFAULT '',
    job_request TEXT NOT NULL DEFAULT '',
    job_failure TEXT NOT NULL DEFAULT '',
    job_run_json TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX thread_agent_setup_person ON thread_agent_setup(coalesce(owner_user_id, ''), project_id);
