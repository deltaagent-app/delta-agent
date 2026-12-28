-- Plans of Agent mode: a parent issue with ordered sub-issues that an agent
-- drafts in a private thread, the person edits as an outline and approves
-- once.
--
-- Additive. The row is private to the thread's owner and goes with the
-- thread, or with its project. It is erased, not only deleted.
--
--   draft     nothing exists in Work yet. revision counts every change, by the
--             agent or the person, and a change made from an old one is refused;
--   creating  its new project is being made (new_project_json), which a clone
--             can take minutes for. A stopped server settles it at boot;
--   created   every issue exists. They were made in the transaction that set
--             this state, and body_json holds their ids from then on.
--
-- turn is the opener of the turn that last wrote it, where its outline shows.
-- draft_key fingerprints what the agent asked for, so that a repeated call
-- drafts nothing new. edited says that the person changed it since; untrusted
-- and task_output what the turns that wrote it rest on. error is why the last
-- approval did not get through.
--
-- body_json is the parent and its items in outline order. Each item keeps its
-- id: its blockers name it, and the task that starts it follows from it.
--
-- starts is '' when the person did not choose to start the work, else on or
-- stopped, starts_level the agent's level when they chose, and hold_json what
-- keeps all of it from starting. What one item waits for is in body_json.
CREATE TABLE agent_plan (
    id TEXT PRIMARY KEY NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    draft_key TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft', 'creating', 'created')),
    revision INTEGER NOT NULL DEFAULT 1,
    edited INTEGER NOT NULL DEFAULT 0,
    untrusted INTEGER NOT NULL DEFAULT 0,
    task_output INTEGER NOT NULL DEFAULT 0,
    project_id TEXT NOT NULL DEFAULT '',
    new_project_json TEXT NOT NULL DEFAULT '',
    body_json TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    starts TEXT NOT NULL DEFAULT '' CHECK (starts IN ('', 'on', 'stopped', 'done')),
    starts_level TEXT NOT NULL DEFAULT '',
    hold_json TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX agent_plan_thread ON agent_plan(thread_id, turn);
-- A thread has one plan at a time that is not approved.
CREATE UNIQUE INDEX agent_plan_open ON agent_plan(thread_id) WHERE state <> 'created';
CREATE INDEX agent_plan_starts ON agent_plan(created_at) WHERE starts = 'on';
