-- One state per Agent thread: needs you, working or recent. The state itself is
-- not stored. It follows from the messages, actions, plans and tasks each time
-- it is read (ThreadFacts), so a restart or a change made in Work cannot leave
-- an old one behind. Two things follow from nothing and are kept here.
--
-- active_at is when something last happened in the thread: a new message, of
-- the person or the agent, or news of a task its agent started. updated_at
-- also moves with a rename, an archive and every other write, so it cannot
-- say that. A thread that exists starts at its last message.
ALTER TABLE agent_thread ADD COLUMN active_at INTEGER NOT NULL DEFAULT 0;

UPDATE agent_thread SET active_at = coalesce(
    (SELECT m.created_at FROM agent_message m WHERE m.thread_id = agent_thread.id ORDER BY m.seq DESC LIMIT 1),
    created_at);

-- What the person marked as handled without acting on it: an answer the agent
-- waits for, or a failure. item names exactly one (a reply, a turn, one change
-- of status of a task), so the next one makes the thread wait again. Private to
-- the thread's owner and erased with the thread.
CREATE TABLE agent_thread_handled (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    item TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (thread_id, item)
);

-- The few actions that wait or run, without reading every one a thread made.
CREATE INDEX agent_action_open ON agent_action(thread_id) WHERE state IN ('waiting', 'running');
