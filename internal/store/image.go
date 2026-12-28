package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const imageColumns = `id, COALESCE(project_id, ''), COALESCE(task_id, ''), name,
	mime, size, created_at`

// CreateImage stores an uploaded image. ID, MIME and data are required; Size
// is taken from data and CreatedAt defaults to now.
func (s *Store) CreateImage(ctx context.Context, img model.Image, data []byte) (*model.Image, error) {
	if img.ID == "" {
		id, err := newID("img")
		if err != nil {
			return nil, wrap("create image", err)
		}
		img.ID = id
	}
	if strings.TrimSpace(img.MIME) == "" {
		return nil, errors.New("store: create image: mime is required")
	}
	if len(data) == 0 {
		return nil, errors.New("store: create image: data is required")
	}
	img.Size = int64(len(data))
	if img.CreatedAt.IsZero() {
		img.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO image (id, project_id, task_id, name, mime, size, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		img.ID, nullString(img.ProjectID), nullString(img.TaskID), img.Name,
		img.MIME, img.Size, data, toMillis(img.CreatedAt)); err != nil {
		return nil, wrapID("create image", img.ID, err)
	}
	return &img, nil
}

// GetImage returns an image's metadata without its bytes.
func (s *Store) GetImage(ctx context.Context, id string) (*model.Image, error) {
	img, err := scanImage(s.db.QueryRowContext(ctx,
		`SELECT `+imageColumns+` FROM image WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get image", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get image", id, err)
	}
	return img, nil
}

// GetImageData returns an image's metadata and bytes.
func (s *Store) GetImageData(ctx context.Context, id string) (*model.Image, []byte, error) {
	var data []byte
	row := s.db.QueryRowContext(ctx,
		`SELECT `+imageColumns+`, data FROM image WHERE id = ?`, id)
	img, err := scanImage(row, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, wrapID("get image", id, ErrNotFound)
	}
	if err != nil {
		return nil, nil, wrapID("get image", id, err)
	}
	return img, data, nil
}

// LinkImages assigns unsent images to the task that sent them. Images already
// linked to a task keep their owner.
func (s *Store) LinkImages(ctx context.Context, taskID string, ids []string) error {
	if err := linkImages(ctx, s.db, taskID, ids); err != nil {
		return wrapID("link images", taskID, err)
	}
	return nil
}

func linkImages(ctx context.Context, ex sqlExecer, taskID string, ids []string) error {
	for _, id := range ids {
		if _, err := ex.ExecContext(ctx,
			`UPDATE image SET task_id = ? WHERE id = ? AND task_id IS NULL`, taskID, id); err != nil {
			return err
		}
	}
	return nil
}

// DeleteUnsentImagesBefore removes uploads that were never sent with a brief
// or message and are older than cutoff. It returns how many were removed.
func (s *Store) DeleteUnsentImagesBefore(ctx context.Context, cutoff time.Time) (int, error) {
	if cutoff.IsZero() {
		return 0, errors.New("store: delete unsent images: cutoff is required")
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM image WHERE task_id IS NULL AND created_at < ?`, toMillis(cutoff))
	if err != nil {
		return 0, wrap("delete unsent images", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, wrap("delete unsent images", err)
	}
	return int(n), nil
}

func scanImage(sc rowScanner, extra ...any) (*model.Image, error) {
	var (
		img     model.Image
		created int64
	)
	dest := append([]any{&img.ID, &img.ProjectID, &img.TaskID, &img.Name,
		&img.MIME, &img.Size, &created}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return nil, err
	}
	img.CreatedAt = fromMillis(created)
	return &img, nil
}

func imageRefIDs(refs []model.ImageRef) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ref.ID)
	}
	return out
}

// encodeImageRefs serializes a brief's images. An empty list is stored as
// NULL (via nullString).
func encodeImageRefs(refs []model.ImageRef) string {
	if len(refs) == 0 {
		return ""
	}
	b, err := json.Marshal(refs)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeImageRefs is lenient: a malformed value reads as no images.
func decodeImageRefs(raw string) []model.ImageRef {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var refs []model.ImageRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil
	}
	return refs
}
