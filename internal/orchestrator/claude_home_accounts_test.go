//go:build unix

package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

// The sign-in script gives an added account a folder of its own in the home it
// runs in, with the home's conversations in it, and starts Claude Code there.
// Running it again keeps what is there.
func TestClaudeHomeLoginScript(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	writeProbeFile(t, filepath.Join(bin, "claude"), "#!/bin/sh\necho \"$CLAUDE_CONFIG_DIR\"\npwd\n")
	if err := os.Chmod(filepath.Join(bin, "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeProbeFile(t, filepath.Join(home, ".claude", "projects", "-r", "s.jsonl"), "{}\n")
	dir := claudeHomeAccountDir(home, "cacct_work")
	for range 2 {
		cmd := exec.Command("/bin/sh", "-c", ClaudeHomeLoginScript, "delta-agent", "cacct_work")
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != dir+"\n"+home+"\n" {
			t.Fatalf("script = %q, %v; want Claude Code in %s", out, err, dir)
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("folder = %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "projects", "-r", "s.jsonl")); err != nil {
		t.Fatalf("the home's conversations are not in the account's folder: %v", err)
	}
	for _, id := range []string{"", DefaultClaudeAccountID, "../x", "a/b"} {
		if got := claudeHomeAccountDir(home, id); got != "" {
			t.Errorf("folder of %q = %q, want none", id, got)
		}
	}
}

// In a container an added account signs in from its own folder in the
// container home. Without one it uses the home's sign-in, except when Delta
// Agent deleted its token: then the start fails and says how to sign in.
func TestStartInContainerWithAccountFolder(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")
	start := func(id string) error {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{ID: id, Title: id, Prompt: "do", RepoPath: repo,
			AgentKind: "claude", AgentAccount: work.ID, AgentConfigDir: work.ConfigDir, Status: model.TaskQueued}); err != nil {
			t.Fatal(err)
		}
		_, err := o.StartTask(ctx, id)
		return err
	}
	if _, err := seedLogin(ctx, o, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken}); err != nil {
		t.Fatal(err)
	}
	o.claudeTokenPass(ctx, time0)
	o.claudeTokenPass(ctx, time0.Add(claudeTokenGrace))
	err := start("tsk_ctr_gone")
	if err == nil || !strings.Contains(err.Error(), "delta-agent container login claude --account "+work.ID) {
		t.Fatalf("start after the token's end = %v, want the command that signs the account in", err)
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("%d workspaces were created on the container home's sign-in", n)
	}

	// Nor is the home's sign-in asked about the account's plan usage.
	if _, err := o.runClaudeUsage(ctx, o.localHost(), work); err == nil {
		t.Error("Claude Code was asked for the account's usage on the container home's sign-in")
	}

	home := filepath.Join(dataDir, "container-home")
	dir := claudeHomeAccountDir(home, work.ID)
	writeProbeFile(t, filepath.Join(dir, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"x"}}`)
	if err := start("tsk_ctr_folder"); err != nil {
		t.Fatalf("start with the account's folder = %v", err)
	}
	env := fake.workspaceEnvs()[0]
	got := env["CLAUDE_CONFIG_DIR"]
	if !strings.HasSuffix(got, "/"+claudeHomeAccountsName+"/"+work.ID) {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q, want the account's folder in the container", got)
	}
	if keep := strings.Split(env[envPlatformAgentEnv], ","); !containsString(keep, "CLAUDE_CONFIG_DIR") {
		t.Errorf("%s = %q, missing CLAUDE_CONFIG_DIR", envPlatformAgentEnv, env[envPlatformAgentEnv])
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".claude.json")); err != nil || !strings.Contains(string(b), `"hasCompletedOnboarding": true`) {
		t.Errorf("account folder .claude.json = %s, %v", b, err)
	}
	if _, err := o.runClaudeUsage(ctx, o.localHost(), work); err != nil {
		t.Errorf("ask for the account's usage = %v", err)
	}
	if calls := eng.calls(t); !strings.Contains(calls[len(calls)-1], "env CLAUDE_CONFIG_DIR="+got+" claude -p /usage") {
		t.Errorf("last engine call = %q, want /usage in the account's folder", calls[len(calls)-1])
	}
	// What the person answered for the home's sign-in does not count for the
	// account's folder, which has its own answers.
	task := model.Task{RepoPath: repo, AgentKind: "claude", AgentAccount: work.ID, AgentConfigDir: work.ConfigDir}
	trusted := `{"projects":{` + strconv.Quote(resolvePath(repo)) + `:{"hasTrustDialogAccepted":true}}}`
	writeProbeFile(t, filepath.Join(home, ".claude.json"), trusted)
	if asks := o.claudeAsksFirst(ctx, o.localHost(), task, model.Run{AgentKind: "claude"}); asks != &msgClaudeFolderTrust {
		t.Errorf("trust in the home's sign-in counted for the account: %v", asks)
	}
	writeProbeFile(t, filepath.Join(dir, ".claude.json"), trusted)
	if asks := o.claudeAsksFirst(ctx, o.localHost(), task, model.Run{AgentKind: "claude"}); asks != nil {
		t.Errorf("trust in the account's folder did not count: %v", asks)
	}
	l := claudeEntry(t, o, work.ID)
	if l.TokenRemovedAt != nil {
		t.Errorf("signed in again, but still asked to: %+v", l)
	}
	for _, rt := range l.Runtimes {
		if rt.Runtime == model.LoginRuntimeContainer && (!rt.SignedIn || rt.Shared || rt.Where != dir) {
			t.Errorf("container runtime = %+v, want its own folder", rt)
		}
	}
}

// An account without a config directory on the host shows the usage its runs
// report once it has a folder in the container home.
func TestUsageOfAccountInContainerHome(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dataDir := t.TempDir()
	o, _, _ := newPhase3Test(t, containerConfig(t, dataDir))
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	dir := claudeHomeAccountDir(filepath.Join(dataDir, "container-home"), work.ID)
	writeProbeFile(t, filepath.Join(dir, ".claude.json"), `{"oauthAccount":{"accountUuid":"work","organizationUuid":"org"}}`)
	at := time.Now().Add(-time.Minute)
	if !o.saveClaudeUsage(ctx, o.localHost(), work.ID, false, at, at, []limits.Window{{Key: "weekly", Percent: 30}}) {
		t.Fatal("the reading was not kept")
	}
	for _, row := range o.ClaudeUsageRows(ctx) {
		if row.Account == work.ID && (row.Status != limits.StatusOK || row.Windows[0].Percent != 30) {
			t.Errorf("row = %+v, want the account's own reading", row)
		}
	}
}

// The agent user's keep list passes CLAUDE_CONFIG_DIR only for a folder in its
// own home: the operator's folders are closed to it.
func TestAgentEnvListAccountFolder(t *testing.T) {
	for dir, want := range map[string]string{
		"/home/agent/.claude-accounts/cacct_1": "CLAUDE_CONFIG_DIR",
		"/home/me/.claude-work":                "",
	} {
		if got := agentEnvList(map[string]string{"CLAUDE_CONFIG_DIR": dir}); got != want {
			t.Errorf("agentEnvList(%s) = %q, want %q", dir, got, want)
		}
	}
}

// A task made while its account had no config directory takes the folder the
// account has now, with its conversation, and keeps running on that account.
func TestStartAdoptsAccountFolder(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	home, _ := os.UserHomeDir()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "tsk_adopt", Title: "a", Prompt: "do", RepoPath: repo,
		AgentKind: "claude", AgentAccount: work.ID, Status: model.TaskQueued}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_old", TaskID: task.ID, Attempt: 1, AgentKind: "claude", AgentAccount: work.ID, AgentSessionID: "11111111-2222-4333-8444-555555555555"}
	// The task ran on the default account before a switch that kept nothing.
	before := model.Run{ID: "run_before", TaskID: task.ID, Attempt: 1, AgentKind: "claude", AgentAccount: DefaultClaudeAccountID, AgentSessionID: "99999999-2222-4333-8444-555555555555"}
	slug := strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(repo)
	old := filepath.Join(home, ".claude", "projects", slug)
	writeProbeFile(t, filepath.Join(old, run.AgentSessionID+".jsonl"), "{\"type\":\"user\"}\n")
	writeProbeFile(t, filepath.Join(old, before.AgentSessionID+".jsonl"), "{\"type\":\"user\"}\n")
	writeProbeFile(t, filepath.Join(old, run.AgentSessionID, "subagents", "x.jsonl"), "{}\n")

	dir := t.TempDir()
	if _, err := o.SetClaudeAccountFolder(ctx, work.ID, ClaudeAccountFolderInput{ConfigDir: dir}); err != nil {
		t.Fatal(err)
	}
	if err := o.adoptClaudeFolder(ctx, &task, []model.Run{before, run}); err != nil {
		t.Fatal(err)
	}
	if task.AgentConfigDir != dir {
		t.Fatalf("task folder = %q, want %q", task.AgentConfigDir, dir)
	}
	for _, rel := range []string{run.AgentSessionID + ".jsonl", filepath.Join(run.AgentSessionID, "subagents", "x.jsonl")} {
		if _, err := os.Stat(filepath.Join(dir, "projects", slug, rel)); err != nil {
			t.Errorf("the conversation did not come along: %v", err)
		}
		if _, err := os.Stat(filepath.Join(old, rel)); err != nil {
			t.Errorf("the original is gone: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "projects", slug, before.AgentSessionID+".jsonl")); !os.IsNotExist(err) {
		t.Errorf("the default account's session went to the added account's folder: %v", err)
	}
	if _, err := o.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("StartTask = %v", err)
	}
	if got := fake.workspaceEnvs()[0]["CLAUDE_CONFIG_DIR"]; got != dir {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q, want %q", got, dir)
	}
	stored, err := st.GetTask(ctx, task.ID)
	if err != nil || stored.AgentConfigDir != dir || stored.AgentAccount != work.ID {
		t.Fatalf("task = %+v, %v", stored, err)
	}
}

func TestClaudeLoginCommand(t *testing.T) {
	host := config.Defaults()
	ctr := config.Defaults()
	ctr.Container.Enabled = true
	agent := config.Defaults()
	agent.AgentUser.Name = "agent"
	for _, tc := range []struct {
		cfg          config.Config
		account, dir string
		want         string
	}{
		{host, "default", "", "claude"},
		{host, "cacct_1", "/h/.claude-work", "CLAUDE_CONFIG_DIR="},
		{host, "cacct_1", "", ""},
		{ctr, "default", "", "delta-agent container login claude"},
		{ctr, "cacct_1", "", "delta-agent container login claude --account "},
		{agent, "default", "", "delta-agent agent-user login"},
		{agent, "cacct_1", "", "delta-agent agent-user login --account "},
	} {
		got := claudeLoginCommand(tc.cfg, tc.account, tc.dir)
		if !strings.HasPrefix(got, tc.want) || (tc.want == "") != (got == "") || (tc.account == "default" && strings.Contains(got, "--account")) {
			t.Errorf("%s in %q: command = %q, want %q…", tc.account, tc.dir, got, tc.want)
		}
	}
}
