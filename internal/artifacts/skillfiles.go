package artifacts

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// skillFilesDir holds the supporting files of skills loaded from a source
// (GitHub): one folder per skill id, laid out as in the skill's repository
// folder, so relative paths in its instructions (scripts/fill.py) resolve
// against it.
const skillFilesDir = "skill-files"

// SkillFilesPath is the folder a skill's supporting files are written to,
// relative to the working directory, without a trailing slash.
func SkillFilesPath(skillID string) string {
	return WorkDir + "/" + skillFilesDir + "/" + skillID
}

// SkillFile is one supporting file to write.
type SkillFile struct {
	// Path is relative to the skill's folder, slash separated.
	Path       string
	Executable bool
	Data       []byte
}

// WriteSkillFiles makes SkillFilesPath(skillID) under root hold exactly
// files: changed files are rewritten, missing ones written and any other file
// removed, so an updated skill never leaves a stale copy behind. Writes go
// through an os.Root, so a path can never climb out of the folder.
func WriteSkillFiles(root, skillID string, files []SkillFile) error {
	if !safeName(skillID) {
		return fmt.Errorf("skill id %q is not a file name", skillID)
	}
	work, err := ensureDir(root, WorkDir)
	if err != nil {
		return err
	}
	dir := filepath.Join(work, skillFilesDir, skillID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer r.Close()

	keep := make(map[string]bool, len(files))
	for _, f := range files {
		if !validRelPath(f.Path) {
			return fmt.Errorf("skill file %q is not a relative path", f.Path)
		}
		keep[f.Path] = true
		mode := fs.FileMode(0o644)
		if f.Executable {
			mode = 0o755
		}
		if info, err := r.Lstat(f.Path); err == nil {
			if info.Mode().IsRegular() && info.Mode().Perm() == mode {
				if current, err := r.ReadFile(f.Path); err == nil && bytes.Equal(current, f.Data) {
					continue
				}
			}
			if err := r.RemoveAll(f.Path); err != nil {
				return err
			}
		}
		if parent := path.Dir(f.Path); parent != "." {
			if err := r.MkdirAll(parent, 0o755); err != nil {
				return err
			}
		}
		if err := r.WriteFile(f.Path, f.Data, mode); err != nil {
			return err
		}
		// WriteFile applies the mode only on create, and through the umask.
		if err := r.Chmod(f.Path, mode); err != nil {
			return err
		}
	}

	// Remove whatever the set no longer holds, deepest first so emptied
	// folders can go too.
	var extra []string
	err = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		if d.IsDir() {
			extra = append(extra, p)
			return nil
		}
		if !keep[p] {
			extra = append(extra, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Slice(extra, func(i, j int) bool { return len(extra[i]) > len(extra[j]) })
	for _, p := range extra {
		info, err := r.Lstat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			// Only an empty folder is removed; one still holding kept files stays.
			if entries, err := fs.ReadDir(r.FS(), p); err != nil || len(entries) > 0 {
				continue
			}
		}
		if err := r.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func validRelPath(p string) bool {
	return p != "" && p != "." && fs.ValidPath(p) && !strings.Contains(p, "\\")
}
