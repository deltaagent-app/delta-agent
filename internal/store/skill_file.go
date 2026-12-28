package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"

	"deltaagent.app/delta-agent/internal/model"
)

// ReplaceSkillFiles makes files the complete set of a skill's supporting
// files: rows not in files are removed, changed rows rewritten. It reports
// whether the set differs from what was stored. Size and SHA256 are computed
// from Data.
func (s *Store) ReplaceSkillFiles(ctx context.Context, skillID string, files []model.SkillFile) (bool, error) {
	if skillID == "" {
		return false, errors.New("store: replace skill files: skill id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, wrapID("replace skill files", skillID, err)
	}
	defer func() { _ = tx.Rollback() }()

	type stored struct {
		sha        string
		executable bool
	}
	current := map[string]stored{}
	rows, err := tx.QueryContext(ctx,
		`SELECT path, sha256, executable FROM skill_file WHERE skill_id = ?`, skillID)
	if err != nil {
		return false, wrapID("replace skill files", skillID, err)
	}
	for rows.Next() {
		var (
			path, sha string
			exec      int
		)
		if err := rows.Scan(&path, &sha, &exec); err != nil {
			rows.Close()
			return false, wrapID("replace skill files", skillID, err)
		}
		current[path] = stored{sha: sha, executable: exec != 0}
	}
	if err := rows.Close(); err != nil {
		return false, wrapID("replace skill files", skillID, err)
	}

	changed := false
	keep := make(map[string]bool, len(files))
	for _, f := range files {
		if f.Path == "" || keep[f.Path] {
			return false, errors.New("store: replace skill files: empty or duplicate path")
		}
		keep[f.Path] = true
		sum := sha256.Sum256(f.Data)
		sha := hex.EncodeToString(sum[:])
		if have, ok := current[f.Path]; ok && have.sha == sha && have.executable == f.Executable {
			continue
		}
		changed = true
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO skill_file (skill_id, path, executable, size, sha256, data)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (skill_id, path) DO UPDATE SET
			  executable = excluded.executable, size = excluded.size,
			  sha256 = excluded.sha256, data = excluded.data`,
			skillID, f.Path, boolInt(f.Executable), len(f.Data), sha, f.Data); err != nil {
			return false, wrapID("replace skill files", skillID, err)
		}
	}
	for path := range current {
		if keep[path] {
			continue
		}
		changed = true
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM skill_file WHERE skill_id = ? AND path = ?`, skillID, path); err != nil {
			return false, wrapID("replace skill files", skillID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, wrapID("replace skill files", skillID, err)
	}
	return changed, nil
}

// ListSkillFiles returns a skill's supporting files with their bytes, in path
// order.
func (s *Store) ListSkillFiles(ctx context.Context, skillID string) ([]model.SkillFile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, executable, size, sha256, data
		FROM skill_file WHERE skill_id = ? ORDER BY path ASC`, skillID)
	if err != nil {
		return nil, wrapID("list skill files", skillID, err)
	}
	defer rows.Close()
	out := make([]model.SkillFile, 0)
	for rows.Next() {
		var (
			f    model.SkillFile
			exec int
		)
		if err := rows.Scan(&f.Path, &exec, &f.Size, &f.SHA256, &f.Data); err != nil {
			return nil, wrapID("list skill files", skillID, err)
		}
		f.Executable = exec != 0
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list skill files", skillID, err)
	}
	return out, nil
}

// ListSkillFileInfo returns a skill's supporting files without their bytes
// (Data is nil), in path order.
func (s *Store) ListSkillFileInfo(ctx context.Context, skillID string) ([]model.SkillFile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, executable, size, sha256
		FROM skill_file WHERE skill_id = ? ORDER BY path ASC`, skillID)
	if err != nil {
		return nil, wrapID("list skill file info", skillID, err)
	}
	defer rows.Close()
	out := make([]model.SkillFile, 0)
	for rows.Next() {
		var (
			f    model.SkillFile
			exec int
		)
		if err := rows.Scan(&f.Path, &exec, &f.Size, &f.SHA256); err != nil {
			return nil, wrapID("list skill file info", skillID, err)
		}
		f.Executable = exec != 0
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list skill file info", skillID, err)
	}
	return out, nil
}

// GetSkillFile returns one supporting file of a skill with its bytes, or
// ErrNotFound.
func (s *Store) GetSkillFile(ctx context.Context, skillID, path string) (*model.SkillFile, error) {
	var (
		f    model.SkillFile
		exec int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT path, executable, size, sha256, data
		FROM skill_file WHERE skill_id = ? AND path = ?`, skillID, path).
		Scan(&f.Path, &exec, &f.Size, &f.SHA256, &f.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, wrapID("get skill file", skillID, err)
	}
	f.Executable = exec != 0
	return &f, nil
}
