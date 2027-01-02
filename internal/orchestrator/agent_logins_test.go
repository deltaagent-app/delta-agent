package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

const (
	heldClaudeToken     = "sk-ant-oat01-HeldDefaultToken0123456789abcdefghijklmnop"
	heldClaudeWorkToken = "sk-ant-oat01-HeldWorkAccountToken0123456789abcdefghij"
	heldClaudeKey       = "sk-ant-api03-HeldApiKey0123456789abcdefghijklmnopqrstu"
)

// containsValue reports whether any of the strings holds secret.
func containsValue(secret string, ss ...string) bool {
	for _, s := range ss {
		if strings.Contains(s, secret) {
			return true
		}
	}
	return false
}

// assertNowhere fails when secret is in a start's argv, the pane input,
// the timeline or the wrapper files under dir.
func assertNowhere(t *testing.T, secret string, st *store.Store, taskID string, fake *resumeFakeHerdr, dir string) {
	t.Helper()
	for _, args := range fake.startArgs() {
		if containsValue(secret, args...) {
			t.Errorf("agent.start args carry the credential: %q", args)
		}
	}
	if containsValue(secret, fake.paneCallLog()...) {
		t.Errorf("pane input carries the credential: %q", fake.paneCallLog())
	}
	evs, err := st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(evs)
	if strings.Contains(string(raw), secret) {
		t.Errorf("the timeline carries the credential")
	}
	if dir == "" {
		return
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), secret) {
			t.Errorf("%s carries the credential", path)
		}
		return nil
	})
}

func TestAgentLoginsSealedAndWriteOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	l, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: "default", Method: model.LoginAPIKey, Value: " " + heldClaudeKey + "\n",
	})
	if err != nil {
		t.Fatalf("SetAgentLogin: %v", err)
	}
	if l.Kind != "claude" || l.Account != DefaultClaudeAccountID || l.Method != model.LoginAPIKey || l.UpdatedAt == nil {
		t.Fatalf("stored = %+v", l)
	}
	if len(l.Runtimes) == 0 || l.Runtimes[0].Runtime != model.LoginRuntimeHost || !l.Runtimes[0].Active ||
		l.Runtimes[0].Source != model.LoginSourcePlatform || !l.Runtimes[0].SignedIn {
		t.Fatalf("runtimes = %+v", l.Runtimes)
	}
	raw, _ := json.Marshal(l)
	if strings.Contains(string(raw), heldClaudeKey) {
		t.Fatalf("the login's JSON carries its credential: %s", raw)
	}
	rec, err := st.GetAgentLogin(ctx, "claude", DefaultClaudeAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.Sealed, "v1:") || strings.Contains(rec.Sealed, heldClaudeKey) {
		t.Fatalf("stored credential is not sealed: %q", rec.Sealed)
	}

	list, err := o.ListAgentLogins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Claude, Codex, OpenCode, OpenCode's Mistral and Gemini keys and the
	// OpenCode Go key Claude and Codex use.
	if len(list) != 6 || list[0].Kind != "claude" || list[0].Method != model.LoginAPIKey || len(list[0].Methods) != 1 ||
		list[0].UsedBy != nil || list[5].Account != openCodeGo.ID {
		t.Fatalf("list = %+v", list)
	}
	raw, _ = json.Marshal(list)
	if strings.Contains(string(raw), heldClaudeKey) {
		t.Fatal("the list carries the credential")
	}
	evs, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(evs)
	if !strings.Contains(string(raw), "agent_login.changed") || strings.Contains(string(raw), heldClaudeKey) {
		t.Fatalf("timeline = %s", raw)
	}

	for name, in := range map[string]AgentLoginInput{
		"token":          {Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken},
		"key as token":   {Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeKey},
		"token as key":   {Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeToken},
		"empty":          {Kind: "claude", Method: model.LoginAPIKey, Value: "  "},
		"inner space":    {Kind: "claude", Method: model.LoginAPIKey, Value: "sk-ant-api03 abc"},
		"unknown method": {Kind: "claude", Method: "password", Value: heldClaudeKey},
		"codex":          {Kind: "codex", Method: model.LoginAPIKey, Value: "sk-proj-abc"},
		"codex account":  {Kind: "codex", Account: "work", Method: model.LoginAPIKey, Value: "sk-proj-abc"},
		"no account":     {Kind: "claude", Account: "cacct_missing", Method: model.LoginAPIKey, Value: heldClaudeKey},
		"custom kind":    {Kind: "aider", Method: model.LoginAPIKey, Value: "x"},
	} {
		if _, err := o.SetAgentLogin(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	// A replacement changes the method and keeps one row.
	if _, err := seedLogin(ctx, o, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := st.ListAgentLogins(ctx); len(rows) != 1 || rows[0].Method != model.LoginAPIKey {
		t.Fatalf("rows = %+v", rows)
	}

	if err := o.DeleteAgentLogin(ctx, "claude", "default"); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteAgentLogin(ctx, "claude", "default"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}

	// Removing an added account removes the sign-in held for it.
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedLogin(ctx, o, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken}); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteClaudeAccount(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetAgentLogin(ctx, "claude", work.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the removed account's sign-in = %v, want gone", err)
	}
}

// Codex and OpenCode are listed with their own sign-in per runtime and no
// method Delta Agent can hold; the OpenCode Go key Claude and Codex can use
// comes last.
func TestAgentLoginsListOtherAgents(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	c := *o.conf()
	c.Agents.Allowed = []string{"claude", "codex"}
	o.cfg.Store(&c)
	list, err := o.ListAgentLogins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[1].Kind != "codex" || list[1].Account != "" || len(list[1].Methods) != 0 ||
		list[1].Runtimes[0].Source != model.LoginSourceFiles || list[2].Account != openCodeGo.ID {
		t.Fatalf("list = %+v", list)
	}
}

// A container run of an account with no held sign-in uses the container
// home's sign-in, shared by every Claude account; the list says so.
func TestAgentLoginRuntimesInContainer(t *testing.T) {
	home := t.TempDir()
	cfg := config.Defaults()
	cfg.Container.Enabled = true
	cfg.Container.Home = home
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	rts := loginRuntimes(cfg, model.AgentLogin{Kind: "claude"}, "/nowhere", nil, false)
	if len(rts) != 2 || rts[0].Active || rts[0].SignedIn || !rts[1].Active || !rts[1].SignedIn ||
		rts[1].Where != home || !rts[1].Shared || rts[1].Source != model.LoginSourceFiles {
		t.Fatalf("runtimes = %+v", rts)
	}
	rts = loginRuntimes(cfg, model.AgentLogin{Kind: "claude", Method: model.LoginOAuthToken}, "/nowhere", nil, false)
	if rts[1].Source != model.LoginSourcePlatform || !rts[1].SignedIn || rts[1].Shared || rts[1].Where != "" {
		t.Fatalf("held runtimes = %+v", rts)
	}
	rts = loginRuntimes(cfg, model.AgentLogin{Kind: "claude", Method: model.LoginOAuthToken, Locked: true}, "/nowhere", nil, false)
	if rts[0].SignedIn || rts[1].SignedIn {
		t.Fatalf("locked runtimes = %+v", rts)
	}
}

// Antigravity CLI's host sign-in comes from `agy login --status`, which is
// asked once per list; its container and agent user rows have no file check.
func TestAgentLoginsAgyHostSignIn(t *testing.T) {
	o, f := setupOrchestrator(t, "agy")
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{transcript.AgentAgy} })
	ctx := context.Background()
	list, err := o.ListAgentLogins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Kind != transcript.AgentAgy || len(list[0].Runtimes) != 1 ||
		!list[0].Runtimes[0].SignedIn || list[0].Runtimes[0].Source != model.LoginSourceFiles ||
		list[0].Runtimes[0].Where == "" {
		t.Fatalf("signed-in agy = %+v", list)
	}
	f.mu.Lock()
	f.out["agy login --status"] = "Not signed in\n"
	f.codes["agy login --status"] = 1
	f.mu.Unlock()
	list, err = o.ListAgentLogins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Runtimes[0].SignedIn {
		t.Fatalf("signed-out agy = %+v", list)
	}
}

// On the host a held token reaches the run through the workspace
// environment only; the home's .claude.json is marked onboarded.
func TestStartWithHeldClaudeToken(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	if _, err := seedLogin(ctx, o, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
		t.Fatal(err)
	}
	createSharedTask(t, st, "tsk_held", repo)
	view, err := o.StartTask(ctx, "tsk_held")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", view.Task, err)
	}
	envs := fake.workspaceEnvs()
	if len(envs) != 1 || envs[0][envClaudeOAuthToken] != heldClaudeToken {
		t.Fatalf("workspace env = %v", envs)
	}
	if _, ok := envs[0][envClaudeAPIKey]; ok {
		t.Errorf("%s set for a token", envClaudeAPIKey)
	}
	assertNowhere(t, heldClaudeToken, st, "tsk_held", fake, "")
	evs, _ := st.ListEvents(ctx, "tsk_held", 0)
	found := false
	for _, ev := range evs {
		if ev.Type == "run.starting" && ev.Payload["held_login"] == model.LoginOAuthToken {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not record the held sign-in's method: %+v", evs)
	}
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil || !strings.Contains(string(b), `"hasCompletedOnboarding": true`) {
		t.Fatalf("~/.claude.json = %s, %v", b, err)
	}
}

// HeldClaudeLogins gives the usage reader each Claude account's method and
// opened credential; the credential still never appears in API views.
func TestHeldClaudeLoginsOpensValues(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	if _, err := seedLogin(ctx, o, AgentLoginInput{
		Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken,
	}); err != nil {
		t.Fatal(err)
	}
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: work.ID, Method: model.LoginAPIKey, Value: heldClaudeKey,
	}); err != nil {
		t.Fatal(err)
	}
	held := o.HeldClaudeLogins()
	if held[DefaultClaudeAccountID] != (limits.HeldLogin{Method: model.LoginOAuthToken, Value: heldClaudeToken}) {
		t.Errorf("default held login = %+v", held[DefaultClaudeAccountID])
	}
	if held[work.ID] != (limits.HeldLogin{Method: model.LoginAPIKey, Value: heldClaudeKey}) {
		t.Errorf("work held login = %+v", held[work.ID])
	}
}

// Two Claude accounts sharing an unauthenticated ~/.claude each run with
// their own held token, including Default and Work on the same config dir.
func TestStartSharedClaudeConfigDirUsesHeldTokens(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account string
		token   string
		other   string
	}{
		{"default", "", heldClaudeToken, heldClaudeWorkToken},
		{"work", "work", heldClaudeWorkToken, heldClaudeToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			repo := newGitRepo(t)
			o, st, fake := newPhase3Test(t, nil)
			ctx := context.Background()
			home, _ := os.UserHomeDir()
			shared := filepath.Join(home, ".claude")
			if err := os.MkdirAll(shared, 0o700); err != nil {
				t.Fatal(err)
			}
			work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: shared})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := seedLogin(ctx, o, AgentLoginInput{
				Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := seedLogin(ctx, o, AgentLoginInput{
				Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken,
			}); err != nil {
				t.Fatal(err)
			}
			id := "tsk_shared_" + tc.name
			task := model.Task{
				ID: id, Title: id, Prompt: "do " + id, RepoPath: repo,
				AgentKind: "claude", Status: model.TaskQueued,
			}
			if tc.account == "work" {
				task.AgentAccount, task.AgentConfigDir = work.ID, shared
			}
			if err := st.CreateTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			view, err := o.StartTask(ctx, id)
			if err != nil || view.Task.Status == model.TaskFailed {
				t.Fatalf("StartTask = %+v, %v", view.Task, err)
			}
			envs := fake.workspaceEnvs()
			if len(envs) != 1 || envs[0][envClaudeOAuthToken] != tc.token {
				t.Fatalf("workspace env = %v, want %s", envs, envClaudeOAuthToken)
			}
			if _, ok := envs[0][envClaudeAPIKey]; ok {
				t.Errorf("%s set for a token", envClaudeAPIKey)
			}
			if _, err := os.Stat(filepath.Join(shared, ".credentials.json")); !os.IsNotExist(err) {
				t.Fatalf("shared unauthenticated directory gained a credential: %v", err)
			}
			assertNowhere(t, tc.token, st, id, fake, "")
			assertNowhere(t, tc.other, st, id, fake, "")
		})
	}
}

// A held API key goes in Delta Agent's own variable, read by an apiKeyHelper
// merged into the mode's --settings; ANTHROPIC_API_KEY would make Claude
// Code ask about it and show its end on screen.
func TestStartWithHeldClaudeKeyMergesSettings(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	createModeTask(t, o, "tsk_key", repo, "claude", model.PermissionReadOnly)
	view, err := o.StartTask(ctx, "tsk_key")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", view.Task, err)
	}
	env := fake.workspaceEnvs()[0]
	if env[envClaudeAPIKey] != heldClaudeKey {
		t.Fatalf("%s = %q", envClaudeAPIKey, env[envClaudeAPIKey])
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", envClaudeOAuthToken} {
		if _, ok := env[name]; ok {
			t.Errorf("%s set for a held API key", name)
		}
	}
	args := fake.startArgs()[0]
	settings := 0
	for i, a := range args {
		if a != "--settings" || i+1 >= len(args) {
			continue
		}
		settings++
		var doc map[string]any
		if err := json.Unmarshal([]byte(args[i+1]), &doc); err != nil {
			t.Fatalf("--settings %q: %v", args[i+1], err)
		}
		if doc["apiKeyHelper"] != claudeAPIKeyHelper || doc["permissions"] == nil {
			t.Errorf("--settings = %v, want the mode's and the key helper", doc)
		}
	}
	if settings != 1 {
		t.Fatalf("args = %q, want one --settings", args)
	}
	assertNowhere(t, heldClaudeKey, st, "tsk_key", fake, "")
}

// A held sign-in that cannot be opened fails the start instead of running
// the task on another sign-in.
func TestStartFailsWhenHeldLoginCannotOpen(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{
		Kind: "claude", Account: DefaultClaudeAccountID, Method: model.LoginOAuthToken, Sealed: "v1:not-sealed-here",
	}); err != nil {
		t.Fatal(err)
	}
	createSharedTask(t, st, "tsk_bad", repo)
	_, err := o.StartTask(ctx, "tsk_bad")
	task, gerr := st.GetTask(ctx, "tsk_bad")
	if err == nil || gerr != nil || task.Status != model.TaskFailed || !strings.Contains(err.Error(), "sign-in") {
		t.Fatalf("start = %v; task = %+v, %v; want failed on the sign-in", err, task, gerr)
	}
	if len(fake.workspaceEnvs()) != 0 {
		t.Fatal("a workspace was created")
	}
	if list, _ := o.ListAgentLogins(ctx); len(list) == 0 || !list[0].Unreadable || list[0].Runtimes[0].SignedIn {
		t.Fatalf("list = %+v", list)
	}
}

func TestWithClaudeSettings(t *testing.T) {
	args := []string{"--session-id", "s"}
	got, err := withClaudeSettings(args, nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("no extra = %q, %v", got, err)
	}
	got, err = withClaudeSettings(args, map[string]any{"apiKeyHelper": "h"})
	if err != nil || len(got) != 4 || got[2] != "--settings" || got[3] != `{"apiKeyHelper":"h"}` {
		t.Fatalf("appended = %q, %v", got, err)
	}
	if len(args) != 2 {
		t.Fatal("the input was changed")
	}
	got, err = withClaudeSettings([]string{"--settings", claudeSandboxSettings, "--x"}, map[string]any{"apiKeyHelper": "h"})
	if err != nil || len(got) != 3 {
		t.Fatalf("merged = %q, %v", got, err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(got[1]), &doc); err != nil || doc["apiKeyHelper"] != "h" || doc["sandbox"] == nil {
		t.Fatalf("merged settings = %s, %v", got[1], err)
	}
	if _, err := withClaudeSettings([]string{"--settings", "[1]"}, map[string]any{"a": 1}); err == nil {
		t.Fatal("a non-object --settings was merged")
	}
}

func TestSeedClaudeOnboarding(t *testing.T) {
	dir := t.TempDir()
	fresh := filepath.Join(dir, "fresh.json")
	if err := seedClaudeOnboarding(fresh); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("created = %v, %v", info, err)
	}

	kept := filepath.Join(dir, "kept.json")
	if err := os.WriteFile(kept, []byte(`{"userID":"u","projects":{"/r":{"hasTrustDialogAccepted":true}}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := seedClaudeOnboarding(kept); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	b, _ := os.ReadFile(kept)
	if err := json.Unmarshal(b, &doc); err != nil || doc["hasCompletedOnboarding"] != true || doc["userID"] != "u" || doc["projects"] == nil {
		t.Fatalf("seeded = %s, %v", b, err)
	}
	if info, _ := os.Stat(kept); info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640 kept", info.Mode().Perm())
	}

	// Already onboarded: not rewritten.
	done := filepath.Join(dir, "done.json")
	body := []byte(`{"hasCompletedOnboarding":true,"x":1}`)
	if err := os.WriteFile(done, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedClaudeOnboarding(done); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(done); string(b) != string(body) {
		t.Errorf("an onboarded file was rewritten: %s", b)
	}

	// Not JSON: left alone.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedClaudeOnboarding(bad); err == nil {
		t.Error("a file that is not JSON was accepted")
	}
	if b, _ := os.ReadFile(bad); string(b) != "not json" {
		t.Errorf("a file that is not JSON was rewritten: %s", b)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 4 {
		t.Errorf("temporary files left behind: %v", entries)
	}
}

// The run's Claude config file follows its environment and runtime.
func TestClaudeRunConfigFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o := &Orchestrator{}
	cfg := config.Defaults()
	o.cfg.Store(&cfg)
	if got := o.claudeRunConfigFile(map[string]string{}); got != filepath.Join(home, ".claude.json") {
		t.Errorf("default account = %q", got)
	}
	if got := o.claudeRunConfigFile(map[string]string{"CLAUDE_CONFIG_DIR": "/acct/work"}); got != "/acct/work/.claude.json" {
		t.Errorf("added account = %q", got)
	}
	cfg.Container.Enabled, cfg.Container.Home = true, "/data/container-home"
	o.cfg.Store(&cfg)
	if got := o.claudeRunConfigFile(map[string]string{}); got != "/data/container-home/.claude.json" {
		t.Errorf("container = %q", got)
	}
}

// What a task's agent prints of a held credential is masked before it is
// stored.
func TestMaskerMasksHeldLogins(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	const odd = "held-credential-without-a-known-shape-0123"
	if _, err := seedLogin(ctx, o, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: odd}); err != nil {
		t.Fatal(err)
	}
	got := o.maskerFor(ctx, "").Mask("token=" + odd)
	if strings.Contains(got, odd) || !strings.Contains(got, "[sign-in "+transcript.AgentClaude+"]") {
		t.Fatalf("masked = %q", got)
	}
}

// An added Claude account with no config directory reports no runtime as
// signed in from local files, and no home's sign-in as shared: it needs a
// folder of its own there; a held sign-in, when present, is what makes it
// run everywhere. Local defaults cannot claim it.
func TestAgentLoginRuntimesConfigLessClaude(t *testing.T) {
	cfg := config.Defaults()
	cfg.Container.Enabled, cfg.Container.Home = true, t.TempDir()
	cfg.AgentUser.Name, cfg.AgentUser.HomeView = "agent", t.TempDir()

	claimed := loginRuntimes(cfg, model.AgentLogin{Kind: "claude", Account: "cacct_shared"}, "", nil, false)
	if len(claimed) != 3 {
		t.Fatalf("claimed runtimes = %+v, want host, container and agent user", claimed)
	}
	for i, rt := range claimed {
		where := claudeHomeAccountDir(map[string]string{
			model.LoginRuntimeContainer: cfg.Container.Home, model.LoginRuntimeAgentUser: cfg.AgentUser.HomeView,
		}[rt.Runtime], "cacct_shared")
		if rt.Source != model.LoginSourceFiles || rt.SignedIn || rt.Where != where || rt.Shared {
			t.Errorf("runtime %d = %+v, want unclaimed local files in %q", i, rt, where)
		}
		if rt.Active != (i > 0) {
			t.Errorf("runtime %d active = %v, want only the active runtime marked", i, rt.Active)
		}
	}

	held := loginRuntimes(cfg, model.AgentLogin{Kind: "claude", Account: "cacct_shared", Method: model.LoginOAuthToken}, "", nil, false)
	if len(held) != 3 {
		t.Fatalf("held runtimes = %+v, want host, container and agent user", held)
	}
	for i, rt := range held {
		if rt.Source != model.LoginSourcePlatform || !rt.SignedIn || rt.Where != "" {
			t.Errorf("held runtime %d = %+v, want platform sign-in with no local location", i, rt)
		}
	}
}

// A config-less Claude account cannot start without a stored sign-in, and
// starts with only that sign-in when one is held: no CLAUDE_CONFIG_DIR, never
// the operator's ~/.claude sign-in.
func TestStartConfigLessClaudeAccountNeedsHeldLogin(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	t.Run("without held login", func(t *testing.T) {
		repo := newGitRepo(t)
		o, st, fake := newPhase3Test(t, nil)
		ctx := context.Background()
		account, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Shared"})
		if err != nil {
			t.Fatal(err)
		}
		id := "tsk_configless_none"
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "do " + id, RepoPath: repo,
			AgentKind: "claude", AgentAccount: account.ID, Status: model.TaskQueued,
		}); err != nil {
			t.Fatal(err)
		}
		_, err = o.StartTask(ctx, id)
		task, gerr := st.GetTask(ctx, id)
		if err == nil || gerr != nil || task.Status != model.TaskFailed ||
			!strings.Contains(err.Error(), "no config directory") || !strings.Contains(err.Error(), "sign-in") {
			t.Fatalf("start = %v; task = %+v, %v; want failed naming the missing stored sign-in", err, task, gerr)
		}
		if len(fake.workspaceEnvs()) != 0 {
			t.Fatal("a workspace was created without a stored sign-in")
		}

		list, err := o.ListAgentLogins(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range list {
			if entry.Kind != "claude" || entry.Account != account.ID {
				continue
			}
			found = true
			if entry.Method != "" || len(entry.Runtimes) == 0 {
				t.Fatalf("config-less login entry = %+v", entry)
			}
			for _, rt := range entry.Runtimes {
				if rt.Source != model.LoginSourceFiles || rt.SignedIn || rt.Where != "" {
					t.Errorf("config-less runtime = %+v, want no local sign-in", rt)
				}
			}
		}
		if !found {
			t.Fatalf("list = %+v, want the config-less account", list)
		}
	})

	for _, tc := range []struct {
		name   string
		method string
		value  string
		env    string
		forbid string
	}{
		{"token", model.LoginOAuthToken, heldClaudeToken, envClaudeOAuthToken, envClaudeAPIKey},
		{"api key", model.LoginAPIKey, heldClaudeKey, envClaudeAPIKey, envClaudeOAuthToken},
	} {
		t.Run("with held "+tc.name, func(t *testing.T) {
			repo := newGitRepo(t)
			o, st, fake := newPhase3Test(t, nil)
			ctx := context.Background()
			account, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Shared"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := seedLogin(ctx, o, AgentLoginInput{
				Kind: "claude", Account: account.ID, Method: tc.method, Value: tc.value,
			}); err != nil {
				t.Fatal(err)
			}
			id := "tsk_configless_" + strings.ReplaceAll(tc.name, " ", "_")
			if err := st.CreateTask(ctx, model.Task{
				ID: id, Title: id, Prompt: "do " + id, RepoPath: repo,
				AgentKind: "claude", AgentAccount: account.ID, Status: model.TaskQueued,
				PermissionMode: model.PermissionReadOnly,
			}); err != nil {
				t.Fatal(err)
			}
			view, err := o.StartTask(ctx, id)
			if err != nil || view.Task.Status == model.TaskFailed {
				t.Fatalf("StartTask = %+v, %v", view.Task, err)
			}
			envs := fake.workspaceEnvs()
			if len(envs) != 1 {
				t.Fatalf("workspace envs = %v, want one start", envs)
			}
			if envs[0][tc.env] != tc.value {
				t.Fatalf("%s = %q, want the held credential", tc.env, envs[0][tc.env])
			}
			if _, ok := envs[0][tc.forbid]; ok {
				t.Errorf("%s set for a %s sign-in", tc.forbid, tc.name)
			}
			if _, ok := envs[0]["CLAUDE_CONFIG_DIR"]; ok {
				t.Errorf("CLAUDE_CONFIG_DIR = %q, want unset for a config-less task", envs[0]["CLAUDE_CONFIG_DIR"])
			}
			assertNowhere(t, tc.value, st, id, fake, "")

			list, err := o.ListAgentLogins(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range list {
				if entry.Kind == "claude" && entry.Account == account.ID {
					if entry.Method != tc.method || len(entry.Runtimes) == 0 {
						t.Fatalf("login entry = %+v", entry)
					}
					for _, rt := range entry.Runtimes {
						if rt.Source != model.LoginSourcePlatform || !rt.SignedIn || rt.Where != "" {
							t.Errorf("held runtime = %+v, want platform sign-in", rt)
						}
					}
					return
				}
			}
			t.Fatalf("list = %+v, want the config-less account", list)
		})
	}
}
