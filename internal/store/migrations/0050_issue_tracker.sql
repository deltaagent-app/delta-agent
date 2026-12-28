-- External issue trackers: a project can mirror its issues with GitHub
-- Issues, GitLab issues or Linear.
--
-- Additive, in-place upgrade.
--
--   * issue_tracker is a project's link to one tracker (at most one per
--     project). provider is github, gitlab or linear; repo is GitHub's
--     owner/name, GitLab's project path or Linear's team key; base_url names
--     a self-hosted GitHub or GitLab. token_secret is the NAME of a Platform
--     secret holding the token, never the token itself; empty borrows the gh
--     or glab login. import and export switch the two directions; enabled
--     pauses the sync. cursor is the newest remote updated_at the last pull
--     saw (millis); last_sync_at and last_error report the last run.
--   * issue.external_* link an issue to its copy in the tracker:
--     external_id is the tracker's stable id (GitHub number, GitLab iid,
--     Linear UUID), external_key what people call it ("#12", "ENG-42"),
--     external_url its page, external_snapshot the remote fields last seen
--     (JSON) so a sync can tell which side changed a field, and
--     external_synced_at when the two last agreed. Deleting the tracker
--     clears every link of its project.

CREATE TABLE IF NOT EXISTS issue_tracker (
  project_id    TEXT PRIMARY KEY,
  provider      TEXT NOT NULL,
  repo          TEXT NOT NULL,
  base_url      TEXT NOT NULL DEFAULT '',
  token_secret  TEXT NOT NULL DEFAULT '',
  import        INTEGER NOT NULL DEFAULT 1,
  import_status TEXT NOT NULL DEFAULT 'backlog',
  export        INTEGER NOT NULL DEFAULT 0,
  enabled       INTEGER NOT NULL DEFAULT 1,
  cursor        INTEGER,
  last_sync_at  INTEGER,
  last_error    TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

ALTER TABLE issue ADD COLUMN external_provider TEXT;
ALTER TABLE issue ADD COLUMN external_id TEXT;
ALTER TABLE issue ADD COLUMN external_key TEXT;
ALTER TABLE issue ADD COLUMN external_url TEXT;
ALTER TABLE issue ADD COLUMN external_snapshot TEXT;
ALTER TABLE issue ADD COLUMN external_synced_at INTEGER;

CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_external
  ON issue(project_id, external_provider, external_id) WHERE external_id IS NOT NULL;
