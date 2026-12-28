-- Artifact revisions.
--
-- Before this migration a new version of an artifact overwrote the row and
-- the earlier version was lost. Now the store copies the outgoing version into
-- artifact_revision inside the same transaction that writes the new one, so
-- every path (an agent's platform:artifact block, PATCH /api/artifacts/{id},
-- restore) keeps history. The current version stays on the artifact row;
-- artifact_revision holds only the earlier ones.
--
-- A version is "the body": a new HTML document or new image bytes makes a new
-- version. Renaming or relabelling without a body change updates the current
-- version in place, so a revision row is the last state of its version (its
-- final title and description included).
--
-- History is capped per artifact by the store, oldest pruned first: at most
-- 50 revisions and 32 MiB of bodies (HTML plus image bytes, size_bytes). The
-- newest revision is always kept. Version numbers are never reused, so a
-- pruned history starts above v1.
--
-- Who made each version: the artifact row gains version_by (user|agent),
-- version_task_id/version_run_id (the task and run that published it, for an
-- agent), version_at and restored_from (the version a restore copied). They
-- move into the revision row when that version is replaced. task_id and
-- run_id are not foreign keys, like artifact.task_id: history outlives task
-- retention.
--
-- Deleting an artifact (or its project) deletes its revisions through the
-- foreign key. Retention keeps artifacts, so it keeps revisions too. Backups
-- (VACUUM INTO) carry the table; the JSON export lists it as
-- artifact_revisions.
--
-- Existing rows: version 1 was made by the artifact's creator when it was
-- created. For a later version the timeline names the agent task and run that
-- published it (artifact.updated with the same version); a version with no
-- such event was a human edit or is unknown, and keeps version_by NULL.

ALTER TABLE artifact ADD COLUMN version_by TEXT;
ALTER TABLE artifact ADD COLUMN version_task_id TEXT;
ALTER TABLE artifact ADD COLUMN version_run_id TEXT;
ALTER TABLE artifact ADD COLUMN version_at INTEGER;
ALTER TABLE artifact ADD COLUMN restored_from INTEGER;

UPDATE artifact
SET version_by = created_by, version_task_id = task_id,
    version_run_id = run_id, version_at = created_at
WHERE version <= 1;

UPDATE artifact
SET (version_by, version_task_id, version_run_id, version_at) = (
  SELECT 'agent', e.task_id, e.run_id, e.created_at
  FROM event e
  WHERE e.type = 'artifact.updated'
    AND json_extract(e.payload, '$.artifact') = artifact.id
    AND json_extract(e.payload, '$.version') = artifact.version
  ORDER BY e.id DESC
  LIMIT 1)
WHERE version > 1;

UPDATE artifact SET version_at = updated_at WHERE version_at IS NULL;

CREATE TABLE IF NOT EXISTS artifact_revision (
  artifact_id   TEXT NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
  version       INTEGER NOT NULL,
  type          TEXT NOT NULL,
  title         TEXT NOT NULL,
  description   TEXT NOT NULL DEFAULT '',
  html          TEXT NOT NULL DEFAULT '',
  mime          TEXT,
  data          BLOB,
  size_bytes    INTEGER NOT NULL,
  created_by    TEXT,              -- user|agent; NULL when unknown
  task_id       TEXT,
  run_id        TEXT,
  restored_from INTEGER,
  created_at    INTEGER NOT NULL,  -- when this version was made
  replaced_at   INTEGER NOT NULL,  -- when the next version replaced it
  PRIMARY KEY (artifact_id, version)
);
