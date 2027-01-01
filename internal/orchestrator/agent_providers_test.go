package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

const heldGoKey = "sk-HeldGoKey0123456789abcdefghijk"

// goCatalog is a cut of OpenCode Go's /v1/models: two chat models with
// tools, a decision model and an embedding model.
const goCatalog = `{"object":"list","data":[
	{"id":"glm-5.3","name":"GLM-5.3","type":"chat","limit":{"context":1000000,"output":131072},
	 "capabilities":{"tools":{"supported":true},"reasoning":{"supported":true,"effort":["low","high","max"]}}},
	{"id":"gpt-6-luna","name":"GPT-6 Luna","type":"chat","limit":{"context":1050000},
	 "capabilities":{"tools":{"supported":true},"reasoning":{"supported":true,"effort":["none","low","medium","high","xhigh","max"]}}},
	{"id":"gemini-decision-1","name":"Decision","type":"decision","capabilities":{"tools":{"supported":false}}},
	{"id":"qwen3-embedding-8b","name":"Embedding","type":"embedding","capabilities":{"tools":{"supported":false}}}]}`

// fakeGoCatalog serves goCatalog and counts the reads.
func fakeGoCatalog(o *Orchestrator) *int {
	calls := 0
	o.providerCatalog = func(_ context.Context, url string) ([]byte, error) {
		calls++
		if url != openCodeGo.ModelsURL {
			return nil, errors.New("unexpected url " + url)
		}
		return []byte(goCatalog), nil
	}
	return &calls
}

func TestAgentProviderModel(t *testing.T) {
	for _, tc := range []struct {
		kind, model, id string
		ok              bool
	}{
		{"claude", "opencode-go/deepseek-v4-pro", "deepseek-v4-pro", true},
		{"codex", " opencode-go/kimi-k3 ", "kimi-k3", true},
		{"opencode", "opencode-go/kimi-k3", "", false},
		{"claude", "opus[1m]", "", false},
		{"claude", "opencode-go/", "", false},
		{"codex", "openrouter/openai/gpt-6", "", false},
	} {
		_, id, ok := agentProviderModel(tc.kind, tc.model)
		if ok != tc.ok || id != tc.id {
			t.Errorf("agentProviderModel(%q, %q) = %q, %v", tc.kind, tc.model, id, ok)
		}
	}
	for _, tc := range []struct {
		task          model.Task
		kind, account string
	}{
		{model.Task{AgentKind: "claude", AgentAccount: "cacct_1", AgentModel: "opencode-go/glm-5.3"}, "opencode", ""},
		{model.Task{AgentKind: "claude", AgentAccount: "cacct_1", AgentModel: " opencode-go/kimi-k3 "}, "opencode", ""},
		{model.Task{AgentKind: "claude", AgentAccount: "cacct_1", AgentModel: "opencode-go/"}, "claude", "cacct_1"},
		{model.Task{AgentKind: "claude", AgentAccount: "cacct_1", AgentModel: "openrouter/glm-5.3"}, "claude", "cacct_1"},
		{model.Task{AgentKind: "claude", AgentAccount: "cacct_1", AgentModel: "opus"}, "claude", "cacct_1"},
		{model.Task{AgentKind: "claude"}, "claude", "default"},
		{model.Task{AgentKind: "codex", AgentModel: "opencode-go/glm-5.3"}, "opencode", ""},
		{model.Task{AgentKind: "codex", AgentModel: "openai/gpt-6"}, "codex", ""},
		{model.Task{AgentKind: "codex", AgentModel: "gpt-6"}, "codex", ""},
		{model.Task{AgentKind: "codex"}, "codex", ""},
		{model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm-5.3"}, "opencode", ""},
		{model.Task{AgentKind: "opencode", AgentModel: " mistral/mistral-large "}, "opencode", "mistral"},
		{model.Task{AgentKind: "opencode", AgentModel: "mistral/mistral-large"}, "opencode", "mistral"},
		{model.Task{AgentKind: "opencode", AgentModel: "google/gemini-3.8-flash"}, "opencode", "google"},
		{model.Task{AgentKind: "opencode", AgentModel: "openai/gpt-5"}, "codex", ""},
		{model.Task{AgentKind: "opencode", AgentModel: "openai/gpt-5/mini"}, "codex", ""},
		{model.Task{AgentKind: "opencode", AgentModel: "openai/"}, "opencode", ""},
		{model.Task{AgentKind: "opencode", AgentModel: "/gpt-5"}, "opencode", ""},
		{model.Task{AgentKind: "opencode", AgentModel: "unknown/model"}, "opencode", ""},
		{model.Task{AgentKind: "opencode"}, "opencode", ""},
	} {
		if kind, account := planAccount(tc.task); kind != tc.kind || account != tc.account {
			t.Errorf("planAccount(%+v) = %s/%s, want %s/%s", tc.task, kind, account, tc.kind, tc.account)
		}
		want := [2]string{tc.kind, tc.account}
		if got := billingAccount(tc.task); got != want {
			t.Errorf("billingAccount(%+v) = %v, want %v", tc.task, got, want)
		}
	}
	for _, tc := range []struct {
		kind, account, want string
	}{
		{"claude", "", "claude"},
		{"claude", "default", "claude account default"},
		{"claude", "cacct_1", "claude account cacct_1"},
		{"codex", "", "ChatGPT"},
		{"codex", "cacct_1", "codex account cacct_1"},
		{"opencode", "", "OpenCode Go"},
		{"opencode", "mistral", "Mistral"},
		{"opencode", "google", "Google Gemini"},
		{"opencode", "other", "opencode account other"},
		{"agy", "", "Antigravity CLI"},
		{"agy", "other", "agy account other"},
		{"aider", "", "aider"},
	} {
		if got := planName(tc.kind, tc.account); got != tc.want {
			t.Errorf("planName(%q, %q) = %q, want %q", tc.kind, tc.account, got, tc.want)
		}
	}
}

func TestPricingProviderForTask(t *testing.T) {
	for _, tc := range []struct {
		task model.Task
		want string
	}{
		{model.Task{AgentKind: "claude", AgentModel: "opencode-go/glm-5.3"}, "opencode-go"},
		{model.Task{AgentKind: "claude", AgentModel: " opencode-go/glm-5.3 "}, "opencode-go"},
		{model.Task{AgentKind: "codex", AgentModel: "opencode-go/gpt-6-luna"}, "opencode-go"},
		{model.Task{AgentKind: "claude", AgentModel: "opus"}, ""},
		{model.Task{AgentKind: "codex", AgentModel: "gpt-6"}, ""},
		{model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm-5.3"}, ""},
		{model.Task{AgentKind: "opencode", AgentModel: "mistral/mistral-large"}, ""},
	} {
		if got := pricingProviderForTask(tc.task); got != tc.want {
			t.Errorf("pricingProviderForTask(%+v) = %q, want %q", tc.task, got, tc.want)
		}
	}
	task := model.Task{AgentKind: "claude", AgentModel: "opencode-go/glm-5.3"}
	if got := pricingProviderForTaskRun(task, model.Run{AgentKind: "codex"}); got != "opencode-go" {
		t.Errorf("codex run on Go model = %q, want opencode-go", got)
	}
	if got := pricingProviderForTaskRun(task, model.Run{AgentKind: "opencode"}); got != "" {
		t.Errorf("opencode run = %q, want empty", got)
	}
	if got := pricingProviderForTaskRun(task, model.Run{}); got != "opencode-go" {
		t.Errorf("run without kind = %q, want opencode-go", got)
	}
}

// Claude's effort stays within `claude --effort`'s levels; Codex passes any.
func TestNormalizeProviderModel(t *testing.T) {
	if m, e, err := normalizeAgentModel("claude", " opencode-go/glm-5.3 ", "max"); err != nil || m != "opencode-go/glm-5.3" || e != "max" {
		t.Fatalf("claude = %q %q %v", m, e, err)
	}
	if _, _, err := normalizeAgentModel("claude", "opencode-go/gpt-6-luna", "none"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("claude effort none = %v, want ErrInvalid", err)
	}
	if m, e, err := normalizeAgentModel("codex", "opencode-go/gpt-6-luna", "none"); err != nil || m != "opencode-go/gpt-6-luna" || e != "none" {
		t.Fatalf("codex = %q %q %v", m, e, err)
	}
}

func TestModelArgsOnProvider(t *testing.T) {
	got := modelArgs("claude", "opencode-go/glm-5.3", "high")
	if !slices.Equal(got, []string{"--model", "glm-5.3", "--effort", "high"}) {
		t.Fatalf("claude args = %q", got)
	}
	got = modelArgs("codex", "opencode-go/glm-5.3", "high")
	want := []string{
		"-c", `model_provider="platform-opencode-go"`,
		"-c", `model_providers.platform-opencode-go={name="OpenCode Go",base_url="https://opencode.ai/inference/go/openai/v1",env_key="DELTA_AGENT_OPENCODE_GO_KEY",wire_api="responses"}`,
		"-m", "glm-5.3",
		"-c", `model_reasoning_effort="high"`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("codex args = %q\nwant %q", got, want)
	}
	if got := modelArgs("codex", "gpt-6-sol", ""); !slices.Equal(got, []string{"-m", "gpt-6-sol"}) {
		t.Fatalf("codex own model args = %q", got)
	}
}

// A Claude run on Go's model gets the Go key as its token and nothing of an
// Anthropic sign-in, which Claude Code would send to OpenCode beside it.
func TestProviderLoginEnv(t *testing.T) {
	l := providerLogin("claude", openCodeGo, "glm-5.3", heldGoKey)
	if l.env[envAnthropicBaseURL] != "https://opencode.ai/inference/go/anthropic" || l.env[envAnthropicAuthToken] != heldGoKey {
		t.Fatalf("claude env = %v", l.env)
	}
	for _, name := range []string{envAnthropicAPIKey, envClaudeOAuthToken, envClaudeAPIKey} {
		if v, ok := l.env[name]; !ok || v != "" {
			t.Errorf("%s = %q, %v; want it blanked", name, v, ok)
		}
	}
	for _, name := range claudeModelPins {
		if l.env[name] != "glm-5.3" {
			t.Errorf("%s = %q", name, l.env[name])
		}
	}
	if h, ok := l.settings["apiKeyHelper"]; !ok || h != "" {
		t.Errorf("settings = %v, want an empty apiKeyHelper", l.settings)
	}
	if !slices.Equal(l.providers, []string{"opencode-go"}) || l.method != model.LoginAPIKey {
		t.Errorf("login = %+v", l)
	}
	l = providerLogin("codex", openCodeGo, "glm-5.3", heldGoKey)
	if len(l.env) != 1 || l.env["DELTA_AGENT_OPENCODE_GO_KEY"] != heldGoKey || l.settings != nil {
		t.Fatalf("codex login = %+v", l)
	}
}

// Delta Agent holds Go's key under OpenCode, for Claude Code and Codex: an
// unheld row has no runtime to sign in from, and OpenCode's sk- keys pass.
func TestOpenCodeGoLoginRow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	c := *o.conf()
	c.Agents.Allowed = []string{"claude", "codex"}
	o.cfg.Store(&c)
	find := func() *model.AgentLogin {
		list, err := o.ListAgentLogins(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range list {
			if list[i].Kind == "opencode" && list[i].Account == "opencode-go" {
				return &list[i]
			}
			if list[i].Kind == "opencode" {
				t.Fatalf("OpenCode's own row listed while OpenCode is not allowed: %+v", list[i])
			}
		}
		return nil
	}
	row := find()
	if row == nil || row.Label != "OpenCode Go" || !slices.Equal(row.UsedBy, []string{"claude", "codex"}) ||
		!slices.Equal(row.Methods, []string{model.LoginAPIKey}) || len(row.Runtimes) != 0 {
		t.Fatalf("row = %+v", row)
	}
	for _, v := range []string{"sk-ant-api03-notgo", "sk-proj-notgo"} {
		in := AgentLoginInput{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: v}
		if _, err := o.SetAgentLogin(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("SetAgentLogin(%q) = %v, want ErrInvalid", v, err)
		}
	}
	l, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: heldGoKey})
	if err != nil || l.Label != "OpenCode Go" || len(l.Runtimes) != 1 || !l.Runtimes[0].SignedIn ||
		l.Runtimes[0].Source != model.LoginSourcePlatform || !slices.Equal(l.UsedBy, []string{"claude", "codex"}) {
		t.Fatalf("stored = %+v, %v", l, err)
	}
	if r, err := st.GetAgentLogin(ctx, "opencode", "opencode-go"); err != nil || strings.Contains(r.Sealed, heldGoKey) {
		t.Fatalf("record = %+v, %v; want it sealed", r, err)
	}
	if row := find(); row == nil || row.Method != model.LoginAPIKey || len(row.Runtimes) != 1 {
		t.Fatalf("held row = %+v", row)
	}
	// OpenCode's own runs do not take it: OpenCode signs in to Go itself.
	if login, err := o.runOpenCodeLogins(ctx, model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm-5.3"}, false); err != nil || login != nil {
		t.Fatalf("OpenCode run login = %+v, %v", login, err)
	}
}

// Claude's and Codex's menus list Go's chat models while the key is held,
// with the efforts each agent can pass on.
func TestAgentModelsListProviderModels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	o, _ := newTestOrchestrator(t)
	calls := fakeGoCatalog(o)
	ctx := context.Background()
	before, err := o.AgentModels(ctx, "claude", "", "")
	if err != nil || *calls != 0 {
		t.Fatalf("models without a key = %+v, %v; catalog reads %d", before, err, *calls)
	}
	for _, m := range before.Models {
		if strings.HasPrefix(m.ID, "opencode-go/") {
			t.Fatalf("Go model listed without a key: %+v", m)
		}
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: heldGoKey}); err != nil {
		t.Fatal(err)
	}
	efforts := func(kind string) map[string][]string {
		// Codex's own list is not cached on this machine; that error is
		// Codex's.
		out, err := o.AgentModels(ctx, kind, "", "")
		if err != nil || strings.Contains(out.Error, "OpenCode Go") {
			t.Fatalf("%s models = %+v, %v", kind, out, err)
		}
		got := map[string][]string{}
		for _, m := range out.Models {
			if strings.HasPrefix(m.ID, "opencode-go/") {
				got[m.ID] = m.Efforts
			}
		}
		return got
	}
	// The key alone adds nothing: each app offers its own models until its
	// switch is on.
	if got := efforts("claude"); len(got) != 0 || *calls != 0 {
		t.Fatalf("Go models with the switch off = %v; catalog reads %d", got, *calls)
	}
	switchOn := func(kinds ...string) {
		t.Helper()
		if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsOtherModels: append([]string{}, kinds...)})); err != nil {
			t.Fatal(err)
		}
	}
	switchOn("claude")
	if got := efforts("codex"); len(got) != 0 {
		t.Fatalf("Codex lists Go models on Claude Code's switch: %v", got)
	}
	switchOn("claude", "codex")
	claude := efforts("claude")
	if len(claude) != 2 || !slices.Equal(claude["opencode-go/gpt-6-luna"], []string{"low", "medium", "high", "xhigh", "max"}) ||
		!slices.Equal(claude["opencode-go/glm-5.3"], []string{"low", "high", "max"}) {
		t.Fatalf("claude Go models = %v", claude)
	}
	codex := efforts("codex")
	if len(codex) != 2 || !slices.Equal(codex["opencode-go/gpt-6-luna"], []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("codex Go models = %v", codex)
	}
	if *calls != 1 {
		t.Errorf("catalog reads = %d, want one, cached", *calls)
	}
	// Every one of them, and its family, names the plan that pays; an own
	// model names none.
	menu, err := o.AgentModels(ctx, "claude", "", "")
	if err != nil {
		t.Fatal(err)
	}
	planOf := func(id string) string {
		if strings.HasPrefix(id, "opencode-go/") {
			return "OpenCode Go"
		}
		return ""
	}
	for _, m := range menu.Models {
		if m.Plan != planOf(m.ID) {
			t.Errorf("model %s: plan = %q", m.ID, m.Plan)
		}
	}
	goFamilies := 0
	for _, f := range menu.Families {
		if f.Plan != planOf(f.Choice) {
			t.Errorf("family %s: plan = %q", f.Choice, f.Plan)
		}
		if f.Plan != "" {
			goFamilies++
		}
	}
	if goFamilies == 0 {
		t.Errorf("no Go family in %+v", menu.Families)
	}
	// Off again takes them out, on puts them back.
	switchOn()
	if got := efforts("claude"); len(got) != 0 {
		t.Fatalf("Go models after switching off = %v", got)
	}
	switchOn("claude", "codex")
	if got := efforts("claude"); len(got) != 2 {
		t.Fatalf("Go models after switching on again = %v", got)
	}
	// Removing the key drops them again.
	if err := o.DeleteAgentLogin(ctx, "opencode", "opencode-go"); err != nil {
		t.Fatal(err)
	}
	if got := efforts("claude"); len(got) != 0 {
		t.Fatalf("Go models after removal = %v", got)
	}
}

// A Claude task on Go's model starts on the Go key, never on the Claude
// account's held token, and names its model by Go's id.
func TestStartClaudeOnOpenCodeGo(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	for _, in := range []AgentLoginInput{
		{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken},
		{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: heldGoKey},
	} {
		if _, err := o.SetAgentLogin(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: repo, AgentKind: "claude",
		AgentModel: strp("opencode-go/glm-5.3"), AgentEffort: strp("high"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	started, err := o.StartTask(ctx, view.ID)
	if err != nil || started.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", started.Task, err)
	}
	env := fake.workspaceEnvs()[0]
	if env[envAnthropicAuthToken] != heldGoKey || env[envAnthropicBaseURL] != openCodeGo.AnthropicURL ||
		env["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "glm-5.3" {
		t.Fatalf("workspace env = %v", env)
	}
	for _, name := range []string{envClaudeOAuthToken, envAnthropicAPIKey, envClaudeAPIKey} {
		if env[name] != "" {
			t.Errorf("%s = %q, want it blank", name, env[name])
		}
	}
	args := fake.startArgs()[0]
	if i := slices.Index(args, "--model"); i < 0 || args[i+1] != "glm-5.3" {
		t.Fatalf("args = %q, want --model glm-5.3", args)
	}
	// One --settings, the MCP call hook's file, holds both: Claude Code
	// reads only the last one.
	fake.mu.Lock()
	files := slices.Clone(fake.hookSettings)
	fake.mu.Unlock()
	if len(files) != 1 || slices.Contains(args, "--settings") {
		t.Fatalf("settings files = %q, args = %q; want one file only", files, args)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc["apiKeyHelper"] != "" || doc["hooks"] == nil || doc["statusLine"] != nil {
		t.Fatalf("settings = %s, %v; want an empty apiKeyHelper beside the hook", raw, err)
	}
	assertNowhere(t, heldGoKey, st, view.ID, fake, "")
	assertNowhere(t, heldClaudeToken, st, view.ID, fake, "")
	evs, _ := st.ListEvents(ctx, view.ID, 0)
	found := false
	for _, ev := range evs {
		if ps, _ := ev.Payload["held_providers"].([]any); ev.Type == "run.starting" && len(ps) == 1 && ps[0] == "opencode-go" {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not name OpenCode Go: %+v", evs)
	}
}

// A Codex task on Go's model gets Go defined as its provider, the key by
// variable only, and the model's window from Go's list.
func TestStartCodexOnOpenCodeGo(t *testing.T) {
	installFakeAgent(t, "codex")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	fakeGoCatalog(o)
	ctx := context.Background()
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: heldGoKey}); err != nil {
		t.Fatal(err)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: repo, AgentKind: "codex",
		AgentModel: strp("opencode-go/gpt-6-luna"), AgentEffort: strp("none"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	started, err := o.StartTask(ctx, view.ID)
	if err != nil || started.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", started.Task, err)
	}
	if env := fake.workspaceEnvs()[0]; env[openCodeGo.KeyEnv] != heldGoKey {
		t.Fatalf("workspace env = %v", env)
	}
	args := strings.Join(fake.startArgs()[0], " ")
	for _, want := range []string{`model_provider="platform-opencode-go"`, "-m gpt-6-luna", "model_context_window=1050000", `model_reasoning_effort="none"`} {
		if !strings.Contains(args, want) {
			t.Errorf("args = %s, want %s", args, want)
		}
	}
	assertNowhere(t, heldGoKey, st, view.ID, fake, "")
}

// Without a held Go key the start fails and says where to store one, rather
// than run on the agent's own sign-in.
func TestStartOnOpenCodeGoWithoutKeyFails(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: repo, AgentKind: "claude",
		AgentModel: strp("opencode-go/glm-5.3"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	_, _ = o.StartTask(ctx, view.ID)
	task, err := st.GetTask(ctx, view.ID)
	if err != nil || task.Status != model.TaskFailed {
		t.Fatalf("task = %+v, %v; want failed", task, err)
	}
	if len(fake.startArgs()) != 0 {
		t.Fatalf("agent started: %q", fake.startArgs())
	}
	run, err := st.LatestRun(ctx, view.ID)
	if err != nil || run == nil || !strings.Contains(run.ExitReason, "OpenCode Go API key") {
		t.Fatalf("run = %+v, %v", run, err)
	}
}

// A Claude task on Go's model waits for the Go plan, not its Claude
// account, and does not fail over between Claude accounts.
func TestUsageHoldOnOpenCodeGo(t *testing.T) {
	now := time.Now()
	soon := now.Add(time.Hour)
	goUsage := func(windows ...limits.Window) limits.Provider {
		p := claudeUsage("", windows...)
		p.Kind, p.Label = limits.KindOpenCode, "OpenCode Go"
		return p
	}
	task := model.Task{AgentKind: "claude", AgentModel: "opencode-go/glm-5.3"}
	exhaustedClaude := limits.Snapshot{Providers: []limits.Provider{
		claudeUsage("default", fullWindow(soon)), claudeUsage("cacct_2"), goUsage(),
	}}
	if a := assessUsage(task, exhaustedClaude, true, now); a.hold != nil {
		t.Fatalf("held by the Claude plan: %+v", a.hold)
	}
	exhaustedGo := limits.Snapshot{Providers: []limits.Provider{
		claudeUsage("default"), claudeUsage("cacct_2"), goUsage(fullWindow(soon)),
	}}
	a := assessUsage(task, exhaustedGo, true, now)
	if a.hold == nil || a.hold.Kind != "opencode" || a.hold.Account != "" {
		t.Fatalf("assessment = %+v, hold %+v", a, a.hold)
	}
}
