-- What a project decided about the tools of its connections
-- (model.ConnectionTool). seen_* and the texts are the tool as its MCP server
-- last described it; fingerprint is the form a person decided about, so a tool
-- that became another one is not allowed by what was said of the first. The
-- row with an empty tool is the connection as a whole, which is what an API
-- connection has.
CREATE TABLE connection_tool (
    project_id       TEXT NOT NULL,
    connection_id    TEXT NOT NULL,
    tool             TEXT NOT NULL,
    setting          TEXT NOT NULL DEFAULT '',
    reads            INTEGER NOT NULL DEFAULT 0,
    fingerprint      TEXT NOT NULL DEFAULT '',
    decided_by       TEXT NOT NULL DEFAULT '',
    decided_at       INTEGER,
    title            TEXT NOT NULL DEFAULT '',
    description      TEXT NOT NULL DEFAULT '',
    inputs           TEXT NOT NULL DEFAULT '',
    says_reads       INTEGER NOT NULL DEFAULT 0,
    seen_fingerprint TEXT NOT NULL DEFAULT '',
    seen_at          INTEGER,
    PRIMARY KEY (project_id, connection_id, tool)
);
CREATE INDEX connection_tool_connection ON connection_tool (connection_id);

-- A question can be about a tool of a connection, or about an API connection.
-- input is what the agent wants to call the tool with, masked and cut to a
-- bound; fingerprint is the form of the tool the answer holds for.
ALTER TABLE sandbox_question ADD COLUMN connection_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sandbox_question ADD COLUMN connection TEXT NOT NULL DEFAULT '';
ALTER TABLE sandbox_question ADD COLUMN tool TEXT NOT NULL DEFAULT '';
ALTER TABLE sandbox_question ADD COLUMN input TEXT NOT NULL DEFAULT '';
ALTER TABLE sandbox_question ADD COLUMN input_cut INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sandbox_question ADD COLUMN fingerprint TEXT NOT NULL DEFAULT '';
CREATE INDEX sandbox_question_connection ON sandbox_question (task_id, connection_id, tool);
