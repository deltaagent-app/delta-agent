-- Runner labels and pools.
--
-- Additive, in-place upgrade: three columns, each defaulting to what
-- phase 1 did.
--
--   * runner.labels is a JSON array of the labels an admin gave the runner
--     ("gpu", "macos"): lowercase words a pool asks for.
--   * project.runner_pool and task.runner_pool are '' for no pool (the
--     runner_id column decides: '' = this machine), else a JSON array of
--     labels: the task runs on any connected runner that carries every one
--     of them ('[]' = any runner) and has a free queue slot. A pooled task's
--     runner_id stays '' until the queue places it, then names the runner it
--     was placed on, and its repo_path becomes the folder there ("~" in a
--     pool's path is each runner's own home).

ALTER TABLE runner ADD COLUMN labels TEXT NOT NULL DEFAULT '[]';
ALTER TABLE project ADD COLUMN runner_pool TEXT NOT NULL DEFAULT '';
ALTER TABLE task ADD COLUMN runner_pool TEXT NOT NULL DEFAULT '';
