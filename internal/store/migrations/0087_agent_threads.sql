-- Private Agent history has no project, task, run or shared search index.
-- A NULL user is the single installation operator, never a wildcard.
CREATE TABLE agent_thread (
    id TEXT PRIMARY KEY NOT NULL,
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    archived INTEGER NOT NULL DEFAULT 0,
    share_memory INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX agent_thread_list ON agent_thread(owner_user_id, archived, updated_at DESC, id);

-- The opening message's sequence identifies a turn. Only that row carries
-- state. The answer, if any, is committed with the transition to completed.
CREATE TABLE agent_message (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL CHECK (seq > 0),
    turn INTEGER NOT NULL,
    role TEXT NOT NULL,
    client_id TEXT,
    content TEXT NOT NULL,
    state TEXT,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (thread_id, seq),
    UNIQUE (thread_id, client_id),
    UNIQUE (thread_id, turn, role),
    CHECK ((role = 'user' AND turn = seq AND client_id IS NOT NULL AND state IS NOT NULL
            AND state IN ('pending', 'completed', 'failed', 'cancelled'))
        OR (role = 'assistant' AND turn < seq AND client_id IS NULL AND state IS NULL))
);
CREATE UNIQUE INDEX agent_pending ON agent_message(thread_id) WHERE state = 'pending';

-- Private timeline. Deleting the thread also erases its metadata.
CREATE TABLE agent_thread_event (
    id INTEGER PRIMARY KEY,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX agent_thread_history ON agent_thread_event(thread_id, id);
