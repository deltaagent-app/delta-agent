-- Image input.
--
-- A human can attach images to a brief or a chat message. The UI uploads each
-- image first (POST /api/images) and then names it by id when it creates the
-- task or sends the message. The bytes live here so a backup carries them; the
-- platform writes a copy into the run's working directory, where the agent
-- opens it by path.
--
-- task_id is NULL until the image is first sent with a brief or message: an
-- upload the human removed again or never sent is pruned after a day. Retention
-- deletes an image with the task that used it. It is deliberately not a
-- foreign key, matching artifact.task_id.
--
-- task.image_refs is the brief's JSON array of {id, name, mime, size}: a
-- display snapshot like artifact_refs. Follow-up messages carry their images in
-- the delivered text instead, so they need no column.

CREATE TABLE IF NOT EXISTS image (
  id          TEXT PRIMARY KEY,
  project_id  TEXT,
  task_id     TEXT,
  name        TEXT NOT NULL DEFAULT '',
  mime        TEXT NOT NULL,
  size        INTEGER NOT NULL,
  data        BLOB NOT NULL,
  created_at  INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_image_task ON image(task_id);
CREATE INDEX IF NOT EXISTS idx_image_unsent ON image(created_at) WHERE task_id IS NULL;

ALTER TABLE task ADD COLUMN image_refs TEXT;
