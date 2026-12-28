-- What an agent of Agent mode may do in Work, and what it did.
--
-- autonomy is how far an agent goes without asking its owner: ask (every
-- change waits for them), manage (the default) or autopilot. Only the owner
-- sets it.
ALTER TABLE thread_agent ADD COLUMN autonomy TEXT NOT NULL DEFAULT 'manage'
    CHECK (autonomy IN ('ask', 'manage', 'autopilot'));

-- The built-in Agent has no thread_agent row: its level is kept per person.
-- No row is manage; a NULL owner is the operator.
CREATE TABLE agent_builtin (
    owner_user_id TEXT REFERENCES app_user(id) ON DELETE CASCADE,
    autonomy TEXT NOT NULL CHECK (autonomy IN ('ask', 'manage', 'autopilot')),
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX agent_builtin_owner ON agent_builtin(coalesce(owner_user_id, ''));

-- One change a turn made in Work, or proposes to make: a card its owner
-- accepts or rejects. It belongs to the thread and is erased with it; what
-- was made in Work stays.
--
-- approval is why the owner has to accept it ('' when they need not).
-- idempotency_key fingerprints what is asked, so a repeated call finds the
-- first one. target_id is what it made in Work, no foreign key on purpose:
-- it may be deleted there.
CREATE TABLE agent_action (
    id TEXT PRIMARY KEY NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    idempotency_key TEXT NOT NULL,
    name TEXT NOT NULL,
    title TEXT NOT NULL,
    input_json TEXT NOT NULL,
    project_id TEXT NOT NULL DEFAULT '',
    approval TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL CHECK (state IN ('waiting', 'running', 'done', 'failed', 'rejected')),
    error TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX agent_action_thread ON agent_action(thread_id, turn, created_at);
-- The same change is open or made once per key.
CREATE UNIQUE INDEX agent_action_once ON agent_action(thread_id, idempotency_key)
    WHERE state IN ('waiting', 'running', 'done');

-- Turns whose reply rests on web pages or private files, their own or those
-- behind an earlier reply they were sent. Nothing such a turn, or one that is
-- sent its reply, wants to change happens without the owner's approval.
CREATE TABLE agent_untrusted_turn (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    PRIMARY KEY (thread_id, turn)
);

-- Turns from before this was recorded: every one from the first that
-- researched the web on, and every one after a file was attached.
INSERT INTO agent_untrusted_turn(thread_id, turn)
SELECT m.thread_id, m.seq FROM agent_message m
WHERE m.role = 'user' AND (
    EXISTS (SELECT 1 FROM agent_message r
        WHERE r.thread_id = m.thread_id AND r.role = 'user' AND r.seq <= m.seq AND r.research_json IS NOT NULL)
    OR EXISTS (SELECT 1 FROM agent_thread_event e
        WHERE e.thread_id = m.thread_id AND e.kind = 'file.added' AND e.created_at <= m.created_at));
