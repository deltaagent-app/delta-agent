-- What an agent of Agent mode remembers for one person between threads.
--
-- A note belongs to a person and an agent. A NULL owner is the operator token
-- and a NULL agent the built-in Agent. Everyone who uses a shared agent has
-- notes of their own, which its owner never learns of. A note goes with the
-- agent and with the person's account.
--
-- project_id names the one project a note is about, '' for none. It has no
-- foreign key on purpose: whether the note is used is decided at every turn.
-- thread_id is the thread it was made in, while that exists.
CREATE TABLE agent_note (
    id TEXT PRIMARY KEY NOT NULL,
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    agent_id TEXT REFERENCES thread_agent(id) ON DELETE CASCADE,
    project_id TEXT NOT NULL DEFAULT '',
    text TEXT NOT NULL,
    thread_id TEXT REFERENCES agent_thread(id) ON DELETE SET NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
-- The same text is kept once per project. The index holds no text: the store
-- compares it.
CREATE INDEX agent_note_person ON agent_note(coalesce(owner_user_id, ''), coalesce(agent_id, ''), created_at);
CREATE INDEX agent_note_thread ON agent_note(thread_id) WHERE thread_id IS NOT NULL;

-- A row means that the person switched notes off for this agent; no row is
-- on. agent_thread.share_memory, an unused consent of migration 0087, is
-- retired by it: nothing reads or writes that column any more.
CREATE TABLE agent_note_off (
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    agent_id TEXT REFERENCES thread_agent(id) ON DELETE CASCADE,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX agent_note_off_person ON agent_note_off(coalesce(owner_user_id, ''), coalesce(agent_id, ''));

-- How many notes a turn was sent, and how many did not fit beside them.
CREATE TABLE agent_turn_note (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    used INTEGER NOT NULL,
    left_out INTEGER NOT NULL,
    PRIMARY KEY (thread_id, turn)
);

-- Turns whose reply rests on what the agent of a task wrote, read by
-- themselves or behind an earlier reply they were sent. A note outlives its
-- thread, so one such a turn wants to save waits for the person.
CREATE TABLE agent_task_output_turn (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    PRIMARY KEY (thread_id, turn)
);

-- Nothing recorded which turns before this read a task, so each of them
-- counts as one that did.
INSERT INTO agent_task_output_turn(thread_id, turn)
SELECT thread_id, seq FROM agent_message WHERE role = 'user';
