-- Give every run its own Platform API credential.
--
-- The agent's shell receives a random task-scoped token instead of the
-- operator's token. Only its SHA-256 (hex) is stored, so a database copy does
-- not reveal a usable credential. The token is accepted while the run has not
-- ended; the API refuses the human-gate endpoints to it. Older rows and runs
-- that predate this migration keep NULL. Additive and safe on an existing
-- database.

ALTER TABLE run ADD COLUMN api_token_hash TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS run_api_token_hash
    ON run(api_token_hash) WHERE api_token_hash IS NOT NULL;
