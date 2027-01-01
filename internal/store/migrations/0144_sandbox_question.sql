-- What a sandboxed run asks a person for before something leaves the sandbox
-- (model.SandboxQuestion): a host that nobody listed, or a push. An allowed
-- host stays open for its run, so these rows are also what a run's gateway is
-- opened with again after a restart. told_at is set once the agent has heard
-- the answer.
CREATE TABLE sandbox_question (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL DEFAULT '',
    task_id     TEXT NOT NULL,
    run_id      TEXT NOT NULL,
    kind        TEXT NOT NULL,
    host        TEXT NOT NULL DEFAULT '',
    port        INTEGER NOT NULL DEFAULT 0,
    private     INTEGER NOT NULL DEFAULT 0,
    own_machine INTEGER NOT NULL DEFAULT 0,
    address     TEXT NOT NULL DEFAULT '',
    branch      TEXT NOT NULL DEFAULT '',
    commit_id   TEXT NOT NULL DEFAULT '',
    commits     INTEGER NOT NULL DEFAULT 0,
    reason      TEXT NOT NULL DEFAULT '',
    doing       TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL,
    scope       TEXT NOT NULL DEFAULT '',
    decided_by  TEXT NOT NULL DEFAULT '',
    outcome     TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    decided_at  INTEGER,
    told_at     INTEGER
);
CREATE INDEX sandbox_question_task ON sandbox_question (task_id, status);
CREATE INDEX sandbox_question_run ON sandbox_question (run_id, kind, host, port);
CREATE INDEX sandbox_question_project ON sandbox_question (project_id);

-- A consent for a secret given while the agent was busy is told to it later
-- too. What was decided before this counts as told.
ALTER TABLE secret_request ADD COLUMN told_at INTEGER;
UPDATE secret_request SET told_at = decided_at WHERE decided_at IS NOT NULL;
