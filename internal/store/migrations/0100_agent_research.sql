-- Web research of private Agent threads. research is the owner's switch on
-- the thread, off until they turn it on: only then do its turns search and
-- read public web pages.
ALTER TABLE agent_thread ADD COLUMN research INTEGER NOT NULL DEFAULT 0;

-- What one turn's research did, as JSON on its opening message: the search
-- queries and, per page, its address and whether it was read, refused or
-- failed and why. Page titles and text are never stored.
ALTER TABLE agent_message ADD COLUMN research_json TEXT;
