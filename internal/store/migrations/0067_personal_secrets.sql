-- Personal secrets.
--
-- Additive, in-place upgrade: one column, and the secret names' unique index
-- widened to include it.
--
--   * secret.owner_user_id names the account a personal secret belongs to;
--     '' for every project and shared secret, as before. A personal secret
--     has project_id '' and a scope like a shared one (all projects, or the
--     ones in secret_project), and only tasks of its owner can read it. Its
--     name is unique per owner, so the index that kept names unique per
--     project (shared secrets being project '') now keys on the owner too.
--     Every existing row has owner '', so the wider index holds them all.
--
-- The secrets key's slots (one per admin, under their password) are not
-- here: they live in the key file beside the operator token's wrapping, so
-- a database backup still opens nothing on its own.

ALTER TABLE secret ADD COLUMN owner_user_id TEXT NOT NULL DEFAULT '';

DROP INDEX IF EXISTS idx_secret_project_name;

CREATE UNIQUE INDEX IF NOT EXISTS idx_secret_owner_project_name
  ON secret(owner_user_id, project_id, name COLLATE NOCASE);
