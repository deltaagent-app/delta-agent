// Package projectfs reads a project's working directory for the file viewer.
//
// Every read is confined to the project root with os.Root, so neither a ".."
// segment nor a symbolic link can reach a file outside it. Paths in and out are
// slash-separated and relative to the root; the root itself is "". Listings
// skip entries that cannot be read inside the root (escaping or dangling links,
// sockets, devices) and the .git folder, so the tree shows only project files.
// The package never writes.
package projectfs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// MaxEntries caps one directory listing. Larger folders are cut after sorting
// and marked truncated rather than slowing the tree down.
const MaxEntries = 2000

// MaxTextBytes caps the text returned for one file. A longer file comes back
// with its first MaxTextBytes and Truncated set.
const MaxTextBytes = 1 << 20

// sniffBytes is how much of a file decides whether it is text.
const sniffBytes = 8 << 10

var (
	// ErrInvalidPath rejects an absolute path, a ".." segment or a NUL byte.
	ErrInvalidPath = errors.New("invalid project path")
	// ErrOutside reports a path that resolves outside the project root, or
	// that cannot be opened inside it.
	ErrOutside = errors.New("path is outside the project")
	// ErrNotFound reports a path that does not exist in the project.
	ErrNotFound = errors.New("no such file in the project")
	// ErrNotDir reports a listing request for something that is not a folder.
	ErrNotDir = errors.New("not a folder")
	// ErrNotFile reports a read request for a folder or a special file.
	ErrNotFile = errors.New("not a regular file")
	// ErrUnreadable reports a path the server is not allowed to read.
	ErrUnreadable = errors.New("cannot read")
)

// Entry is one item in a directory listing.
type Entry struct {
	Name string `json:"name"`
	// Path is relative to the project root, slash-separated.
	Path string `json:"path"`
	// Kind is "dir" or "file".
	Kind string `json:"kind"`
	// Size is the file size in bytes; zero for folders.
	Size int64 `json:"size"`
	// Hidden marks dot-files and dot-folders.
	Hidden bool `json:"hidden"`
}

// Listing is one directory of the project, one level deep.
type Listing struct {
	// Path is the listed folder relative to the root; "" is the root.
	Path      string  `json:"path"`
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated,omitempty"`
	// HiddenSecrets counts the entries left out because they look like
	// they hold secrets and the reader is a viewer (SecretLooking).
	HiddenSecrets int `json:"hidden_secrets,omitempty"`
}

// File is one file's metadata and, when it is text, its content.
type File struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
	// MediaType is the sniffed or extension-derived type without parameters.
	MediaType string `json:"media_type"`
	// Text reports whether the file is UTF-8 text the viewer can show.
	Text bool `json:"text"`
	// Content is the text, empty when Text is false.
	Content string `json:"content"`
	// Truncated is set when Content holds only the first MaxTextBytes.
	Truncated bool `json:"truncated,omitempty"`
}

// CleanPath validates a client-supplied relative path and returns it in
// canonical slash form. "" and "." both mean the root.
func CleanPath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: the path contains a NUL byte", ErrInvalidPath)
	}
	p := strings.ReplaceAll(raw, "\\", "/")
	if p == "" || p == "." {
		return "", nil
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: use a path relative to the project", ErrInvalidPath)
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." {
			return "", fmt.Errorf("%w: \"..\" is not allowed", ErrInvalidPath)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(cleaned)) {
		return "", fmt.Errorf("%w: %q is not inside the project", ErrInvalidPath, raw)
	}
	return cleaned, nil
}

// List returns one folder of the project rooted at root. Folders sort before
// files, then by name without case.
func List(root, rel string) (*Listing, error) {
	rel, err := CleanPath(rel)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open project folder: %w", err)
	}
	defer r.Close()

	dir, err := r.Open(osName(rel))
	if err != nil {
		return nil, classify(rel, err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, classify(rel, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrNotDir, display(rel))
	}

	dirents, err := dir.ReadDir(-1)
	if err != nil && len(dirents) == 0 {
		return nil, classify(rel, err)
	}

	listing := &Listing{Path: rel, Entries: make([]Entry, 0, min(len(dirents), MaxEntries))}
	for _, d := range dirents {
		name := d.Name()
		if name == ".git" {
			continue
		}
		child := name
		if rel != "" {
			child = rel + "/" + name
		}
		mode := d.Type()
		var size int64
		switch {
		case mode&fs.ModeSymlink != 0:
			// Stat through the root: it follows a link only while the
			// target stays inside, so escaping or dangling links drop out.
			target, statErr := r.Stat(osName(child))
			if statErr != nil {
				continue
			}
			mode = target.Mode().Type()
			size = target.Size()
		case mode.IsRegular():
			info, infoErr := d.Info()
			if infoErr != nil {
				continue
			}
			size = info.Size()
		}
		entry := Entry{Name: name, Path: child, Hidden: strings.HasPrefix(name, ".")}
		switch {
		case mode.IsDir():
			entry.Kind = "dir"
		case mode.IsRegular():
			entry.Kind = "file"
			entry.Size = size
		default:
			continue // sockets, pipes and devices are not project files
		}
		listing.Entries = append(listing.Entries, entry)
	}

	sort.Slice(listing.Entries, func(i, j int) bool {
		a, b := listing.Entries[i], listing.Entries[j]
		if a.Kind != b.Kind {
			return a.Kind == "dir"
		}
		la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if la != lb {
			return la < lb
		}
		return a.Name < b.Name
	})
	if len(listing.Entries) > MaxEntries {
		listing.Entries = listing.Entries[:MaxEntries]
		listing.Truncated = true
	}
	return listing, nil
}

// Read returns one file of the project rooted at root. Text files carry their
// content (capped at MaxTextBytes); anything else returns metadata and its
// media type with Text false, so the caller can explain why it is not shown.
func Read(root, rel string) (*File, error) {
	rel, err := CleanPath(rel)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, fmt.Errorf("%w: the project root is a folder", ErrNotFile)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open project folder: %w", err)
	}
	defer r.Close()

	// Check the type before opening: opening a named pipe for reading would
	// block until a writer appears.
	info, err := r.Stat(osName(rel))
	if err != nil {
		return nil, classify(rel, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotFile, display(rel))
	}
	// O_NONBLOCK closes the gap if the file is swapped for a pipe between the
	// stat and the open; for a regular file it changes nothing.
	f, err := r.OpenFile(osName(rel), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, classify(rel, err)
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, classify(rel, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotFile, display(rel))
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxTextBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", display(rel), err)
	}

	file := Classify(path.Base(rel), data)
	file.Path = rel
	file.Size = info.Size()
	file.ModifiedAt = info.ModTime().UTC()
	return &file, nil
}

// Classify decides how the viewer shows a file named name from its bytes
// (or its first MaxTextBytes+1 of them). UTF-8 text comes back in Content,
// cut at MaxTextBytes with Truncated set; anything else returns its media
// type with Text false. Name is set; Path, Size and ModifiedAt are left to
// the caller.
func Classify(name string, data []byte) File {
	truncated := len(data) > MaxTextBytes
	if truncated {
		data = data[:MaxTextBytes]
	}
	file := File{Name: name}
	if isText(data, truncated) {
		file.Text = true
		file.MediaType = textMediaType(name)
		file.Content = string(trimPartialRune(data, truncated))
		file.Truncated = truncated
		return file
	}
	file.MediaType = binaryMediaType(name, data)
	return file
}

// isText reports whether data is UTF-8 text: no NUL bytes in the first
// sniffBytes and valid UTF-8 throughout (a rune cut by truncation is allowed).
func isText(data []byte, truncated bool) bool {
	if len(data) == 0 {
		return true
	}
	head := data[:min(len(data), sniffBytes)]
	for _, b := range head {
		if b == 0 {
			return false
		}
	}
	return utf8.Valid(trimPartialRune(data, truncated))
}

// trimPartialRune drops an incomplete trailing rune left by the size cap.
func trimPartialRune(data []byte, truncated bool) []byte {
	if !truncated {
		return data
	}
	for cut := 0; cut < utf8.UTFMax && cut < len(data); cut++ {
		if utf8.Valid(data[:len(data)-cut]) {
			return data[:len(data)-cut]
		}
	}
	return data
}

func textMediaType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".mdown", ".mkd", ".mdx":
		return "text/markdown"
	}
	if t := baseType(mime.TypeByExtension(path.Ext(name))); t != "" {
		return t
	}
	return "text/plain"
}

func binaryMediaType(name string, data []byte) string {
	sniffed := baseType(http.DetectContentType(data))
	if sniffed != "" && sniffed != "application/octet-stream" && !strings.HasPrefix(sniffed, "text/") {
		return sniffed
	}
	if t := baseType(mime.TypeByExtension(path.Ext(name))); t != "" && !strings.HasPrefix(t, "text/") {
		return t
	}
	return "application/octet-stream"
}

func baseType(t string) string {
	if t == "" {
		return ""
	}
	media, _, err := mime.ParseMediaType(t)
	if err != nil {
		return ""
	}
	return media
}

// classify turns an os.Root error into one of the package sentinels. A path
// that escapes the root (through a symbolic link) fails with an unexported
// error inside *PathError, so anything that is neither "missing" nor "denied"
// is reported as outside.
func classify(rel string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %s", ErrNotFound, display(rel))
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%w: permission denied: %s", ErrUnreadable, display(rel))
	case errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("%w: %s", ErrNotFound, display(rel))
	default:
		return fmt.Errorf("%w: %s", ErrOutside, display(rel))
	}
}

func osName(rel string) string {
	if rel == "" {
		return "."
	}
	return filepath.FromSlash(rel)
}

func display(rel string) string {
	if rel == "" {
		return "the project root"
	}
	return rel
}

// secretNames are file names that usually hold credentials.
var secretNames = map[string]bool{
	".env": true, ".envrc": true, ".netrc": true, "_netrc": true, ".npmrc": true,
	".pypirc": true, ".pgpass": true, ".git-credentials": true, ".htpasswd": true,
	".dockercfg": true, "id_rsa": true, "id_dsa": true, "id_ecdsa": true,
	"id_ed25519": true, "credentials": true, "credentials.json": true,
	"secrets.json": true, "secrets.yaml": true, "secrets.yml": true, "secrets.toml": true,
}

// secretExtensions are file extensions of keys, keystores and secret
// variables.
var secretExtensions = []string{
	".env", ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".p8", ".ppk", ".kdbx", ".tfvars",
}

// secretDirs are folders that hold keys.
var secretDirs = map[string]bool{".ssh": true, ".gnupg": true}

// envTemplates are the suffixes of a .env file that documents variables
// rather than holding them.
var envTemplates = map[string]bool{"example": true, "sample": true, "template": true, "dist": true, "defaults": true}

// SecretLooking reports whether the project path rel looks like it holds a
// secret: a .env file (not its .example), a private key or keystore, a
// credentials file, or anything under .ssh or .gnupg. The file pane keeps
// such files from a viewer. It goes by name alone, so it needs no
// git call and holds for a project outside git or on a runner.
func SecretLooking(rel string) bool {
	segments := strings.Split(strings.ToLower(strings.Trim(rel, "/")), "/")
	for _, dir := range segments[:len(segments)-1] {
		if secretDirs[dir] {
			return true
		}
	}
	name := segments[len(segments)-1]
	if secretNames[name] || secretDirs[name] {
		return true
	}
	if rest, ok := strings.CutPrefix(name, ".env."); ok {
		return !envTemplates[rest]
	}
	for _, ext := range secretExtensions {
		if strings.HasSuffix(name, ext) && len(name) > len(ext) {
			return true
		}
	}
	return false
}
