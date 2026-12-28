-- The newest plan usage a Claude account's own runs reported: Claude Code
-- gives its status line the 5-hour and weekly percentages Anthropic sends
-- with each answer, and each run on a held OAuth token saves them. It is what
-- the usage panel shows for a token Anthropic refuses the usage endpoint to
-- (`claude setup-token`). One row per account ("default" or its id), replaced
-- by a newer reading. run_started_at tells a reading made with a token that
-- was replaced since: it may be another account's, so it is not used.
CREATE TABLE claude_run_usage (
    account TEXT PRIMARY KEY NOT NULL,
    run_started_at INTEGER NOT NULL,
    read_at INTEGER NOT NULL,
    windows_json TEXT NOT NULL
);
