//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// CI runs only `make verify-docs` for a change scripts/docs-only.sh calls
// documentation, so whatever it does not know has to come out as code.
func TestDocsOnlyScript(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	script := copyReleaseScript(t, repo, "docs-only.sh")
	git := func(args ...string) string {
		t.Helper()
		out, err := runScript(t, repo, nil, "git", args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The answer is the last line; the reason on stderr comes before it.
	answer := func(base string) (string, error) {
		out, err := runScript(t, repo, nil, "bash", script, base)
		return out[strings.LastIndex(out, "\n")+1:], err
	}
	git("init", "-q")
	write("internal/x/x.go", "package x\n\n// Enough text for git to see a rename.\n")
	write("docs/old.md", "# Old\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")

	for _, c := range []struct {
		name   string
		change func()
		want   string
	}{
		{"nothing", func() {}, "false"},
		{"markdown", func() {
			write("README.md", "x")
			write("docs/user/guides/a.md", "x")
			write(".github/pull_request_template.md", "x")
		}, "true"},
		{"page list and image", func() {
			write("docs/site.json", "{}")
			write("docs/user/assets/a.png", "x")
		}, "true"},
		{"deleted page", func() { git("rm", "-q", "docs/old.md") }, "true"},
		{"markdown and code", func() {
			write("README.md", "x")
			write("internal/x/x.go", "package x\n")
			write("docs/z.md", "x")
		}, "false"},
		{"code moved into docs", func() { git("mv", "internal/x/x.go", "docs/x.md") }, "false"},
		{"embedded markdown", func() { write("internal/sampleproject/repo/README.md", "x") }, "false"},
		{"other file in docs", func() { write("docs/build.sh", "x") }, "false"},
		{"other file at the top", func() { write("Makefile", "x") }, "false"},
		{"workflow", func() { write(".github/workflows/ci.yml", "x") }, "false"},
		{"quoted name", func() { write("docs/a\nb.md", "x") }, "false"},
	} {
		c.change()
		git("add", "-A")
		git("commit", "-q", "--allow-empty", "-m", c.name)
		if got, err := answer(base); err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %s", c.name, got, err, c.want)
		}
		git("reset", "-q", "--hard", base)
	}

	if got, err := answer(strings.Repeat("1", 40)); err == nil || got == "true" {
		t.Errorf("a base that is not there: %q, %v", got, err)
	}
}

// go test -run passes when a name matches nothing, so a renamed test would
// leave `make verify-docs` unnoticed.
func TestDocsTestsExist(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	words := func(variable string) []string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^` + variable + ` := (.+)$`).FindSubmatch(makefile)
		if m == nil {
			t.Fatalf("the Makefile has no %s", variable)
		}
		return strings.Fields(string(m[1]))
	}
	var sources strings.Builder
	for _, dir := range words("DOCS_TEST_PACKAGES") {
		files, err := filepath.Glob(filepath.Join("..", "..", dir, "*_test.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s has no tests: %v", dir, err)
		}
		for _, file := range files {
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			sources.Write(src)
		}
	}
	for _, name := range words("DOCS_TESTS") {
		if !strings.Contains(sources.String(), "\nfunc "+name+"(t *testing.T)") {
			t.Errorf("DOCS_TESTS names %s, which is in none of DOCS_TEST_PACKAGES", name)
		}
	}
}
