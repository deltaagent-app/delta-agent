package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// An OpenCode task on a Claude Agent model runs on a Claude account, and its
// work counts against that account's plan.
func TestRunsOnClaudeAccount(t *testing.T) {
	for _, tc := range []struct {
		kind, model string
		want        bool
	}{
		{"claude", "", true},
		{"claude", "opencode-go/glm-5.3", true},
		{"opencode", "claude-agent/opus", true},
		{"opencode", " claude-agent/claude-opus-5-5 ", true},
		{"opencode", "claude-agent/", false},
		{"opencode", "opencode-go/glm-5.3", false},
		{"opencode", "", false},
		{"codex", "claude-agent/opus", false},
	} {
		if got := runsOnClaudeAccount(tc.kind, tc.model); got != tc.want {
			t.Errorf("runsOnClaudeAccount(%q, %q) = %v", tc.kind, tc.model, got)
		}
	}
	for _, tc := range []struct {
		task          model.Task
		kind, account string
	}{
		{model.Task{AgentKind: "opencode", AgentModel: "claude-agent/opus"}, "claude", DefaultClaudeAccountID},
		{model.Task{AgentKind: "opencode", AgentModel: "claude-agent/opus", AgentAccount: "cacct_1"}, "claude", "cacct_1"},
		{model.Task{AgentKind: "opencode", AgentModel: "mistral/mistral-large-latest"}, "opencode", "mistral"},
	} {
		if kind, account := planAccount(tc.task); kind != tc.kind || account != tc.account {
			t.Errorf("planAccount(%+v) = %s/%s", tc.task, kind, account)
		}
		if got := billingAccount(tc.task); got != [2]string{tc.kind, tc.account} {
			t.Errorf("billingAccount(%+v) = %v", tc.task, got)
		}
	}
	// The agent account stays OpenCode's: only the plan is Claude's.
	if kind, account := usageAccount(model.Task{AgentKind: "opencode", AgentModel: "claude-agent/opus", AgentAccount: "cacct_1"}); kind != "opencode" || account != "" {
		t.Errorf("usageAccount = %s/%s", kind, account)
	}
}

// Claude Agent's efforts are Claude Code's.
func TestNormalizeClaudeAgentModel(t *testing.T) {
	if m, e, err := normalizeAgentModel("opencode", " claude-agent/opus ", "xhigh"); err != nil || m != "claude-agent/opus" || e != "xhigh" {
		t.Fatalf("claude-agent model = %q, %q, %v", m, e, err)
	}
	if _, _, err := normalizeAgentModel("opencode", "claude-agent/sonnet", ""); err != nil {
		t.Fatalf("claude-agent without effort: %v", err)
	}
	_, _, err := normalizeAgentModel("opencode", "claude-agent/opus", "ultra")
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Claude Agent effort") {
		t.Fatalf("unknown effort err = %v", err)
	}
	if _, _, err := normalizeAgentModel("opencode", "openrouter/x", ""); err == nil || !strings.Contains(err.Error(), "Claude Agent (claude-agent/<model>)") {
		t.Fatalf("other provider err = %v, want Claude Agent listed", err)
	}
}

// A task, template or profile on a Claude Agent model takes a Claude account;
// one on another OpenCode model refuses an explicit account and drops an
// inherited pin. Moving a queued task's model onto or off Claude Agent
// resolves its account afresh.
func TestOpenCodeTaskOnClaudeAccount(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	work := addTestClaudeAccount(t, o, "Work")

	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: repo, AgentKind: "opencode", AgentModel: strp("claude-agent/opus"),
		AgentEffort: strp("high"), AgentAccount: strp(work.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	task, err := st.GetTask(ctx, view.ID)
	if err != nil || task.AgentAccount != work.ID || task.AgentConfigDir != work.ConfigDir {
		t.Fatalf("task = %+v, %v", task, err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: repo, AgentKind: "opencode", AgentModel: strp("opencode-go/glm-5.3"),
		AgentAccount: strp(work.ID), Autostart: boolp(false),
	}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "claude-agent/<model>") {
		t.Fatalf("account on another model err = %v", err)
	}

	if _, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Go"), Prompt: strp("p"), AgentKind: strp("opencode"), AgentModel: strp("opencode-go/glm-5.3"),
		AgentAccount: strp(work.ID),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("template pin on another model err = %v", err)
	}
	tmpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Claude Agent"), Prompt: strp("p"), AgentKind: strp("opencode"), AgentModel: strp("claude-agent/sonnet"),
		AgentAccount: strp(work.ID),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	fromTemplate, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "go", RepoPath: repo, TemplateID: tmpl.ID, Autostart: boolp(false)})
	if err != nil || fromTemplate.AgentAccount != work.ID {
		t.Fatalf("task from template = %+v, %v", fromTemplate, err)
	}
	other, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "go", RepoPath: repo, TemplateID: tmpl.ID, AgentModel: strp("opencode-go/glm-5.3"), Autostart: boolp(false),
	})
	if err != nil || other.AgentAccount != "" {
		t.Fatalf("task from template on another model = %+v, %v", other, err)
	}

	// Off Claude Agent the account goes; back on, an explicit one applies.
	edited, err := o.EditTask(ctx, view.ID, EditTaskInput{AgentModel: strp("opencode-go/glm-5.3"), AgentEffort: strp("")})
	if err != nil || edited.AgentAccount != "" {
		t.Fatalf("edit off Claude Agent = %+v, %v", edited, err)
	}
	if task, _ := st.GetTask(ctx, view.ID); task.AgentConfigDir != "" {
		t.Fatalf("config dir after moving off = %q", task.AgentConfigDir)
	}
	if _, err := o.EditTask(ctx, view.ID, EditTaskInput{AgentAccount: strp(work.ID)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("account on another model err = %v", err)
	}
	edited, err = o.EditTask(ctx, view.ID, EditTaskInput{AgentModel: strp("claude-agent/fable"), AgentAccount: strp(work.ID)})
	if err != nil || edited.AgentAccount != work.ID {
		t.Fatalf("edit onto Claude Agent = %+v, %v", edited, err)
	}
	if task, _ := st.GetTask(ctx, view.ID); task.AgentConfigDir != work.ConfigDir {
		t.Fatalf("config dir after moving on = %q", task.AgentConfigDir)
	}
}

// An OpenCode run on Claude Agent gets the task's Claude account: its config
// directory and the sign-in Delta Agent holds for it, beside the provider keys
// every OpenCode run gets. The token travels only in the workspace
// environment.
func TestStartOpenCodeOnClaudeAgent(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home, _ := os.UserHomeDir()
	storeOpenCodeCredential(t, home, "claude-agent")
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")
	for _, in := range []AgentLoginInput{
		{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken},
		{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken},
		{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: heldMistralKey},
	} {
		if _, err := seedLogin(ctx, o, in); err != nil {
			t.Fatal(err)
		}
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode", AgentModel: strp("claude-agent/opus"),
		AgentEffort: strp("high"), AgentAccount: strp(work.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	envs := fake.workspaceEnvs()
	if len(envs) != 1 {
		t.Fatalf("workspaces = %d", len(envs))
	}
	env := envs[0]
	if env[envClaudeOAuthToken] != heldClaudeWorkToken || env["CLAUDE_CONFIG_DIR"] != work.ConfigDir ||
		env["MISTRAL_API_KEY"] != heldMistralKey {
		t.Fatalf("workspace env = %v", env)
	}
	if m := api.sessionBody(t)["model"].(map[string]any); m["providerID"] != "claude-agent" || m["id"] != "opus" {
		t.Fatalf("session model = %v", m)
	}
	assertNowhere(t, heldClaudeWorkToken, st, view.ID, fake, "")
	evs, _ := st.ListEvents(ctx, view.ID, 0)
	found := false
	for _, ev := range evs {
		ps, _ := ev.Payload["held_providers"].([]any)
		if ev.Type == "run.starting" && ev.Payload["held_login"] == model.LoginOAuthToken && len(ps) == 1 && ps[0] == "mistral" {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not name the held sign-ins: %+v", evs)
	}
}

// Without a held sign-in the run signs in from the default account's own
// configuration, with no config directory of the pane's own.
func TestStartOpenCodeOnClaudeAgentDefaultAccount(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, _, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home, _ := os.UserHomeDir()
	storeOpenCodeCredential(t, home, "claude-agent")
	o.opencodeAPI = (&fakeOpenCodeAPI{}).run
	ctx := context.Background()
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode", AgentModel: strp("claude-agent/haiku"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	env := fake.workspaceEnvs()[0]
	for _, name := range []string{envClaudeOAuthToken, "CLAUDE_CONFIG_DIR"} {
		if v, ok := env[name]; ok {
			t.Errorf("%s = %q, want it unset", name, v)
		}
	}
}

// A run on Claude Agent does not start where OpenCode has no Claude Agent
// connection (no claude-agent model to run). With one, a held API key is enough.
func TestStartOpenCodeOnClaudeAgentNeedsConnection(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	o.opencodeAPI = (&fakeOpenCodeAPI{}).run
	ctx := context.Background()
	create := func() string {
		view, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode", AgentModel: strp("claude-agent/opus"), Autostart: boolp(false),
		})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		return view.ID
	}
	if _, err := o.StartTask(ctx, create()); err == nil || !strings.Contains(err.Error(), "no Claude Agent connection") {
		t.Fatalf("start without a connection = %v", err)
	}
	home, _ := os.UserHomeDir()
	storeOpenCodeCredential(t, home, "claude-agent")
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("%d workspaces were created", n)
	}
	// A held API key reaches Claude Code in its own variable: OpenCode passes
	// it no settings file an apiKeyHelper could be in.
	id := create()
	if _, err := o.StartTask(ctx, id); err != nil {
		t.Fatalf("start on a held API key = %v", err)
	}
	env := fake.workspaceEnvs()[0]
	if env["ANTHROPIC_API_KEY"] != heldClaudeKey || env[envClaudeAPIKey] != "" || env[envClaudeOAuthToken] != "" {
		t.Fatalf("workspace env = %v", env)
	}
	assertNowhere(t, heldClaudeKey, st, id, fake, "")
}

// In the sandbox OpenCode reads only the home of its own tasks: the
// connection must be there, and the Claude sign-in one Delta Agent holds.
func TestClaudeAgentInTheSandbox(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled, c.Container.Home = true, t.TempDir() })
	ctx, data := context.Background(), o.conf().Storage.DataDir
	if data == "" {
		data = t.TempDir()
		setConfig(o, func(c *config.Config) { c.Storage.DataDir = data })
	}
	task := model.Task{ID: "tsk_box", AgentKind: "opencode", AgentModel: "claude-agent/opus"}
	run := model.Run{ID: "run_box", TaskID: task.ID, AgentKind: "opencode", Sandbox: &model.SandboxRecipe{Mounts: sandboxHome{}.mounts()}}
	storeOpenCodeCredential(t, o.conf().Container.Home, "claude-agent")
	if _, err := o.runClaudeAgentLogin(ctx, task, run, nil); err == nil || !strings.Contains(err.Error(), "container login opencode --sandbox") {
		t.Fatalf("connected in the container home only: %v", err)
	}
	storeOpenCodeCredential(t, taskhome.AgentDir(data, "opencode"), "claude-agent")
	if _, err := o.runClaudeAgentLogin(ctx, task, run, nil); err == nil || !strings.Contains(err.Error(), "Anthropic API key") {
		t.Fatalf("without a held sign-in: %v", err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.runClaudeAgentLogin(ctx, task, run, nil); err != nil {
		t.Fatalf("with both: %v", err)
	}
}

// The queue holds a Claude Agent task while its Claude account's plan is
// spent, and only then.
func TestUsageHoldOnClaudeAgent(t *testing.T) {
	now := time.Now()
	soon := now.Add(time.Hour)
	task := model.Task{AgentKind: "opencode", AgentModel: "claude-agent/opus", AgentAccount: "cacct_2"}
	otherSpent := limits.Snapshot{Providers: []limits.Provider{claudeUsage("default", fullWindow(soon)), claudeUsage("cacct_2")}}
	if a := assessUsage(task, otherSpent, true, now); a.hold != nil {
		t.Fatalf("held by another account: %+v", a.hold)
	}
	spent := limits.Snapshot{Providers: []limits.Provider{claudeUsage("default"), claudeUsage("cacct_2", fullWindow(soon))}}
	a := assessUsage(task, spent, true, now)
	if a.hold == nil || a.hold.Kind != "claude" || a.hold.Account != "cacct_2" {
		t.Fatalf("assessment = %+v, hold %+v", a, a.hold)
	}
	onGo := model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm-5.3"}
	if a := assessUsage(onGo, spent, true, now); a.hold != nil {
		t.Fatalf("OpenCode Go held by a Claude plan: %+v", a.hold)
	}
}

func TestClaudeAgentConnectedOnRunner(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	rec, err := st.CreateRunner(ctx, store.RunnerRecord{Name: "build-box", TokenSHA256: "h"})
	if err != nil {
		t.Fatal(err)
	}
	runnerID := rec.ID

	var (
		gotReq runnerapi.OpenCodeCredentialRequest
		resp   runnerapi.OpenCodeCredentialResponse
		status int
	)
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != runnerapi.PathOpenCodeCredential {
			runnerapi.WriteError(w, http.StatusNotFound, "", "unexpected path")
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatal(err)
		}
		if status != 0 {
			runnerapi.WriteError(w, status, "", "boom")
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, resp)
	})
	connectLookRunner(t, o, runnerID, api, runnerapi.FeatureOpenCodeCredential)
	task := model.Task{AgentKind: "opencode", AgentModel: "claude-agent/opus", RunnerID: runnerID}

	// Disconnected on the runner: fails before starting with a clear error.
	resp = runnerapi.OpenCodeCredentialResponse{Stored: false, OK: true}
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err == nil ||
		!strings.Contains(err.Error(), "no Claude Agent connection") ||
		!strings.Contains(err.Error(), "build-box") {
		t.Fatalf("disconnected runner err = %v", err)
	}
	if gotReq.Home != "" || gotReq.Integration != "claude-agent" {
		t.Fatalf("request = %+v", gotReq)
	}

	// Connected on the runner: allowed.
	resp = runnerapi.OpenCodeCredentialResponse{Stored: true, OK: true}
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err != nil {
		t.Fatalf("connected runner err = %v", err)
	}

	// Unreadable DB on the runner: fails open.
	resp = runnerapi.OpenCodeCredentialResponse{Stored: false, OK: false}
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err != nil {
		t.Fatalf("unreadable runner err = %v", err)
	}

	// Tunnel / handler failure: fails open.
	status = http.StatusInternalServerError
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err != nil {
		t.Fatalf("erroring runner err = %v", err)
	}
	status = 0

	// Container / agent-user home is rebased to the runner's data directory.
	serverData := filepath.Join(t.TempDir(), "server-data")
	runnerData := filepath.Join(t.TempDir(), "runner-data")
	cfg := *o.conf()
	cfg.Storage.DataDir = serverData
	cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: filepath.Join(serverData, "agent-home")}
	o.cfg.Store(&cfg)
	o.runnersMu.Lock()
	o.runnerConns[runnerID].facts = &runnerapi.Facts{OS: "linux", DataDir: runnerData}
	o.runnersMu.Unlock()
	resp = runnerapi.OpenCodeCredentialResponse{Stored: false, OK: true}
	wantHome := filepath.Join(runnerData, "agent-home")
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err == nil || !strings.Contains(err.Error(), wantHome) {
		t.Fatalf("rebased err = %v, want %s", err, wantHome)
	}
	if gotReq.Home != wantHome {
		t.Fatalf("rebased home = %q, want %q", gotReq.Home, wantHome)
	}

	// Without facts when a rebased home is needed: fails open.
	o.runnersMu.Lock()
	o.runnerConns[runnerID].facts = nil
	o.runnersMu.Unlock()
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err != nil {
		t.Fatalf("runner without facts err = %v", err)
	}

	// Older runner without FeatureOpenCodeCredential: fails open.
	o.runnersMu.Lock()
	o.runnerConns[runnerID].hello = tunnel.Hello{}
	o.runnersMu.Unlock()
	if _, err := o.runClaudeAgentLogin(ctx, task, model.Run{RunnerID: runnerID}, nil); err != nil {
		t.Fatalf("older runner err = %v", err)
	}
}
