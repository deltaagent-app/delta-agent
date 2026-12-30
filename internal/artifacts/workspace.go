package artifacts

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// WorkDir is the folder Delta Agent keeps in a run's working directory. It holds
// the artifact-building guides an agent reads on demand, the current HTML of
// artifacts a human referenced, and the agent's own drafts. A .gitignore that
// ignores everything keeps it out of git status, diffs and commits.
const WorkDir = ".delta-agent-artifacts"

// guidesDir holds one Markdown file per artifact skill.
const guidesDir = "skills"

const gitignoreBody = "# Written by Delta Agent for its agents: artifact guides, exported artifacts\n" +
	"# and drafts. Not part of the repository.\n*\n"

// RefPath is where an exported HTML artifact is written, relative to the
// working directory. Agents edit this file and publish it back by id.
func RefPath(id string) string {
	return WorkDir + "/" + id + ".html"
}

// RefPathFor is where an exported artifact of the given type is written: the
// HTML path, or for an image the id with the extension of its type.
func RefPathFor(id, kind, mime string) string {
	if !IsImage(kind) {
		return RefPath(id)
	}
	ext, ok := ImageExtension(mime)
	if !ok {
		ext = "img"
	}
	return WorkDir + "/" + id + "." + ext
}

// GuidePath is where a skill's guide is written, relative to the working
// directory.
func GuidePath(key string) string {
	return WorkDir + "/" + guidesDir + "/" + key + ".md"
}

// imagesDir holds the images a human attached to a brief or message.
const imagesDir = "images"

// imageExtensions maps the image types Delta Agent accepts to a file extension.
var imageExtensions = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

// ImageExtension returns the file extension for an accepted image type, and
// false for any other type.
func ImageExtension(mime string) (string, bool) {
	ext, ok := imageExtensions[mime]
	return ext, ok
}

// ImagePath is where an attached image is written, relative to the working
// directory. The agent opens it by this path.
func ImagePath(id, mime string) string {
	ext, ok := ImageExtension(mime)
	if !ok {
		ext = "img"
	}
	return WorkDir + "/" + imagesDir + "/" + id + "." + ext
}

// ExportImage writes an attached image to ImagePath(id, mime) under root. The
// bytes of an id never change, so a file that is already there is kept.
func ExportImage(root, id, mime string, data []byte) error {
	if !safeName(id) {
		return fmt.Errorf("image id %q is not a file name", id)
	}
	dir, err := EnsureWorkDir(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, imagesDir), 0o755); err != nil {
		return err
	}
	path := filepath.Join(root, filepath.FromSlash(ImagePath(id, mime)))
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		return nil
	}
	return os.WriteFile(path, data, 0o644)
}

// libraryDir holds library skills a human named with /name in a message. It is
// separate from guidesDir, which WriteGuides prunes at every run start.
const libraryDir = "library"

// LibrarySkillPath is where a library skill named in a message is written,
// relative to the working directory.
func LibrarySkillPath(slug string) string {
	return WorkDir + "/" + libraryDir + "/" + slug + ".md"
}

// ExportLibrarySkill writes a library skill to LibrarySkillPath(slug) under
// root, replacing any earlier copy.
func ExportLibrarySkill(root, slug, body string) error {
	if !safeName(slug) {
		return fmt.Errorf("skill %q is not a file name", slug)
	}
	dir, err := EnsureWorkDir(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, libraryDir), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, filepath.FromSlash(LibrarySkillPath(slug))), []byte(body), 0o644)
}

// EnsureWorkDir creates root/WorkDir with its self-ignoring .gitignore and
// returns the folder's path.
func EnsureWorkDir(root string) (string, error) { return ensureDir(root, WorkDir) }
func ensureDir(root, name string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("no working directory")
	}
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ignore := filepath.Join(dir, ".gitignore")
	if current, err := os.ReadFile(ignore); err != nil || string(current) != gitignoreBody {
		if err := os.WriteFile(ignore, []byte(gitignoreBody), 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// Export writes an artifact's HTML to RefPath(id) under root, replacing any
// earlier copy.
func Export(root, id, html string) error {
	if !safeName(id) {
		return fmt.Errorf("artifact id %q is not a file name", id)
	}
	if _, err := EnsureWorkDir(root); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, filepath.FromSlash(RefPath(id))), []byte(html), 0o644)
}

// ExportImageArtifact writes an image artifact's bytes to RefPathFor(id,
// image, mime) under root, replacing any earlier copy.
func ExportImageArtifact(root, id, mime string, data []byte) error {
	if !safeName(id) {
		return fmt.Errorf("artifact id %q is not a file name", id)
	}
	if _, err := EnsureWorkDir(root); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, filepath.FromSlash(RefPathFor(id, TypeImage, mime))), data, 0o644)
}

// WriteGuides replaces the guides folder with one file per key. Guides that
// are no longer in the map (an archived skill) are removed so an agent never
// follows a stale copy.
func WriteGuides(root string, guides map[string]string) error {
	dir, err := ensureDir(root, WorkDir)
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, guidesDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for key, body := range guides {
		if !safeName(key) {
			return fmt.Errorf("guide key %q is not a file name", key)
		}
		path := filepath.Join(dir, key+".md")
		if current, err := os.ReadFile(path); err == nil && string(current) == body {
			continue
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".md") {
			continue
		}
		if _, keep := guides[strings.TrimSuffix(name, ".md")]; !keep {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// ReadFile reads the HTML document an agent published by path. path is
// relative to root or absolute; either way it must resolve, symlinks
// included, to a regular file inside root. The body must look like HTML and
// fit MaxHTMLBytes.
func ReadFile(root, path string) (string, error) {
	path = strings.TrimSpace(path)
	body, err := readInside(root, path, MaxHTMLBytes)
	if err != nil {
		return "", err
	}
	if _, isImage := SniffImage(body); isImage {
		return "", fmt.Errorf("file %s is an image; publish it with type: image", path)
	}
	html := strings.TrimSpace(string(body))
	if html == "" || !strings.Contains(html, "<") {
		return "", fmt.Errorf("file %s is not an HTML document", path)
	}
	return html, nil
}

// ReadImageFile reads the image an agent published by path, under the same
// rules as ReadFile. It returns the bytes and the type sniffed from them; only
// PNG, JPEG, GIF and WebP up to MaxImageBytes are accepted.
func ReadImageFile(root, path string) ([]byte, string, error) {
	path = strings.TrimSpace(path)
	data, err := readInside(root, path, MaxImageBytes)
	if err != nil {
		return nil, "", err
	}
	mime, ok := SniffImage(data)
	if !ok {
		if len(data) == 0 {
			return nil, "", fmt.Errorf("file %s is empty", path)
		}
		return nil, "", fmt.Errorf("file %s is %s, not a PNG, JPEG, GIF or WebP image", path, mime)
	}
	return data, mime, nil
}

// readInside reads a regular file that resolves, symlinks included, inside
// root and is at most limit bytes.
func readInside(root, path string, limit int64) ([]byte, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("file %s: the run has no working directory", path)
	}
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, full)
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("file %s was not found; write it before publishing", path)
		}
		return nil, fmt.Errorf("file %s: %v", path, err)
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("file %s: %v", path, err)
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("file %s is outside the working directory", path)
	}
	// The agent can still change the folder: opened through an os.Root, a
	// link put there since the check cannot lead the read outside it.
	dir, err := os.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("file %s: %v", path, err)
	}
	defer dir.Close()
	info, err := dir.Stat(rel)
	if err != nil {
		return nil, fmt.Errorf("file %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("file %s is not a regular file", path)
	}
	f, err := dir.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("file %s: %v", path, err)
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("file %s: %v", path, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("file %s is larger than %s", path, sizeLabel(limit))
	}
	return body, nil
}

// sizeLabel names a byte limit in the unit the guides use.
func sizeLabel(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n/1024)
}

// safeName accepts the characters Delta Agent ids and skill keys use, so a value
// can never climb out of the folder it is written to.
func safeName(s string) bool {
	if s == "" || len(s) > 120 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// ReadBytes reads a regular file that resolves, symlinks included, inside
// root and is at most limit bytes, with the same words for a refusal as
// ReadFile. A remote runner serves a published file with it.
func ReadBytes(root, path string, limit int64) ([]byte, error) {
	return readInside(root, path, limit)
}
