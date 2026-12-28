-- Passkeys and single sign-on beside passwords.
--
-- Additive, in-place upgrade: three columns and three tables. Nothing that
-- exists changes meaning: every account keeps its password, has no passkey
-- and no linked identity, and every session reads as a password sign-in.
--
--   * app_user.email is an optional address, stored lower case and unique
--     when set. Single sign-on links an account it has not seen by it, when
--     the provider marks its email verified.
--   * app_user.recovery_until is the end of a password's recovery window:
--     a password an admin or `platform user` set signs in on its own until
--     then, even where a passkey or single sign-on is required or the
--     account has passkeys. NULL: no window.
--   * user_session.method is how the session signed in: password,
--     password+passkey, passkey or oidc.
--   * user_passkey is one WebAuthn credential of an account: its id and
--     COSE public key (both base64url), the algorithm, the signature counter
--     the authenticator last sent, the relying party (the host name it was
--     made at; it works only there), and what the browser said of it.
--   * user_identity is an account's identity at an OpenID Connect provider,
--     by issuer and subject, with the email the provider last named.
--   * auth_secret holds sign-in credentials Platform keeps for itself,
--     sealed with the secrets key like a connection value: the OIDC client
--     secret, under name 'oidc_client_secret'.
--
-- No foreign keys, like the other tables: deleting a user removes its
-- passkeys and identities in the store.

ALTER TABLE app_user ADD COLUMN email TEXT NOT NULL DEFAULT '';
ALTER TABLE app_user ADD COLUMN recovery_until INTEGER;
ALTER TABLE user_session ADD COLUMN method TEXT NOT NULL DEFAULT 'password';

CREATE UNIQUE INDEX IF NOT EXISTS idx_app_user_email ON app_user(email) WHERE email <> '';

CREATE TABLE IF NOT EXISTS user_passkey (
  id            TEXT PRIMARY KEY,
  user_id       TEXT NOT NULL,
  credential_id TEXT NOT NULL UNIQUE,
  public_key    TEXT NOT NULL,
  algorithm     INTEGER NOT NULL,
  sign_count    INTEGER NOT NULL DEFAULT 0,
  rp_id         TEXT NOT NULL,
  name          TEXT NOT NULL,
  transports    TEXT NOT NULL DEFAULT '',
  discoverable  INTEGER NOT NULL DEFAULT 0,
  backed_up     INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL,
  last_used_at  INTEGER
);

CREATE INDEX IF NOT EXISTS idx_user_passkey_user ON user_passkey(user_id);

CREATE TABLE IF NOT EXISTS user_identity (
  id           TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL,
  issuer       TEXT NOT NULL,
  subject      TEXT NOT NULL,
  email        TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER,
  UNIQUE (issuer, subject)
);

CREATE INDEX IF NOT EXISTS idx_user_identity_user ON user_identity(user_id);

CREATE TABLE IF NOT EXISTS auth_secret (
  name       TEXT PRIMARY KEY,
  secret     TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
