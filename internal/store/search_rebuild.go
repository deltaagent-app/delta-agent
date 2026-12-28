package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// searchIndexTables are the FTS5 tables in the schema. Backups leave them
// empty, and a restore or start fills them again from the base rows.
var searchIndexTables = []string{"task_fts", "message_fts", "library_fts"}

// searchIndexSourceQueries report whether each search table's source rows
// exist, for deciding whether an empty search table means an omitted index.
var searchIndexSourceQueries = map[string]string{
	"task_fts":    `SELECT EXISTS(SELECT 1 FROM task)`,
	"message_fts": `SELECT EXISTS(SELECT 1 FROM message)`,
	"library_fts": `SELECT EXISTS(SELECT 1 FROM skill UNION ALL SELECT 1 FROM memory UNION ALL SELECT 1 FROM artifact)`,
}

type sqlRowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// tableExists reports whether name is a table or virtual table in the
// database.
func tableExists(ctx context.Context, q sqlRowQueryer, name string) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx,
		`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ensureSearchIndex rebuilds the search index when a search table is empty
// while its source rows exist. A backup omits the index on purpose; restoring
// one leaves these tables empty and this fills them before the store serves
// queries. A database with any rows already indexed is left alone; the
// artifact backfill fills a partially indexed library.
func (s *Store) ensureSearchIndex(ctx context.Context) error {
	needs, err := s.searchIndexNeedsRebuild(ctx)
	if err != nil {
		return wrap("check search index", err)
	}
	if !needs {
		return nil
	}
	if err := s.RebuildSearchIndex(ctx); err != nil {
		return err
	}
	return nil
}

// searchIndexNeedsRebuild reports whether a search table indexes no row while
// its source rows exist. It asks the table's docsize shadow table, which has
// a row for each indexed row: a query on the table itself would read an
// external-content table's rows from the table it indexes (message_fts reads
// message), which has them whether they are indexed or not.
func (s *Store) searchIndexNeedsRebuild(ctx context.Context) (bool, error) {
	for _, name := range searchIndexTables {
		exists, err := tableExists(ctx, s.db, name)
		if err != nil {
			return false, err
		}
		if !exists {
			continue
		}
		source := searchIndexSourceQueries[name]
		if source == "" {
			continue
		}
		var sourceHas, indexHas bool
		query := `SELECT (` + source + `), EXISTS(SELECT 1 FROM ` + name + `_docsize)`
		if err := s.db.QueryRowContext(ctx, query).Scan(&sourceHas, &indexHas); err != nil {
			return false, err
		}
		if sourceHas && !indexHas {
			return true, nil
		}
	}
	return false, nil
}

// RebuildSearchIndex empties and refills task_fts, message_fts and library_fts
// from their base rows. Only tables that exist in the database's schema are
// touched, so it also works on an older backup before it is migrated: there
// message_fts may still be the regular FTS5 table that kept its own copy of
// each message (before migration 0077), which is filled with that copy.
func (s *Store) RebuildSearchIndex(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("rebuild search index", err)
	}
	defer func() { _ = tx.Rollback() }()

	hasTask, err := tableExists(ctx, tx, "task_fts")
	if err != nil {
		return wrap("rebuild search index", err)
	}
	hasMessage, err := tableExists(ctx, tx, "message_fts")
	if err != nil {
		return wrap("rebuild search index", err)
	}
	hasLibrary, err := tableExists(ctx, tx, "library_fts")
	if err != nil {
		return wrap("rebuild search index", err)
	}

	if hasTask {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_fts`); err != nil {
			return wrap("rebuild search index", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO task_fts(id, title, prompt) SELECT id, title, prompt FROM task`); err != nil {
			return wrap("rebuild search index", err)
		}
	}
	if hasMessage {
		// A regular FTS5 table has a content shadow table; the
		// external-content one reads message instead.
		copied, err := tableExists(ctx, tx, "message_fts_content")
		if err != nil {
			return wrap("rebuild search index", err)
		}
		if copied {
			if _, err := tx.ExecContext(ctx, `DELETE FROM message_fts`); err != nil {
				return wrap("rebuild search index", err)
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO message_fts(rowid, id, run_id, content)
				 SELECT rowid, id, run_id, content FROM message ORDER BY rowid`); err != nil {
				return wrap("rebuild search index", err)
			}
		} else if _, err := tx.ExecContext(ctx,
			`INSERT INTO message_fts(message_fts) VALUES ('rebuild')`); err != nil {
			return wrap("rebuild search index", err)
		}
	}
	if hasLibrary {
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_fts`); err != nil {
			return wrap("rebuild search index", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_fts(kind, id, title, body)
			SELECT 'skill', id, name,
			       description || char(10) || when_to_use || char(10) || tags || char(10) || instructions
			FROM skill`); err != nil {
			return wrap("rebuild search index", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_fts(kind, id, title, body)
			SELECT 'memory', id, '', content || char(10) || when_to_use || char(10) || tags
			FROM memory`); err != nil {
			return wrap("rebuild search index", err)
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT id, title, description, html FROM artifact ORDER BY rowid`)
		if err != nil {
			return wrap("rebuild search index", err)
		}
		type artifactRow struct{ id, title, description, doc string }
		var artifacts []artifactRow
		for rows.Next() {
			var a artifactRow
			if err := rows.Scan(&a.id, &a.title, &a.description, &a.doc); err != nil {
				_ = rows.Close()
				return wrap("rebuild search index", err)
			}
			artifacts = append(artifacts, a)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return wrap("rebuild search index", err)
		}
		if err := rows.Close(); err != nil {
			return wrap("rebuild search index", err)
		}
		for _, a := range artifacts {
			if err := indexArtifact(ctx, tx, a.id, a.title, a.description, a.doc); err != nil {
				return err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return wrap("rebuild search index", err)
	}
	return nil
}

// stripSearchIndex empties the search tables in a database copy without
// iterating their rows: it drops each FTS5 table and creates it again from
// the statement the copy's own schema records, so a copy at an older schema
// keeps its own kind of table, then VACUUMs so the freed pages leave the file
// before it is compressed. Tables absent from an older schema are left
// alone. Triggers that write a dropped table (message_fts's, on message) name
// it only in their bodies and survive.
func stripSearchIndex(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("strip search index: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, name := range searchIndexTables {
		var ddl string
		err := tx.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&ddl)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("strip search index: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE `+name); err != nil {
			return fmt.Errorf("strip search index: drop %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("strip search index: recreate %s: %w", name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("strip search index: %w", err)
	}
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("strip search index: vacuum: %w", err)
	}
	return nil
}
