-- Search over the project library: artifacts, skills and memories.
--
-- library_fts is a regular FTS5 table (it stores its own content), like
-- task_fts and message_fts. Skills and memories are kept in sync by the
-- triggers below, so every write path (the API, learnings, built-in seeding,
-- import, project delete) is covered without store code. Artifacts are indexed
-- by the store instead: their body is HTML, and the store indexes the visible
-- text, not the markup and inline CSS. The delete trigger still removes an
-- artifact's row, and the store fills rows that are missing when it opens, so
-- the backfill of existing artifacts happens on first start after upgrade.
--
-- kind is "artifact", "skill" or "memory"; id is the row's primary key.

CREATE VIRTUAL TABLE IF NOT EXISTS library_fts USING fts5(
  kind UNINDEXED,
  id UNINDEXED,
  title,
  body
);

CREATE TRIGGER IF NOT EXISTS skill_library_fts_ai AFTER INSERT ON skill BEGIN
  INSERT INTO library_fts(kind, id, title, body)
  VALUES ('skill', new.id, new.name,
          new.description || char(10) || new.when_to_use || char(10) ||
          new.tags || char(10) || new.instructions);
END;

CREATE TRIGGER IF NOT EXISTS skill_library_fts_au AFTER UPDATE ON skill BEGIN
  DELETE FROM library_fts WHERE kind = 'skill' AND id = old.id;
  INSERT INTO library_fts(kind, id, title, body)
  VALUES ('skill', new.id, new.name,
          new.description || char(10) || new.when_to_use || char(10) ||
          new.tags || char(10) || new.instructions);
END;

CREATE TRIGGER IF NOT EXISTS skill_library_fts_ad AFTER DELETE ON skill BEGIN
  DELETE FROM library_fts WHERE kind = 'skill' AND id = old.id;
END;

CREATE TRIGGER IF NOT EXISTS memory_library_fts_ai AFTER INSERT ON memory BEGIN
  INSERT INTO library_fts(kind, id, title, body)
  VALUES ('memory', new.id, '',
          new.content || char(10) || new.when_to_use || char(10) || new.tags);
END;

CREATE TRIGGER IF NOT EXISTS memory_library_fts_au AFTER UPDATE ON memory BEGIN
  DELETE FROM library_fts WHERE kind = 'memory' AND id = old.id;
  INSERT INTO library_fts(kind, id, title, body)
  VALUES ('memory', new.id, '',
          new.content || char(10) || new.when_to_use || char(10) || new.tags);
END;

CREATE TRIGGER IF NOT EXISTS memory_library_fts_ad AFTER DELETE ON memory BEGIN
  DELETE FROM library_fts WHERE kind = 'memory' AND id = old.id;
END;

CREATE TRIGGER IF NOT EXISTS artifact_library_fts_ad AFTER DELETE ON artifact BEGIN
  DELETE FROM library_fts WHERE kind = 'artifact' AND id = old.id;
END;

INSERT INTO library_fts(kind, id, title, body)
SELECT 'skill', id, name,
       description || char(10) || when_to_use || char(10) || tags || char(10) || instructions
FROM skill;

INSERT INTO library_fts(kind, id, title, body)
SELECT 'memory', id, '', content || char(10) || when_to_use || char(10) || tags
FROM memory;
