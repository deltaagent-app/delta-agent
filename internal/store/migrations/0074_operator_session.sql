-- Browser sessions and one-time links for the operator token.
--
-- Additive, in-place upgrade: one new table.
--
-- A browser that presents the operator token used to keep the token itself in
-- its cookie. It now gets a random session, and a sign-in link carries a
-- random code that is exchanged for one, once. operator_session holds both:
--
--   * token_hash is the SHA-256 of the session or code.
--   * kind is 'session' (a cookie), 'link' (from `platform token url`) or
--     'first_link' (printed by the start that made the operator token, which
--     nobody has seen until the link is used).
--   * operator_sha256 is the SHA-256 of the operator token the row stands
--     for. A row for another token than the configured one opens nothing, so
--     a new operator token ends every session.
--   * sealed_token is that operator token sealed under a key derived from the
--     session or code itself, which is stored nowhere: the server reads it
--     only while the browser presents its cookie, to open the secrets key
--     after a restart. Empty for a link made without the token.

CREATE TABLE IF NOT EXISTS operator_session (
  token_hash      TEXT PRIMARY KEY,
  kind            TEXT NOT NULL,          -- session|link|first_link
  operator_sha256 TEXT NOT NULL,
  sealed_token    TEXT NOT NULL DEFAULT '',
  user_agent      TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  expires_at      INTEGER NOT NULL
);
