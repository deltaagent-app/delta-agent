//go:build unix

package artifacts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The agent writes in the folder, and the server with the operator's rights. A
// link the agent leaves there must not take a write elsewhere, not even to
// another place in the workspace: Git's configuration can be one.
func TestWritesFollowNoLink(t *testing.T) {
	writes := map[string]func(root string) error{
		"ignore file":   func(root string) error { _, err := EnsureWorkDir(root); return err },
		"artifact":      func(root string) error { return Export(root, "art_1", "<p>new</p>") },
		"image":         func(root string) error { return ExportImage(root, "img_1", "image/png", pngHeader) },
		"image work":    func(root string) error { return ExportImageArtifact(root, "art_2", "image/png", pngHeader) },
		"library skill": func(root string) error { return ExportLibrarySkill(root, "deploy", "new") },
		"guide":         func(root string) error { return WriteGuides(root, map[string]string{"doc": "new"}) },
		"skill file": func(root string) error {
			return WriteSkillFiles(root, "skl_1", []SkillFile{{Path: "run/a.sh", Data: []byte("new"), Executable: true}})
		},
		"core": func(root string) error { return WriteIn(root, WorkDir+"/core.md", []byte("new")) },
	}
	// What the writes above make, and the folders on the way.
	files := []string{
		".gitignore", "art_1.html", "images/img_1.png", "art_2.png", "library/deploy.md", "skills/doc.md",
		"skill-files/skl_1/run/a.sh", "core.md",
	}
	folders := []string{"", "images", "library", "skills", "skill-files", "skill-files/skl_1", "skill-files/skl_1/run"}
	for _, inside := range []bool{false, true} {
		for name, write := range writes {
			for _, at := range append(append([]string{}, files...), folders...) {
				root, target := t.TempDir(), t.TempDir()
				if inside {
					target = filepath.Join(root, "other")
				}
				kept := filepath.Join(target, "kept")
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(kept, []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(root, WorkDir, filepath.FromSlash(at))
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				to := target
				if strings.Contains(at, ".") {
					to = kept
				}
				if inside {
					to, _ = filepath.Rel(filepath.Dir(link), to)
				}
				if err := os.Symlink(to, link); err != nil {
					t.Fatal(err)
				}
				err := write(root) // refused, or the link replaced
				entries, _ := os.ReadDir(target)
				if b, _ := os.ReadFile(kept); string(b) != "mine" || len(entries) != 1 {
					t.Errorf("%s with a link at %q (inside: %v): %q, %d files, %v", name, at, inside, b, len(entries), err)
				}
			}
		}
	}
}

// A link where a file goes is replaced, so an agent cannot keep a file away.
func TestWriteReplacesALink(t *testing.T) {
	root, outside := t.TempDir(), filepath.Join(t.TempDir(), "file")
	if err := os.MkdirAll(filepath.Join(root, WorkDir), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, RefPath("art_1"))
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"<p>one</p>", "<p>two</p>"} {
		if err := Export(root, "art_1", body); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%v, %v", info, err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != body {
			t.Fatalf("%q, %v", b, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(root, WorkDir, ".tmp-*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}
