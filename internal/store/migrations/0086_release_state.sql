-- Release state: which version last ran against this database, the last
-- version whose CHANGELOG section was acknowledged, and the cached result of
-- the opt-in release check. One row (id = 1).
CREATE TABLE release_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  last_run_version TEXT NOT NULL DEFAULT '',
  last_seen_version TEXT NOT NULL DEFAULT '',
  latest_version TEXT NOT NULL DEFAULT '',
  released_at INTEGER NOT NULL DEFAULT 0,
  release_url TEXT NOT NULL DEFAULT '',
  install_url TEXT NOT NULL DEFAULT '',
  checked_at INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT ''
);
INSERT INTO release_state(id) VALUES (1);
