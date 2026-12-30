-- Replies whose artifact, learnings or issue blocks were handled.
--
-- Additive, in-place upgrade. A run's log is read from its start again after
-- a restart, a reconcile or a runner's reconnect. An artifact block was then
-- applied once more: a second artifact without a key, an older version
-- brought back, a person's edit replaced. A row here says how many blocks of
-- one reply were handled, in order, and whether all were. It is keyed by the
-- reply, not by its text: publishing an earlier text again in a later reply
-- is a new version.
CREATE TABLE reply_capture (
  run_id     TEXT NOT NULL REFERENCES run(id) ON DELETE CASCADE,
  source_key TEXT NOT NULL,              -- message.source_key: the reply in the agent's log
  module     TEXT NOT NULL,              -- artifacts | library | issues
  blocks     INTEGER NOT NULL DEFAULT 0, -- blocks handled so far, in reply order
  done       INTEGER NOT NULL DEFAULT 0, -- 1 once the whole reply was handled
  PRIMARY KEY (run_id, source_key, module)
) WITHOUT ROWID;

-- The runs that are live now have no rows, and the first start after this
-- migration reads their logs again. captured_until is how far into its log
-- an older build had read such a run (Unix ms); NULL for every other run.
--
-- The newest stored row that came from the log proves it for all before it.
-- A reply that was only an artifact block stored no row of its own, just the
-- status line about it, stamped by this machine moments after the reply. When
-- such a line is the last thing that happened, the time gets some slack: a
-- second for a clock that stepped back, a minute for a runner's own clock.
ALTER TABLE run ADD COLUMN captured_until INTEGER;

UPDATE run SET captured_until = (
  SELECT MAX(p.at) FROM (
    SELECT m.created_at AS at FROM message m
    WHERE m.run_id = run.id AND m.source_key IS NOT NULL AND m.role IN ('assistant', 'tool')
    UNION ALL
    SELECT m.created_at + CASE WHEN COALESCE(run.runner_id, '') = '' THEN 1000 ELSE 60000 END
    FROM message m
    WHERE m.run_id = run.id AND m.role = 'system' AND m.content_msg IS NOT NULL
      AND json_extract(m.content_msg, '$.code') IN (
        'server.status.artifactCreated', 'server.status.artifactUpdated',
        'server.status.artifactBlockIgnored', 'server.status.artifactBlockUnread')
      AND m.seq > COALESCE((
        SELECT MAX(l.seq) FROM message l
        WHERE l.run_id = run.id AND l.source_key IS NOT NULL AND l.role IN ('assistant', 'tool')), 0)
  ) p
)
WHERE status <> 'ended';
