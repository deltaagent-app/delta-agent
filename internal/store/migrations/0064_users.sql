-- User accounts and roles.
--
-- Additive, in-place upgrade: three new tables and five new columns.
--
--   * app_user is a person who signs in: a username (lower case, unique), a
--     display name, a role (admin, operator or viewer) and a password hash
--     (PBKDF2-HMAC-SHA512, empty for an account that cannot sign in with a
--     password). disabled_at set means the account cannot sign in and its
--     sessions and tokens stop working. While the table is empty Platform
--     runs as before: one operator token, or no sign-in at all.
--   * user_session is a browser's sign-in, by the SHA-256 of its cookie.
--   * user_token is a personal API token, by the SHA-256 of the token; the
--     token itself is shown once, when it is made. prefix is its first
--     characters, so the owner can tell their tokens apart.
--   * event.actor_id and event.actor_name record the person behind a
--     timeline event: a user's id and their display name at the time, or
--     "operator" for the shared operator token once accounts exist. Both stay
--     NULL for events nobody signed in caused (an agent, a schedule, the
--     server itself) and for every event from before accounts.
--   * message.actor_id and message.actor_name do the same for a message a
--     person caused: a follow-up they sent, or a status line their action
--     wrote ("Marked done"). An agent's own reply never carries one.
--   * task.created_by_user_id is the user who briefed a task.
--
-- No foreign keys, like the other tables: deleting a user removes its
-- sessions and tokens in the store, and keeps its name on the timeline.

CREATE TABLE IF NOT EXISTS app_user (
  id            TEXT PRIMARY KEY,
  username      TEXT NOT NULL UNIQUE,
  display_name  TEXT NOT NULL DEFAULT '',
  role          TEXT NOT NULL,          -- admin|operator|viewer
  password_hash TEXT NOT NULL DEFAULT '',
  disabled_at   INTEGER,
  last_seen_at  INTEGER,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS user_session (
  token_hash   TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL,
  user_agent   TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_user_session_user ON user_session(user_id);

CREATE TABLE IF NOT EXISTS user_token (
  id           TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL,
  name         TEXT NOT NULL,
  prefix       TEXT NOT NULL,
  token_hash   TEXT NOT NULL UNIQUE,
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER,
  expires_at   INTEGER
);

CREATE INDEX IF NOT EXISTS idx_user_token_user ON user_token(user_id);

ALTER TABLE event ADD COLUMN actor_id TEXT;
ALTER TABLE event ADD COLUMN actor_name TEXT;
ALTER TABLE message ADD COLUMN actor_id TEXT;
ALTER TABLE message ADD COLUMN actor_name TEXT;
ALTER TABLE task ADD COLUMN created_by_user_id TEXT;
