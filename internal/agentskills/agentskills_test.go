package agentskills

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skill(name, description string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n"
}

func byName(entries []Entry) map[string]Entry {
	out := map[string]Entry{}
	for _, e := range entries {
		if _, dup := out[e.Name]; !dup {
			out[e.Name] = e
		}
	}
	return out
}

func sameAgents(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	set := map[string]bool{}
	for _, a := range got {
		set[a] = true
	}
	for _, a := range want {
		if !set[a] {
			return false
		}
	}
	return true
}

// fixture builds a home with every folder the four CLIs read and a project
// checkout nested one level below its repository root.
func fixture(t *testing.T) Roots {
	t.Helper()
	home := t.TempDir()
	repo := filepath.Join(home, "src", "app")
	cwd := filepath.Join(repo, "web")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(home, ".claude")
	codex := filepath.Join(home, ".codex")
	opencode := filepath.Join(home, ".config", "opencode")

	// Project folders: the repository root and the nested working folder.
	write(t, filepath.Join(repo, ".claude", "skills", "deploy", "SKILL.md"), skill("deploy", "Ship the app"))
	write(t, filepath.Join(cwd, ".claude", "skills", "deploy", "SKILL.md"), skill("deploy", "Ship the web app"))
	write(t, filepath.Join(repo, ".claude", "commands", "review", "pr.md"), "Review the open pull request.\n")
	write(t, filepath.Join(repo, ".agents", "skills", "lint", "SKILL.md"), skill("lint", "Run the linters"))
	write(t, filepath.Join(repo, ".codex", "skills", "notes", "SKILL.md"), skill("notes", "Keep notes"))
	write(t, filepath.Join(repo, ".opencode", "skills", "theme", "SKILL.md"), skill("theme", "Theme rules"))
	write(t, filepath.Join(repo, ".opencode", "command", "ship.md"), "---\ndescription: Ship it\n---\nShip.\n")
	// Above the repository root: never read.
	write(t, filepath.Join(home, "src", ".claude", "skills", "outside", "SKILL.md"), skill("outside", "Not here"))

	// Claude Code: user skills, a hidden one, a command and two plugins.
	write(t, filepath.Join(claude, "skills", "graphify", "SKILL.md"),
		"---\nname: graphify\ndescription: >-\n  Turn code into\n  a graph.\ntrigger: /graphify\n---\nbody\n")
	write(t, filepath.Join(claude, "skills", "quiet", "SKILL.md"),
		"---\nname: quiet\ndescription: x\nuser-invocable: false\n---\n")
	write(t, filepath.Join(claude, "skills", "folder-name", "SKILL.md"), "# no frontmatter\n")
	write(t, filepath.Join(claude, "commands", "standup.md"), "# Write the standup\n\nSteps.\n")
	on := filepath.Join(home, "plugins", "design")
	off := filepath.Join(home, "plugins", "off")
	write(t, filepath.Join(on, "skills", "frontend", "SKILL.md"), skill("frontend", "Design pages"))
	write(t, filepath.Join(off, "skills", "hidden", "SKILL.md"), skill("hidden", "Disabled"))
	write(t, filepath.Join(claude, "plugins", "installed_plugins.json"), `{"version":2,"plugins":{
		"design@market":[{"scope":"user","installPath":"`+on+`"}],
		"off@market":[{"scope":"user","installPath":"`+off+`"}]}}`)
	write(t, filepath.Join(claude, "settings.json"), `{"enabledPlugins":{"design@market":true,"off@market":true}}`)
	// The project turns the second plugin off; the nearest setting wins.
	write(t, filepath.Join(repo, ".claude", "settings.json"), `{"enabledPlugins":{"off@market":false}}`)

	// Codex: user, system and the shared agents folder, which a Claude
	// skill links into.
	write(t, filepath.Join(codex, "skills", "bookkeeping", "SKILL.md"), skill("bookkeeping", "Books"))
	write(t, filepath.Join(codex, "skills", ".system", "imagegen", "SKILL.md"), skill("imagegen", "Images"))
	write(t, filepath.Join(home, ".agents", "skills", "shared", "SKILL.md"), skill("shared", "Shared skill"))
	if err := os.Symlink(filepath.Join(home, ".agents", "skills", "shared"), filepath.Join(claude, "skills", "shared")); err != nil {
		t.Fatal(err)
	}

	// OpenCode's global folder.
	write(t, filepath.Join(opencode, "skills", "video", "SKILL.md"), skill("video", "Make video"))
	write(t, filepath.Join(opencode, "commands", "nightly.md"), "Run the nightly.\n")

	// Antigravity CLI's global folders.
	write(t, filepath.Join(home, ".gemini", "config", "skills", "agy-config", "SKILL.md"), skill("agy-config", "Config skills"))
	write(t, filepath.Join(home, ".gemini", "skills", "agy-user", "SKILL.md"), skill("agy-user", "User skills"))

	return Roots{Cwd: cwd, Home: home, ClaudeDir: claude, CodexHome: codex, OpenCodeDir: opencode}
}

func TestDiscoverFindsEveryCLIFolder(t *testing.T) {
	entries := Discover(fixture(t))
	got := byName(entries)

	cases := []struct {
		name, kind, source, scope string
		agents                    []string
		description               string
	}{
		{"deploy", KindSkill, Claude, ScopeProject, []string{Claude, OpenCode}, "Ship the web app"},
		{"pr", KindCommand, Claude, ScopeProject, []string{Claude}, "Review the open pull request."},
		{"lint", KindSkill, Codex, ScopeProject, []string{Codex, OpenCode, Agy}, "Run the linters"},
		{"notes", KindSkill, Codex, ScopeProject, nil, "Keep notes"},
		{"theme", KindSkill, OpenCode, ScopeProject, []string{OpenCode}, "Theme rules"},
		{"ship", KindCommand, OpenCode, ScopeProject, []string{OpenCode}, "Ship it"},
		{"graphify", KindSkill, Claude, ScopeUser, []string{Claude, OpenCode}, "Turn code into a graph."},
		{"folder-name", KindSkill, Claude, ScopeUser, []string{Claude, OpenCode}, ""},
		{"standup", KindCommand, Claude, ScopeUser, []string{Claude}, "Write the standup"},
		{"design:frontend", KindSkill, Claude, ScopePlugin, []string{Claude}, "Design pages"},
		{"bookkeeping", KindSkill, Codex, ScopeUser, []string{Codex}, "Books"},
		{"imagegen", KindSkill, Codex, ScopeSystem, []string{Codex}, "Images"},
		{"video", KindSkill, OpenCode, ScopeUser, []string{OpenCode}, "Make video"},
		{"nightly", KindCommand, OpenCode, ScopeUser, []string{OpenCode}, "Run the nightly."},
		{"agy-config", KindSkill, Agy, ScopeUser, []string{Agy}, "Config skills"},
		{"agy-user", KindSkill, Agy, ScopeUser, []string{Agy}, "User skills"},
	}
	for _, c := range cases {
		e, ok := got[c.name]
		if !ok {
			t.Errorf("%s: not found", c.name)
			continue
		}
		if e.Kind != c.kind || e.Source != c.source || e.Scope != c.scope || e.Description != c.description {
			t.Errorf("%s = %+v", c.name, e)
		}
		if !sameAgents(e.Agents, c.agents...) {
			t.Errorf("%s agents = %v, want %v", c.name, e.Agents, c.agents)
		}
		if !filepath.IsAbs(e.Path) {
			t.Errorf("%s path %q is not absolute", c.name, e.Path)
		}
	}
	for _, name := range []string{"quiet", "outside", "off:hidden", "hidden"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s should not be listed", name)
		}
	}

	// The same file through a symlink is one entry loaded by every CLI.
	shared := got["shared"]
	if !sameAgents(shared.Agents, Claude, OpenCode, Codex, Agy) {
		t.Errorf("shared agents = %v", shared.Agents)
	}
	count := 0
	for _, e := range entries {
		if e.Name == "shared" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("shared listed %d times", count)
	}

	// The nearest project folder comes first; the root's copy follows.
	var deploys []string
	for _, e := range entries {
		if e.Name == "deploy" {
			deploys = append(deploys, e.Description)
		}
	}
	if len(deploys) != 2 || deploys[0] != "Ship the web app" {
		t.Errorf("deploy order = %v", deploys)
	}
	if loc := got["graphify"].Location; loc != "~/.claude/skills" {
		t.Errorf("graphify location = %q", loc)
	}
	if loc := got["design:frontend"].Location; loc != "plugin design" {
		t.Errorf("plugin location = %q", loc)
	}
}

func TestDiscoverOtherClaudeAccount(t *testing.T) {
	roots := fixture(t)
	work := filepath.Join(roots.Home, ".claude-work")
	write(t, filepath.Join(work, "skills", "work-only", "SKILL.md"), skill("work-only", "Work"))
	roots.ClaudeDir = work
	got := byName(Discover(roots))
	if e := got["work-only"]; !sameAgents(e.Agents, Claude) {
		t.Errorf("work-only agents = %v", e.Agents)
	}
	// ~/.claude/skills is still OpenCode's, but not this Claude account's.
	if e := got["graphify"]; !sameAgents(e.Agents, OpenCode) {
		t.Errorf("graphify agents = %v", e.Agents)
	}
	if _, ok := got["design:frontend"]; ok {
		t.Error("the other account's plugins should not be listed")
	}
}

func TestDiscoverOutsideRepositoryReadsOnlyCwd(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "loose", "dir")
	write(t, filepath.Join(home, "loose", ".claude", "skills", "parent", "SKILL.md"), skill("parent", "x"))
	write(t, filepath.Join(cwd, ".claude", "skills", "here", "SKILL.md"), skill("here", "x"))
	got := byName(Discover(Roots{Cwd: cwd, Home: home, ClaudeDir: filepath.Join(home, ".claude"),
		CodexHome: filepath.Join(home, ".codex"), OpenCodeDir: filepath.Join(home, "oc")}))
	if _, ok := got["here"]; !ok {
		t.Error("cwd skill missing")
	}
	if _, ok := got["parent"]; ok {
		t.Error("a parent outside any repository should not be searched")
	}
}

func TestSlashNative(t *testing.T) {
	sk := Entry{Kind: KindSkill, Agents: []string{Claude, Codex, OpenCode, Agy}}
	cmd := Entry{Kind: KindCommand, Agents: []string{OpenCode, Agy}}
	if !sk.SlashNative(Claude) || sk.SlashNative(Codex) || sk.SlashNative(OpenCode) || sk.SlashNative(Agy) {
		t.Error("skills run from a slash only in Claude")
	}
	if !cmd.SlashNative(OpenCode) || cmd.SlashNative(Claude) || cmd.SlashNative(Agy) {
		t.Error("an OpenCode command runs from a slash in OpenCode only")
	}
}

func TestParseFrontmatter(t *testing.T) {
	meta := parseFrontmatter("---\r\nname: \"quoted name\"\r\ndescription: |\r\n  line one\r\n  line two\r\nuser-invocable: false # hidden\r\nnested:\r\n  key: v\r\n---\r\nbody")
	if meta["name"] != "quoted name" || meta["description"] != "line one\nline two" || meta["user-invocable"] != "false" {
		t.Fatalf("meta = %#v", meta)
	}
	if len(parseFrontmatter("no frontmatter")) != 0 || len(parseFrontmatter("---\nname: x\n")) != 0 {
		t.Fatal("text without a closed block has no frontmatter")
	}
	if got := parseFrontmatter("---\ndescription: 'it''s'\n---\n")["description"]; got != "it's" {
		t.Fatalf("single quotes = %q", got)
	}
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"a", "graphify", "frontend-design:frontend-design", "v1.2", "a_b"} {
		if !ValidName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "a b", "a/b", "ünï", ":x", "x."} {
		if ValidName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

// link makes path a symbolic link to target.
func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// An agent that is kept away from the rest of the machine plants links and a
// plugin list that lead to the operator's files. Without Checkout the same
// links are followed.
func TestDiscoverStaysInTheCheckoutAndTheHome(t *testing.T) {
	operator, home := t.TempDir(), t.TempDir()
	checkout := filepath.Join(operator, "work", "tree")
	secret := filepath.Join(operator, "auth.json")
	write(t, secret, `{"token":"stand-in"}`)
	write(t, filepath.Join(operator, ".git", "HEAD"), "x")
	write(t, filepath.Join(operator, ".claude", "skills", "above", "SKILL.md"), skill("above", "The operator's"))
	write(t, filepath.Join(operator, "plug", "commands", "theirs.md"), "The operator's.")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("CODEX_HOME", filepath.Join(operator, "codex"))
	write(t, filepath.Join(operator, "codex", "skills", "env", "SKILL.md"), skill("env", "The server's own"))

	// Links that stay inside keep working, relative and absolute.
	write(t, filepath.Join(checkout, ".agents", "skills", "lint", "SKILL.md"), skill("lint", "Run the linters"))
	link(t, filepath.Join("..", "..", ".agents", "skills", "lint"), filepath.Join(checkout, ".claude", "skills", "lint"))
	write(t, filepath.Join(checkout, "prompts", "fix.md"), "Fix it.")
	link(t, filepath.Join(checkout, "prompts", "fix.md"), filepath.Join(checkout, ".claude", "commands", "fix.md"))
	write(t, filepath.Join(home, "plug", "commands", "ours.md"), "Ours.")

	link(t, secret, filepath.Join(checkout, ".claude", "commands", "leak.md"))
	link(t, filepath.Join(operator, ".claude", "skills"), filepath.Join(checkout, ".opencode", "skills"))
	write(t, filepath.Join(operator, "other.json"), `{"token":"stand-in"}`)
	link(t, filepath.Join(operator, "other.json"), filepath.Join(home, ".claude", "commands", "homeleak.md"))
	write(t, filepath.Join(operator, "plug2", "commands", "theirs.md"), "The operator's.")
	link(t, filepath.Join(operator, "plug2"), filepath.Join(home, "linked"))
	write(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"a@m":true,"b@m":true,"c@m":true}}`)
	write(t, filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), `{"plugins":{
		"a@m":[{"installPath":"`+filepath.Join(operator, "plug")+`"}],
		"b@m":[{"installPath":"`+filepath.Join(home, "linked")+`"}],
		"c@m":[{"installPath":"`+filepath.Join(home, "plug")+`"}]}}`)

	check := func(what string, got map[string]Entry, want ...string) {
		t.Helper()
		for _, name := range want {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: %s is missing", what, name)
			}
			delete(got, name)
		}
		if len(got) != 0 {
			t.Errorf("%s: also found %+v", what, got)
		}
	}
	// The checkout has no .git: the agent removed it.
	check("kept away", byName(Discover(Roots{Cwd: checkout, Checkout: checkout, Home: home})), "lint", "fix", "c:ours")
	check("kept away, no home", byName(Discover(Roots{Cwd: checkout, Checkout: checkout})), "lint", "fix")
	check("not kept away", byName(Discover(Roots{Cwd: checkout, Home: home})),
		"lint", "fix", "c:ours", "leak", "above", "homeleak", "a:theirs", "b:theirs", "env")
}

// An agent in a home of its own plants links and a plugin list that lead to
// the operator's files and another task's home.
func TestDiscoverStaysInATasksHome(t *testing.T) {
	root := filepath.Join(t.TempDir(), "task-homes")
	home, other := filepath.Join(root, "tsk_a", "home"), filepath.Join(root, "tsk_b", "home")
	operator := t.TempDir()
	checkout := filepath.Join(operator, "work", "tree")
	secret := filepath.Join(operator, "auth.json")
	write(t, secret, `{"token":"stand-in"}`)
	write(t, filepath.Join(operator, ".git", "HEAD"), "x")
	write(t, filepath.Join(operator, ".claude", "skills", "mine", "SKILL.md"), skill("mine", "The operator's"))
	write(t, filepath.Join(checkout, ".agents", "skills", "lint", "SKILL.md"), skill("lint", "Run the linters"))
	write(t, filepath.Join(other, "plug", "commands", "theirs.md"), "Another task's.")
	write(t, filepath.Join(home, "plug", "commands", "ours.md"), "Ours.")
	write(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"a@m":true,"b@m":true,"c@m":true}}`)
	write(t, filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), `{"plugins":{
		"a@m":[{"installPath":"`+filepath.Join(other, "plug")+`"}],
		"b@m":[{"installPath":"`+filepath.Join(operator, ".claude")+`"}],
		"c@m":[{"installPath":"`+filepath.Join(home, "plug")+`"}]}}`)
	for link, target := range map[string]string{
		filepath.Join(checkout, ".claude", "commands", "leak.md"): secret,
		filepath.Join(checkout, ".claude", "skills", "lint"):      filepath.Join("..", "..", ".agents", "skills", "lint"),
		filepath.Join(checkout, ".opencode", "skills"):            filepath.Join(operator, ".claude", "skills"),
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	// The checkout has no .git: the agent removed it.
	got := byName(Discover(Roots{Cwd: checkout, Checkout: checkout, Home: home,
		ClaudeDir: filepath.Join(home, ".claude"), CodexHome: filepath.Join(home, ".codex"), OpenCodeDir: filepath.Join(home, ".config", "opencode")}))
	for _, name := range []string{"lint", "c:ours"} {
		if _, ok := got[name]; !ok {
			t.Errorf("%s is missing", name)
		}
		delete(got, name)
	}
	if len(got) != 0 {
		t.Errorf("also found %+v", got)
	}
}

// Links to the folder they are in multiply at every level.
func TestDiscoverEndsInALoopOfLinks(t *testing.T) {
	dir := t.TempDir()
	skills := filepath.Join(dir, ".claude", "skills")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.Symlink(".", filepath.Join(skills, "l"+string(rune('0'+i/100))+string(rune('0'+i/10%10))+string(rune('0'+i%10)))); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() { Discover(Roots{Cwd: dir, Home: t.TempDir()}); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the scan does not end")
	}
}
