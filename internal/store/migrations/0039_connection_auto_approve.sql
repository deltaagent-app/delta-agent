-- Opt-in auto-approval of a connection's MCP tools.
--
-- Additive, in-place upgrade: one new column, default off. When set, a run
-- that loads the MCP connection starts with that server's tools pre-approved
-- (Codex default_tools_approval_mode, Claude --allowedTools, OpenCode
-- permission), so the agent no longer stops to ask before each tool call.
-- Only the human sets it, in the connection form; an api connection ignores
-- it and stores 0.

ALTER TABLE connection ADD COLUMN auto_approve_tools INTEGER NOT NULL DEFAULT 0;
