package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
)

// Erasing text from the database file takes three things SQLite does not
// do by default:
//
//   - A delete or an update leaves the freed cells and pages as they were,
//     so the old text stays in the file until the space is reused.
//     withSecureDelete zeroes them. It has to be on for every write of a
//     private row, not only its delete: an update (a turn settling, a new
//     title) frees the old cell, and a freed overflow page is only zeroed
//     then.
//   - A page split or merge moves cells between pages and leaves copies of
//     them in the page's unused gap, secure_delete or not. erase zeroes the
//     unused space of the private tables' pages (zeroUnusedSpace).
//   - The write-ahead log keeps every page image written since the last
//     checkpoint. erase ends with wipeLog.
//
// So every write to the private tables (privateTables) runs through
// withSecureDelete, and every deletion of their rows through erase.

// withSecureDelete runs fn in one transaction with SQLite's secure_delete
// on, so every cell and page the transaction frees is zeroed instead of left
// holding what it held, then puts back the setting the connection had. The
// setting belongs to the connection, and the store's one connection
// otherwise frees space as it is (cheaper for retention's large deletes).
// The call holds that connection from setting it to putting it back: no
// other statement runs with the setting changed meanwhile, and two calls
// cannot undo each other's. fn must use tx only; another call on the store
// would wait for the connection forever.
func (s *Store) withSecureDelete(ctx context.Context, fn func(tx *sql.Tx) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	var was int
	if err := conn.QueryRowContext(ctx, `PRAGMA secure_delete`).Scan(&was); err != nil {
		return err
	}
	if was != 1 {
		if _, err := conn.ExecContext(ctx, `PRAGMA secure_delete = ON`); err != nil {
			return err
		}
		defer func() {
			// After a cancelled ctx too: the transaction is over, the
			// connection is still held.
			_, err := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA secure_delete = `+strconv.Itoa(was))
			if err != nil {
				s.log.Warn("store: secure_delete stays on", "err", err)
			}
		}()
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// erase is withSecureDelete for a deletion of private rows: in the same
// transaction it zeroes the unused space of the private tables' pages, and
// once that committed, wipeLog takes the old page images out of the
// write-ahead log. Nothing is deleted unless all of it succeeds.
func (s *Store) erase(ctx context.Context, fn func(tx *sql.Tx) error) error {
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return zeroUnusedSpace(ctx, tx, privateTables)
	})
	if err != nil {
		return err
	}
	s.wipeLog(ctx)
	return nil
}

var errPageLayout = errors.New("unexpected b-tree page layout")

// zeroUnusedSpace zeroes, in every b-tree page of tables and their
// indexes, the bytes that hold no cell: the gap between the cell pointers
// and the cell content, and the bodies of free blocks. When SQLite splits
// or merges pages it rebuilds them from their cells without clearing that
// gap, so a page that still holds other rows can keep a copy of a moved or
// deleted cell. The pages are read and written through sqlite_dbpage within
// tx, which the b-tree layer sees as its own; a page with nothing to clear
// is not written. Overflow pages need nothing: secure_delete zeroes one when
// it is freed, and a chain's unused tail was zero when it was allocated.
func zeroUnusedSpace(ctx context.Context, tx *sql.Tx, tables []string) error {
	args := make([]any, len(tables))
	for i, t := range tables {
		args[i] = t
	}
	rows, err := tx.QueryContext(ctx, `SELECT rootpage FROM sqlite_schema
		WHERE tbl_name IN (`+placeholders(len(tables))+`) AND rootpage > 0`, args...)
	if err != nil {
		return err
	}
	var pending []int64
	for rows.Next() {
		var root int64
		if err := rows.Scan(&root); err != nil {
			_ = rows.Close()
			return err
		}
		pending = append(pending, root)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for len(pending) > 0 {
		pgno := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[pgno] {
			continue
		}
		seen[pgno] = true
		var page []byte
		if err := tx.QueryRowContext(ctx, `SELECT data FROM sqlite_dbpage WHERE pgno = ?`, pgno).Scan(&page); err != nil {
			return fmt.Errorf("read page %d: %w", pgno, err)
		}
		children, changed, err := clearPage(page, pgno == 1)
		if err != nil {
			return fmt.Errorf("page %d: %w", pgno, err)
		}
		pending = append(pending, children...)
		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE sqlite_dbpage SET data = ? WHERE pgno = ?`, page, pgno); err != nil {
				return fmt.Errorf("write page %d: %w", pgno, err)
			}
		}
	}
	return nil
}

// clearPage zeroes the unused space of one b-tree page in place (the
// layout is SQLite's file format, section 1.6) and returns the child pages
// of an interior page. It reports whether any byte changed, and refuses a
// page whose header or free-block chain points outside it.
func clearPage(page []byte, first bool) (children []int64, changed bool, err error) {
	hdr := 0
	if first {
		hdr = 100 // the database header
	}
	if len(page) < hdr+12 {
		return nil, false, errPageLayout
	}
	interior := false
	switch page[hdr] {
	case 2, 5:
		interior = true
	case 10, 13:
	default:
		return nil, false, fmt.Errorf("%w: type %d", errPageLayout, page[hdr])
	}
	u16 := func(at int) int { return int(binary.BigEndian.Uint16(page[at:])) }
	cells, content := u16(hdr+3), u16(hdr+5)
	if content == 0 {
		content = 65536
	}
	pointers := hdr + 8
	if interior {
		pointers = hdr + 12
	}
	gap := pointers + 2*cells
	if gap > content || content > len(page) {
		return nil, false, errPageLayout
	}
	if interior {
		for i := range cells {
			at := u16(pointers + 2*i)
			if at < content || at+4 > len(page) {
				return nil, false, errPageLayout
			}
			children = append(children, int64(binary.BigEndian.Uint32(page[at:])))
		}
		children = append(children, int64(binary.BigEndian.Uint32(page[hdr+8:])))
	}
	// Free blocks run in ascending order; each starts with the offset of
	// the next and its own size, which stay.
	type span struct{ from, to int }
	clear := []span{{gap, content}}
	for at, prev := u16(hdr+1), 0; at != 0; prev, at = at, u16(at) {
		if at <= prev || at < content || at+4 > len(page) {
			return nil, false, errPageLayout
		}
		size := u16(at + 2)
		if size < 4 || at+size > len(page) {
			return nil, false, errPageLayout
		}
		clear = append(clear, span{at + 4, at + size})
	}
	for _, sp := range clear {
		for i := sp.from; i < sp.to; i++ {
			if page[i] != 0 {
				page[i] = 0
				changed = true
			}
		}
	}
	return children, changed, nil
}

// wipeLog checkpoints the write-ahead log into the database and truncates
// it, so neither holds a page image from before the erasures that committed
// first: the database file gets the zeroed pages, and the log is emptied. A
// reader holds both back: a running backup's read-only connection
// (openAside), which runs the checkpoint when it closes, or one in another
// process, after which the next wipeLog, a backup's end or the server's
// close (SQLite checkpoints on the last close) completes it.
func (s *Store) wipeLog(ctx context.Context) {
	want := s.wipe.erased.Add(1)
	if s.wipe.asides.Load() > 0 {
		return
	}
	s.checkpointLog(ctx, want)
}

// checkpointLog runs a TRUNCATE checkpoint and records that it covered the
// erasures counted up to want. A cancelled ctx does not stop it: the
// erasure it completes has committed.
func (s *Store) checkpointLog(ctx context.Context, want int64) {
	var busy, frames, done int
	err := s.db.QueryRowContext(context.WithoutCancel(ctx), `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &done)
	if err != nil || busy != 0 {
		s.log.Warn("store: write-ahead log not truncated after an erasure; a reader holds it",
			"err", err, "frames", frames, "copied", done)
		return
	}
	for {
		have := s.wipe.wiped.Load()
		if have >= want || s.wipe.wiped.CompareAndSwap(have, want) {
			return
		}
	}
}

// openAside opens a second, read-only connection to the database for a
// backup that leaves the store's connection free; close it with done. Its
// read transaction keeps the write-ahead log from being truncated, so
// wipeLog leaves the checkpoint to done instead of waiting on the busy
// timeout with the store's connection held.
func (s *Store) openAside(ctx context.Context) (ro *Store, done func(), err error) {
	// Counted before the connection opens and after it closes, so a
	// wipeLog in between always finds it.
	s.wipe.asides.Add(1)
	end := func() {
		if s.wipe.asides.Add(-1) == 0 {
			if want := s.wipe.erased.Load(); s.wipe.wiped.Load() < want {
				s.checkpointLog(ctx, want)
			}
		}
	}
	ro, err = OpenReadOnly(ctx, s.path)
	if err != nil {
		end()
		return nil, nil, err
	}
	return ro, func() { _ = ro.Close(); end() }, nil
}
