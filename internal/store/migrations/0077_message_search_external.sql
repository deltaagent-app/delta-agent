-- The message search index reads its text from message instead of keeping
-- a copy of its own.
--
-- In-place upgrade: message_fts is dropped and created again; no other table
-- changes.
--
-- Since 0003 message_fts was a regular FTS5 table, which stores every indexed
-- value again in message_fts_content: a second full copy of every message,
-- about as large as the message table itself. As an external-content table
-- (content='message') it keeps only the index, and snippet() reads the text
-- from the message row with the same rowid. message rowids are implicit, and
-- VACUUM and VACUUM INTO keep them because message has indexes.
--
-- The index now follows message through the triggers below, so no Go code
-- writes message_fts rows any more. FTS5 must be told an external row's old
-- text to delete it, and fails a delete of a row it never indexed as a
-- corrupt index ("database disk image is malformed"). The delete triggers
-- therefore delete only a row the index holds (message_fts_docsize has one
-- row per indexed rowid), so a message missing from the index, such as one
-- stored while a restored copy's omitted index was still empty, never blocks
-- deleting or rewriting it.
--
-- The store fills the new index after this script, in the same transaction,
-- in batches with progress logged (fillMessageSearch in
-- message_search_migrate.go): on a large database that takes minutes. The
-- dropped table's pages stay free inside the file until `platform db compact`
-- shrinks it.
DROP TABLE IF EXISTS message_fts;

CREATE VIRTUAL TABLE message_fts USING fts5(content, content='message', content_rowid='rowid');

CREATE TRIGGER message_fts_insert AFTER INSERT ON message BEGIN
  INSERT INTO message_fts(rowid, content) VALUES (new.rowid, new.content);
END;

CREATE TRIGGER message_fts_delete AFTER DELETE ON message
WHEN EXISTS (SELECT 1 FROM message_fts_docsize WHERE id = old.rowid) BEGIN
  INSERT INTO message_fts(message_fts, rowid, content) VALUES ('delete', old.rowid, old.content);
END;

CREATE TRIGGER message_fts_update AFTER UPDATE OF content ON message
WHEN old.content IS NOT new.content BEGIN
  INSERT INTO message_fts(message_fts, rowid, content)
    SELECT 'delete', old.rowid, old.content
    WHERE EXISTS (SELECT 1 FROM message_fts_docsize WHERE id = old.rowid);
  INSERT INTO message_fts(rowid, content) VALUES (new.rowid, new.content);
END;
