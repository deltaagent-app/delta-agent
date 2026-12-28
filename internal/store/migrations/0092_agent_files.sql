-- A private CSV or plain-text file attached to an Agent thread (at most
-- 1 MiB, analysed once on upload into profile_json). It belongs to the
-- thread's owner through the thread: deleting the thread, or the owner's
-- account, deletes it. Only that thread's turns read the content, as data
-- in the model's input; it never reaches a project, task, artifact, search
-- index or log. Backups copy the database, so they keep these files until
-- they rotate.
CREATE TABLE agent_file (
    id TEXT PRIMARY KEY NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('csv', 'text')),
    size INTEGER NOT NULL,
    content TEXT NOT NULL,
    profile_json TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (thread_id, name)
);
