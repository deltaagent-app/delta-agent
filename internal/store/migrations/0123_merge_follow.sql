-- A project can have Delta Agent mark a task done once a person merged its
-- pull or merge request on the Git host. Off for every project: only a person
-- switches it on. Merges from before close_merged_since do not count, unless
-- the person chose to include them (0).
ALTER TABLE project ADD COLUMN close_merged_tasks INTEGER NOT NULL DEFAULT 0;
ALTER TABLE project ADD COLUMN close_merged_since INTEGER NOT NULL DEFAULT 0;

-- What Delta Agent knows about the merged request of a task and why the task is
-- still open (model.MergeFollow as JSON), with a person's choice to keep the
-- task open after its merge. NULL for a task without either.
ALTER TABLE task ADD COLUMN merge_follow TEXT;
