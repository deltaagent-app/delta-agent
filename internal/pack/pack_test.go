package pack

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func samplePack() Pack {
	return Pack{
		Version:     Version,
		Kind:        Kind,
		Name:        "go-review-gate",
		Description: "Review gate pack for Go repos",
		Profiles: []Profile{
			{
				Name:         "Review gate",
				Role:         "Code reviewer",
				Instructions: "Review diffs carefully.",
				Emoji:        "🔍",
				Accent:       "teal",
				AgentKind:    "claude",
				Worktree:     BoolPtr(true),
				Rubric:       "Go PR review",
				Skills:       []string{"Go checks"},
				Memories: []Memory{
					{Content: "Run go vet first.", Category: "workflow", Importance: 4, Pinned: true, Tags: []string{"go"}},
				},
			},
		},
		Skills: []Skill{
			{
				Name:         "Go checks",
				Description:  "Go verification steps",
				WhenToUse:    "Reviewing Go code",
				Instructions: "# Checks\n\nRun go vet and go test.",
				Tags:         []string{"go", "review"},
				Group:        "Quality",
				Files: []SkillFile{
					NewSkillFile("scripts/check.sh", true, []byte("#!/bin/sh\ngo vet ./...\n")),
					NewSkillFile("assets/icon.bin", false, []byte{0x00, 0x01, 0x02, 0xff}),
				},
			},
		},
		Memories: []Memory{
			{Content: "Repository uses Go 1.27.", Category: "project", Importance: 3},
		},
		Rubrics: []Rubric{
			{Name: "Go PR review", Description: "Done checklist", Criteria: []string{"Tests pass", "gofmt clean"}},
		},
		Templates: []Template{
			{Name: "Review PR", Prompt: "Review the diff.", AgentKind: "claude", Worktree: BoolPtr(true)},
		},
	}
}

func TestRoundTripYAMLAndJSON(t *testing.T) {
	p := samplePack()
	dir := t.TempDir()

	yamlPath := filepath.Join(dir, "pack.yaml")
	if err := WriteFile(yamlPath, p, "yaml"); err != nil {
		t.Fatalf("WriteFile yaml: %v", err)
	}
	fromYAML, err := ReadPath(yamlPath)
	if err != nil {
		t.Fatalf("ReadPath yaml: %v", err)
	}
	if fromYAML.Name != p.Name || len(fromYAML.Profiles) != 1 || len(fromYAML.Skills) != 1 || len(fromYAML.Skills[0].Files) != 2 {
		t.Fatalf("unexpected yaml round-trip: %+v", fromYAML)
	}
	bin, err := fromYAML.Skills[0].Files[1].Bytes()
	if err != nil || len(bin) != 4 || bin[0] != 0x00 || bin[3] != 0xff {
		t.Fatalf("binary file round-trip mismatch: %v %x", err, bin)
	}

	jsonPath := filepath.Join(dir, "pack.json")
	if err := WriteFile(jsonPath, p, ""); err != nil {
		t.Fatalf("WriteFile json: %v", err)
	}
	fromJSON, err := ReadPath(jsonPath)
	if err != nil {
		t.Fatalf("ReadPath json: %v", err)
	}
	if fromJSON.Rubrics[0].Name != "Go PR review" || fromJSON.Templates[0].Name != "Review PR" {
		t.Fatalf("unexpected json round-trip: %+v", fromJSON)
	}
}

func TestRoundTripDirectory(t *testing.T) {
	p := samplePack()
	dir := filepath.Join(t.TempDir(), "my-pack")
	if err := WriteDir(dir, p); err != nil {
		t.Fatalf("WriteDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pack.yaml")); err != nil {
		t.Fatalf("missing pack.yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "go-checks", "SKILL.md")); err != nil {
		t.Fatalf("missing SKILL.md: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, "skills", "go-checks", "scripts", "check.sh"))
	if err != nil {
		t.Fatalf("missing supporting script: %v", err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit on check.sh, got %o", fi.Mode().Perm())
	}

	got, err := ReadPath(dir)
	if err != nil {
		t.Fatalf("ReadPath dir: %v", err)
	}
	if len(got.Profiles) != 1 || got.Profiles[0].Rubric != "Go PR review" {
		t.Fatalf("profile mismatch: %+v", got.Profiles)
	}
	if len(got.Skills) != 1 || got.Skills[0].Name != "Go checks" || len(got.Skills[0].Files) != 2 {
		t.Fatalf("skill mismatch: %+v", got.Skills)
	}
	if got.Skills[0].Instructions != "# Checks\n\nRun go vet and go test." {
		t.Fatalf("instructions mismatch: %q", got.Skills[0].Instructions)
	}
	if got.Skills[0].Files[0].Path != "assets/icon.bin" || got.Skills[0].Files[0].Encoding != "base64" {
		t.Fatalf("expected binary file encoded as base64 at index 0, got %+v", got.Skills[0].Files)
	}
}

func TestReadDirRefusesSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "skills", "bad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "bad", "SKILL.md"), []byte("---\nname: bad\n---\nhi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "skills", "bad", "escape.txt")); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDir(dir, "")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	// Symlinks are not regular files so they are skipped.
	if len(got.Skills) != 1 || len(got.Skills[0].Files) != 0 {
		t.Fatalf("expected symlink to be ignored, got %+v", got.Skills[0].Files)
	}
}

func TestValidateRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"no version", "kind: platform-pack\nskills:\n  - name: a\n"},
		{"bad version", "version: 99\nkind: platform-pack\nskills:\n  - name: a\n"},
		{"bad kind", "version: 1\nkind: other\nskills:\n  - name: a\n"},
		{"no items", "version: 1\nkind: platform-pack\nname: empty\n"},
		{"path traversal", "version: 1\nkind: platform-pack\nskills:\n  - name: a\n    files:\n      - path: ../evil\n        content: x\n"},
		{"git path", "version: 1\nkind: platform-pack\nskills:\n  - name: a\n    files:\n      - path: .git/config\n        content: x\n"},
		{"bad rubric", "version: 1\nkind: platform-pack\nrubrics:\n  - name: r\n    criteria: []\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.raw)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected ErrInvalid, got %v", err)
			}
		})
	}
}

func TestParseURL(t *testing.T) {
	cases := []struct {
		in         string
		allowLocal bool
		want       Source
	}{
		{"acme/go-pack", false, Source{URL: "https://github.com/acme/go-pack.git"}},
		{"https://github.com/acme/go-pack/tree/main/packs/review", false, Source{URL: "https://github.com/acme/go-pack.git", Ref: "main", Path: "packs/review"}},
		{"https://gitlab.com/org/sub/packs/-/tree/v1.0/go", false, Source{URL: "https://gitlab.com/org/sub/packs.git", Ref: "v1.0", Path: "go"}},
		{"https://codeberg.org/alice/pack.git#main", false, Source{URL: "https://codeberg.org/alice/pack.git", Ref: "main"}},
		{"git@github.com:acme/go-pack.git", false, Source{URL: "git@github.com:acme/go-pack.git"}},
		{"ssh://git@gitlab.example.com/team/pack.git?ref=dev&path=agent", false, Source{URL: "ssh://git@gitlab.example.com/team/pack.git", Ref: "dev", Path: "agent"}},
		{"file:///tmp/repo", true, Source{URL: "file:///tmp/repo"}},
	}
	for _, tc := range cases {
		got, err := ParseURL(tc.in, tc.allowLocal)
		if err != nil {
			t.Errorf("ParseURL(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseURL(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}

	for _, bad := range []string{
		"",
		"-upload-pack=evil",
		"file:///etc/passwd",
		"https://github.com/acme/repo/tree/main/../etc",
		"https://github.com/acme/repo#../bad",
	} {
		if _, err := ParseURL(bad, false); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseURL(%q) expected ErrInvalid, got %v", bad, err)
		}
	}
}

func TestFetcherCloneLocalRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	work := filepath.Join(base, "work")
	if err := WriteDir(filepath.Join(work, "review-pack"), samplePack()); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit(work, "init", "-b", "main")
	runGit(work, "add", ".")
	runGit(work, "commit", "-m", "init")

	src, err := ParseURL("file://"+work+"?path=review-pack", true)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "clone")
	sha, err := (Fetcher{AllowLocal: true}).Clone(context.Background(), src, dest)
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if len(strings.TrimSpace(sha)) != 40 {
		t.Fatalf("expected 40-char sha, got %q", sha)
	}
	p, err := ReadDir(dest, src.Path)
	if err != nil {
		t.Fatalf("ReadDir clone: %v", err)
	}
	if p.Name != "go-review-gate" || len(p.Profiles) != 1 || len(p.Skills) != 1 {
		t.Fatalf("unexpected cloned pack: %+v", p)
	}
}

func TestStartersValid(t *testing.T) {
	starters := Starters()
	if len(starters) < 2 {
		t.Fatalf("expected at least 2 starter packs, got %d", len(starters))
	}
	for _, s := range starters {
		p := s.Pack
		if err := p.NormalizeAndValidate(); err != nil {
			t.Errorf("starter %q invalid: %v", s.ID, err)
		}
		if _, ok := FindStarter(s.ID); !ok {
			t.Errorf("FindStarter(%q) returned false", s.ID)
		}
	}
}
