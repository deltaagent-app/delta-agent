-- Initial schema from docs/plans/agent-platform/plan.md §6.
-- All timestamps are Unix milliseconds (UTC).
-- run.last_activity_at and run.prompt_delivery_id are additions required by
-- model.Run; every other column matches the plan exactly.

CREATE TABLE IF NOT EXISTS task (
  id          TEXT PRIMARY KEY,        -- tsk_<ulid>
  title       TEXT NOT NULL,
  prompt      TEXT NOT NULL,
  repo_path   TEXT NOT NULL,
  agent_kind  TEXT NOT NULL,           -- claude | codex | opencode
  status      TEXT NOT NULL,           -- queued|starting|running|needs_input|review|done|failed|stopped
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL,
  finished_at INTEGER,
  error       TEXT
);

CREATE TABLE IF NOT EXISTS run (       -- one attempt; allows retry/resume
  id               TEXT PRIMARY KEY,   -- run_<ulid>
  task_id          TEXT NOT NULL REFERENCES task(id) ON DELETE CASCADE,
  attempt          INTEGER NOT NULL,
  herdr_session    TEXT NOT NULL,
  workspace_id     TEXT,
  pane_id          TEXT,
  agent_name       TEXT,               -- [a-z][a-z0-9_-]{0,31}
  agent_kind       TEXT NOT NULL,
  agent_session_id TEXT,               -- herdr agent_session.value
  transcript_path  TEXT,
  status           TEXT NOT NULL,
  started_at       INTEGER,
  ended_at         INTEGER,
  exit_reason      TEXT,
  last_activity_at INTEGER NOT NULL,
  prompt_delivery_id TEXT
);

CREATE TABLE IF NOT EXISTS message (
  id         TEXT PRIMARY KEY,
  run_id     TEXT NOT NULL REFERENCES run(id) ON DELETE CASCADE,
  seq        INTEGER NOT NULL,
  role       TEXT NOT NULL,            -- user|assistant|tool|system
  kind       TEXT NOT NULL,            -- text|thinking|tool_use|tool_result|diff|terminal|status|error
  content    TEXT NOT NULL,            -- markdown, or JSON for tool payloads
  tool_name  TEXT,
  partial    INTEGER NOT NULL DEFAULT 0,
  source_key TEXT,                     -- transcript uuid / hash for dedupe
  created_at INTEGER NOT NULL,
  UNIQUE (run_id, source_key)
);

CREATE TABLE IF NOT EXISTS event (     -- audit timeline
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id    TEXT,
  run_id     TEXT,
  type       TEXT NOT NULL,
  payload    TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS repo (
  path         TEXT PRIMARY KEY,
  name         TEXT,
  last_used_at INTEGER
);

CREATE INDEX IF NOT EXISTS idx_task_status_updated_at ON task(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_run_task_started_at    ON run(task_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_message_run_seq        ON message(run_id, seq);
CREATE INDEX IF NOT EXISTS idx_event_task_id          ON event(task_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_run_status             ON run(status);
