package skillrepo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		want Repo
	}{
		{"anthropics/skills", Repo{Owner: "anthropics", Repo: "skills"}},
		{"github.com/anthropics/skills", Repo{Owner: "anthropics", Repo: "skills"}},
		{"https://github.com/anthropics/skills", Repo{Owner: "anthropics", Repo: "skills"}},
		{"https://www.GitHub.com/anthropics/skills.git/", Repo{Owner: "anthropics", Repo: "skills"}},
		{"git@github.com:anthropics/skills.git", Repo{Owner: "anthropics", Repo: "skills"}},
		{"https://github.com/anthropics/skills?tab=readme#top", Repo{Owner: "anthropics", Repo: "skills"}},
		{"https://github.com/anthropics/skills/tree/main", Repo{Owner: "anthropics", Repo: "skills", Ref: "main"}},
		{"https://github.com/anthropics/skills/tree/main/document-skills/pdf",
			Repo{Owner: "anthropics", Repo: "skills", Ref: "main", Path: "document-skills/pdf"}},
		{"https://github.com/anthropics/skills/blob/v1.2/pdf/SKILL.md",
			Repo{Owner: "anthropics", Repo: "skills", Ref: "v1.2", Path: "pdf"}},
		{"https://github.com/a/b/blob/main/SKILL.md", Repo{Owner: "a", Repo: "b", Ref: "main"}},
	}
	for _, tc := range cases {
		got, err := Parse(tc.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Parse(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, in := range []string{
		"",
		"skills",
		"https://gitlab.com/a/b",
		"example.com/a/b",
		"https://github.com/-a/b",
		"https://github.com/a/..",
		"https://github.com/a/b/issues/1",
		"https://github.com/a/b/tree/",
		"https://github.com/a/b/tree/-x",
		"https://github.com/a/b/tree/main/../etc",
		"https://github.com/a/b/tree/main/.git/hooks",
		"https://github.com/a/b c",
	} {
		if got, err := Parse(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%q) = %+v, %v; want ErrInvalid", in, got, err)
		}
	}
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScan(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "README.md", "# repo")
	write(t, dir, "skills/pdf/SKILL.md", "---\nname: pdf\ndescription: >\n  Work with\n  PDF files.\nwhen_to_use: A PDF is involved.\n---\n\n# PDF\n\nUse pypdf.\n")
	write(t, dir, "skills/pdf/scripts/fill.py", "print()")
	write(t, dir, "skills/pdf/reference.md", "ref")
	write(t, dir, "skills/plain/SKILL.md", "Just instructions, no frontmatter.")
	write(t, dir, "skills/plain/nested/SKILL.md", "---\nname: nested\n---\nbody")
	write(t, dir, "skills/plain/nested/x.txt", "x")
	write(t, dir, "node_modules/dep/SKILL.md", "ignored")
	write(t, dir, ".git/SKILL.md", "ignored")
	write(t, dir, "skills/huge/SKILL.md", strings.Repeat("a", MaxSkillBytes+1))
	outside := t.TempDir()
	write(t, outside, "SKILL.md", "---\nname: escaped\n---\nsecret")
	if err := os.Symlink(outside, filepath.Join(dir, "skills", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "SKILL.md"), filepath.Join(dir, "skills", "pdf2-SKILL.md")); err != nil {
		t.Fatal(err)
	}

	res, err := Scan(dir, "", "repo")
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 1 {
		t.Errorf("skipped = %d, want 1 (the huge file)", res.Skipped)
	}
	var names []string
	for _, s := range res.Skills {
		names = append(names, s.Path+"="+s.Name)
	}
	if got, want := strings.Join(names, ","), "skills/pdf=pdf,skills/plain=plain,skills/plain/nested=nested"; got != want {
		t.Fatalf("skills = %s, want %s", got, want)
	}
	pdf := res.Skills[0]
	if pdf.Description != "Work with PDF files." || pdf.WhenToUse != "A PDF is involved." {
		t.Errorf("pdf meta = %q / %q", pdf.Description, pdf.WhenToUse)
	}
	if pdf.Instructions != "# PDF\n\nUse pypdf." {
		t.Errorf("pdf instructions = %q", pdf.Instructions)
	}
	if pdf.Files != 2 {
		t.Errorf("pdf files = %d, want 2", pdf.Files)
	}
	if res.Skills[1].Files != 0 || res.Skills[2].Files != 1 {
		t.Errorf("files = %d/%d, want 0/1", res.Skills[1].Files, res.Skills[2].Files)
	}
	if res.Skills[1].Instructions != "Just instructions, no frontmatter." {
		t.Errorf("plain instructions = %q", res.Skills[1].Instructions)
	}

	narrowed, err := Scan(dir, "skills/plain", "repo")
	if err != nil {
		t.Fatal(err)
	}
	if len(narrowed.Skills) != 2 {
		t.Errorf("narrowed scan found %d skills, want 2", len(narrowed.Skills))
	}
	if _, err := Scan(dir, "missing", "repo"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing folder: %v, want ErrNotFound", err)
	}
	if _, err := Scan(dir, "skills/link", "repo"); err == nil {
		t.Error("scan through a symlink leaving the clone succeeded")
	}
}

func TestScanRootSkillUsesFallbackName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SKILL.md", "---\ndescription: d\n---\nbody")
	res, err := Scan(dir, "", "my-repo")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skills) != 1 || res.Skills[0].Name != "my-repo" || res.Skills[0].Path != "" {
		t.Fatalf("skills = %+v", res.Skills)
	}
}

// gitRepo makes base/<owner>/<repo>.git, a bare repository with the given
// files committed on main, and returns the commit.
func gitRepo(t *testing.T, base, owner, repo string, files map[string]string) string {
	t.Helper()
	work := t.TempDir()
	for rel, content := range files {
		write(t, work, rel, content)
	}
	run := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(work, "init", "--quiet", "-b", "main")
	run(work, "add", ".")
	run(work, "commit", "--quiet", "-m", "init")
	bare := filepath.Join(base, owner, repo+".git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bare); err == nil {
		run(work, "push", "--quiet", "--force", bare, "main")
	} else {
		run(base, "clone", "--quiet", "--bare", work, bare)
	}
	return run(work, "rev-parse", "HEAD")
}

func TestClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	commit := gitRepo(t, base, "acme", "skills", map[string]string{
		"pdf/SKILL.md": "---\nname: pdf\n---\nbody",
	})
	f := Fetcher{BaseURL: "file://" + base}

	dir := filepath.Join(t.TempDir(), "clone")
	got, err := f.Clone(context.Background(), Repo{Owner: "acme", Repo: "skills"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != commit {
		t.Errorf("commit = %s, want %s", got, commit)
	}
	res, err := Scan(dir, "", "skills")
	if err != nil || len(res.Skills) != 1 {
		t.Fatalf("scan = %+v, %v", res, err)
	}

	byRef := filepath.Join(t.TempDir(), "clone")
	if _, err := f.Clone(context.Background(), Repo{Owner: "acme", Repo: "skills", Ref: "main"}, byRef); err != nil {
		t.Errorf("clone by branch: %v", err)
	}
	bySHA := filepath.Join(t.TempDir(), "clone")
	if got, err := f.Clone(context.Background(), Repo{Owner: "acme", Repo: "skills", Ref: commit}, bySHA); err != nil || got != commit {
		t.Errorf("clone by commit = %s, %v", got, err)
	}

	_, err = f.Clone(context.Background(), Repo{Owner: "acme", Repo: "skills", Ref: "nope"}, filepath.Join(t.TempDir(), "c"))
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("missing branch: %v, want ErrNotFound", err)
	}
	_, err = f.Clone(context.Background(), Repo{Owner: "acme", Repo: "missing"}, filepath.Join(t.TempDir(), "c"))
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("missing repo: %v, want ErrNotFound", err)
	}
}

func TestReadFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "skills/pdf/SKILL.md", "---\nname: pdf\n---\nRun scripts/fill.py.")
	write(t, dir, "skills/pdf/scripts/fill.py", "print('fill')")
	write(t, dir, "skills/pdf/reference.md", "ref")
	write(t, dir, "skills/pdf/big.bin", strings.Repeat("b", 64))
	write(t, dir, "skills/pdf/inner/SKILL.md", "---\nname: inner\n---\nbody")
	write(t, dir, "skills/pdf/inner/own.txt", "inner's own")
	if err := os.Chmod(filepath.Join(dir, "skills/pdf/scripts/fill.py"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	write(t, outside, "secret.txt", "secret")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "skills/pdf/leak.txt")); err != nil {
		t.Fatal(err)
	}

	res, err := Scan(dir, "", "repo")
	if err != nil {
		t.Fatal(err)
	}
	pdf := res.Skills[0]
	if pdf.Path != "skills/pdf" || pdf.Files != 3 || pdf.FileBytes != int64(64+len("print('fill')")+3) {
		t.Fatalf("pdf = %s files %d bytes %d", pdf.Path, pdf.Files, pdf.FileBytes)
	}

	set, err := ReadFiles(dir, pdf, FileLimits{MaxFiles: 10, MaxFileBytes: 32, MaxTotalBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range set.Files {
		got = append(got, fmt.Sprintf("%s:%v:%s", f.Path, f.Executable, f.Data))
	}
	if want := "reference.md:false:ref,scripts/fill.py:true:print('fill')"; strings.Join(got, ",") != want {
		t.Errorf("files = %s, want %s", strings.Join(got, ","), want)
	}
	if set.Omitted != 1 {
		t.Errorf("omitted = %d, want 1 (big.bin over the per-file cap)", set.Omitted)
	}

	capped, err := ReadFiles(dir, pdf, FileLimits{MaxFiles: 1, MaxFileBytes: 1024, MaxTotalBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if len(capped.Files) != 1 || capped.Files[0].Path != "big.bin" || capped.Omitted != 2 {
		t.Errorf("file-count cap kept %d (%v), omitted %d", len(capped.Files), capped.Files, capped.Omitted)
	}
	total, err := ReadFiles(dir, pdf, FileLimits{MaxFiles: 10, MaxFileBytes: 1024, MaxTotalBytes: 70})
	if err != nil {
		t.Fatal(err)
	}
	if len(total.Files) != 2 || total.Omitted != 1 {
		t.Errorf("total cap kept %d, omitted %d; want 2 and 1", len(total.Files), total.Omitted)
	}
}
