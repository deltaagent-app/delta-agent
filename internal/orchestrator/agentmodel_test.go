package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func TestNormalizeAgentModel(t *testing.T) {
	cases := []struct {
		kind, model, effort string
		wantModel, wantEff  string
		wantErr             bool
	}{
		{kind: "claude", wantModel: "", wantEff: ""},
		{kind: "claude", model: " opus[1m] ", effort: " HIGH ", wantModel: "opus[1m]", wantEff: "high"},
		{kind: "claude", effort: "ultra", wantErr: true},
		{kind: "codex", model: "gpt-6-sol", effort: "ultra", wantModel: "gpt-6-sol", wantEff: "ultra"},
		{kind: "codex", model: "gpt 6", wantErr: true},
		{kind: "codex", model: "$(rm -rf)", wantErr: true},
		{kind: "opencode", model: "opencode-go/glm-5.3", effort: "max", wantModel: "opencode-go/glm-5.3", wantEff: "max"},
		// Only OpenCode Go models may be picked.
		{kind: "opencode", model: "openrouter/anthropic/claude", wantErr: true},
		{kind: "opencode", model: "opencode/hy4-flash-free", wantErr: true},
		{kind: "opencode", model: "glm-5.3", wantErr: true},
		{kind: "opencode", effort: "high", wantEff: "high"},
		{kind: "agy", model: "gemini-3.1-pro", effort: "xhigh", wantModel: "gemini-3.1-pro", wantEff: "xhigh"},
		{kind: "agy", effort: "none", wantEff: "none"},
		{kind: "agy", effort: "minimal", wantErr: true},
		{kind: "aider", model: "x", wantErr: true},
		{kind: "aider", wantModel: ""},
	}
	for _, tc := range cases {
		gotModel, gotEff, err := normalizeAgentModel(tc.kind, tc.model, tc.effort)
		if tc.wantErr {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("normalize(%q, %q, %q) err = %v, want ErrInvalid", tc.kind, tc.model, tc.effort, err)
			}
			continue
		}
		if err != nil || gotModel != tc.wantModel || gotEff != tc.wantEff {
			t.Errorf("normalize(%q, %q, %q) = %q, %q, %v; want %q, %q",
				tc.kind, tc.model, tc.effort, gotModel, gotEff, err, tc.wantModel, tc.wantEff)
		}
	}
	if _, _, err := validateDefaultAgentModel(&config.Config{}, "", "opus", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("model without kind err = %v, want ErrInvalid", err)
	}
}

func TestResolveAgentModelPrecedence(t *testing.T) {
	tpl := agentModelLayer{kind: "claude", model: "opus", effort: "high"}
	prof := agentModelLayer{kind: "codex", model: "gpt-6-sol", effort: "xhigh"}

	if m, e := resolveAgentModel("claude", nil, nil, tpl, prof); m != "opus" || e != "high" {
		t.Fatalf("claude = %q/%q, want template's opus/high", m, e)
	}
	// The template is for another agent: only the matching profile applies.
	if m, e := resolveAgentModel("codex", nil, nil, tpl, prof); m != "gpt-6-sol" || e != "xhigh" {
		t.Fatalf("codex = %q/%q, want profile's gpt-6-sol/xhigh", m, e)
	}
	// An explicit effort overrides only the effort.
	if m, e := resolveAgentModel("claude", nil, strp("low"), tpl, prof); m != "opus" || e != "low" {
		t.Fatalf("explicit effort = %q/%q, want opus/low", m, e)
	}
	// An explicit "" is the CLI default, not "inherit".
	if m, e := resolveAgentModel("claude", strp(""), strp(""), tpl, prof); m != "" || e != "" {
		t.Fatalf("explicit default = %q/%q, want empty", m, e)
	}
	if m, e := resolveAgentModel("opencode", nil, nil, tpl, prof); m != "" || e != "" {
		t.Fatalf("no matching layer = %q/%q, want defaults", m, e)
	}
}

func TestModelArgs(t *testing.T) {
	cases := []struct {
		kind, model, effort string
		want                []string
	}{
		{"claude", "opus[1m]", "max", []string{"--model", "opus[1m]", "--effort", "max"}},
		{"claude", "", "low", []string{"--effort", "low"}},
		{"codex", "gpt-6-sol", "xhigh", []string{"-m", "gpt-6-sol", "-c", `model_reasoning_effort="xhigh"`}},
		{"codex", "gpt-6-sol", "", []string{"-m", "gpt-6-sol"}},
		{"opencode", "a/b", "high", nil},
		{"agy", "gemini-3.1-pro", "high", []string{"--model", "gemini-3.1-pro", "--effort", "high"}},
		{"agy", "", "none", []string{"--effort", "none"}},
	}
	for _, tc := range cases {
		if got := modelArgs(tc.kind, tc.model, tc.effort); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("modelArgs(%q, %q, %q) = %q, want %q", tc.kind, tc.model, tc.effort, got, tc.want)
		}
	}
}

func TestLaunchArgsResumeKeepsModel(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	task := model.Task{AgentKind: "claude", AgentModel: "sonnet", AgentEffort: "high"}
	run := model.Run{AgentKind: "claude", Resumed: true, AgentSessionID: "s1"}
	got, err := o.launchArgs(context.Background(), task, &run)
	if err != nil {
		t.Fatal(err)
	}
	// Every run, a resumed one too, gets the compaction window.
	if want := "--resume s1 --autocompact 280000 --model sonnet --effort high"; strings.Join(got, " ") != want {
		t.Fatalf("claude resume args = %q, want %q", got, want)
	}

	task = model.Task{AgentKind: "codex", AgentModel: "gpt-6-sol", AgentEffort: "low"}
	run = model.Run{AgentKind: "codex", Resumed: true, AgentSessionID: "s2"}
	if got, _ = o.launchArgs(context.Background(), task, &run); strings.Join(got, " ") != `resume s2 -c model_auto_compact_token_limit=252000 -m gpt-6-sol -c model_reasoning_effort="low"` {
		t.Fatalf("codex resume args = %q", got)
	}

	// A resumed opencode session already runs its model: no new session.
	o.opencodeAPI = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("opencode api called on resume")
		return nil, nil
	}
	task = model.Task{AgentKind: "opencode", AgentModel: "a/b", AgentEffort: "high"}
	run = model.Run{AgentKind: "opencode", Resumed: true, AgentSessionID: "ses_old"}
	if got, _ = o.launchArgs(context.Background(), task, &run); strings.Join(got, " ") != "--standalone --session ses_old" {
		t.Fatalf("opencode resume args = %q", got)
	}

	task = model.Task{AgentKind: "agy", AgentModel: "gemini-3.1-pro", AgentEffort: "medium"}
	run = model.Run{AgentKind: "agy", Resumed: true, AgentSessionID: "conv_old"}
	if got, _ = o.launchArgs(context.Background(), task, &run); strings.Join(got, " ") != "--conversation conv_old --mode auto --model gemini-3.1-pro --effort medium" {
		t.Fatalf("agy resume args = %q", got)
	}

	task = model.Task{AgentKind: "agy"}
	run = model.Run{AgentKind: "agy"}
	if got, err := o.launchArgs(context.Background(), task, &run); err != nil || strings.Join(got, " ") != "--mode auto" {
		t.Fatalf("fresh agy args = %q, %v", got, err)
	}
	// Ask first never starts in auto mode, resumed neither.
	run = model.Run{AgentKind: "agy", Resumed: true, AgentSessionID: "conv_old", PermissionMode: model.PermissionAsk}
	if got, err := o.launchArgs(context.Background(), task, &run); err != nil || strings.Join(got, " ") != "--conversation conv_old" {
		t.Fatalf("agy ask args = %q, %v", got, err)
	}
}

func TestLaunchArgsFreshClaudeChoosesSession(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	uuidRE := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	task := model.Task{AgentKind: "claude"}
	run := model.Run{AgentKind: "claude"}
	got, err := o.launchArgs(context.Background(), task, &run)
	if err != nil {
		t.Fatal(err)
	}
	if !uuidRE.MatchString(run.AgentSessionID) {
		t.Fatalf("session id = %q, want a v4 UUID", run.AgentSessionID)
	}
	if want := "--session-id " + run.AgentSessionID + " --autocompact 280000"; strings.Join(got, " ") != want {
		t.Fatalf("fresh claude args = %q, want %q", got, want)
	}

	task.AgentModel, task.AgentEffort = "opus", "high"
	run = model.Run{AgentKind: "claude"}
	got, _ = o.launchArgs(context.Background(), task, &run)
	if want := "--session-id " + run.AgentSessionID + " --autocompact 280000 --model opus --effort high"; strings.Join(got, " ") != want {
		t.Fatalf("fresh claude args with model = %q, want %q", got, want)
	}

	// Codex has no way to choose its id; it still learns it from herdr.
	run = model.Run{AgentKind: "codex"}
	if got, _ = o.launchArgs(context.Background(), model.Task{AgentKind: "codex"}, &run); strings.Join(got, " ") != "-c model_auto_compact_token_limit=252000" || run.AgentSessionID != "" {
		t.Fatalf("fresh codex args = %q, session %q", got, run.AgentSessionID)
	}
}

func TestLaunchArgsFreshOpenCodeCreatesSession(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	task := model.Task{AgentKind: "opencode", RepoPath: "/repo"}

	// Without a model the session is still created, so its log is known.
	run := model.Run{AgentKind: "opencode"}
	got, err := o.launchArgs(context.Background(), task, &run)
	if err != nil || strings.Join(got, " ") != "--standalone --session ses_test123" || run.AgentSessionID != "ses_test123" {
		t.Fatalf("fresh opencode = %q, session %q, %v", got, run.AgentSessionID, err)
	}
	want := map[string]any{"providerID": "opencode", "id": "hy4-flash-free"}
	if got := api.sessionBody(t)["model"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("session model = %v, want OpenCode's default %v", got, want)
	}

	// Without a model a failure is soft: start without a session id and let
	// the tailer find the session by its brief.
	o.opencodeAPI = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("service down") }
	run = model.Run{AgentKind: "opencode"}
	if got, err = o.launchArgs(context.Background(), task, &run); err != nil || strings.Join(got, " ") != "--standalone" || run.AgentSessionID != "" {
		t.Fatalf("opencode with the service down = %q, session %q, %v", got, run.AgentSessionID, err)
	}

	// A resumed run keeps its session and creates none.
	run = model.Run{AgentKind: "opencode", Resumed: true, AgentSessionID: "ses_old"}
	if got, err = o.launchArgs(context.Background(), task, &run); err != nil || run.AgentSessionID != "ses_old" {
		t.Fatalf("resumed opencode = %q, session %q, %v", got, run.AgentSessionID, err)
	}
}

// fakeOpenCodeAPI records `opencode api` calls and answers the ones the
// orchestrator makes. Each answer is for the location the call named, as
// OpenCode's are; answerFor, when set, stands in for every location, as
// OpenCode 2.3 does for a call that names none. While loading is above zero it
// answers as OpenCode 2.7 does for a folder it has not loaded: plugin.list,
// each call of which counts loading down, and model.list are empty, and
// model.default is null.
type fakeOpenCodeAPI struct {
	loading    int
	mu         sync.Mutex
	calls      [][]string
	dirs       []string
	answerFor  string
	defaultIDs map[string]string
}

func (f *fakeOpenCodeAPI) run(_ context.Context, dir string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.dirs = append(f.dirs, dir)
	answerFor := f.answerFor
	loading := f.loading > 0
	if args[0] == "plugin.list" && loading {
		f.loading--
	}
	f.mu.Unlock()
	location := func(asked string) string {
		if answerFor != "" {
			asked = answerFor
		}
		b, _ := json.Marshal(map[string]string{"directory": asked})
		return string(b)
	}
	var asked string
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "--param" {
			if v, ok := strings.CutPrefix(args[i+1], "location[directory]="); ok {
				asked = v
			}
		}
	}
	if loading && slices.Contains([]string{"plugin.list", "model.list"}, args[0]) {
		return []byte(`{"location":` + location(asked) + `,"data":[]}`), nil
	}
	if loading && args[0] == "model.default" {
		return []byte(`{"location":` + location(asked) + `,"data":null}`), nil
	}
	switch args[0] {
	case "plugin.list":
		return []byte(`{"location":` + location(asked) + `,"data":[{"id":"opencode.config.mcp"}]}`), nil
	case "models":
		return []byte("opencode-go/glm-5.3\nmistral/mistral-large-latest\n"), nil
	case "model.default":
		id := f.defaultIDs[asked]
		if id == "" {
			id = "hy4-flash-free"
		}
		data, _ := json.Marshal(opencodeModelRef{ID: id, ProviderID: "opencode"})
		return []byte(`{"location":` + location(asked) + `,"data":` + string(data) + `}`), nil
	case "session.create":
		var body struct {
			Location struct {
				Directory string `json:"directory"`
			} `json:"location"`
		}
		if len(args) != 3 || args[1] != "-d" || json.Unmarshal([]byte(args[2]), &body) != nil {
			return nil, errors.New("session.create without a body")
		}
		return []byte(`{"data":{"id":"ses_test123","location":` + location(body.Location.Directory) + `}}`), nil
	case "model.list":
		return []byte(`{"location":` + location(asked) + `,"data":[
			{"id":"glm-5.3","providerID":"opencode-go","name":"GLM-5.3","enabled":true,"status":"active",
			 "variants":[{"id":"high"},{"id":"low"},{"id":"max"}]},
			{"id":"glm-5.3","providerID":"ollama-cloud","name":"GLM-5.3","enabled":true,"status":"active",
			 "variants":[{"id":"ultra"}]},
			{"id":"old","providerID":"opencode-go","name":"Old","enabled":false,"variants":[]},
			{"id":"plain","providerID":"opencode-go","name":"Plain","enabled":true,"variants":[]}]}`), nil
	}
	return nil, errors.New("unexpected call")
}

func (f *fakeOpenCodeAPI) sessionBody(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call[0] == "session.create" && len(call) == 3 && call[1] == "-d" {
			var body map[string]any
			if err := json.Unmarshal([]byte(call[2]), &body); err != nil {
				t.Fatalf("session.create body: %v", err)
			}
			return body
		}
	}
	t.Fatalf("no session.create call in %v", f.calls)
	return nil
}

func TestStartTaskPassesModelAndEffort(t *testing.T) {
	installFakeAgent(t, "codex")
	o, _, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "codex",
		AgentModel: strp("gpt-6-sol"), AgentEffort: strp("xhigh"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.AgentModel != "gpt-6-sol" || view.AgentEffort != "xhigh" {
		t.Fatalf("stored model/effort = %q/%q", view.AgentModel, view.AgentEffort)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	args := fake.startArgs()
	if len(args) != 1 || strings.Join(args[0], " ") != `-m gpt-6-sol -c model_reasoning_effort="xhigh"` {
		t.Fatalf("codex start args = %q", args)
	}
}

func TestStartTaskCreatesOpenCodeSession(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	ctx := context.Background()
	repo := t.TempDir()
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: repo, AgentKind: "opencode",
		AgentModel: strp("opencode-go/glm-5.3"), AgentEffort: strp("high"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	args := fake.startArgs()
	if len(args) != 1 || strings.Join(args[0], " ") != "--standalone --session ses_test123" {
		t.Fatalf("opencode start args = %q", args)
	}
	body := api.sessionBody(t)
	wantModel := map[string]any{"providerID": "opencode-go", "id": "glm-5.3", "variant": "high"}
	if !reflect.DeepEqual(body["model"], wantModel) {
		t.Fatalf("session model = %v, want %v", body["model"], wantModel)
	}
	if loc, _ := body["location"].(map[string]any); loc["directory"] != repo {
		t.Fatalf("session location = %v, want %s", body["location"], repo)
	}
	if api.dirs[0] != repo {
		t.Fatalf("opencode api ran in %q, want the task directory", api.dirs[0])
	}
	runs, err := st.ListRuns(ctx, view.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	if runs[0].AgentSessionID != "ses_test123" && runs[0].AgentSessionID == "" {
		t.Fatalf("run session id = %q, want the created session", runs[0].AgentSessionID)
	}
}

func TestOpenCodeEffortOnlyUsesDefaultModel(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	id, err := o.createOpenCodeSession(context.Background(), o.localHost(), "/repo", "", "max")
	if err != nil || id != "ses_test123" {
		t.Fatalf("createOpenCodeSession = %q, %v", id, err)
	}
	want := map[string]any{"providerID": "opencode", "id": "hy4-flash-free", "variant": "max"}
	if got := api.sessionBody(t)["model"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("session model = %v, want %v", got, want)
	}
	// `opencode api` ignores its working directory, so the default is asked
	// for the task's directory by name: a project's opencode.json decides it.
	if got := strings.Join(api.calls[1], " "); got != "model.default --param location[directory]=/repo" {
		t.Fatalf("default model call = %q, want it to name the task directory", got)
	}
}

// OpenCode 2.7 answers for a folder before it has loaded it: the session of a
// new worktree waits for the default model, and the menu for the list.
func TestOpenCodeWaitsForLoadingFolder(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{loading: 3}
	o.opencodeAPI = api.run
	if id, err := o.createOpenCodeSession(context.Background(), o.localHost(), "/repo", "", ""); err != nil || id != "ses_test123" {
		t.Fatalf("createOpenCodeSession = %q, %v", id, err)
	}
	if got := api.sessionBody(t)["model"].(map[string]any)["id"]; got != "hy4-flash-free" {
		t.Fatalf("session model = %v, want the default once loaded", got)
	}

	api = &fakeOpenCodeAPI{loading: 2}
	o.opencodeAPI = api.run
	menu := o.opencodeModels(context.Background(), o.localHost(), "")
	if menu.Error != "" || len(menu.Models) != 2 || menu.DefaultModel != "opencode/hy4-flash-free" {
		t.Fatalf("menu = %+v, want the models once loaded", menu)
	}

	// A caller that gives up ends the wait.
	api = &fakeOpenCodeAPI{loading: 1 << 30}
	o.opencodeAPI = api.run
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o.waitOpenCodeLocation(ctx, o.localHost(), "/repo", "/repo")
	if len(api.calls) != 1 {
		t.Fatalf("a canceled wait made %d calls, want 1", len(api.calls))
	}
}

// A private server whose list stays empty leaves the ids `opencode models`
// prints, those of a provider Delta Agent holds a key for among them.
func TestOpenCodeProviderModelsFallBackToIDs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{loading: 1}
	o.opencodeAPI = api.run
	ctx := context.Background()
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: heldMistralKey}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range o.opencodeModels(ctx, o.localHost(), "").Models {
		got = append(got, m.ID)
	}
	if want := []string{"mistral/mistral-large-latest", "opencode-go/glm-5.3"}; !slices.Equal(got, want) {
		t.Fatalf("models = %v, want %v", got, want)
	}
	if len(api.calls) < 2 || strings.Join(api.calls[1], " ") != "models --standalone" {
		t.Fatalf("calls = %v, want opencode models in a private server second", api.calls)
	}
}

// OpenCode answers a call that names no location for its service's default
// location, usually the home directory. An answer for another directory is
// the default of the wrong opencode.json, so no session is made from it.
func TestOpenCodeSessionRefusesAnswerForAnotherLocation(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{answerFor: "/home/someone"}
	o.opencodeAPI = api.run
	_, err := o.createOpenCodeSession(context.Background(), o.localHost(), "/repo", "", "max")
	if err == nil || !strings.Contains(err.Error(), `answered for "/home/someone", not "/repo"`) {
		t.Fatalf("createOpenCodeSession err = %v, want the location mismatch", err)
	}
	for _, call := range api.calls {
		if call[0] == "session.create" {
			t.Fatalf("session created from another location's default: %v", api.calls)
		}
	}

	// A named model needs no default, but the session itself must still be
	// at the task's directory.
	api = &fakeOpenCodeAPI{answerFor: "/home/someone"}
	o.opencodeAPI = api.run
	if _, err := o.createOpenCodeSession(context.Background(), o.localHost(), "/repo", "opencode-go/glm-5.3", ""); err == nil ||
		!strings.Contains(err.Error(), `answered for "/home/someone", not "/repo"`) {
		t.Fatalf("session at another location err = %v", err)
	}

	// OpenCode drops a trailing slash; that is still the same directory.
	api = &fakeOpenCodeAPI{answerFor: "/repo"}
	o.opencodeAPI = api.run
	if id, err := o.createOpenCodeSession(context.Background(), o.localHost(), "/repo/", "", ""); err != nil || id != "ses_test123" {
		t.Fatalf("createOpenCodeSession with a trailing slash = %q, %v", id, err)
	}

	// An answer without a location cannot be told apart from the wrong one.
	o.opencodeAPI = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		return []byte(`{"data":{"id":"hy4-flash-free","providerID":"opencode"}}`), nil
	}
	if _, err := o.createOpenCodeSession(context.Background(), o.localHost(), "/repo", "", ""); err == nil ||
		!strings.Contains(err.Error(), "named no location") {
		t.Fatalf("answer without a location err = %v", err)
	}
}

func TestOpenCodeSessionFailureFailsStart(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	o.opencodeAPI = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("service down")
	}
	ctx := context.Background()
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode",
		AgentModel: strp("opencode-go/b"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err == nil {
		t.Fatal("StartTask succeeded without an opencode session")
	}
	if n := len(fake.startArgs()); n != 0 {
		t.Fatalf("agent.start calls = %d, want none", n)
	}
	task, err := st.GetTask(ctx, view.ID)
	if err != nil || task.Status != model.TaskFailed || !strings.Contains(task.Error, "service down") {
		t.Fatalf("task = %+v, %v; want failed naming the cause", task, err)
	}
}

func TestCreateTaskModelPrecedence(t *testing.T) {
	installFakeAgent(t, "codex")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()

	profile := createTestProfile(t, o, "Reviewer", "", "", nil)
	setAgent(t, o, profile.ID, func(p *model.AgentProfile) {
		p.AgentKind, p.AgentModel, p.AgentEffort = "codex", "gpt-6-sol", "xhigh"
	})
	tpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("T"), Prompt: strp("p"), AgentKind: strp("claude"),
		AgentModel: strp("opus"), AgentEffort: strp("high"),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}

	check := func(name string, in CreateTaskInput, kind, mdl, effort string) {
		t.Helper()
		in.Prompt, in.RepoPath, in.Autostart = "brief", repo, boolp(false)
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatalf("%s: CreateTask: %v", name, err)
		}
		if view.AgentKind != kind || view.AgentModel != mdl || view.AgentEffort != effort {
			t.Fatalf("%s: got %s/%q/%q, want %s/%q/%q", name,
				view.AgentKind, view.AgentModel, view.AgentEffort, kind, mdl, effort)
		}
	}
	check("profile", CreateTaskInput{kept: keptOf(t, o, profile.ID)}, "codex", "gpt-6-sol", "xhigh")
	check("template beats profile", CreateTaskInput{kept: keptOf(t, o, profile.ID), TemplateID: tpl.ID}, "claude", "opus", "high")
	check("explicit kind picks matching layer", CreateTaskInput{kept: keptOf(t, o, profile.ID), TemplateID: tpl.ID, AgentKind: "codex"}, "codex", "gpt-6-sol", "xhigh")
	check("explicit effort only", CreateTaskInput{TemplateID: tpl.ID, AgentEffort: strp("max")}, "claude", "opus", "max")
	check("explicit default beats template", CreateTaskInput{TemplateID: tpl.ID, AgentModel: strp(""), AgentEffort: strp("")}, "claude", "", "")
	check("no layer", CreateTaskInput{AgentKind: "codex"}, "codex", "", "")

	if _, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "x", RepoPath: repo, AgentKind: "claude", AgentEffort: strp("ultra"), Autostart: boolp(false),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("claude effort ultra err = %v, want ErrInvalid", err)
	}
}

func TestDefaultsRequireKindAndDropStaleModel(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	if _, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("T"), Prompt: strp("p"), AgentModel: strp("opus"),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("template model without kind err = %v, want ErrInvalid", err)
	}
	tpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("T"), Prompt: strp("p"), AgentKind: strp("claude"),
		AgentModel: strp("opus"), AgentEffort: strp("high"),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	// Changing only the prompt keeps the model.
	if tpl, err = o.UpdateTemplate(ctx, tpl.ID, TemplateInput{Prompt: strp("p2")}); err != nil || tpl.AgentModel != "opus" {
		t.Fatalf("prompt update = %+v, %v", tpl, err)
	}
	// Switching the kind without a model drops claude's model.
	tpl, err = o.UpdateTemplate(ctx, tpl.ID, TemplateInput{AgentKind: strp("codex")})
	if err != nil || tpl.AgentModel != "" || tpl.AgentEffort != "" {
		t.Fatalf("kind switch = %+v, %v; want model cleared", tpl, err)
	}

	sched, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("S"), Prompt: strp("p"), RepoPath: strp(t.TempDir()), IntervalMinutes: intp(60),
		AgentKind: strp("claude"), AgentModel: strp("sonnet"), AgentEffort: strp("low"),
	})
	if err != nil || sched.AgentModel != "sonnet" || sched.AgentEffort != "low" {
		t.Fatalf("CreateSchedule = %+v, %v", sched, err)
	}
	view, err := o.createTaskFromSchedule(ctx, *sched, "")
	if err != nil || view.AgentModel != "sonnet" || view.AgentEffort != "low" {
		t.Fatalf("scheduled task = %+v, %v", view, err)
	}

	// A schedule that names no model stores its template's, like agent_kind.
	claudeTpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("C"), Prompt: strp("p"), AgentKind: strp("claude"),
		AgentModel: strp("opus"), AgentEffort: strp("max"),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	fromTpl, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("S2"), Prompt: strp("p"), RepoPath: strp(t.TempDir()), IntervalMinutes: intp(60),
		TemplateID: strp(claudeTpl.ID),
	})
	if err != nil || fromTpl.AgentKind != "claude" || fromTpl.AgentModel != "opus" || fromTpl.AgentEffort != "max" {
		t.Fatalf("schedule from template = %+v, %v", fromTpl, err)
	}
	// Explicit "" keeps the CLI default even with that template.
	plain, err := o.UpdateSchedule(ctx, fromTpl.ID, ScheduleInput{AgentModel: strp(""), AgentEffort: strp("")})
	if err != nil || plain.AgentModel != "" || plain.AgentEffort != "" {
		t.Fatalf("cleared schedule = %+v, %v", plain, err)
	}
	if again, err := o.UpdateSchedule(ctx, fromTpl.ID, ScheduleInput{Name: strp("S3")}); err != nil || again.AgentModel != "" {
		t.Fatalf("rename re-inherited model: %+v, %v", again, err)
	}
}

func intp(v int) *int { return &v }

func TestAgentModelsDiscovery(t *testing.T) {
	codexDir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	writeFile(t, filepath.Join(codexDir, "config.toml"), "model = \"gpt-6.1-sol\"\nmodel_reasoning_effort = \"xhigh\"\n")
	writeFile(t, filepath.Join(codexDir, "models_cache.json"), `{"models":[
		{"slug":"gpt-6-sol","display_name":"GPT-6-Sol","visibility":"list","default_reasoning_level":"medium",
		 "supported_reasoning_levels":[{"effort":"ultra"},{"effort":"low"},{"effort":"high"}]},
		{"slug":"hidden","visibility":"hide","supported_reasoning_levels":[{"effort":"low"}]}]}`)
	// The default Claude account is ~/.claude. CLAUDE_CONFIG_DIR in the
	// server's own environment must not leak into the menu: every claude run
	// gets its account's directory, never the server's.
	home := t.TempDir()
	t.Setenv("HOME", home)
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(claudeDir, "settings.json"),
		`{"model":"opus[1m]","effortLevel":"high","modelSettings":{"claude-opus-5-5":{"effortLevel":"xhigh"},"claude-bogus":{"effortLevel":"turbo"}}}`)
	serverEnvDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", serverEnvDir)
	writeFile(t, filepath.Join(serverEnvDir, "settings.json"), `{"model":"haiku"}`)
	workDir := t.TempDir()
	writeFile(t, filepath.Join(workDir, "settings.json"),
		`{"model":"fable","modelSettings":{"claude-fable-5-2":{"effortLevel":"low"}}}`)

	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	ctx := context.Background()

	codex, err := o.AgentModels(ctx, "codex", "", "")
	if err != nil || codex.Error != "" {
		t.Fatalf("codex models = %+v, %v", codex, err)
	}
	if len(codex.Models) != 1 || codex.Models[0].ID != "gpt-6-sol" || codex.Models[0].DefaultEffort != "medium" {
		t.Fatalf("codex models = %+v", codex.Models)
	}
	if !reflect.DeepEqual(codex.Efforts, []string{"low", "high", "ultra"}) {
		t.Fatalf("codex efforts = %v, want ordered low/high/ultra", codex.Efforts)
	}
	if codex.DefaultModel != "gpt-6.1-sol" || codex.DefaultEffort != "xhigh" {
		t.Fatalf("codex defaults = %q/%q", codex.DefaultModel, codex.DefaultEffort)
	}

	// Claude Code ignores the top-level effortLevel, so it is not reported as
	// the default; per-model levels are, minus ones claude would reject.
	claude, err := o.AgentModels(ctx, "claude", "", "")
	if err != nil || claude.DefaultModel != "opus[1m]" || claude.DefaultEffort != "" || len(claude.Models) == 0 {
		t.Fatalf("claude models = %+v, %v", claude, err)
	}
	if !reflect.DeepEqual(claude.ModelEfforts, map[string]string{"claude-opus-5-5": "xhigh"}) {
		t.Fatalf("claude model efforts = %v", claude.ModelEfforts)
	}
	if def, err := o.AgentModels(ctx, "claude", DefaultClaudeAccountID, ""); err != nil || def.DefaultModel != "opus[1m]" {
		t.Fatalf("claude default account models = %+v, %v", def, err)
	}

	// An additional account reports its own settings, cached separately.
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	wm, err := o.AgentModels(ctx, "claude", work.ID, "")
	if err != nil || wm.DefaultModel != "fable" || wm.DefaultEffort != "" ||
		!reflect.DeepEqual(wm.ModelEfforts, map[string]string{"claude-fable-5-2": "low"}) {
		t.Fatalf("work account models = %+v, %v", wm, err)
	}
	if _, err := o.AgentModels(ctx, "claude", "cacct_missing", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown account err = %v, want ErrInvalid", err)
	}
	// account is meaningless for other kinds and ignored there.
	if _, err := o.AgentModels(ctx, "codex", "cacct_missing", "prj_missing"); err != nil {
		t.Fatalf("codex with account err = %v", err)
	}

	oc, err := o.AgentModels(ctx, "opencode", "", "")
	if err != nil || oc.Error != "" {
		t.Fatalf("opencode models = %+v, %v", oc, err)
	}
	// Only OpenCode Go models are listed; opencode's own default is reported
	// as-is because a task without a model runs it.
	if len(oc.Models) != 2 || oc.Models[0].ID != "opencode-go/glm-5.3" || oc.Models[1].ID != "opencode-go/plain" ||
		oc.DefaultModel != "opencode/hy4-flash-free" {
		t.Fatalf("opencode models = %+v", oc)
	}
	if !reflect.DeepEqual(oc.Efforts, []string{"low", "high", "max"}) {
		t.Fatalf("opencode efforts = %v", oc.Efforts)
	}
	// With no project, the menu names the home directory, since
	// `opencode api` would otherwise answer for wherever its service started.
	for i, call := range api.calls {
		if want := "--param location[directory]=" + home; strings.Join(call[1:], " ") != want || api.dirs[i] != home {
			t.Fatalf("opencode menu call %v in %q, want %q in the home directory", call, api.dirs[i], want)
		}
	}
	// Cached: a second call does not shell out again.
	before := len(api.calls)
	if _, err := o.AgentModels(ctx, "opencode", "", ""); err != nil || len(api.calls) != before {
		t.Fatalf("second opencode lookup made %d calls, want cached", len(api.calls)-before)
	}

	// A list for another directory is not offered, and not cached.
	o.models.mu.Lock()
	o.models.entries = nil
	o.models.mu.Unlock()
	api.mu.Lock()
	api.answerFor = "/elsewhere"
	api.mu.Unlock()
	if oc, err := o.AgentModels(ctx, "opencode", "", ""); err != nil || len(oc.Models) != 0 ||
		!strings.Contains(oc.Error, `answered for "/elsewhere"`) {
		t.Fatalf("opencode models for another location = %+v, %v", oc, err)
	}

	if _, err := o.AgentModels(ctx, "nope", "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown kind err = %v, want ErrNotFound", err)
	}
	setConfig(o, func(c *config.Config) { c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "aider")} })
	if _, err := o.AgentModels(ctx, "aider", "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("custom kind err = %v, want ErrInvalid", err)
	}
}

func TestAgyModelsDiscovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = append(c.Agents.Allowed, "agy") })
	ctx := context.Background()
	listing := strings.Join([]string{
		"gemini-4-neon-high\tGemini Neon (High)",
		"gemini-4-neon-xhigh\tGemini Neon (XHigh)",
		"gemini-4-neon-medium\tGemini Neon (Medium)",
		"gemini-4-neon-low\tGemini Neon (Low)",
		"gemini-4-neon-high\tGemini Neon (High)",
		"gemini-helium-xhigh\tGemini Helium (XHigh)",
		"gemini-helium-medium\tGemini Helium (Medium)",
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)",
		"gemini-pro-orchestrator\tOrchestrator (Carbon)",
		"claude-opus-5-5-low\tClaude Opus 5.5 (Low)",
		"claude-opus-5-5-high\tClaude Opus 5.5 (High)",
		"Fetching available models...",
	}, "\n") + "\n"
	wantModels := []AgentModelOption{
		{ID: "gemini-4-neon", Key: "gemini-4-neon", Label: "Gemini Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
		{ID: "gemini-helium", Key: "gemini-helium", Label: "Gemini Helium", Efforts: []string{"medium", "xhigh"}},
		{ID: "gemini-pro-orchestrator-neon", Key: "gemini-pro-orchestrator-neon", Label: "Orchestrator (Neon)"},
		{ID: "gemini-pro-orchestrator", Key: "gemini-pro-orchestrator", Label: "Orchestrator (Carbon)"},
		{ID: "claude-opus-5-5", Key: "claude-opus-5-5", Label: "Claude Opus 5.5", Efforts: []string{"low", "high"}, Family: "claude-opus", Version: "5.5"},
	}
	calls := 0
	o.agyModelsCommand = func(context.Context) ([]byte, error) {
		calls++
		return []byte(listing), nil
	}
	got, err := o.AgentModels(ctx, "agy", "", "")
	if err != nil || got.DefaultModel != "" || got.DefaultEffort != "" ||
		!reflect.DeepEqual(got.Models, wantModels) ||
		!reflect.DeepEqual(got.Efforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("agy without settings = %+v, %v", got, err)
	}
	// Cached: a second call does not shell out again.
	if _, err := o.AgentModels(ctx, "agy", "", ""); err != nil || calls != 1 {
		t.Fatalf("cached agy lookup made %d calls, want 1", calls)
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		setting string
		want    string
	}{
		{"Gemini Helium (XHigh)", "gemini-helium"},
		{"gemini-helium-xhigh", "gemini-helium"},
		{"Gemini Helium", "gemini-helium"},
		{"gemini-helium", "gemini-helium"},
		{"custom-model-id", "custom-model-id"},
	} {
		writeFile(t, filepath.Join(dir, "settings.json"), `{"model":"`+tc.setting+`","toolPermission":"request-review"}`)
		o.models.mu.Lock()
		o.models.entries = nil
		o.models.mu.Unlock()
		got, err = o.AgentModels(ctx, "agy", "", "")
		if err != nil || got.DefaultModel != tc.want || got.DefaultEffort != "" ||
			!reflect.DeepEqual(got.Models, wantModels) ||
			!reflect.DeepEqual(got.Efforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
			t.Fatalf("agy with settings model %q = %+v, %v; want default %q", tc.setting, got, err, tc.want)
		}
	}

	// A failed listing is reported and not cached; the settings default is
	// still offered as a fallback.
	o.models.mu.Lock()
	o.models.entries = nil
	o.models.mu.Unlock()
	o.agyModelsCommand = func(context.Context) ([]byte, error) {
		return nil, errors.New("agy models: not signed in")
	}
	got, err = o.AgentModels(ctx, "agy", "", "")
	if err != nil || !strings.Contains(got.Error, "not signed in") ||
		len(got.Models) != 0 || got.DefaultModel != "custom-model-id" ||
		!reflect.DeepEqual(got.Efforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("agy failed listing = %+v, %v", got, err)
	}
	o.agyModelsCommand = func(context.Context) ([]byte, error) { return []byte(listing), nil }
	got, err = o.AgentModels(ctx, "agy", "", "")
	if err != nil || got.Error != "" || !reflect.DeepEqual(got.Models, wantModels) {
		t.Fatalf("agy retry after failure = %+v, %v", got, err)
	}
}

// TestAgyModelsCommandRunsBinary drives the production agyModelsFunc against
// a fake `agy` on PATH: TSV stdout is returned, and a signed-out failure
// carries the CLI's stderr.
func TestAgyModelsCommandRunsBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, _ := newTestOrchestrator(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	writeScript := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)

	writeScript("printf '%s\\n' 'gemini-helium-xhigh\tGemini Helium (XHigh)'\n")
	raw, err := o.runAgyModels(context.Background(), o.localHost())
	if err != nil || !strings.Contains(string(raw), "gemini-helium-xhigh\tGemini Helium (XHigh)") {
		t.Fatalf("runAgyModels = %q, %v", raw, err)
	}

	writeScript("printf '%s\\n' 'Error: not signed in' >&2\nexit 1\n")
	if raw, err := o.runAgyModels(context.Background(), o.localHost()); err == nil || len(raw) != 0 || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("failed runAgyModels = %q, %v; want signed-out error", raw, err)
	}
}

// The menu of a switched project loads nothing from its folder, which a task
// may have written in, and says so by naming no default.
func TestOpenCodeModelMenuOfASandboxedProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Switched", t.TempDir())
	if err := o.st.SetProjectSandbox(ctx, project.ID, true); err != nil {
		t.Fatal(err)
	}
	api := &fakeOpenCodeAPI{defaultIDs: map[string]string{project.Path: "project-model"}}
	o.opencodeAPI = api.run
	menu, err := o.AgentModels(ctx, "opencode", "", project.ID)
	if err != nil || menu.Error != "" || menu.DefaultModel != "" || len(menu.Models) != 2 {
		t.Fatalf("menu = %+v, %v; want the models and no default", menu, err)
	}
	for i, call := range api.calls {
		if api.dirs[i] == project.Path || strings.Contains(strings.Join(call, " "), project.Path) {
			t.Fatalf("the menu asked OpenCode about the project's folder: %v in %s", call, api.dirs[i])
		}
	}
}

func TestOpenCodeModelMenuProjectDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, _ := newTestOrchestrator(t)
	first := createTestProject(t, o, "First", t.TempDir())
	second := createTestProject(t, o, "Second", t.TempDir())
	api := &fakeOpenCodeAPI{defaultIDs: map[string]string{
		first.Path:  "first-model",
		second.Path: "second-model",
	}}
	o.opencodeAPI = api.run
	ctx := context.Background()

	for _, tt := range []struct {
		projectID string
		location  string
		want      string
	}{
		{"", home, "opencode/hy4-flash-free"},
		{first.ID, first.Path, "opencode/first-model"},
		{second.ID, second.Path, "opencode/second-model"},
	} {
		before := len(api.calls)
		menu, err := o.AgentModels(ctx, "opencode", "", tt.projectID)
		if err != nil || menu.Error != "" || menu.DefaultModel != tt.want || len(menu.Models) != 2 {
			t.Fatalf("menu for %q = %+v, %v, want default %q and suggestions", tt.projectID, menu, err, tt.want)
		}
		wantCalls := [][]string{
			{"plugin.list", "--param", "location[directory]=" + home},
			{"model.list", "--param", "location[directory]=" + home},
			{"plugin.list", "--param", "location[directory]=" + tt.location},
			{"model.default", "--param", "location[directory]=" + tt.location},
		}
		if !reflect.DeepEqual(api.calls[before:], wantCalls) ||
			!reflect.DeepEqual(api.dirs[before:], []string{home, home, tt.location, tt.location}) {
			t.Fatalf("menu calls = %v in %v, want %v", api.calls[before:], api.dirs[before:], wantCalls)
		}
	}

	before := len(api.calls)
	menu, err := o.AgentModels(ctx, "opencode", "", first.ID)
	if err != nil || menu.DefaultModel != "opencode/first-model" || len(api.calls) != before {
		t.Fatalf("cached menu for %q = %+v, %v with %d new calls", first.ID, menu, err, len(api.calls)-before)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeFakeCodex installs an executable `codex` on PATH whose --help output
// is help, and returns its path.
func writeFakeCodex(t *testing.T, dir, help string) string {
	t.Helper()
	path := filepath.Join(dir, "codex")
	// printf is a shell builtin, so the script runs with PATH set to dir.
	script := "#!/bin/sh\nprintf '%s\\n' '" + help + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLaunchArgsCodexNoDaemon(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	o.codexHelp = nil // run the fake binary below

	dir := t.TempDir()
	t.Setenv("PATH", dir)
	path := writeFakeCodex(t, dir, "Options:\n      --no-daemon\n          Run without the shared background server")

	// A codex that knows the flag keeps the session in the pane, so herdr's
	// SessionStart hook sees HERDR_* and reports the session id.
	run := model.Run{AgentKind: "codex"}
	got, err := o.launchArgs(context.Background(), model.Task{AgentKind: "codex"}, &run)
	if err != nil || strings.Join(got, " ") != "--no-daemon -c model_auto_compact_token_limit=252000" || run.AgentSessionID != "" {
		t.Fatalf("fresh codex = %q, session %q, %v", got, run.AgentSessionID, err)
	}

	task := model.Task{AgentKind: "codex", AgentModel: "gpt-6-sol", AgentEffort: "low"}
	run = model.Run{AgentKind: "codex", Resumed: true, AgentSessionID: "s2"}
	got, _ = o.launchArgs(context.Background(), task, &run)
	if want := `resume s2 --no-daemon -c model_auto_compact_token_limit=252000 -m gpt-6-sol -c model_reasoning_effort="low"`; strings.Join(got, " ") != want {
		t.Fatalf("resumed codex = %q, want %q", got, want)
	}

	// Replacing the binary (an upgrade or downgrade under a running server)
	// is probed again; an older codex would reject the unknown flag.
	writeFakeCodex(t, dir, "Options:\n      --oss\n          Use a local provider")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	run = model.Run{AgentKind: "codex"}
	if got, _ = o.launchArgs(context.Background(), model.Task{AgentKind: "codex"}, &run); slices.Contains(got, "--no-daemon") {
		t.Fatalf("codex without --no-daemon = %q", got)
	}

	// No codex on PATH: no probe, no flag.
	t.Setenv("PATH", t.TempDir())
	o.codexHelp = func(context.Context, string) ([]byte, error) {
		t.Fatal("codex probed without a binary")
		return nil, nil
	}
	if got, _ = o.launchArgs(context.Background(), model.Task{AgentKind: "codex"}, &run); slices.Contains(got, "--no-daemon") {
		t.Fatalf("codex missing = %q", got)
	}
}
