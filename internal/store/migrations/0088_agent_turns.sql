-- Provider accounting belongs to the private turn, without a Work run.
ALTER TABLE agent_message ADD COLUMN usage_json TEXT;
ALTER TABLE agent_message ADD COLUMN failure TEXT NOT NULL DEFAULT '';
