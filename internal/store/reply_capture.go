package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ReplyBlock names one control block of an agent's reply: the block at Index
// (from 0) among those of Module in the reply SourceKey of a run's log.
type ReplyBlock struct {
	RunID     string
	SourceKey string
	Module    string
	Index     int
}

// ErrReplyBlockApplied refuses a write for a block that was applied before.
var ErrReplyBlockApplied = errors.New("store: this block of the reply was applied before")

// ReplyCaptured reports how much of a reply's blocks of a module was handled
// before: blocks counts them from the first, and done says that nothing is
// left. at is the reply's own time, zero when its log gives none.
//
// A resumed run shares its session's log, and so its source keys, with the
// attempts before it: what one of those handled counts too. Other runs never
// do, because some agents number their replies from 1 in every session. A
// run that was live when migration 0138 came has no rows for what an older
// build handled; run.captured_until answers for those.
func (s *Store) ReplyCaptured(ctx context.Context, runID, sourceKey, module string, at time.Time) (blocks int, done bool, err error) {
	if sourceKey == "" {
		return 0, false, nil
	}
	err = s.db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(c.blocks), 0), COALESCE(MAX(c.done), 0)
		FROM run me
		JOIN run r ON r.task_id = me.task_id AND (r.id = me.id
			OR (me.resumed = 1 AND me.agent_session_id <> '' AND r.agent_session_id = me.agent_session_id))
		JOIN reply_capture c ON c.run_id = r.id AND c.source_key = ? AND c.module = ?
		WHERE me.id = ?`, sourceKey, module, runID).Scan(&blocks, &done)
	if err != nil {
		return 0, false, wrapID("reply captured in run", runID, err)
	}
	if done || blocks > 0 {
		return blocks, done, nil
	}
	var until sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT captured_until FROM run WHERE id = ?`, runID).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !until.Valid) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, wrapID("reply captured in run", runID, err)
	}
	if !at.IsZero() && toMillis(at) <= until.Int64 {
		return 0, true, nil
	}
	// A log without times: the row the older build stored has one.
	err = s.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM message WHERE run_id = ? AND source_key = ? AND created_at <= ?)`,
		runID, sourceKey, until.Int64).Scan(&done)
	if err != nil {
		return 0, false, wrapID("reply captured in run", runID, err)
	}
	return 0, done, nil
}

// MarkReplyBlock records a block that was handled without an artifact write:
// it changed nothing, or was refused. Marking it again changes nothing.
func (s *Store) MarkReplyBlock(ctx context.Context, b ReplyBlock) error {
	if b.SourceKey == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("mark reply block of run", b.RunID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := claimReplyBlock(ctx, tx, &b); err != nil && !errors.Is(err, ErrReplyBlockApplied) {
		return err
	}
	if err := tx.Commit(); err != nil {
		return wrapID("mark reply block of run", b.RunID, err)
	}
	return nil
}

// MarkReplyCaptured records that nothing of a module's blocks in a reply is
// left to handle. A reply without a source key cannot be told apart from
// another one and is not marked.
func (s *Store) MarkReplyCaptured(ctx context.Context, runID, sourceKey, module string) error {
	if sourceKey == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO reply_capture (run_id, source_key, module, done) VALUES (?, ?, ?, 1)
		ON CONFLICT (run_id, source_key, module) DO UPDATE SET done = 1`,
		runID, sourceKey, module); err != nil {
		return wrapID("mark reply captured in run", runID, err)
	}
	return nil
}

// claimReplyBlock marks b inside the transaction that applies it, so a block
// is applied and marked or neither, and a second reader of the same log is
// refused with ErrReplyBlockApplied. A nil b claims nothing.
func claimReplyBlock(ctx context.Context, tx *sql.Tx, b *ReplyBlock) error {
	if b == nil || b.SourceKey == "" {
		return nil
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO reply_capture (run_id, source_key, module, blocks) VALUES (?, ?, ?, ?)
		ON CONFLICT (run_id, source_key, module) DO UPDATE SET blocks = excluded.blocks
		WHERE reply_capture.done = 0 AND reply_capture.blocks < excluded.blocks`,
		b.RunID, b.SourceKey, b.Module, b.Index+1)
	if err != nil {
		return wrapID("claim reply block of run", b.RunID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("claim reply block of run", b.RunID, err)
	}
	if n == 0 {
		return ErrReplyBlockApplied
	}
	return nil
}
