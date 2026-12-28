-- Per-run transcript usage and resume marker.
--
-- Every column is additive so an existing database upgrades in place: rows
-- written before this migration read back as zero usage and a non-resumed run.

ALTER TABLE run ADD COLUMN tokens_input       INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN tokens_output      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN tokens_reasoning   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN tokens_cache_read  INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN tokens_cache_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN cost_usd           REAL    NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN model              TEXT;
ALTER TABLE run ADD COLUMN context_window     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN resumed            INTEGER NOT NULL DEFAULT 0;
