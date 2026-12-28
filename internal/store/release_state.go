package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// GetReleaseState returns the single release-state row. A missing row reads as
// the zero state (the migration seeds it, so this only survives an odd
// restore).
func (s *Store) GetReleaseState(ctx context.Context) (model.ReleaseState, error) {
	var (
		rs                    model.ReleaseState
		releasedAt, checkedAt int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT last_run_version, last_seen_version, latest_version, released_at,
		       release_url, install_url, checked_at, last_error
		FROM release_state WHERE id = 1`).Scan(
		&rs.LastRunVersion, &rs.LastSeenVersion, &rs.LatestVersion, &releasedAt,
		&rs.ReleaseURL, &rs.InstallURL, &checkedAt, &rs.LastError)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.ReleaseState{}, nil
		}
		return model.ReleaseState{}, wrap("get release state", err)
	}
	rs.ReleasedAt = timeFromMillisOrZero(releasedAt)
	rs.CheckedAt = timeFromMillisOrZero(checkedAt)
	return rs, nil
}

// SaveReleaseState replaces the single release-state row.
func (s *Store) SaveReleaseState(ctx context.Context, rs model.ReleaseState) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO release_state(id, last_run_version, last_seen_version, latest_version,
		                          released_at, release_url, install_url, checked_at, last_error)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		  last_run_version = excluded.last_run_version,
		  last_seen_version = excluded.last_seen_version,
		  latest_version = excluded.latest_version,
		  released_at = excluded.released_at,
		  release_url = excluded.release_url,
		  install_url = excluded.install_url,
		  checked_at = excluded.checked_at,
		  last_error = excluded.last_error`,
		rs.LastRunVersion, rs.LastSeenVersion, rs.LatestVersion,
		millisOrZero(rs.ReleasedAt), rs.ReleaseURL, rs.InstallURL,
		millisOrZero(rs.CheckedAt), rs.LastError)
	if err != nil {
		return wrap("save release state", err)
	}
	return nil
}

func timeFromMillisOrZero(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return fromMillis(ms)
}
