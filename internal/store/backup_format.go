package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	// BackupArchiveExt is the extension of the compressed backup format:
	// a small JSON header (schema version, creation time) followed by a
	// zstd-compressed SQLite database without its search index.
	BackupArchiveExt = ".db.zst"
	backupArchiveVer = 1
)

var backupArchiveMagic = []byte("PLTBAK01\n")

var zstdFrameMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// backupArchiveHeader is the JSON header before the zstd frame.
type backupArchiveHeader struct {
	Format             int       `json:"format"`
	SchemaVersion      int       `json:"schema_version"`
	CreatedAt          time.Time `json:"created_at"`
	SearchIndexOmitted bool      `json:"search_index_omitted,omitempty"`
}

// copyContext copies src to dst in bounded chunks and stops when ctx is done.
func copyContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// writeBackupArchive writes header and the zstd-compressed raw database at
// rawPath to archivePath atomically, readable by its owner only.
func writeBackupArchive(ctx context.Context, rawPath, archivePath string, header backupArchiveHeader) error {
	if header.Format == 0 {
		header.Format = backupArchiveVer
	}
	if header.CreatedAt.IsZero() {
		header.CreatedAt = time.Now().UTC()
	}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return fmt.Errorf("store: backup %q: encode archive header: %w", archivePath, err)
	}
	if len(headerJSON) > 64<<10 {
		return fmt.Errorf("store: backup %q: archive header is too large", archivePath)
	}
	if dir := filepath.Dir(archivePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("store: backup %q: create directory: %w", archivePath, err)
		}
	}
	dir := filepath.Dir(archivePath)
	tmp, err := os.CreateTemp(dir, ".platform-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("store: backup %q: create archive: %w", archivePath, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: %w", archivePath, err)
	}
	if _, err := tmp.Write(backupArchiveMagic); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: write archive header: %w", archivePath, err)
	}
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(headerJSON)))
	if _, err := tmp.Write(length[:]); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: write archive header: %w", archivePath, err)
	}
	if _, err := tmp.Write(headerJSON); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: write archive header: %w", archivePath, err)
	}
	raw, err := os.Open(rawPath)
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: open copy: %w", archivePath, err)
	}
	enc, err := zstd.NewWriter(tmp, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		_ = raw.Close()
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: compressor: %w", archivePath, err)
	}
	copyErr := copyContext(ctx, enc, raw)
	closeEncErr := enc.Close()
	closeRawErr := raw.Close()
	if copyErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: compress: %w", archivePath, copyErr)
	}
	if closeEncErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: compress: %w", archivePath, closeEncErr)
	}
	if closeRawErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: read copy: %w", archivePath, closeRawErr)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: backup %q: sync: %w", archivePath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("store: backup %q: close: %w", archivePath, err)
	}
	if err := os.Remove(archivePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: backup %q: remove existing file: %w", archivePath, err)
	}
	if err := os.Rename(tmpPath, archivePath); err != nil {
		return fmt.Errorf("store: backup %q: replace file: %w", archivePath, err)
	}
	cleanup = false
	if err := os.Chmod(archivePath, 0o600); err != nil {
		return fmt.Errorf("store: backup %q: %w", archivePath, err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("store: backup %q: %w", archivePath, err)
	}
	return nil
}

// readArchiveHeaderFrom reads the header from r, leaving r at the start of
// the zstd frame.
func readArchiveHeaderFrom(r io.Reader, path string) (backupArchiveHeader, error) {
	var header backupArchiveHeader
	magic := make([]byte, len(backupArchiveMagic))
	if _, err := io.ReadFull(r, magic); err != nil {
		return header, fmt.Errorf("%s is not a Delta Agent backup archive", path)
	}
	if string(magic) != string(backupArchiveMagic) {
		return header, fmt.Errorf("%s is not a Delta Agent backup archive", path)
	}
	var length [4]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return header, fmt.Errorf("%s: truncated backup archive header", path)
	}
	n := binary.BigEndian.Uint32(length[:])
	if n == 0 || n > 64<<10 {
		return header, fmt.Errorf("%s: invalid backup archive header", path)
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return header, fmt.Errorf("%s: truncated backup archive header", path)
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return header, fmt.Errorf("%s: invalid backup archive header: %w", path, err)
	}
	if header.Format != backupArchiveVer {
		return header, fmt.Errorf("%s: unsupported backup archive format %d", path, header.Format)
	}
	if header.SchemaVersion <= 0 {
		return header, fmt.Errorf("%s: not a Delta Agent database: no migration is recorded", path)
	}
	return header, nil
}

// readBackupArchiveHeader reads the header of an archive and checks that a
// zstd frame follows it, without decompressing the database.
func readBackupArchiveHeader(path string) (backupArchiveHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return backupArchiveHeader{}, err
	}
	defer f.Close()
	header, err := readArchiveHeaderFrom(f, path)
	if err != nil {
		return backupArchiveHeader{}, err
	}
	magic := make([]byte, len(zstdFrameMagic))
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != string(zstdFrameMagic) {
		return backupArchiveHeader{}, fmt.Errorf("%s: compressed backup has no zstd frame", path)
	}
	return header, nil
}

// hasArchiveMagic reports whether path starts with the backup archive magic.
func hasArchiveMagic(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, len(backupArchiveMagic))
	n, err := io.ReadFull(f, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return n == len(backupArchiveMagic) && string(buf) == string(backupArchiveMagic), nil
}

// isArchivePath reports whether path is a Delta Agent backup archive. A .db.zst
// file without the magic is rejected as an archive error rather than handed
// to SQLite.
func isArchivePath(path string) (bool, error) {
	magic, err := hasArchiveMagic(path)
	if err != nil {
		return false, err
	}
	if magic {
		return true, nil
	}
	if strings.HasSuffix(path, BackupArchiveExt) {
		return false, fmt.Errorf("%s is not a Delta Agent backup archive", path)
	}
	return false, nil
}

// extractBackupArchive decompresses archivePath into destPath, checking the
// header and the zstd stream.
func extractBackupArchive(ctx context.Context, archivePath, destPath string) error {
	in, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := readArchiveHeaderFrom(in, archivePath); err != nil {
		return err
	}
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(destPath)
		}
	}()
	dec, err := zstd.NewReader(in)
	if err != nil {
		return fmt.Errorf("%s: open compressed backup: %w", archivePath, err)
	}
	copyErr := copyContext(ctx, out, dec)
	dec.Close()
	if copyErr != nil {
		return fmt.Errorf("%s: decompress: %w", archivePath, copyErr)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("%s: sync extracted backup: %w", archivePath, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("%s: close extracted backup: %w", archivePath, err)
	}
	if err := os.Chmod(destPath, 0o600); err != nil {
		return err
	}
	ok = true
	return nil
}

// materializeBackup returns a path to a raw SQLite copy of backup, which may
// be a compressed archive: the current zstd format or an older gzip copy.
// When compressed, cleanup removes the temporary extracted database.
func materializeBackup(ctx context.Context, path string) (rawPath string, compressed bool, cleanup func(), err error) {
	archive, err := isArchivePath(path)
	if err != nil {
		return "", false, nil, err
	}
	if archive {
		dir, err := os.MkdirTemp(filepath.Dir(path), ".platform-restore-*")
		if err != nil {
			dir, err = os.MkdirTemp("", "platform-restore-*")
			if err != nil {
				return "", true, nil, err
			}
		}
		cleanupDir := func() { _ = os.RemoveAll(dir) }
		raw := filepath.Join(dir, "delta-agent.db")
		if err := extractBackupArchive(ctx, path, raw); err != nil {
			cleanupDir()
			return "", true, nil, err
		}
		return raw, true, cleanupDir, nil
	}
	gz, _, err := readGzipHeader(path)
	if err != nil {
		return "", false, nil, err
	}
	if gz {
		raw, err := tempCopyFor(path)
		if err != nil {
			return "", true, nil, err
		}
		return raw, true, func() { _ = os.Remove(raw) }, nil
	}
	return path, false, func() {}, nil
}

// openRawFile opens a temporary SQLite file for maintenance without WAL or a
// rollback journal and without migrations, so rewriting its search tables
// neither leaves sidecar files nor makes a huge journal for a disposable
// copy.
func openRawFile(ctx context.Context, path string) (*Store, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, path: livePath(path), maxRevisionBytes: MaxArtifactRevisionBytes,
		log: slog.New(slog.DiscardHandler)}, nil
}

// stripSearchIndexFile drops and recreates the FTS tables of the database at
// path and VACUUMs it so the file shrinks before compression.
func stripSearchIndexFile(ctx context.Context, path string) error {
	st, err := openRawFile(ctx, path)
	if err != nil {
		return fmt.Errorf("store: strip search index: %w", err)
	}
	stripErr := stripSearchIndex(ctx, st.db)
	closeErr := st.Close()
	if stripErr != nil {
		return stripErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

// rebuildSearchIndexFile fills an omitted search index in a raw database
// copy without migrating it.
func rebuildSearchIndexFile(ctx context.Context, path string) error {
	st, err := openRawFile(ctx, path)
	if err != nil {
		return fmt.Errorf("store: rebuild search index: %w", err)
	}
	rebuildErr := st.ensureSearchIndex(ctx)
	closeErr := st.Close()
	if rebuildErr != nil {
		return rebuildErr
	}
	return closeErr
}

// BackupCompressed writes a compressed, search-index-free copy of the live
// database to path: VACUUM INTO to a temporary file, drop the FTS tables and
// VACUUM the copy, then write the archive. The existing file at path is
// replaced.
func (s *Store) BackupCompressed(ctx context.Context, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("store: backup: path is required")
	}
	path = filepath.Clean(path)
	abs := path
	if resolved, err := filepath.Abs(path); err == nil {
		abs = resolved
	}
	if s.path != "" && abs == s.path {
		return errors.New("store: backup: destination is the live database")
	}
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		dir = "."
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("store: backup %q: create directory: %w", path, err)
	}
	tmpDir, err := os.MkdirTemp(dir, ".platform-backup-*")
	if err != nil {
		return fmt.Errorf("store: backup %q: create temporary directory: %w", path, err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	raw := filepath.Join(tmpDir, "backup.db")
	if err := s.Backup(ctx, raw); err != nil {
		return err
	}
	if err := stripSearchIndexFile(ctx, raw); err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	version, err := FileSchemaVersion(ctx, raw)
	if err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	header := backupArchiveHeader{
		Format:             backupArchiveVer,
		SchemaVersion:      version,
		CreatedAt:          time.Now().UTC(),
		SearchIndexOmitted: true,
	}
	return writeBackupArchive(ctx, raw, path, header)
}

// BackupCompressedAside writes the same compressed backup as BackupCompressed
// on a second, read-only connection, so the store's single connection stays
// free while a large database is copied. An in-memory store uses its own
// connection.
func (s *Store) BackupCompressedAside(ctx context.Context, path string) error {
	if s.path == "" {
		return s.BackupCompressed(ctx, path)
	}
	ro, done, err := s.openAside(ctx)
	if err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	defer done()
	return ro.BackupCompressed(ctx, path)
}

// BackupFileCompressed copies the database at src to dst as a compressed
// backup without migrating it, so a database at any schema can be copied
// before it is replaced. It is safe while a server uses src.
func BackupFileCompressed(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("store: backup %q: %w", src, err)
	}
	st, err := openDB(ctx, src)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return st.BackupCompressed(ctx, dst)
}

// CopyBackupFile copies a backup archive from src to dst atomically, readable
// by its owner only. The caller uses it when one scheduled run produces both
// a daily and a weekly copy.
func CopyBackupFile(src, dst string) error {
	if dir := filepath.Dir(dst); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("store: copy backup %q: create directory: %w", dst, err)
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("store: copy backup %q: %w", src, err)
	}
	defer in.Close()
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".platform-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("store: copy backup %q: %w", dst, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: copy backup %q: %w", dst, err)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: copy backup %q: %w", dst, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: copy backup %q: %w", dst, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("store: copy backup %q: %w", dst, err)
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: copy backup %q: remove existing file: %w", dst, err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("store: copy backup %q: replace file: %w", dst, err)
	}
	cleanup = false
	if err := os.Chmod(dst, 0o600); err != nil {
		return fmt.Errorf("store: copy backup %q: %w", dst, err)
	}
	return nil
}
