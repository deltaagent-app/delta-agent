-- usage_limited marks a task that stopped because its agent account hit a
-- plan usage limit. The task page then offers to switch it to another
-- subscription and model, which starts a fresh run.
ALTER TABLE task ADD COLUMN usage_limited INTEGER NOT NULL DEFAULT 0;
