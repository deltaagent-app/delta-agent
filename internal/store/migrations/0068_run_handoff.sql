-- Moving a task to another machine.
--
-- Additive, in-place upgrade: one column that defaults to "none".
--
--   * run.handoff is the conversation so far, rendered for an agent that
--     starts fresh on another machine because its session stayed behind.
--     A move writes it on the ended run that records the move (exit_reason
--     'moved', the task's new checkout there) and the first start after the
--     move copies it onto its own row, whose brief then carries it. Empty
--     on every other run.

ALTER TABLE run ADD COLUMN handoff TEXT NOT NULL DEFAULT '';
