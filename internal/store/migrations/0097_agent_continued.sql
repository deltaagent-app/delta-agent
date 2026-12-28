-- A stopped (cancelled) turn keeps the text its reader had as the turn's
-- assistant message. Later turns do not send that pair to the provider
-- until the person continues from it, which sets this on the opener.
ALTER TABLE agent_message ADD COLUMN continued INTEGER NOT NULL DEFAULT 0;
