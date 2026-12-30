package docscheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The repository's own documentation. `make docs` runs this alone.
func TestDocumentation(t *testing.T) {
	if err := Check(filepath.Join("..", "..")); err != nil {
		t.Errorf("fix the documentation or docs/site.json:\n%v", err)
	}
}

func TestCheckFindsProblems(t *testing.T) {
	files := map[string]string{
		"docs/site.json": `{"assets": "docs/assets", "home_source": "docs/index.md", "sections": [
			{"slug": "start", "title": "Start", "pages": [
				{"slug": "install", "title": "Install", "source": "docs/install.md"},
				{"slug": "tasks", "title": "Tasks", "source": "docs/tasks.md"}]}]}`,
		"README.md":           "# Repo\n",
		"docs/assets/one.png": "PNG",
		"docs/index.md":       "# Home\n\n[Install](install.md#a-tasks-token_sha256), [readme](/README.md), [web](https://example.com/x#y).\n\n![One](assets/one.png)\n",
		"docs/install.md":     "# Install\n\n## A task's `token_sha256`\n\n## Twice\n\n## Twice\n\n[Second](#twice-1)\n\n```\n[not a link](nope.md)\n```\n",
		"docs/tasks.md":       "# Tasks\n",
	}
	for _, tc := range []struct{ name, file, old, new, want string }{
		{name: "sound"},
		{"missing file", "docs/index.md", "/README.md", "gone.md", "docs/index.md: link \"gone.md\": docs/gone.md does not exist"},
		{"missing anchor", "docs/index.md", "#a-tasks-token_sha256", "#gone", "docs/install.md has no heading #gone"},
		{"anchor of the title", "docs/install.md", "#twice-1", "#install", "has no heading #install"},
		{"outside", "docs/index.md", "/README.md", "../../x.md", "points outside the repository"},
		{"missing image", "docs/index.md", "one.png", "two.png", "docs/assets/two.png does not exist"},
		{"image elsewhere", "docs/index.md", "assets/one.png", "../README.md", "must be a file under docs/assets"},
		{"missing page", "docs/site.json", "docs/tasks.md", "docs/gone.md", "docs/gone.md"},
		{"page twice", "docs/site.json", "docs/tasks.md", "docs/install.md", "docs/install.md is listed twice"},
		{"address twice", "docs/site.json", `"slug": "tasks"`, `"slug": "install"`, `page "start/install" needs a slug of its own`},
		{"unknown field", "docs/site.json", `"assets"`, `"title": "x", "assets"`, `unknown field "title"`},
		{"id twice", "docs/tasks.md", "# Tasks\n", "# Tasks\n\n## A {#a}\n\n## B {#a}\n", "heading id used twice: a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for rel, body := range files {
				if rel == tc.file {
					if !strings.Contains(body, tc.old) {
						t.Fatalf("%s lacks %q", rel, tc.old)
					}
					body = strings.Replace(body, tc.old, tc.new, 1)
				}
				name := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := Check(root)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}
