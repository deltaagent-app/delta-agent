-- Work sources: read-only Work data a thread's owner attaches to a private
-- Agent thread. Both tables are private: they live and die with the thread,
-- and no project, task or issue row points back at them.
--
-- agent_thread_source is the owner's selection: project ids and a date
-- range (a preset resolved at each turn, or custom calendar dates) in the
-- owner's timezone, as JSON. Selecting grants nothing in the projects:
-- access is checked again at every turn.
CREATE TABLE agent_thread_source (
    thread_id TEXT PRIMARY KEY NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    sources_json TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);

-- agent_turn_source records what one turn sent: the resolved window, per
-- project the counts and flags and the citations it offered (record ids,
-- never titles or text), and the projects it dropped with why. A reopened
-- thread shows it; reads hide what the owner no longer reaches.
CREATE TABLE agent_turn_source (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    sources_json TEXT NOT NULL,
    PRIMARY KEY (thread_id, turn)
);
