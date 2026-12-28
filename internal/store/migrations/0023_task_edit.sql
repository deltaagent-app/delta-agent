-- Edit, delete and reorder queued tasks.
--
-- Additive, in-place upgrade.
--
--   * queue_rank is the manual position of a queued task inside its priority
--     band. NULL means "never reordered": the task then ranks by created_at
--     (milliseconds), so the queue stays first in, first out until a human
--     reorders it. POST /api/queue/order renumbers every queued task from 1,
--     which places all of them ahead of tasks created later. Admission order
--     is issue priority band, then COALESCE(queue_rank, created_at), then
--     created_at and id. The column is meaningless once a task leaves queued.
--   * context_inputs records the explicit picks the context snapshot was
--     rendered from ({skill_ids, memory_ids, no_agent_roster} as JSON), so
--     PATCH /api/tasks/{id} can re-render task.context for a queued task
--     without losing them. NULL on tasks created before this migration: their
--     picks are unknown, and a re-render uses only what the edit sends.

ALTER TABLE task ADD COLUMN queue_rank INTEGER;
ALTER TABLE task ADD COLUMN context_inputs TEXT;
