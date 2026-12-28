-- A proposal the owner filed from a private Agent thread into a Work
-- project's triage. The row is private: it lives and dies with the thread,
-- while the issue belongs to the project and stays when the thread goes.
-- The issue itself names no thread (source 'agent_thread', no
-- source_task_id), so project readers learn nothing about the chat.
--
-- (thread_id, proposal_key) is the client's submission key. The issue and
-- this row are written in one transaction, so a retry, a concurrent
-- submission or a lost response finds the same issue. digest covers the
-- target project and the submitted fields: the same key with other content
-- is a conflict, never a second issue. issue_id has no foreign key: a
-- deleted issue leaves the row behind and a replay reports it as gone
-- instead of filing it again.
CREATE TABLE agent_proposal (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    proposal_key TEXT NOT NULL,
    project_id TEXT NOT NULL,
    issue_id TEXT NOT NULL,
    digest TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (thread_id, proposal_key)
);
CREATE UNIQUE INDEX agent_proposal_issue ON agent_proposal(issue_id);
