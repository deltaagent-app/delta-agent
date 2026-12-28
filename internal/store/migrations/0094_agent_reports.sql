-- A private report its owner makes from an Agent thread: a summary,
-- evidence, tables, uncertainties and recommended actions, which they
-- refine through a turn or edit directly. Like the thread's files it
-- belongs to the thread's owner through the thread: deleting the report,
-- the thread or the owner's account erases it with every revision. It
-- never reaches a project, an artifact list, a task, a search index or a
-- log; filing a recommendation into Work sends only that recommendation's
-- brief (agent_proposal). Backups copy the database, so they keep reports
-- until they rotate.
--
-- job is the model call running on the report (pending) or the last one
-- that failed: generate (the first revision, or a fresh one) or refine (one
-- section). A stopped job leaves nothing. job_id names that call, so a late
-- answer never settles a newer one. client_id makes creating a report a
-- safe retry.
CREATE TABLE agent_report (
    id TEXT PRIMARY KEY NOT NULL,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    client_id TEXT NOT NULL,
    title TEXT NOT NULL,
    job TEXT NOT NULL DEFAULT '' CHECK (job IN ('', 'generate', 'refine')),
    job_id TEXT NOT NULL DEFAULT '',
    job_state TEXT NOT NULL DEFAULT '' CHECK (job_state IN ('', 'pending', 'failed')),
    job_section TEXT NOT NULL DEFAULT '',
    job_instruction TEXT NOT NULL DEFAULT '',
    job_failure TEXT NOT NULL DEFAULT '',
    job_started_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (thread_id, client_id)
);
CREATE INDEX agent_report_thread ON agent_report(thread_id, created_at);

-- Every save of a report is a new numbered revision holding all its
-- sections: a generation, a section refined through a turn, a direct
-- edit, or a restore, which copies an older revision's content. Nothing
-- rewrites a revision. basis_json is what the content was made from: the
-- part of the conversation read, the files and the Work sources records.
CREATE TABLE agent_report_revision (
    report_id TEXT NOT NULL REFERENCES agent_report(id) ON DELETE CASCADE,
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    number INTEGER NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('generated', 'refined', 'edited', 'restored')),
    section TEXT NOT NULL DEFAULT '',
    restored_from INTEGER NOT NULL DEFAULT 0,
    sections_json TEXT NOT NULL,
    basis_json TEXT NOT NULL,
    usage_json TEXT,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (report_id, number)
);
CREATE INDEX agent_report_revision_thread ON agent_report_revision(thread_id);
