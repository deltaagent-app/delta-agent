-- Artifact references.
--
-- A brief may reference existing project artifacts so the agent can read them
-- or revise them. artifact_refs is a JSON array of {id, title, type}: the id is
-- what the agent publishes back to, and title/type are a display snapshot.
-- The platform exports each artifact's current HTML into the run's working
-- directory at start. Follow-up messages carry their references in the
-- delivered text instead, so they need no column.

ALTER TABLE task ADD COLUMN artifact_refs TEXT;
