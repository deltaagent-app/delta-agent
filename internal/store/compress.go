package store

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// gzipSchemaPrefix labels the gzip header comment that records the schema
// version of a compressed backup. Listing backups reads only this header, so
// a directory of large copies does not have to be decompressed to show their
// schema.
const gzipSchemaPrefix = "platform-schema="

// readGzipHeader reports whether path is gzip-compressed and, if its comment
// records a schema version, returns it. It reads only the header.
func readGzipHeader(path string) (compressed bool, schema int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = f.Close() }()
	var magic [2]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, 0, nil
		}
		return false, 0, err
	}
	if magic[0] != 0x1f || magic[1] != 0x8b {
		return false, 0, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return true, 0, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return true, 0, err
	}
	defer func() { _ = zr.Close() }()
	if strings.HasPrefix(zr.Header.Comment, gzipSchemaPrefix) {
		if v, err := strconv.Atoi(strings.TrimPrefix(zr.Header.Comment, gzipSchemaPrefix)); err == nil && v > 0 {
			schema = v
		}
	}
	return true, schema, nil
}

// compressFile writes src as a gzip stream to dst, recording schema in the
// header comment when it is positive. The destination is readable by its
// owner only.
func compressFile(src, dst string, schema int) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(dst)
		}
	}()
	zw := gzip.NewWriter(out)
	if schema > 0 {
		zw.Header.Comment = gzipSchemaPrefix + strconv.Itoa(schema)
	}
	if _, err := io.Copy(zw, in); err != nil {
		_ = zw.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// decompressBackup writes the decompressed contents of src to dst with mode.
func decompressBackup(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		_ = zr.Close()
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(dst)
		}
	}()
	if _, err := io.Copy(out, zr); err != nil {
		_ = zr.Close()
		return err
	}
	if err := zr.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(dst, mode); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// tempCopyFor reads a compressed backup into a hidden temporary file next to
// it (or in the system temporary directory when that directory is not
// writable). The caller owns the returned path.
func tempCopyFor(path string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".platform-backup-*.tmp")
	if err != nil {
		f, err = os.CreateTemp("", "platform-backup-*.tmp")
		if err != nil {
			return "", err
		}
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := decompressBackup(path, name, 0o600); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("decompress %s: %w", path, err)
	}
	return name, nil
}
