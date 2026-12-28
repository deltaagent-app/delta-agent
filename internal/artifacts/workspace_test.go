package artifacts

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractFileAndIDBlocks(t *testing.T) {
	text := "Updated both.\n\n" +
		"````delta-agent:artifact\n" +
		"key: Launch Deck\n" +
		"type: deck\n" +
		"title: Launch deck\n" +
		"file: .delta-agent-artifacts/launch-deck.html\n" +
		"````\n\n" +
		"````delta-agent:artifact\n" +
		"id: art_0123abcd\n" +
		"file: .delta-agent-artifacts/art_0123abcd.html\n" +
		"````\n\n" +
		"````delta-agent:artifact\n" +
		"id: art_0123abcd\n" +
		"title: Renamed only\n" +
		"````\n"
	clean, proposals := Extract(text)
	if clean != "Updated both." {
		t.Fatalf("visible text = %q", clean)
	}
	if len(proposals) != 3 {
		t.Fatalf("proposals = %+v", proposals)
	}
	created := proposals[0]
	if created.Key != "launch-deck" || created.Type != TypeSlides || created.File != ".delta-agent-artifacts/launch-deck.html" ||
		created.HTML != "" || created.ID != "" {
		t.Fatalf("file block = %+v", created)
	}
	// An update by id without a type keeps the stored type: Type stays empty.
	update := proposals[1]
	if update.ID != "art_0123abcd" || update.Type != "" || update.File == "" || update.Title != "" {
		t.Fatalf("id block = %+v", update)
	}
	rename := proposals[2]
	if rename.ID != "art_0123abcd" || rename.Title != "Renamed only" || rename.HTML != "" || rename.File != "" {
		t.Fatalf("metadata-only block = %+v", rename)
	}
}

func TestExtractRejectsHeaderOnlyWithoutFileOrID(t *testing.T) {
	_, proposals := Extract("````delta-agent:artifact\nkey: x\ntype: doc\ntitle: Nothing\n````\n")
	if len(proposals) != 0 {
		t.Fatalf("header-only block without file or id accepted: %+v", proposals)
	}
	_, proposals = Extract("````delta-agent:artifact\nid: art_1\ntype: hologram\n````\n")
	if len(proposals) != 0 {
		t.Fatalf("unknown type accepted on an id update: %+v", proposals)
	}
}

func TestReadFileStaysInsideTheWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, WorkDir, "deck.html"), "  <html>deck</html>\n")
	write(filepath.Join(root, "notes.txt"), "plain text")
	outside := filepath.Join(t.TempDir(), "x.html")
	write(outside, "<html>outside</html>")
	if err := os.Symlink(outside, filepath.Join(root, "escape.html")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(root, "big.html"), "<"+strings.Repeat("x", MaxHTMLBytes))

	if got, err := ReadFile(root, WorkDir+"/deck.html"); err != nil || got != "<html>deck</html>" {
		t.Fatalf("relative = %q, %v", got, err)
	}
	if got, err := ReadFile(root, filepath.Join(root, WorkDir, "deck.html")); err != nil || got != "<html>deck</html>" {
		t.Fatalf("absolute inside = %q, %v", got, err)
	}
	for path, want := range map[string]string{
		"missing.html":      "was not found",
		"../x.html":         "was not found",
		outside:             "outside the working directory",
		"escape.html":       "outside the working directory",
		"notes.txt":         "not an HTML document",
		"big.html":          "larger than",
		WorkDir:             "not a regular file",
		"./" + WorkDir + "": "not a regular file",
	} {
		if _, err := ReadFile(root, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ReadFile(%q) err = %v, want %q", path, err, want)
		}
	}
	if _, err := ReadFile("", "deck.html"); err == nil {
		t.Error("ReadFile without a working directory succeeded")
	}
}

func TestWorkDirExportsAndGuides(t *testing.T) {
	root := t.TempDir()
	if err := Export(root, "art_1", "<html>one</html>"); err != nil {
		t.Fatalf("Export: %v", err)
	}
	if err := Export(root, "../escape", "<html></html>"); err == nil {
		t.Fatal("Export accepted an id with a path")
	}
	if body, err := os.ReadFile(filepath.Join(root, RefPath("art_1"))); err != nil || string(body) != "<html>one</html>" {
		t.Fatalf("export = %q, %v", body, err)
	}
	ignore, err := os.ReadFile(filepath.Join(root, WorkDir, ".gitignore"))
	if err != nil || !strings.HasSuffix(string(ignore), "\n*\n") {
		t.Fatalf(".gitignore = %q, %v", ignore, err)
	}

	if err := WriteGuides(root, map[string]string{"artifact-doc": "doc", "artifact-slides": "slides"}); err != nil {
		t.Fatalf("WriteGuides: %v", err)
	}
	if err := WriteGuides(root, map[string]string{"artifact-doc": "doc v2"}); err != nil {
		t.Fatalf("WriteGuides again: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(root, GuidePath("artifact-doc"))); string(body) != "doc v2" {
		t.Fatalf("guide not rewritten: %q", body)
	}
	if _, err := os.Stat(filepath.Join(root, GuidePath("artifact-slides"))); !os.IsNotExist(err) {
		t.Fatalf("stale guide kept: %v", err)
	}
	// Exports live beside the guides and survive a guide rewrite.
	if _, err := os.Stat(filepath.Join(root, RefPath("art_1"))); err != nil {
		t.Fatalf("export removed by WriteGuides: %v", err)
	}
}

// pngHeader is enough of a PNG for the type sniffer.
var pngHeader = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

func TestReadImageFileSniffsAndBounds(t *testing.T) {
	root := t.TempDir()
	files := map[string][]byte{
		"shot.png":  pngHeader,
		"page.html": []byte("<!doctype html><title>x</title>"),
		"logo.svg":  []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
		"empty.png": {},
		"huge.png":  append(append([]byte{}, pngHeader...), make([]byte, MaxImageBytes)...),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, mime, err := ReadImageFile(root, "shot.png")
	if err != nil || mime != "image/png" || !bytes.Equal(data, pngHeader) {
		t.Fatalf("ReadImageFile(png) = %d bytes, %q, %v", len(data), mime, err)
	}
	for name, want := range map[string]string{
		"page.html": "not a PNG, JPEG, GIF or WebP image",
		"logo.svg":  "not a PNG, JPEG, GIF or WebP image",
		"empty.png": "is empty",
		"huge.png":  "larger than 10 MiB",
		"gone.png":  "was not found",
	} {
		if _, _, err := ReadImageFile(root, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ReadImageFile(%s) = %v, want %q", name, err, want)
		}
	}
	// An HTML publish of an image says which type to use.
	if _, err := ReadFile(root, "shot.png"); err == nil || !strings.Contains(err.Error(), "publish it with type: image") {
		t.Fatalf("ReadFile(png) = %v", err)
	}
}

func TestImageArtifactExportPath(t *testing.T) {
	root := t.TempDir()
	if got := RefPathFor("art_1", TypeImage, "image/jpeg"); got != WorkDir+"/art_1.jpg" {
		t.Fatalf("RefPathFor(image) = %q", got)
	}
	if got := RefPathFor("art_1", TypeDoc, ""); got != RefPath("art_1") {
		t.Fatalf("RefPathFor(doc) = %q", got)
	}
	if err := ExportImageArtifact(root, "art_1", "image/png", pngHeader); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, WorkDir, "art_1.png"))
	if err != nil || !bytes.Equal(got, pngHeader) {
		t.Fatalf("exported = %q, %v", got, err)
	}
	if err := ExportImageArtifact(root, "../escape", "image/png", pngHeader); err == nil {
		t.Fatal("unsafe id was exported")
	}
}
