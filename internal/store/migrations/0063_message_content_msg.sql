-- A status line's wording for the panel.
--
-- Additive, in-place upgrade. Platform writes status lines into a task's
-- conversation (role system, kind status) in English. content keeps that
-- English: search, exports and the CLI read it. content_msg adds the line as
-- the panel's catalogue words it, a JSON {"code": "server.status.…",
-- "params": {…}}, so the panel shows the line in its own language. Rows
-- written before, and every other message, have none and show content.

ALTER TABLE message ADD COLUMN content_msg TEXT;
