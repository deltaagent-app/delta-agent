package artifacts

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteSkillFiles(t *testing.T) {
	root := t.TempDir()
	files := []SkillFile{
		{Path: "scripts/fill.py", Executable: true, Data: []byte("print()")},
		{Path: "reference.md", Data: []byte("ref")},
		{Path: "old/gone.txt", Data: []byte("old")},
	}
	if err := WriteSkillFiles(root, "skl_1", files); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, filepath.FromSlash(SkillFilesPath("skl_1")))
	info, err := os.Stat(filepath.Join(dir, "scripts", "fill.py"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("fill.py = %v, %v; want executable", info, err)
	}
	if _, err := os.Stat(filepath.Join(root, WorkDir, ".gitignore")); err != nil {
		t.Fatalf("work dir not self-ignoring: %v", err)
	}

	// An agent's edit and a stray file are replaced by the stored set.
	if err := os.WriteFile(filepath.Join(dir, "reference.md"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	update := []SkillFile{
		{Path: "scripts/fill.py", Data: []byte("print(2)")},
		{Path: "reference.md", Data: []byte("ref")},
	}
	if err := WriteSkillFiles(root, "skl_1", update); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"scripts/fill.py": "print(2)", "reference.md": "ref"} {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if info, _ := os.Stat(filepath.Join(dir, "scripts", "fill.py")); info.Mode().Perm() != 0o644 {
		t.Errorf("fill.py mode = %v, want 0644 after the update", info.Mode().Perm())
	}
	for _, gone := range []string{"stray.txt", "old/gone.txt", "old"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Errorf("%s survived the update: %v", gone, err)
		}
	}

	for _, bad := range []string{"../escape", "/abs", "a/../../b", `a\b`} {
		if err := WriteSkillFiles(root, "skl_1", []SkillFile{{Path: bad, Data: []byte("x")}}); err == nil {
			t.Errorf("path %q was written", bad)
		}
	}
	if err := WriteSkillFiles(root, "../x", nil); err == nil {
		t.Error("an unsafe skill id was accepted")
	}
}
