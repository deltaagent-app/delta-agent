-- Issue comments, mirrored with the project's external tracker.
--
-- Additive, in-place upgrade.
--
--   * issue_comment is one comment on an issue. source says where it was
--     written: platform (the human in Platform, or a fix recorded when a
--     task was marked done; task_id names that task) or tracker (pulled from
--     GitHub, GitLab or Linear; author is the tracker's user name).
--     external_provider/external_id/external_url name the comment's copy in
--     the tracker: set on a pulled comment, and on a Platform comment once it
--     has been posted there (pushed_at). A Platform comment without an
--     external_id on a linked issue is waiting to be posted.
--   * issue_tracker.comment_cursor is the newest remote comment update the
--     last pull saw (millis); NULL until the first comment pull.

CREATE TABLE IF NOT EXISTS issue_comment (
  id                TEXT PRIMARY KEY,
  issue_id          TEXT NOT NULL,
  source            TEXT NOT NULL,
  author            TEXT NOT NULL DEFAULT '',
  body              TEXT NOT NULL,
  task_id           TEXT,
  external_provider TEXT,
  external_id       TEXT,
  external_url      TEXT,
  pushed_at         INTEGER,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_issue_comment_issue ON issue_comment(issue_id, created_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_comment_external
  ON issue_comment(issue_id, external_provider, external_id) WHERE external_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_issue_comment_pending
  ON issue_comment(issue_id) WHERE source = 'platform' AND external_id IS NULL;

ALTER TABLE issue_tracker ADD COLUMN comment_cursor INTEGER;
