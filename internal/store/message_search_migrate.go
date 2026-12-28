package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"
)

// fillMessageSearchBatch is how many message rowids one statement of
// fillMessageSearch covers, and fillMessageSearchProgress how often it logs.
// Vars so tests can shrink them.
var (
	fillMessageSearchBatch    int64 = 20000
	fillMessageSearchProgress       = 10 * time.Second
)

// fillMessageSearch indexes every message in the external-content
// message_fts that migration 77 creates empty. It runs in the migration's
// transaction, so an interrupted fill rolls back with the new table and the
// next start does it again. It inserts in rowid order, which is the order
// FTS5 appends fastest, a batch of rowids per statement, and logs how far it
// got about every fillMessageSearchProgress: on a database with a gigabyte of
// messages the fill takes minutes and the server is not listening yet.
func fillMessageSearch(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	var lo, hi, total int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(rowid), 0), COALESCE(MAX(rowid), 0), COUNT(*) FROM message`).
		Scan(&lo, &hi, &total); err != nil {
		return fmt.Errorf("fill message search: %w", err)
	}
	if total == 0 {
		return nil
	}
	log.Info("rebuilding the message search index without its own copy of every message; this takes a few minutes on a large database",
		"messages", total)
	started := time.Now()
	logged := started
	var indexed int64
	for from := lo; from <= hi; from += fillMessageSearchBatch {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO message_fts(rowid, content)
			SELECT rowid, content FROM message WHERE rowid >= ? AND rowid < ? ORDER BY rowid`,
			from, from+fillMessageSearchBatch)
		if err != nil {
			return fmt.Errorf("fill message search: rowids from %d: %w", from, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("fill message search: %w", err)
		}
		indexed += n
		if now := time.Now(); now.Sub(logged) >= fillMessageSearchProgress {
			log.Info("rebuilding the message search index",
				"indexed", indexed, "messages", total, "percent", indexed*100/total,
				"elapsed", now.Sub(started).Round(time.Second))
			logged = now
		}
	}
	var free, pageSize int64
	if err := tx.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&free); err != nil {
		return fmt.Errorf("fill message search: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize); err != nil {
		return fmt.Errorf("fill message search: %w", err)
	}
	log.Info("message search index rebuilt; the pages of the dropped copy stay free inside the database file, which `delta-agent db compact` (server stopped) shrinks",
		"messages", indexed, "took", time.Since(started).Round(time.Millisecond), "free_bytes", free*pageSize)
	return nil
}
