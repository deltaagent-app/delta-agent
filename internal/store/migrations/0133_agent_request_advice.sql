-- What an agent of Agent mode recommends for one permission request of a task
-- its thread started, with its reason. request_id names that one time the
-- request was open: the same command asked again has another. Whether it is
-- still open is read from the live run, never stored here. task_id is no foreign
-- key: the row is private to its thread and is erased with it.
CREATE TABLE agent_request_advice (
    id TEXT PRIMARY KEY NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    task_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    option_index INTEGER NOT NULL,
    option_label TEXT NOT NULL,
    reason TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (thread_id, request_id)
);
