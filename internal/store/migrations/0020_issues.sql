-- Work tracking: issues, the board and the backlog.
--
-- Additive, in-place upgrade. A task is one agent attempt; an issue is the
-- work item behind it, written down before it is ready to brief and kept
-- after its tasks end.
--
--   * issue is a project's work item. number is allocated per project from
--     issue_project.last_number and never reused, so "ABC-42" keeps meaning
--     the same issue after deletions; the identifier is prefix || '-' ||
--     number and is not stored. status is one of triage, backlog, todo,
--     in_progress, in_review, done, cancelled. priority is 0 none, 1 urgent,
--     2 high, 3 medium, 4 low. labels is a JSON array of strings. assignee
--     is '' (nobody), 'me' (the human operator) or an agent profile id.
--     parent_id makes a sub-issue. sort_order is the manual rank in the
--     backlog (lower first). source records who filed it: human, agent (a
--     platform:issue block, with source_task_id) or trigger (with
--     source_trigger_id); fingerprint de-duplicates agent proposals per task
--     so re-reading a transcript files nothing twice.
--   * issue_project holds the per-project identifier prefix and the last
--     number handed out. A project without a row gets a prefix derived from
--     its name on first use.
--   * issue_blocker is the "blocked by" relation: issue_id cannot finish
--     before blocked_by_id. It is informational; the queue does not read it.
--   * issue_view is a saved board/backlog view: a name plus the layout,
--     grouping and filters as JSON.
--   * task.issue_id links a task (an attempt, a follow-up or a subtask) to
--     its issue. Like schedule_id it has no foreign key: deleting an issue
--     clears the link but keeps the tasks.
--   * event.issue_id puts issue activity on the audit timeline next to task
--     events, so an issue's history is one indexed query.
--   * task_trigger.action is 'task' (start a task, the existing behaviour) or
--     'issue' (file a triage issue). last_issue_id is the issue an issue
--     trigger filed last, for skip_while_active; task_trigger_fire.issue_id
--     replays an Idempotency-Key to that issue (task_id is then '').

CREATE TABLE IF NOT EXISTS issue (
  id                TEXT PRIMARY KEY,
  project_id        TEXT NOT NULL,
  number            INTEGER NOT NULL,
  title             TEXT NOT NULL,
  description       TEXT NOT NULL DEFAULT '',
  status            TEXT NOT NULL,
  priority          INTEGER NOT NULL DEFAULT 0,
  labels            TEXT NOT NULL DEFAULT '[]',
  assignee          TEXT NOT NULL DEFAULT '',
  parent_id         TEXT,
  sort_order        REAL NOT NULL DEFAULT 0,
  source            TEXT NOT NULL DEFAULT 'human',
  source_task_id    TEXT,
  source_trigger_id TEXT,
  fingerprint       TEXT,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL,
  started_at        INTEGER,
  completed_at      INTEGER
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_project_number ON issue(project_id, number);
CREATE INDEX IF NOT EXISTS idx_issue_project_status ON issue(project_id, status, sort_order);
CREATE INDEX IF NOT EXISTS idx_issue_parent ON issue(parent_id) WHERE parent_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_fingerprint
  ON issue(source_task_id, fingerprint) WHERE fingerprint IS NOT NULL;

CREATE TABLE IF NOT EXISTS issue_project (
  project_id  TEXT PRIMARY KEY,
  prefix      TEXT NOT NULL,
  last_number INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS issue_blocker (
  issue_id      TEXT NOT NULL,
  blocked_by_id TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  PRIMARY KEY (issue_id, blocked_by_id)
);

CREATE INDEX IF NOT EXISTS idx_issue_blocker_by ON issue_blocker(blocked_by_id);

CREATE TABLE IF NOT EXISTS issue_view (
  id         TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  name       TEXT NOT NULL,
  layout     TEXT NOT NULL DEFAULT 'list',
  group_by   TEXT NOT NULL DEFAULT 'status',
  filters    TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_issue_view_project ON issue_view(project_id);

ALTER TABLE task ADD COLUMN issue_id TEXT;

CREATE INDEX IF NOT EXISTS idx_task_issue ON task(issue_id) WHERE issue_id IS NOT NULL;

ALTER TABLE event ADD COLUMN issue_id TEXT;

CREATE INDEX IF NOT EXISTS idx_event_issue ON event(issue_id, id DESC) WHERE issue_id IS NOT NULL;

ALTER TABLE task_trigger ADD COLUMN action TEXT NOT NULL DEFAULT 'task';

ALTER TABLE task_trigger ADD COLUMN last_issue_id TEXT;

ALTER TABLE task_trigger_fire ADD COLUMN issue_id TEXT;
