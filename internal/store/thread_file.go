package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrThreadFilesFull refuses a file past the thread's limit.
var ErrThreadFilesFull = errors.New("thread holds the most files it can")

// NewThreadFile is a file read and profiled by the caller. Content is the
// text without a byte-order mark; Size counts the bytes uploaded.
type NewThreadFile struct {
	Name, Kind, Content string
	Size                int64
	Profile             model.FileProfile
}

// ThreadFileContent is a stored file with its text, for a turn or Inspect.
type ThreadFileContent struct {
	model.AgentFile
	Content string
}

const threadFileCols = "id, name, kind, size, created_at, profile_json"

func scanThreadFile(row rowScanner, content *string) (model.AgentFile, error) {
	var f model.AgentFile
	var created int64
	var profile string
	dest := []any{&f.ID, &f.Name, &f.Kind, &f.Size, &created, &profile}
	if content != nil {
		dest = append(dest, content)
	}
	err := row.Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	if err != nil {
		return f, err
	}
	f.CreatedAt = fromMillis(created)
	return f, json.Unmarshal([]byte(profile), &f.Profile)
}

// AddThreadFile stores a file in the owner's thread under a name no other
// file of the thread has, as one change of the thread. An archived thread
// takes no files; a full one refuses with ErrThreadFilesFull.
func (s *Store) AddThreadFile(ctx context.Context, owner, id string, in NewThreadFile, limit int) (*model.AgentFile, error) {
	profile, err := json.Marshal(in.Profile)
	if err != nil {
		return nil, err
	}
	fileID, err := newID("tfl")
	if err != nil {
		return nil, err
	}
	var out model.AgentFile
	_, _, err = s.changeThread(ctx, owner, id, "file.added", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.Archived {
			return false, ErrThreadConflict
		}
		names := map[string]bool{}
		rows, err := tx.QueryContext(ctx, "SELECT name FROM agent_file WHERE thread_id = ?", id)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return false, err
			}
			names[name] = true
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return false, err
		}
		if len(names) >= limit {
			return false, ErrThreadFilesFull
		}
		out, err = scanThreadFile(tx.QueryRowContext(ctx, `INSERT INTO agent_file
			(id, thread_id, name, kind, size, content, profile_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING `+threadFileCols,
			fileID, id, freeName(names, in.Name), in.Kind, in.Size, in.Content, string(profile), time.Now().UnixMilli()), nil)
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// freeName numbers a name another file of the thread already has:
// "data.csv", "data (2).csv".
func freeName(taken map[string]bool, name string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("%s (%d)%s", base, n, ext)
	}
	return name
}

// ListThreadFiles returns the owner's files of a thread, oldest first,
// without their content.
func (s *Store) ListThreadFiles(ctx context.Context, owner, id string) ([]model.AgentFile, error) {
	files, err := s.threadFiles(ctx, owner, id, false)
	out := make([]model.AgentFile, len(files))
	for i, f := range files {
		out[i] = f.AgentFile
	}
	return out, err
}

// ThreadFileContents returns the owner's files of a thread with their
// text, oldest first: what the next turn may read.
func (s *Store) ThreadFileContents(ctx context.Context, owner, id string) ([]ThreadFileContent, error) {
	return s.threadFiles(ctx, owner, id, true)
}

func (s *Store) threadFiles(ctx context.Context, owner, id string, content bool) ([]ThreadFileContent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return nil, err
	}
	cols := threadFileCols
	if content {
		cols += ", content"
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+cols+` FROM agent_file WHERE thread_id = ? ORDER BY created_at, rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ThreadFileContent{}
	for rows.Next() {
		var f ThreadFileContent
		var text *string
		if content {
			text = &f.Content
		}
		if f.AgentFile, err = scanThreadFile(rows, text); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetThreadFile returns one of the owner's files with its text. Another
// owner's file, or one of another thread, is ErrNotFound.
func (s *Store) GetThreadFile(ctx context.Context, owner, id, fileID string) (*ThreadFileContent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := ownedThread(ctx, tx, owner, id); err != nil {
		return nil, err
	}
	var f ThreadFileContent
	f.AgentFile, err = scanThreadFile(tx.QueryRowContext(ctx, `SELECT `+threadFileCols+`, content FROM agent_file
		WHERE thread_id = ? AND id = ?`, id, fileID), &f.Content)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// DeleteThreadFile removes one of the owner's files, archived thread or
// not: taking data away is always allowed. It erases the content, so no
// copy is left in the database file or its write-ahead log.
func (s *Store) DeleteThreadFile(ctx context.Context, owner, id, fileID string) error {
	_, _, err := s.writeThread(ctx, s.erase, owner, id, "file.removed", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, "DELETE FROM agent_file WHERE thread_id = ? AND id = ?", id, fileID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return false, ErrNotFound
		}
		return err == nil, err
	})
	return err
}
