package taskhome

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// recipe gives a run a home of its own with the parts named.
func recipe(signIn string, personal bool) *model.SandboxRecipe {
	r := &model.SandboxRecipe{Mounts: []model.SandboxMount{{Part: model.SandboxHome, Access: model.SandboxWrite}}}
	if signIn != "" {
		r.Mounts = append(r.Mounts, model.SandboxMount{Part: model.SandboxSignInFolder, Access: signIn, Shared: model.SandboxSharedAgent})
	}
	if personal {
		r.Mounts = append(r.Mounts, model.SandboxMount{Part: model.SandboxPersonal, Access: model.SandboxRead})
	}
	return r
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, agent string, r *model.SandboxRecipe) Request {
	t.Helper()
	// EnsureHome asks git for the person's name.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	return Request{DataDir: t.TempDir(), UserHome: t.TempDir(), TaskID: "tsk_a", Agent: agent, Recipe: r}
}

func prepare(t *testing.T, req Request) Home {
	t.Helper()
	h, err := Prepare(req)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A second start finds what the first left, and another task has another
// home.
func TestPrepareKeepsTheTasksHome(t *testing.T) {
	req := request(t, "claude", recipe("", false))
	first := prepare(t, req)
	session := filepath.Join(first.Dir, ".claude", "projects", "s.jsonl")
	write(t, session, "said")
	again := prepare(t, req)
	if got, err := os.ReadFile(session); again.Dir != first.Dir || err != nil || string(got) != "said" {
		t.Errorf("second start: home %s, session %q, %v", again.Dir, got, err)
	}
	if len(again.Mounts) != 1 || again.Mounts[0].Source != first.Dir || again.Mounts[0].ReadOnly {
		t.Errorf("mounts = %+v", again.Mounts)
	}
	req.TaskID = "tsk_b"
	if other := prepare(t, req); other.Dir == first.Dir || strings.HasPrefix(other.Dir, filepath.Dir(first.Dir)+"/") {
		t.Errorf("tsk_b has %s", other.Dir)
	}
	for _, id := range []string{"", ".", "..", "../x", "a/b", "a\x00"} {
		if req.TaskID = id; Dir(req.DataDir, id) != "" {
			t.Errorf("id %q names %s", id, Dir(req.DataDir, id))
		}
		if _, err := Prepare(req); err == nil {
			t.Errorf("id %q got a home", id)
		}
	}
	req.TaskID, req.Recipe = "tsk_a", &model.SandboxRecipe{}
	if _, err := Prepare(req); err == nil {
		t.Error("a recipe without a home of its own got one")
	}
}

// Two tasks of one agent reach the one sign-in, each through links in its own
// home, and the folder with it is the only thing they share.
func TestSignInFolderIsLinkedIn(t *testing.T) {
	for agent, s := range signIns {
		t.Run(agent, func(t *testing.T) {
			req := request(t, agent, recipe(s.access, false))
			var missing *NoSignInError
			if _, err := Prepare(req); !errors.As(err, &missing) || !strings.Contains(err.Error(), "container login "+agent+" --sandbox") {
				t.Fatalf("without a sign-in: %v", err)
			}
			dir := SignInDir(req.DataDir, agent)
			write(t, filepath.Join(dir, s.file), "stand-in")
			for _, id := range []string{"tsk_a", "tsk_b"} {
				req.TaskID = id
				h := prepare(t, req)
				if len(h.Mounts) != 2 || h.Mounts[1].Source != dir || h.Mounts[1].ReadOnly != (s.access == model.SandboxRead) {
					t.Errorf("mounts = %+v", h.Mounts)
				}
				for rel, file := range s.links {
					if got, err := os.Readlink(filepath.Join(h.Dir, rel)); err != nil || got != filepath.Join(dir, file) {
						t.Errorf("%s -> %q, %v", rel, got, err)
					}
				}
			}
			// A renewal that replaced the link, and a folder the agent made a
			// link of, are put right at the next start.
			home := Dir(req.DataDir, "tsk_b")
			for rel := range s.links {
				_ = os.Remove(filepath.Join(home, rel))
				write(t, filepath.Join(home, rel), "renewed here")
			}
			prepare(t, req)
			top := filepath.Join(home, strings.Split(firstLink(s), "/")[0])
			if err := os.RemoveAll(top); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			symlink(t, outside, top)
			prepare(t, req)
			if got, err := os.ReadFile(filepath.Join(home, firstLink(s))); err != nil || string(got) != "stand-in" {
				t.Errorf("after the repair: %q, %v", got, err)
			}
			if left, _ := os.ReadDir(outside); len(left) != 0 {
				t.Errorf("the link was followed: %v", left)
			}
		})
	}
}

// firstLink is the link in a home to the sign-in itself.
func firstLink(s signIn) string {
	for rel, file := range s.links {
		if file == s.file {
			return rel
		}
	}
	return ""
}

// What one task leaves in the sign-in folder is gone before the next starts,
// and a sign-in that is a link is refused.
func TestSignInFolderHoldsTheSignInOnly(t *testing.T) {
	req := request(t, "codex", recipe(model.SandboxWrite, false))
	dir := SignInDir(req.DataDir, "codex")
	write(t, filepath.Join(dir, "auth.json"), "stand-in")
	write(t, filepath.Join(dir, "auth.lock"), "")
	write(t, filepath.Join(dir, "config.toml"), "notify = ['planted']")
	write(t, filepath.Join(dir, "sessions", "s.jsonl"), "said")
	outside := t.TempDir()
	write(t, filepath.Join(outside, "kept"), "x")
	symlink(t, outside, filepath.Join(dir, "auth.json.lock"))
	prepare(t, req)
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"auth.json", "auth.lock"}) {
		t.Errorf("the folder holds %v", names)
	}
	if _, err := os.Stat(filepath.Join(outside, "kept")); err != nil {
		t.Error(err)
	}
	if err := os.Rename(filepath.Join(dir, "auth.json"), filepath.Join(outside, "auth.json")); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(outside, "auth.json"), filepath.Join(dir, "auth.json"))
	if _, err := Prepare(req); err == nil || !strings.Contains(err.Error(), "not a file") {
		t.Errorf("a linked sign-in: %v", err)
	}
	if in, ok := SignedIn(req.DataDir, "codex"); in || !ok {
		t.Errorf("SignedIn = %v, %v", in, ok)
	}
	if _, ok := SignedIn(req.DataDir, "opencode"); ok {
		t.Error("opencode has a sign-in folder")
	}
}

// A task that changed agents keeps no sign-in of the former one.
func TestPrepareDropsOtherAgentsSignIns(t *testing.T) {
	req := request(t, "codex", recipe(model.SandboxWrite, false))
	write(t, filepath.Join(SignInDir(req.DataDir, "codex"), "auth.json"), "stand-in")
	h := prepare(t, req)
	gone := []string{".codex/auth.json", ".local/share/opencode/auth.json", ".gemini/antigravity-cli/antigravity-oauth-token"}
	for _, rel := range gone[1:] {
		write(t, filepath.Join(h.Dir, rel), "stand-in")
	}
	kept := filepath.Join(h.Dir, ".claude", ".credentials.json")
	write(t, kept, "its own")
	req.Agent, req.Recipe = "claude", recipe("", false)
	h = prepare(t, req)
	for _, rel := range gone {
		if _, err := os.Lstat(filepath.Join(h.Dir, rel)); !os.IsNotExist(err) {
			t.Errorf("%s is still there", rel)
		}
	}
	if _, err := os.Stat(kept); err != nil || len(h.Mounts) != 1 {
		t.Errorf("claude's own: %v, mounts %+v", err, h.Mounts)
	}
}

// The person's instructions and skills come as a read-only copy; a sign-in,
// and a link that leads out of the folders taken, never does.
func TestPersonalFiles(t *testing.T) {
	req := request(t, "claude", recipe("", true))
	user := req.UserHome
	outside := t.TempDir()
	write(t, filepath.Join(outside, "notes"), "private")
	write(t, filepath.Join(user, ".claude", "CLAUDE.md"), "be brief")
	write(t, filepath.Join(user, ".claude", ".credentials.json"), "stand-in")
	write(t, filepath.Join(user, ".claude", "settings.json"), "{}")
	skills := filepath.Join(user, ".claude", "skills")
	write(t, filepath.Join(skills, "deploy", "SKILL.md"), "how")
	write(t, filepath.Join(skills, "deploy", ".env"), "TOKEN=stand-in")
	write(t, filepath.Join(skills, "deploy", "auth.json"), "stand-in")
	symlink(t, "deploy", filepath.Join(skills, "alias"))
	symlink(t, outside, filepath.Join(skills, "far"))
	symlink(t, filepath.Join(outside, "notes"), filepath.Join(skills, "deploy", "notes"))
	symlink(t, "../../.credentials.json", filepath.Join(skills, "deploy", "plain.md"))
	if err := os.Link(filepath.Join(user, ".claude", ".credentials.json"), filepath.Join(skills, "deploy", "other.md")); err != nil {
		t.Fatal(err)
	}
	h := prepare(t, req)
	for rel, want := range map[string]string{
		".claude/CLAUDE.md": "be brief", ".claude/skills/deploy/SKILL.md": "how", ".claude/skills/alias/SKILL.md": "how",
	} {
		if got, err := os.ReadFile(filepath.Join(h.Dir, rel)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", rel, got, err)
		}
	}
	got := map[string]string{}
	for _, s := range h.Skipped {
		got[s.Path] = s.Reason
	}
	for rel, want := range map[string]string{
		".claude/skills/deploy/.env": model.SandboxSkipSignIn, ".claude/skills/deploy/auth.json": model.SandboxSkipSignIn,
		".claude/skills/deploy/other.md": model.SandboxSkipSignIn, ".claude/skills/deploy/plain.md": model.SandboxSkipLink,
		".claude/skills/deploy/notes": model.SandboxSkipLink, ".claude/skills/far": model.SandboxSkipLink,
	} {
		if got[rel] != want {
			t.Errorf("%s skipped as %q, want %q", rel, got[rel], want)
		}
	}
	copied := PersonalDir(h.Dir)
	if m := h.Mounts[len(h.Mounts)-1]; m.Source != copied || !m.ReadOnly {
		t.Errorf("mount = %+v", m)
	}
	err := filepath.WalkDir(copied, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if data, _ := os.ReadFile(p); strings.Contains(string(data), "stand-in") || strings.Contains(string(data), "private") {
			t.Errorf("%s was copied", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Switched off, or gone from the person's home, it is gone here too; what
	// the agent added stays.
	write(t, filepath.Join(h.Dir, ".claude", "skills", "own", "SKILL.md"), "mine")
	req.Recipe = recipe("", false)
	prepare(t, req)
	if _, err := os.Lstat(filepath.Join(h.Dir, ".claude", "CLAUDE.md")); !os.IsNotExist(err) {
		t.Errorf("the instructions are still there: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(h.Dir, ".claude", "skills")); len(entries) != 1 || entries[0].Name() != "own" {
		t.Errorf("skills left: %v", entries)
	}
	if _, err := os.Lstat(copied); !os.IsNotExist(err) {
		t.Errorf("the copy is still there: %v", err)
	}
}

// A folder that holds a link to itself, or too much, ends the copy, not the
// start.
func TestPersonalFilesAreBounded(t *testing.T) {
	defer func(n int) { maxPersonalFiles = n }(maxPersonalFiles)
	maxPersonalFiles = 20
	req := request(t, "claude", recipe("", true))
	skills := filepath.Join(req.UserHome, ".claude", "skills")
	write(t, filepath.Join(skills, "a", "SKILL.md"), "x")
	for _, name := range []string{"l1", "l2", "l3"} {
		symlink(t, "..", filepath.Join(skills, "a", name))
	}
	h := prepare(t, req)
	if len(h.Skipped) == 0 || len(h.Skipped) > 200 {
		t.Errorf("%d skipped", len(h.Skipped))
	}
}
