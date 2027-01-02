-- A project can run outside the sandbox as an exception an admin set
-- (model.SandboxException, '' for none). A run keeps the exception it started
-- under, so its task shows it after the project changed.
ALTER TABLE project ADD COLUMN sandbox_exception TEXT NOT NULL DEFAULT '';
ALTER TABLE run ADD COLUMN sandbox_exception TEXT NOT NULL DEFAULT '';

-- Every move of a project into the sandbox, back or outside it
-- (model.SandboxMove): who did it, when, and each value before and after.
-- Going back restores from changes, and its own record names the move it took
-- back in undoes. undone_at says that a later move restored them.
CREATE TABLE sandbox_move (
    id         TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    from_state TEXT NOT NULL,
    to_state   TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    exception  TEXT NOT NULL DEFAULT '',
    changes    TEXT NOT NULL DEFAULT '[]',
    undoes     TEXT NOT NULL DEFAULT '',
    by_id      TEXT NOT NULL DEFAULT '',
    by_name    TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    undone_at  INTEGER
);
CREATE INDEX sandbox_move_project ON sandbox_move (project_id, created_at);
