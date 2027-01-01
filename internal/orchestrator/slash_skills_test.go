package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentskills"
	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func TestFindSlashTokens(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"/review the diff", []string{"review"}},
		{"run /review.", []string{"review"}},
		{"first /a then\n/b:c, and /d-", []string{"a", "b:c", "d"}},
		{"see /usr/bin and a/b and http://x/y", nil},
		{"`/quoted` and (/paren)", nil},
		{"/ alone and /-bad", nil},
		{"tab\t/x", []string{"x"}},
	}
	for _, c := range cases {
		var got []string
		for _, tok := range findSlashTokens(c.text) {
			got = append(got, tok.name)
			if c.text[tok.start] != '/' || c.text[tok.start+1:tok.end] != tok.name {
				t.Errorf("%q: span %d..%d does not hold /%s", c.text, tok.start, tok.end, tok.name)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: tokens = %v, want %v", c.text, got, c.want)
		}
	}
}

func TestSkillCatalogPrefersTheAgentsOwnEntry(t *testing.T) {
	entries := []agentskills.Entry{
		{Name: "lint", Kind: "skill", Source: "codex", Scope: "user", Agents: []string{"codex"}, Path: "/codex/lint"},
		{Name: "lint", Kind: "skill", Source: "claude", Scope: "user", Agents: []string{"claude"}, Path: "/claude/lint"},
		{Name: "deploy", Kind: "skill", Source: "claude", Scope: "user", Agents: []string{"claude"}, Path: "/claude/deploy"},
		{Name: "deploy", Kind: "skill", Source: "claude", Scope: "project", Agents: []string{"claude"}, Path: "/repo/deploy"},
		{Name: "notes", Kind: "skill", Source: "codex", Scope: "project", Agents: nil, Path: "/repo/notes"},
	}
	library := []model.Skill{
		{ID: "skl_1", Name: "Artifact: HTML", Description: "  Build\n a page "},
		{ID: "skl_2", Name: "Lint", WhenToUse: "never wins over a native lint"},
		{ID: "skl_3", Name: "Old", Archived: true},
		{ID: "skl_4", Name: "!!!"},
	}
	got := skillCatalog("claude", entries, library)
	paths := map[string]string{}
	for _, s := range got {
		if _, dup := paths[s.Name]; dup {
			t.Fatalf("%s listed twice", s.Name)
		}
		paths[s.Name] = s.Path + s.SkillID
		if s.Agents == nil {
			t.Errorf("%s has nil agents", s.Name)
		}
	}
	want := map[string]string{
		"deploy":        "/repo/deploy",
		"lint":          "/claude/lint",
		"artifact-html": "skl_1",
		"notes":         "/repo/notes",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("catalog = %v, want %v", paths, want)
	}
	if got[0].Name != "deploy" || !got[0].Native {
		t.Fatalf("first entry = %+v, want the native project skill", got[0])
	}
	for _, s := range got {
		if s.Name == "artifact-html" && (s.Description != "Build a page" || s.Source != SourceLibrary) {
			t.Errorf("library entry = %+v", s)
		}
	}

	// For Codex the codex copy of lint wins.
	for _, s := range skillCatalog("codex", entries, nil) {
		if s.Name == "lint" && s.Path != "/codex/lint" {
			t.Errorf("codex lint = %+v", s)
		}
	}
}

func TestResolveSlashSkillsPerAgent(t *testing.T) {
	catalog := []SlashSkill{
		{Name: "graphify", Kind: "skill", Source: "claude", Scope: "user", Agents: []string{"claude", "opencode", "codex"}, Path: "/h/.claude/skills/graphify/SKILL.md"},
		{Name: "ship", Kind: "command", Source: "opencode", Scope: "project", Agents: []string{"opencode"}, Path: "/r/.opencode/command/ship.md"},
		{Name: "checklist", Kind: "skill", Source: SourceLibrary, Scope: SourceLibrary, Agents: []string{}, SkillID: "skl_1"},
	}
	text := "/graphify the repo, then /checklist and /ship. Leave /unknown and /usr/bin alone; /graphify again."
	cases := map[string]string{
		"claude":   "/graphify the repo, then $checklist and $ship. Leave /unknown and /usr/bin alone; /graphify again.",
		"codex":    "$graphify the repo, then $checklist and $ship. Leave /unknown and /usr/bin alone; $graphify again.",
		"opencode": "$graphify the repo, then $checklist and /ship. Leave /unknown and /usr/bin alone; $graphify again.",
	}
	for kind, want := range cases {
		got, refs := resolveSlashSkills(text, kind, catalog)
		if got != want {
			t.Errorf("%s:\n got %q\nwant %q", kind, got, want)
		}
		if len(refs) != 3 || refs[0].Name != "graphify" || refs[1].Name != "checklist" || refs[2].Name != "ship" {
			t.Errorf("%s refs = %+v", kind, refs)
		}
	}

	if got, refs := resolveSlashSkills("nothing to see /here", "claude", catalog); got != "nothing to see /here" || refs != nil {
		t.Errorf("unknown names changed the text: %q %v", got, refs)
	}

	var many []SlashSkill
	var b strings.Builder
	for i := 0; i < maxSkillRefs+2; i++ {
		name := "s" + string(rune('a'+i))
		many = append(many, SlashSkill{Name: name, Kind: "skill", Source: "claude", Agents: []string{"claude"}})
		b.WriteString("/" + name + " ")
	}
	if _, refs := resolveSlashSkills(b.String(), "claude", many); len(refs) != maxSkillRefs {
		t.Errorf("refs = %d, want the cap %d", len(refs), maxSkillRefs)
	}
}

func TestRenderSkillRefsFormat(t *testing.T) {
	refs := []requestedSkill{
		{SlashSkill: SlashSkill{Name: "graphify", Kind: "skill", Source: "claude", Scope: "user"}, token: "/graphify", file: "/h/SKILL.md"},
		{SlashSkill: SlashSkill{Name: "checklist", Source: SourceLibrary}, token: "$checklist", file: ".delta-agent-artifacts/library/checklist.md"},
	}
	got := withSkillRefs("do it  \n", refs)
	for _, want := range []string{
		"do it\n\n" + skillRefsHeading + "\n",
		"\n- /graphify (claude user skill) → /h/SKILL.md",
		"\n- $checklist (Delta Agent library skill) → .delta-agent-artifacts/library/checklist.md",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered list lacks %q:\n%s", want, got)
		}
	}
	if withSkillRefs("plain", nil) != "plain" {
		t.Error("no refs must leave the text alone")
	}
}

func TestLibrarySlug(t *testing.T) {
	for in, want := range map[string]string{
		"Artifact: HTML":          "artifact-html",
		"  Delta Agent artifacts": "delta-agent-artifacts",
		"Deploy -- checklist!":    "deploy-checklist",
		"Ünïcode only":            "n-code-only",
		"???":                     "",
	} {
		if got := librarySlug(in); got != want {
			t.Errorf("librarySlug(%q) = %q, want %q", in, got, want)
		}
	}
}

// A message that names a project skill and a library skill reaches the agent
// rewritten, with the list of files appended and the library skill exported.
func TestSlashSkillsReachTheAgent(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	home := os.Getenv("HOME")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	ctx := context.Background()
	repo := t.TempDir()
	skillFile := filepath.Join(repo, ".claude", "skills", "deploy", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillFile, []byte("---\nname: deploy\ndescription: Ship it\n---\nSteps.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project := createTestProject(t, o, "Atlas", repo)
	if _, err := o.CreateSkill(ctx, project.ID, SkillInput{
		Name: strp("Release notes"), Description: strp("Write the notes"), Instructions: strp("List every change."),
	}); err != nil {
		t.Fatal(err)
	}
	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "Prepare the release", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	catalog, err := o.TaskSkills(ctx, task.ID)
	if err != nil {
		t.Fatalf("TaskSkills: %v", err)
	}
	names := map[string]SlashSkill{}
	for _, s := range catalog {
		names[s.Name] = s
	}
	if s := names["deploy"]; !s.Native || s.Path != skillFile || s.Scope != "project" {
		t.Fatalf("deploy = %+v", s)
	}
	if s := names["release-notes"]; s.Source != SourceLibrary || s.Native || s.SkillID == "" {
		t.Fatalf("release-notes = %+v", s)
	}

	if _, err := o.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, task.ID, model.TaskReview)
	if _, err := o.SendMessage(ctx, task.ID, "/deploy now, using /release-notes and /nope", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	prompts := fake.promptsCopy()
	last := prompts[len(prompts)-1]
	wantPrefix := "/deploy now, using $release-notes and /nope\n\n" + skillRefsHeading + "\n"
	if !strings.HasPrefix(last, wantPrefix) {
		t.Fatalf("prompt =\n%s", last)
	}
	for _, want := range []string{
		"\n- /deploy (claude project skill) → " + skillFile,
		"\n- $release-notes (Delta Agent library skill) → " + artifactspkg.LibrarySkillPath("release-notes"),
	} {
		if !strings.Contains(last, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, last)
		}
	}
	body, err := os.ReadFile(filepath.Join(repo, artifactspkg.LibrarySkillPath("release-notes")))
	if err != nil || !strings.Contains(string(body), "List every change.") {
		t.Fatalf("exported skill = %q, %v", body, err)
	}

	events, err := st.ListEvents(ctx, task.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Type == "skill.requested" {
			found = true
		}
	}
	if !found {
		t.Fatal("no skill.requested event on the timeline")
	}

	// A message without a known name is delivered untouched.
	waitTaskStatus(t, st, task.ID, model.TaskReview)
	if _, err := o.SendMessage(ctx, task.ID, "plain /nope", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	prompts = fake.promptsCopy()
	if got := prompts[len(prompts)-1]; got != "plain /nope" {
		t.Fatalf("plain prompt = %q", got)
	}
}

// A run in a container or under the agent user can link to files that only
// the server can read. The menu shows nothing of them, from the checkout or
// from the home those runs share. Without isolation linked skills stay.
func TestTaskSkillsOfAnIsolatedRunFollowNoLinkOut(t *testing.T) {
	for name, c := range map[string]struct {
		isolate func(c *config.Config, home string)
		want    []string
	}{
		"container":      {func(c *config.Config, home string) { c.Container.Enabled, c.Container.Home = true, home }, []string{"lint"}},
		"agent user":     {func(c *config.Config, home string) { c.AgentUser.Name, c.AgentUser.HomeView = "agent", home }, []string{"lint"}},
		"none of either": {nil, []string{"leak", "lint", "plug:theirs", "shared"}},
	} {
		t.Run(name, func(t *testing.T) {
			o, st, _ := newPhase3Test(t, nil)
			for _, env := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_CONFIG_HOME"} {
				t.Setenv(env, "")
			}
			home := os.Getenv("HOME")
			if c.isolate != nil {
				home = t.TempDir()
				cfg := *o.conf()
				c.isolate(&cfg, home)
				o.cfg.Store(&cfg)
			}
			operator, repo := t.TempDir(), t.TempDir()
			write := func(path, body string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			link := func(target, path string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			const secret = "stand-in secret"
			write(filepath.Join(operator, "secret"), secret)
			write(filepath.Join(operator, "skills", "shared", "SKILL.md"), "---\ndescription: "+secret+"\n---\n")
			write(filepath.Join(operator, "plug", "commands", "theirs.md"), secret)
			write(filepath.Join(repo, ".agents", "skills", "lint", "SKILL.md"), "---\ndescription: Lint\n---\n")
			link(filepath.Join("..", "..", ".agents", "skills", "lint"), filepath.Join(repo, ".claude", "skills", "lint"))
			link(filepath.Join(operator, "secret"), filepath.Join(repo, ".claude", "commands", "leak.md"))
			link(filepath.Join(operator, "skills", "shared"), filepath.Join(home, ".claude", "skills", "shared"))
			write(filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"plug@m":true}}`)
			write(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"),
				`{"plugins":{"plug@m":[{"scope":"user","installPath":"`+filepath.Join(operator, "plug")+`"}]}}`)

			createQueued(t, st, "tsk_menu", repo, time.Now(), false, "")
			skills, err := o.TaskSkills(context.Background(), "tsk_menu")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, s := range skills {
				got = append(got, s.Name)
				if c.isolate != nil && strings.Contains(s.Description, secret) {
					t.Errorf("%s shows the file behind the link: %q", s.Name, s.Description)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("menu = %q, want %q", got, c.want)
			}
		})
	}
}
