package docssite

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const testManifest = `{
  "title": "Delta Agent",
  "tagline": "Local control for agents",
  "description": "Delta Agent documentation for testing.",
  "repo_url": "https://gitlab.example.com/group/repo/",
  "branch": "main",
  "assets": "docs/user/assets",
  "home_source": "docs/user/index.md",
  "install": "curl -fsSL https://example.invalid/install.sh | sh",
  "demo_image": "demo.png",
  "demo_alt": "The demo board",
  "demo_caption": "A made-up demo board.",
  "sections": [
    {
      "slug": "getting-started",
      "title": "Getting started",
      "description": "Install and begin.",
      "pages": [
        {
          "slug": "install",
          "title": "Install",
          "summary": "Install Delta Agent.",
          "source": "docs/user/getting-started/install.md",
          "featured": true
        }
      ]
    },
    {
      "slug": "concepts",
      "title": "Concepts",
      "description": "The words.",
      "pages": [
        {
          "slug": "index",
          "title": "Concepts overview",
          "summary": "What the pieces are.",
          "source": "docs/user/concepts/index.md"
        },
        {
          "slug": "tasks",
          "title": "Tasks",
          "summary": "Tasks and runs.",
          "source": "docs/user/concepts/tasks.md",
          "featured": true
        }
      ]
    },
    {
      "slug": "guides",
      "title": "Guides",
      "description": "How-to pages.",
      "pages": [
        {
          "slug": "guide",
          "title": "A guide",
          "summary": "A worked example.",
          "source": "docs/user/guides/guide.md"
        }
      ]
    }
  ]
}`

func writeTestRepo(t *testing.T) (root, manifestPath string) {
	t.Helper()
	root = t.TempDir()
	manifestPath = filepath.Join(root, "docs", "site.json")
	writeTestFile(t, root, "docs/site.json", testManifest)
	writeTestFile(t, root, "README.md", "# Repo\n")
	writeTestFile(t, root, "CONTRIBUTING.md", "# Contribute\n")
	writeTestFile(t, root, "docs/adr/0001-record.md", "# ADR\n")
	writeTestFile(t, root, "docs/user/assets/demo.png", "PNG-DEMO\n")
	writeTestFile(t, root, "docs/user/index.md", `# Delta Agent

Welcome to [install](getting-started/install.md#requirements) and
[tasks](/docs/user/concepts/tasks.md#task-lifecycle). Read the
[guide](guides/guide.md). See the [concepts](concepts/index.md) page.

![Demo](assets/demo.png)

Read [the repository file](/CONTRIBUTING.md) and [the ADR folder](/docs/adr).
`)
	writeTestFile(t, root, "docs/user/getting-started/install.md", `# Install

## Requirements

Install it. See [the queue](/docs/user/concepts/tasks.md#queue-order) and
[this section](#requirements). [Back to the docs](/docs/user/index.md).
`)
	writeTestFile(t, root, "docs/user/concepts/index.md", `# Concepts

## Start here

Read about [tasks](tasks.md).
`)
	writeTestFile(t, root, "docs/user/concepts/tasks.md", `# Tasks

## Task lifecycle

A task moves from queued to review.

## Queue order

See [the lifecycle](#task-lifecycle).

## How a task's context is composed

### Accounts without token_sha256

Context details.
`)
	writeTestFile(t, root, "docs/user/guides/guide.md", `# A guide

![Shot](../assets/demo.png)

See [install](../getting-started/install.md#requirements), [the repo](../../../README.md),
and [CONTRIBUTING.md](/CONTRIBUTING.md).
`)
	return root, manifestPath
}

func readOutput(t *testing.T, outDir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func TestSlugifyAndPageOutRel(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Task lifecycle", "task-lifecycle"},
		{"Accounts without token_sha256", "accounts-without-token_sha256"},
		{"How a task's context is composed", "how-a-tasks-context-is-composed"},
		{"Host / DNS rebinding", "host-dns-rebinding"},
		{"  Review  ", "review"},
		{"Changes, review and pull/merge requests", "changes-review-and-pullmerge-requests"},
	} {
		if got := slugify(tc.in); got != tc.want {
			t.Errorf("slugify(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got, want := pageOutRel("concepts", "index"), "concepts/index.html"; got != want {
		t.Errorf("pageOutRel index = %q, want %q", got, want)
	}
	if got, want := pageOutRel("concepts", "tasks"), "concepts/tasks/index.html"; got != want {
		t.Errorf("pageOutRel page = %q, want %q", got, want)
	}
	if got, want := pageOutRel("troubleshooting", "index"), "troubleshooting/index.html"; got != want {
		t.Errorf("pageOutRel section index = %q, want %q", got, want)
	}
}

func TestStripLeadingH1(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"strips", "\n# Title\n\n## Next\nBody\n", "\n## Next\nBody\n"},
		{"only title", "# Title\nBody\n", "Body\n"},
		{"title at end", "# Only title", ""},
		{"keeps later h1", "## First\n\n# Later\n", "## First\n\n# Later\n"},
		{"no h1", "Intro\n\n# Later\n", "Intro\n\n# Later\n"},
		{"not a heading", "#NoSpace\n", "#NoSpace\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(stripLeadingH1([]byte(tc.in))); got != tc.want {
				t.Errorf("stripLeadingH1(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildSite(t *testing.T) {
	root, _ := writeTestRepo(t)
	outDir := filepath.Join(t.TempDir(), "site")
	err := Build(Options{Root: root, OutDir: outDir, Version: "9.9.9"})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	for _, rel := range []string{
		"index.html",
		"getting-started/install/index.html",
		"concepts/index.html",
		"concepts/tasks/index.html",
		"guides/guide/index.html",
		"assets/demo.png",
		"assets/docs.css",
		"assets/docs.js",
		"assets/mark.svg",
		"assets/search-index.js",
	} {
		if data, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(rel))); err != nil {
			t.Errorf("missing output %s: %v", rel, err)
		} else if len(data) == 0 {
			t.Errorf("empty output %s", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(outDir, "concepts", "index", "index.html")); !os.IsNotExist(err) {
		t.Errorf("index page should not have a nested index folder: %v", err)
	}

	home := readOutput(t, outDir, "index.html")
	for _, want := range []string{
		"<title>Delta Agent — Local control for agents</title>",
		"Documentation · 9.9.9",
		"curl -fsSL https://example.invalid/install.sh | sh",
		`src="assets/demo.png"`,
		`alt="The demo board"`,
		"A made-up demo board.",
		`href="getting-started/install/index.html#requirements"`,
		`href="concepts/tasks/index.html#task-lifecycle"`,
		`href="concepts/index.html"`,
		`href="guides/guide/index.html"`,
		`src="assets/demo.png"`,
		`href="https://gitlab.example.com/group/repo/-/blob/main/CONTRIBUTING.md"`,
		`href="https://gitlab.example.com/group/repo/-/tree/main/docs/adr/"`,
		`src="assets/search-index.js"`,
		`href="assets/docs.css"`,
		`src="assets/docs.js"`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("index.html does not contain %q", want)
		}
	}
	if strings.Contains(home, "Welcome to") == false {
		t.Errorf("index.html lost the home markdown body")
	}
	if strings.Count(home, "<h1") != 1 {
		t.Errorf("home page should have one title H1, got %d", strings.Count(home, "<h1"))
	}

	install := readOutput(t, outDir, "getting-started/install/index.html")
	for _, want := range []string{
		`id="requirements"`,
		`<h1>Install</h1>`,
		`href="../../concepts/tasks/index.html#queue-order"`,
		`href="#requirements"`,
		`href="../../index.html"`,
		"../assets/docs.css",
		"../assets/docs.js",
		"../assets/search-index.js",
	} {
		if !strings.Contains(install, want) {
			t.Errorf("install page does not contain %q", want)
		}
	}
	if strings.Contains(install, "# Install") {
		t.Errorf("install page repeated its leading H1")
	}

	tasks := readOutput(t, outDir, "concepts/tasks/index.html")
	for _, want := range []string{
		`id="task-lifecycle"`,
		`id="queue-order"`,
		`id="how-a-tasks-context-is-composed"`,
		`id="accounts-without-token_sha256"`,
		`href="#task-lifecycle"`,
	} {
		if !strings.Contains(tasks, want) {
			t.Errorf("tasks page does not contain %q", want)
		}
	}

	concepts := readOutput(t, outDir, "concepts/index.html")
	if !strings.Contains(concepts, `<h1>Concepts overview</h1>`) {
		t.Errorf("concepts landing page does not use its manifest title")
	}
	if !strings.Contains(concepts, `href="tasks/index.html"`) {
		t.Errorf("concepts landing page lost its relative link to tasks")
	}

	guide := readOutput(t, outDir, "guides/guide/index.html")
	for _, want := range []string{
		`src="../../assets/demo.png"`,
		`href="../../getting-started/install/index.html#requirements"`,
		`href="https://gitlab.example.com/group/repo/-/blob/main/README.md"`,
		`href="https://gitlab.example.com/group/repo/-/blob/main/CONTRIBUTING.md"`,
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("guide page does not contain %q", want)
		}
	}

	if got := readOutput(t, outDir, "assets/demo.png"); got != "PNG-DEMO\n" {
		t.Errorf("copied demo asset = %q", got)
	}
	search := readOutput(t, outDir, "assets/search-index.js")
	if !strings.HasPrefix(search, "window.DOCS_SEARCH = ") || !strings.HasSuffix(search, ";\n") {
		t.Fatalf("unexpected search index wrapper: %q", search[:min(len(search), 60)])
	}
	var docs []struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Text    string `json:"text"`
		Heading []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"headings"`
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(search, "window.DOCS_SEARCH = "), ";\n")
	if err := json.Unmarshal([]byte(payload), &docs); err != nil {
		t.Fatalf("search index JSON: %v", err)
	}
	foundHome, foundTasks := false, false
	for _, d := range docs {
		switch d.URL {
		case "index.html":
			foundHome = strings.Contains(d.Text, "Welcome to install") || strings.Contains(d.Text, "Welcome to")
		case "concepts/tasks/index.html":
			foundTasks = d.Title == "Tasks" && len(d.Heading) >= 3
		}
	}
	if !foundHome || !foundTasks {
		t.Errorf("search index missing home or tasks: %+v", docs)
	}
}

func TestBuildRelativeLinksAndRepoURLDefaultBranch(t *testing.T) {
	root, _ := writeTestRepo(t)
	manifest := strings.Replace(testManifest, `"branch": "main",`, "", 1)
	writeTestFile(t, root, "docs/site.json", manifest)
	outDir := filepath.Join(t.TempDir(), "site")
	if err := Build(Options{Root: root, OutDir: outDir, Version: "1.0.0"}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	home := readOutput(t, outDir, "index.html")
	if !strings.Contains(home, "https://gitlab.example.com/group/repo/-/blob/main/CONTRIBUTING.md") {
		t.Errorf("default branch was not main: %s", home)
	}
}

func TestBuildValidationErrors(t *testing.T) {
	t.Run("broken links", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		writeTestFile(t, root, "docs/user/getting-started/install.md", `# Install

## Requirements

[bad anchor](#missing) and [bad target](#also-missing).

See [missing page](/docs/user/concepts/nope.md) and
[missing anchor](/docs/user/concepts/tasks.md#no-such-heading).
`)
		outDir := filepath.Join(t.TempDir(), "site")
		err := Build(Options{Root: root, OutDir: outDir, Version: "1"})
		if err == nil {
			t.Fatal("Build succeeded with broken links")
		}
		msg := err.Error()
		for _, want := range []string{
			"docs/user/getting-started/install.md",
			`no heading #missing on this page`,
			`no heading #also-missing on this page`,
			`docs/user/concepts/nope.md does not exist`,
			`no heading #no-such-heading in concepts/tasks`,
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("error does not mention %q:\n%s", want, msg)
			}
		}
		if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
			t.Errorf("a failed build created output %s", outDir)
		}
	})

	t.Run("missing asset and repo escape", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		writeTestFile(t, root, "docs/user/guides/guide.md", `# A guide

![Missing](../assets/missing.png)

See [outside](../../../../etc/passwd).

![Bad image target](/docs/user/concepts/tasks.md)
`)
		err := Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil {
			t.Fatal("Build succeeded with missing asset and escaping link")
		}
		msg := err.Error()
		for _, want := range []string{
			`link "../assets/missing.png": asset docs/user/assets/missing.png does not exist`,
			`points outside the repository`,
			`image "/docs/user/concepts/tasks.md" points at a documentation page, not an asset`,
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("error does not mention %q:\n%s", want, msg)
			}
		}
	})

	t.Run("asset collision", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		writeTestFile(t, root, "docs/user/assets/docs.css", "collision")
		err := Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil || !strings.Contains(err.Error(), `asset docs.css under docs/user/assets collides`) {
			t.Fatalf("asset collision error = %v", err)
		}
	})

	t.Run("manifest validations", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		var m Manifest
		if err := json.Unmarshal([]byte(testManifest), &m); err != nil {
			t.Fatal(err)
		}
		m.Sections[0].Pages[0].Source = "docs/user/missing.md"
		m.Sections[1].Pages[0].Source = "docs/user/concepts/tasks.md" // also used by the tasks page
		m.Sections[2].Pages[0].Slug = "Bad Slug"
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, root, "docs/site.json", string(data))
		err = Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil {
			t.Fatal("Build succeeded with an invalid manifest")
		}
		msg := err.Error()
		for _, want := range []string{
			"source docs/user/missing.md does not exist",
			"is also used by",
			"page slug must be lowercase letters, digits and single hyphens",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("error does not mention %q:\n%s", want, msg)
			}
		}
	})

	t.Run("manifest unknown field and trailing content", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		writeTestFile(t, root, "docs/site.json", strings.Replace(testManifest, `"title": "Delta Agent",`, `"title": "Delta Agent", "extra": true,`, 1))
		err := Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil || !strings.Contains(err.Error(), `unknown field "extra"`) {
			t.Fatalf("unknown field error = %v", err)
		}
		writeTestFile(t, root, "docs/site.json", testManifest+"\n{}")
		err = Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil || !strings.Contains(err.Error(), "trailing content") {
			t.Fatalf("trailing content error = %v", err)
		}
	})

	t.Run("duplicate explicit heading id", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		writeTestFile(t, root, "docs/user/concepts/index.md", "# Concepts\n\n## Start here {#same}\n\n## Again {#same}\n")
		err := Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil || !strings.Contains(err.Error(), "duplicate heading id #same") {
			t.Fatalf("duplicate heading error = %v", err)
		}
	})

	t.Run("repo link without repo_url", func(t *testing.T) {
		root, _ := writeTestRepo(t)
		writeTestFile(t, root, "docs/site.json", strings.Replace(testManifest, `"repo_url": "https://gitlab.example.com/group/repo/",`, `"repo_url": "",`, 1))
		err := Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
		if err == nil || !strings.Contains(err.Error(), "manifest has no repo_url") {
			t.Fatalf("no repo_url error = %v", err)
		}
	})
}

func TestBuildRefusesUnsafeOutput(t *testing.T) {
	root, _ := writeTestRepo(t)
	sentinel := filepath.Join(root, "README.md")
	for _, out := range []string{root, filepath.Dir(root), "/"} {
		err := Build(Options{Root: root, OutDir: out, Version: "1"})
		if err == nil || !strings.Contains(err.Error(), "refusing to write output") {
			t.Errorf("Build to %q: err = %v, want refusal", out, err)
		}
		if _, statErr := os.Stat(sentinel); statErr != nil {
			t.Fatalf("refused build damaged the repository: %v", statErr)
		}
	}
}

func TestBuildLinksToAGitHubRepository(t *testing.T) {
	root, _ := writeTestRepo(t)
	writeTestFile(t, root, "docs/site.json",
		strings.Replace(testManifest, "https://gitlab.example.com/group/repo/", "https://github.com/example/repo", 1))
	outDir := filepath.Join(t.TempDir(), "site")
	if err := Build(Options{Root: root, OutDir: outDir, Version: "1.0.0"}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	home := readOutput(t, outDir, "index.html")
	for _, want := range []string{
		`href="https://github.com/example/repo/blob/main/CONTRIBUTING.md"`,
		`href="https://github.com/example/repo/tree/main/docs/adr/"`,
		`href="https://github.com/example/repo/issues"`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("home page lacks %s", want)
		}
	}
	if strings.Contains(home, "/-/") {
		t.Error("home page has a GitLab address for a GitHub repository")
	}
}

func writeHostedRepo(t *testing.T) string {
	t.Helper()
	root, _ := writeTestRepo(t)
	writeTestFile(t, root, "docs/site.json", strings.Replace(testManifest, `"branch": "main",`, `"branch": "main",
  "site_url": "https://site.example",
  "demo_url": "https://demo.site.example",
  "hosted_privacy": "docs/site-privacy.md",
  "highlights": [{"title": "Durable", "text": "Tasks last.", "source": "docs/user/concepts/tasks.md"}],`, 1))
	writeTestFile(t, root, "docs/site-privacy.md",
		"# Privacy\n\n{{operator_name}}, {{operator_address}}, {{contact_email}}. See [tasks](/docs/user/concepts/tasks.md).\n")
	return root
}

func TestBuildHostedSite(t *testing.T) {
	root := writeHostedRepo(t)
	outDir := filepath.Join(t.TempDir(), "site")
	err := Build(Options{Root: root, OutDir: outDir, Version: "1.0.0", Hosted: &Hosted{
		OperatorName: "Example Ltd", ContactEmail: "hello@site.example",
	}})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for rel, wants := range map[string][]string{
		"index.html": {
			`<link rel="canonical" href="https://site.example/">`,
			`href="https://demo.site.example/"`,
			`href="concepts/tasks/"`,
			`href="getting-started/install/#requirements"`,
			`href="site-privacy/"`,
		},
		"concepts/tasks/index.html": {`<link rel="canonical" href="https://site.example/concepts/tasks/">`, `href="../../"`},
		"site-privacy/index.html":   {"Example Ltd", "hello@site.example", PlaceholderMark + " postal address]"},
		"404.html":                  {`data-root="/"`, `href="/assets/docs.css"`, `href="/concepts/tasks/"`},
		"sitemap.xml":               {"<loc>https://site.example/</loc>", "<loc>https://site.example/concepts/tasks/</loc>"},
		"robots.txt":                {"Sitemap: https://site.example/sitemap.xml"},
		"_headers":                  {"script-src 'self' 'sha256-", "media-src 'self' blob:", "connect-src 'self'"},
		"_redirects":                {"/docs/* /:splat 302", "/demo https://demo.site.example/ 302"},
		"assets/search-index.js":    {`"url":"concepts/tasks/"`},
	} {
		got := readOutput(t, outDir, rel)
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %s", rel, want)
			}
		}
		if strings.Contains(got, "index.html") {
			t.Errorf("%s names an index.html, which the host redirects", rel)
		}
	}
}

// The film replaces the picture on the home page, which stays the share image.
func TestHomeVideo(t *testing.T) {
	root, name := writeTestRepo(t)
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	with := func(fields string) {
		t.Helper()
		out := strings.Replace(string(data), `"demo_image"`, fields+`"demo_image"`, 1)
		if err := os.WriteFile(name, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outDir := filepath.Join(root, "out")
	opts := Options{Root: root, OutDir: outDir, Version: "9.9.9"}

	with(`"video": "film.mp4", `)
	err = Build(opts)
	if err == nil || !strings.Contains(err.Error(), "film.mp4 does not exist") || !strings.Contains(err.Error(), "video needs video_poster and video_label") {
		t.Fatalf("a missing film gave %v", err)
	}

	writeTestFile(t, root, "docs/user/assets/film.mp4", "MP4")
	writeTestFile(t, root, "docs/user/assets/film.webp", "WEBP")
	with(`"video": "film.mp4", "video_poster": "film.webp", "video_label": "What it shows", `)
	if err := Build(opts); err != nil {
		t.Fatal(err)
	}
	home := readOutput(t, outDir, "index.html")
	for _, want := range []string{`src="assets/film.mp4"`, `poster="assets/film.webp"`, `aria-label="What it shows"`, "data-hero-video-toggle"} {
		if !strings.Contains(home, want) {
			t.Errorf("home lacks %s", want)
		}
	}
	if strings.Contains(home, `alt="The demo board"`) {
		t.Error("home shows the picture next to the film")
	}
}

// The archive opens from disk and is not the website: it keeps file names and
// holds no page about who runs the site.
func TestArchiveLeavesOutTheHostedPages(t *testing.T) {
	root := writeHostedRepo(t)
	outDir := filepath.Join(t.TempDir(), "site")
	if err := Build(Options{Root: root, OutDir: outDir, Version: "1.0.0"}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, rel := range []string{"site-privacy", "404.html", "_headers", "_redirects", "robots.txt", "sitemap.xml"} {
		if _, err := os.Stat(filepath.Join(outDir, rel)); !os.IsNotExist(err) {
			t.Errorf("the archive has %s (%v)", rel, err)
		}
	}
	home := readOutput(t, outDir, "index.html")
	if !strings.Contains(home, `href="concepts/tasks/index.html"`) || strings.Contains(home, "site-privacy") {
		t.Error("the archive's home page links as the hosted one does")
	}
}

func TestBuildRejectsBadHighlight(t *testing.T) {
	root := writeHostedRepo(t)
	manifest := readOutput(t, root, "docs/site.json")
	writeTestFile(t, root, "docs/site.json", strings.Replace(manifest, `"text": "Tasks last.", "source": "docs/user/concepts/tasks.md"`, `"text": "Tasks last.", "source": "README.md"`, 1))
	err := Build(Options{Root: root, OutDir: filepath.Join(t.TempDir(), "site"), Version: "1"})
	if err == nil || !strings.Contains(err.Error(), `highlight "Durable"`) {
		t.Fatalf("err = %v, want the highlight named", err)
	}
}

func TestBuildHostedSiteWithoutPrivacyPage(t *testing.T) {
	root := writeHostedRepo(t)
	manifest := readOutput(t, root, "docs/site.json")
	writeTestFile(t, root, "docs/site.json", strings.Replace(manifest, `"hosted_privacy": "docs/site-privacy.md",`, "", 1))
	outDir := filepath.Join(t.TempDir(), "site")
	if err := Build(Options{Root: root, OutDir: outDir, Version: "1.0.0", Hosted: &Hosted{}}); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, rel := range []string{"index.html", "sitemap.xml"} {
		if strings.Contains(readOutput(t, outDir, rel), "site-privacy") {
			t.Errorf("%s links to the page that is off", rel)
		}
	}
}
