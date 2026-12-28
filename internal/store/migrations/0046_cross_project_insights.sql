-- Cross-project insights (GET /api/projects/insights).
--
-- The read scans every filed task whose updated_at falls in the window, then
-- joins its runs. idx_task_project cannot narrow that without a project id,
-- so this partial index covers the window across projects while leaving
-- unfiled tasks out.
-- Additive and safe on an existing database.

CREATE INDEX IF NOT EXISTS idx_task_filed_updated ON task(updated_at)
  WHERE project_id IS NOT NULL AND project_id != '';
