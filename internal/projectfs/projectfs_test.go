package projectfs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// project builds a small working directory with a sibling folder outside it,
// so escape attempts have a real target.
func project(t *testing.T) (root, outside string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "repo")
	outside = filepath.Join(base, "secret")
	for _, dir := range []string{root, outside, filepath.Join(root, "docs"), filepath.Join(root, ".git"), filepath.Join(root, "src", "deep")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string][]byte{
		filepath.Join(root, "README.md"):           []byte("# Repo\n\nHello.\n"),
		filepath.Join(root, "b.txt"):               []byte("b"),
		filepath.Join(root, "A.go"):                []byte("package a\n"),
		filepath.Join(root, ".env"):                []byte("KEY=1\n"),
		filepath.Join(root, "docs", "guide.md"):    []byte("guide"),
		filepath.Join(root, ".git", "HEAD"):        []byte("ref: refs/heads/main\n"),
		filepath.Join(root, "song.mp3"):            append([]byte("ID3\x04\x00\x00\x00\x00\x00\x00"), bytes.Repeat([]byte{0xff, 0xfb, 0x90, 0x00}, 64)...),
		filepath.Join(root, "empty.txt"):           nil,
		filepath.Join(root, "src", "deep", "x.ts"): []byte("export const x = 1;\n"),
		filepath.Join(outside, "token.txt"):        []byte("do not show"),
	}
	for name, data := range files {
		if err := os.WriteFile(name, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, outside
}

func TestCleanPath(t *testing.T) {
	ok := map[string]string{
		"":             "",
		".":            "",
		"docs":         "docs",
		"docs/":        "docs",
		"./docs//a.md": "docs/a.md",
		`docs\a.md`:    "docs/a.md",
	}
	for in, want := range ok {
		got, err := CleanPath(in)
		if err != nil || got != want {
			t.Errorf("CleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"/etc/passwd", "..", "../secret", "docs/../../x", `..\x`, "a\x00b"} {
		if _, err := CleanPath(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CleanPath(%q) err = %v; want ErrInvalidPath", in, err)
		}
	}
}

func TestListSortsAndHidesGit(t *testing.T) {
	root, _ := project(t)
	listing, err := List(root, "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range listing.Entries {
		names = append(names, e.Kind+":"+e.Name)
	}
	want := "dir:docs dir:src file:.env file:A.go file:b.txt file:empty.txt file:README.md file:song.mp3"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("root listing\n got %s\nwant %s", got, want)
	}
	for _, e := range listing.Entries {
		if e.Name == ".env" && !e.Hidden {
			t.Error(".env should be marked hidden")
		}
		if e.Name == "b.txt" && e.Size != 1 {
			t.Errorf("b.txt size = %d", e.Size)
		}
	}

	sub, err := List(root, "src/deep")
	if err != nil {
		t.Fatal(err)
	}
	if sub.Path != "src/deep" || len(sub.Entries) != 1 || sub.Entries[0].Path != "src/deep/x.ts" {
		t.Fatalf("nested listing = %+v", sub)
	}
}

func TestListRejectsEscapes(t *testing.T) {
	root, outside := project(t)
	if err := os.Symlink(outside, filepath.Join(root, "linked-out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "token.txt"), filepath.Join(root, "token-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("docs", filepath.Join(root, "docs-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}

	listing, err := List(root, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, e := range listing.Entries {
		seen[e.Name] = e.Kind
	}
	for _, hidden := range []string{"linked-out", "token-link.txt", "dangling", ".git"} {
		if _, ok := seen[hidden]; ok {
			t.Errorf("%s should not be listed", hidden)
		}
	}
	if seen["docs-link"] != "dir" {
		t.Errorf("an in-project link to a folder should list as dir, got %q", seen["docs-link"])
	}

	for _, rel := range []string{"linked-out", "../secret", "/tmp"} {
		if _, err := List(root, rel); err == nil {
			t.Errorf("List(%q) should fail", rel)
		}
	}
	if _, err := List(root, "README.md"); !errors.Is(err, ErrNotDir) {
		t.Errorf("List(file) err = %v; want ErrNotDir", err)
	}
	if _, err := List(root, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("List(missing) err = %v; want ErrNotFound", err)
	}
}

func TestReadText(t *testing.T) {
	root, _ := project(t)
	file, err := Read(root, "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !file.Text || file.Content != "# Repo\n\nHello.\n" || file.MediaType != "text/markdown" || file.Name != "README.md" {
		t.Fatalf("README = %+v", file)
	}
	empty, err := Read(root, "empty.txt")
	if err != nil || !empty.Text || empty.Content != "" {
		t.Fatalf("empty = %+v, %v", empty, err)
	}
	nested, err := Read(root, "./src/deep/x.ts")
	if err != nil || nested.Path != "src/deep/x.ts" || !nested.Text {
		t.Fatalf("nested = %+v, %v", nested, err)
	}
}

func TestReadBinaryIsNotText(t *testing.T) {
	root, _ := project(t)
	file, err := Read(root, "song.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if file.Text || file.Content != "" {
		t.Fatalf("mp3 should not be text: %+v", file)
	}
	if file.MediaType != "audio/mpeg" {
		t.Errorf("mp3 media type = %q", file.MediaType)
	}

	latin1 := filepath.Join(root, "latin1.txt")
	if err := os.WriteFile(latin1, []byte("caf\xe9"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f, err := Read(root, "latin1.txt"); err != nil || f.Text {
		t.Errorf("invalid UTF-8 should not be text: %+v, %v", f, err)
	}
}

func TestReadRejectsEscapesAndSpecialFiles(t *testing.T) {
	root, outside := project(t)
	if err := os.Symlink(filepath.Join(outside, "token.txt"), filepath.Join(root, "token-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked-out")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"token-link.txt", "linked-out/token.txt", "../secret/token.txt", "/etc/hostname"} {
		f, err := Read(root, rel)
		if err == nil {
			t.Errorf("Read(%q) leaked %+v", rel, f)
		}
	}
	if _, err := Read(root, "docs"); !errors.Is(err, ErrNotFile) {
		t.Errorf("Read(dir) err = %v; want ErrNotFile", err)
	}
	if _, err := Read(root, ""); !errors.Is(err, ErrNotFile) {
		t.Errorf("Read(root) err = %v; want ErrNotFile", err)
	}
	if _, err := Read(root, "nope.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read(missing) err = %v; want ErrNotFound", err)
	}

	fifo := filepath.Join(root, "pipe")
	if err := mkfifo(fifo); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if _, err := Read(root, "pipe"); !errors.Is(err, ErrNotFile) {
		t.Errorf("Read(fifo) err = %v; want ErrNotFile", err)
	}
	listing, err := List(root, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range listing.Entries {
		if e.Name == "pipe" {
			t.Error("a named pipe should not be listed")
		}
	}
}

func TestReadTruncatesOnRuneBoundary(t *testing.T) {
	root, _ := project(t)
	// "é" is two bytes; an odd prefix puts the cap in the middle of one.
	data := "x" + strings.Repeat("é", MaxTextBytes/2+10)
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := Read(root, "big.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !file.Text || !file.Truncated {
		t.Fatalf("big file: text=%v truncated=%v", file.Text, file.Truncated)
	}
	if len(file.Content) > MaxTextBytes || !utf8.ValidString(file.Content) {
		t.Fatalf("content len %d valid %v", len(file.Content), utf8.ValidString(file.Content))
	}
	if file.Size != int64(len(data)) {
		t.Errorf("size = %d; want %d", file.Size, len(data))
	}
}
