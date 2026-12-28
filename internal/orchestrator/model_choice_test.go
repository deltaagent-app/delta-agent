package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
)

// claudeCatalog is a catalogue with these versions of Claude's lines, each
// "line version".
func claudeCatalog(t *testing.T, versions ...string) *modelcatalog.Catalog {
	t.Helper()
	var models []modelcatalog.Model
	for _, v := range versions {
		line, version, ok := strings.Cut(v, " ")
		if !ok {
			t.Fatalf("version %q", v)
		}
		models = append(models, modelcatalog.Claude(line, version))
	}
	return modelcatalog.New(models...)
}

// noManagedSettings keeps this machine's own Claude Code policy out of a test.
func noManagedSettings(t *testing.T, o *Orchestrator) string {
	t.Helper()
	o.claudeManagedDir = t.TempDir()
	return o.claudeManagedDir
}

func createModelTask(t *testing.T, o *Orchestrator, kind, mdl string, autostart bool) *model.TaskView {
	t.Helper()
	view, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: kind, AgentModel: strp(mdl), Autostart: boolp(autostart),
	})
	if err != nil {
		t.Fatalf("CreateTask %s %s: %v", kind, mdl, err)
	}
	if view.AgentModel != mdl {
		t.Fatalf("stored model = %q, want the choice %q", view.AgentModel, mdl)
	}
	return view
}

// argModel is the value after the CLI's model flag.
func argModel(args []string) string {
	for i, a := range args {
		if (a == "--model" || a == "-m") && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func payloadsOf(t *testing.T, st *store.Store, taskID, kind string) []map[string]any {
	t.Helper()
	list, err := st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range list {
		if e.Type == kind {
			out = append(out, e.Payload)
		}
	}
	return out
}

// A version added to the catalogue after a task was created is what its family
// choice starts, and changes nothing for a pinned id or an alias.
func TestFamilyChoiceStartsTheNewestVersion(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	noManagedSettings(t, o)
	ctx := context.Background()
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5", "sonnet 5.6")

	family := createModelTask(t, o, "claude", "claude-opus,newest", false)
	pin := createModelTask(t, o, "claude", "claude-opus-5-5", false)
	alias := createModelTask(t, o, "claude", "opus", false)
	unknown := createModelTask(t, o, "claude", "claude-opus-9-preview", false)

	o.modelCatalog = claudeCatalog(t, "opus 5.10", "opus 5.6", "opus 5.5", "sonnet 5.6", "sonnet 6")
	for i, tc := range []struct {
		task         *model.TaskView
		want, choice string
	}{
		{family, "claude-opus-5-10", "claude-opus,newest"},
		{pin, "claude-opus-5-5", ""},
		{alias, "opus", ""},
		{unknown, "claude-opus-9-preview", ""},
	} {
		view, err := o.StartTask(ctx, tc.task.ID)
		if err != nil {
			t.Fatalf("StartTask %s: %v", tc.task.AgentModel, err)
		}
		if got := argModel(fake.startArgs()[i]); got != tc.want {
			t.Errorf("%s started --model %q, want %q", tc.task.AgentModel, got, tc.want)
		}
		if view.AgentModel != tc.task.AgentModel {
			t.Errorf("the start changed the task's choice %q to %q", tc.task.AgentModel, view.AgentModel)
		}
		if view.Run.AgentModel != tc.want || view.Run.AgentModelChoice != tc.choice {
			t.Errorf("%s: run model %q from %q, want %q from %q", tc.task.AgentModel, view.Run.AgentModel, view.Run.AgentModelChoice, tc.want, tc.choice)
		}
		starting := payloadsOf(t, st, tc.task.ID, "run.starting")
		if len(starting) != 1 || starting[0]["model"] != tc.want {
			t.Errorf("%s: run.starting = %v, want model %s", tc.task.AgentModel, starting, tc.want)
		}
		created := payloadsOf(t, st, tc.task.ID, "task.created")
		if tc.choice == "" {
			if starting[0]["model_choice"] != nil || created[0]["model"] != tc.want || created[0]["model_choice"] != nil {
				t.Errorf("%s: events %v, %v", tc.task.AgentModel, created, starting)
			}
		} else if starting[0]["model_choice"] != tc.choice || created[0]["model"] != nil || created[0]["model_choice"] != tc.choice {
			t.Errorf("%s: events %v, %v", tc.task.AgentModel, created, starting)
		}
	}
}

// A queued task gets the version that is newest when the queue starts it.
func TestQueuedFamilyResolvesAtStart(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	noManagedSettings(t, o)
	o.modelCatalog = claudeCatalog(t, "opus 5.6")
	mustPause(t, o, PauseInput{Reason: "test", Source: "ui"})
	task := createModelTask(t, o, "claude", "claude-opus,newest", true)
	runs, err := st.ListRuns(context.Background(), task.ID)
	if err != nil || len(runs) != 0 {
		t.Fatalf("queued task's runs = %+v, %v", runs, err)
	}
	o.modelCatalog = claudeCatalog(t, "opus 5.7", "opus 5.6")
	mustResume(t, o, PauseInput{Source: "ui"})
	waitTaskStatus(t, st, task.ID, model.TaskReview)
	if args := fake.startArgs(); len(args) != 1 || argModel(args[0]) != "claude-opus-5-7" {
		t.Fatalf("queued start args = %q, want claude-opus-5-7", args)
	}
}

// A resumed session keeps the version it ran with; every new session
// resolves the family again.
func TestResumedRunKeepsItsVersion(t *testing.T) {
	for _, failResume := range []bool{false, true} {
		o, st, fake := newResumeTest(t, failResume)
		noManagedSettings(t, o)
		ctx := context.Background()
		o.modelCatalog = claudeCatalog(t, "opus 5.6")
		const id = "tsk_family"
		if err := st.CreateTask(ctx, model.Task{ID: id, Title: id, Prompt: "do", RepoPath: t.TempDir(), AgentKind: "claude",
			AgentModel: "claude-opus,newest", Status: model.TaskQueued}); err != nil {
			t.Fatal(err)
		}
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := o.StopTask(ctx, id); err != nil {
			t.Fatal(err)
		}
		o.modelCatalog = claudeCatalog(t, "opus 5.7", "opus 5.6")
		if _, err := o.RetryTask(ctx, id); err != nil {
			t.Fatal(err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
		args := fake.startArgs()
		if got := strings.Join(args[1], " "); got != "--resume sess_1 --model claude-opus-5-6" {
			t.Fatalf("resume args = %q, want the session's version", got)
		}
		wantRuns := []string{"claude-opus-5-6", "claude-opus-5-6"}
		if failResume {
			// The fallback is a new session.
			if got := argModel(args[2]); got != "claude-opus-5-7" {
				t.Fatalf("fallback started %q, want the newest version", got)
			}
			wantRuns = append(wantRuns, "claude-opus-5-7")
		} else {
			if _, err := o.StopTask(ctx, id); err != nil {
				t.Fatal(err)
			}
			if _, err := o.StartTask(ctx, id); err != nil {
				t.Fatal(err)
			}
			if args := fake.startArgs(); argModel(args[2]) != "claude-opus-5-7" {
				t.Fatalf("fresh start args = %q, want the newest version", args[2])
			}
			wantRuns = append(wantRuns, "claude-opus-5-7")
		}
		runs, err := st.ListRuns(ctx, id)
		if err != nil || len(runs) != len(wantRuns) {
			t.Fatalf("runs = %+v, %v", runs, err)
		}
		for i, want := range wantRuns {
			if runs[i].AgentModel != want || runs[i].AgentModelChoice != "claude-opus,newest" {
				t.Fatalf("run %d = %q from %q, want %q", i+1, runs[i].AgentModel, runs[i].AgentModelChoice, want)
			}
		}
	}
}

// A retry after the choice was changed does not keep the old session's
// version, and a run from before the columns existed resolves too.
func TestRunModelChoice(t *testing.T) {
	const opus = "claude-opus,newest"
	for _, tc := range []struct {
		name, task string
		from       *model.Run
		id, choice string
	}{
		{"pin", "claude-opus-5-5", &model.Run{AgentModel: "claude-opus-5-6", AgentModelChoice: opus}, "claude-opus-5-5", ""},
		{"alias", "opus", nil, "opus", ""},
		{"cli default", "", nil, "", ""},
		{"fresh", opus, nil, "", opus},
		{"resume", opus, &model.Run{AgentModel: "claude-opus-5-6", AgentModelChoice: opus}, "claude-opus-5-6", opus},
		{"other family before", opus, &model.Run{AgentModel: "claude-sonnet-5-6", AgentModelChoice: "claude-sonnet,newest"}, "", opus},
		{"pin before", opus, &model.Run{AgentModel: "claude-opus-5-5"}, "", opus},
	} {
		if id, choice := runModelChoice(model.Task{AgentModel: tc.task}, tc.from); id != tc.id || choice != tc.choice {
			t.Errorf("%s: %q, %q; want %q, %q", tc.name, id, choice, tc.id, tc.choice)
		}
	}
}

// An account whose settings do not allow the newest version starts the newest
// one they do, and one that allows none fails without starting anything.
func TestFamilyWithinTheAccountsModels(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	noManagedSettings(t, o)
	ctx := context.Background()
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5", "sonnet 5.6")
	work := addTestClaudeAccount(t, o, "Work")
	writeTestFile(t, filepath.Join(work.ConfigDir, "settings.json"), `{"availableModels":["claude-opus-5-5","sonnet"]}`)

	start := func(account, mdl string) (*model.TaskView, error) {
		t.Helper()
		view, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "claude",
			AgentAccount: strp(account), AgentModel: strp(mdl), Autostart: boolp(false)})
		if err != nil {
			t.Fatal(err)
		}
		_, err = o.StartTask(ctx, view.ID)
		got, gerr := o.GetTask(ctx, view.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		return got, err
	}
	if view, err := start(work.ID, "claude-opus,newest"); err != nil || view.Run.AgentModel != "claude-opus-5-5" {
		t.Fatalf("restricted account ran %+v, %v; want claude-opus-5-5", view.Run, err)
	}
	if view, err := start("default", "claude-opus,newest"); err != nil || view.Run.AgentModel != "claude-opus-5-6" {
		t.Fatalf("default account ran %+v, %v; want claude-opus-5-6", view.Run, err)
	}

	writeTestFile(t, filepath.Join(work.ConfigDir, "settings.json"), `{"availableModels":["sonnet"]}`)
	started := len(fake.startArgs())
	view, err := start(work.ID, "claude-opus,newest")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no version of Opus is available to claude on this server") {
		t.Fatalf("start without a version = %v", err)
	}
	if len(fake.startArgs()) != started {
		t.Fatal("an agent started without a version of the family")
	}
	if view.Status != model.TaskFailed || !strings.Contains(view.Error, "no version of Opus") ||
		view.Run.AgentModel != "" || view.Run.AgentModelChoice != "claude-opus,newest" {
		t.Fatalf("failed task = %s %q, run %+v", view.Status, view.Error, view.Run)
	}
	if got := payloadsOf(t, st, view.ID, "run.starting"); len(got) != 0 {
		t.Fatalf("run.starting = %v", got)
	}
}

func TestClaudeModelRules(t *testing.T) {
	all := []string{"claude-opus-5-6", "claude-opus-5-5", "claude-opus-5", "claude-sonnet-5-6"}
	catalog := claudeCatalog(t, "opus 5.6", "opus 5.5", "opus 5", "sonnet 5.6")
	for _, tc := range []struct {
		name  string
		rules claudeModelRules
		want  []string
	}{
		{"none", claudeModelRules{}, all},
		{"empty list", claudeModelRules{restricted: true}, nil},
		{"family", claudeModelRules{restricted: true, available: []string{" Opus "}}, all[:3]},
		{"family with context", claudeModelRules{restricted: true, available: []string{"opus[1m]"}}, all[:3]},
		{"prefix", claudeModelRules{restricted: true, available: []string{"claude-opus-5"}}, all[:3]},
		{"id", claudeModelRules{restricted: true, available: []string{"claude-opus-5-5"}}, all[1:2]},
		{"id turns the family off", claudeModelRules{restricted: true, available: []string{"opus", "claude-opus-5-5"}}, all[1:2]},
		{"another family's id does not", claudeModelRules{restricted: true, available: []string{"opus", "claude-sonnet-5-5"}}, all[:3]},
		{"exact", claudeModelRules{restricted: true, exact: true, available: []string{"claude-opus-5"}}, all[2:3]},
		{"default is no model", claudeModelRules{restricted: true, available: []string{"default", "best"}}, nil},
		{"denied family", claudeModelRules{denied: []string{"opus"}}, all[3:]},
		{"denied id", claudeModelRules{denied: []string{"claude-opus-5-6"}}, []string{all[1], all[2], all[3]}},
		{"denied dated id", claudeModelRules{denied: []string{"us.anthropic.claude-opus-5-6-20260901-v1:0"}}, []string{all[1], all[2], all[3]}},
		{"denied without minor", claudeModelRules{denied: []string{"claude-opus-5"}}, all[3:]},
		{"denied zero minor", claudeModelRules{denied: []string{"claude-opus-5-0"}}, []string{all[0], all[1], all[3]}},
		{"denied wins", claudeModelRules{restricted: true, available: []string{"opus"}, denied: []string{"claude-opus-5-6"}}, all[1:3]},
	} {
		var got []string
		for _, m := range catalog.Claude() {
			if tc.rules.allow(m) {
				got = append(got, m.ID)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: allowed %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The files the rules come from: managed settings alone when they hold a
// list, else the account's, the project's and its local list together.
func TestClaudeModelRulesFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	managed := noManagedSettings(t, o)
	account, dir := t.TempDir(), t.TempDir()
	p := modelPlace{h: o.localHost(), kind: "claude", claudeDir: account, dir: dir}
	check := func(what string, want claudeModelRules) {
		t.Helper()
		got := o.claudeModelRules(context.Background(), p)
		if got.restricted != want.restricted || got.exact != want.exact ||
			!slices.Equal(got.available, want.available) || !slices.Equal(got.denied, want.denied) {
			t.Fatalf("%s: rules = %+v, want %+v", what, got, want)
		}
	}
	check("no files", claudeModelRules{})
	writeTestFile(t, filepath.Join(account, "settings.json"), `{"availableModels":["opus"],"deniedModels":["sonnet"],"availableModelsMatch":"exact"}`)
	check("account; its managed-only keys are ignored", claudeModelRules{restricted: true, available: []string{"opus"}})
	writeTestFile(t, filepath.Join(dir, ".claude", "settings.json"), `{"availableModels":["sonnet"]}`)
	writeTestFile(t, filepath.Join(dir, ".claude", "settings.local.json"), `{"availableModels":["haiku"]}`)
	check("account and project", claudeModelRules{restricted: true, available: []string{"opus", "sonnet", "haiku"}})
	writeTestFile(t, filepath.Join(managed, "managed-settings.json"), `{"deniedModels":["fable"]}`)
	check("managed without a list", claudeModelRules{restricted: true, available: []string{"opus", "sonnet", "haiku"}, denied: []string{"fable"}})
	writeTestFile(t, filepath.Join(managed, "managed-settings.d", "20-b.json"), `{"availableModels":["claude-sonnet-5-5"]}`)
	writeTestFile(t, filepath.Join(managed, "managed-settings.d", "10-a.json"), `{"availableModels":["claude-opus-5-5"],"availableModelsMatch":"exact"}`)
	writeTestFile(t, filepath.Join(managed, "managed-settings.d", "note.txt"), `{"availableModels":["haiku"]}`)
	check("managed list", claudeModelRules{restricted: true, exact: true, available: []string{"claude-opus-5-5", "claude-sonnet-5-5"}, denied: []string{"fable"}})
	writeTestFile(t, filepath.Join(managed, "managed-settings.json"), `not json`)
	check("broken file", claudeModelRules{restricted: true, exact: true, available: []string{"claude-opus-5-5", "claude-sonnet-5-5"}})
}

const (
	testCodexCache = `{"models":[
		{"slug":"gpt-6-sol","display_name":"GPT-6 Sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
		{"slug":"gpt-6.2-sol","display_name":"GPT-6.2 Sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
		{"slug":"gpt-6.10-sol","display_name":"GPT-6.10 Sol","visibility":"hide","supported_reasoning_levels":[]},
		{"slug":"gpt-6.1-terra","display_name":"GPT-6.1 Terra","visibility":"list","supported_reasoning_levels":[]},
		{"slug":"codex-next","display_name":"Codex Next","visibility":"list","supported_reasoning_levels":[]}]}`
	testAgyModels = "gemini-4-neon-high\tGemini Neon (High)\nclaude-opus-5-5-high\tClaude Opus 5.5 (High)\nclaude-opus-5-5-low\tClaude Opus 5.5 (Low)\n"
	testGoModels  = `{"data":[
		{"id":"glm-5.3","name":"GLM-5.3","family":"glm","type":"chat","capabilities":{"tools":{"supported":true}}},
		{"id":"glm-5.4","name":"GLM-5.4","family":"glm","type":"chat","capabilities":{"tools":{"supported":true}}}]}`
)

// openCodeListWithFamilies answers model.list with families, and the rest as
// fakeOpenCodeAPI.
func openCodeListWithFamilies(api *fakeOpenCodeAPI) func(context.Context, string, ...string) ([]byte, error) {
	return func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		raw, err := api.run(ctx, dir, args...)
		if err != nil || args[0] != "model.list" {
			return raw, err
		}
		var list map[string]any
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		row := func(id, name, family, status string) map[string]any {
			return map[string]any{"id": id, "providerID": "opencode-go", "name": name, "family": family, "enabled": true,
				"status": status, "variants": []map[string]any{{"id": "high"}}}
		}
		list["data"] = []any{
			row("glm-5.3", "GLM-5.3", "glm", "active"),
			row("glm-5.4", "GLM-5.4", "glm", "active"),
			row("glm-5.5", "GLM-5.5", "glm", "beta"),
			row("mystery-9", "Mystery", "", "active"),
		}
		return json.Marshal(list)
	}
}

// Each agent kind's family starts the newest version its own source offers,
// and nothing of the stored form reaches its command line, its environment or
// its session.
func TestFamilyPerAgentKind(t *testing.T) {
	for _, tc := range []struct {
		name, kind, choice, want string
		arg                      string // the model as the CLI gets it, when it takes one
	}{
		{"claude", "claude", "claude-sonnet,newest", "claude-sonnet-5-6", "claude-sonnet-5-6"},
		{"claude on a provider", "claude", "opencode-go/glm,newest", "opencode-go/glm-5.4", "glm-5.4"},
		{"codex", "codex", "gpt-sol,newest", "gpt-6.2-sol", "gpt-6.2-sol"},
		{"codex on a provider", "codex", "opencode-go/glm,newest", "opencode-go/glm-5.4", "glm-5.4"},
		{"opencode", "opencode", "opencode-go/glm,newest", "opencode-go/glm-5.4", ""},
		{"agy", "agy", "claude-opus,newest", "claude-opus-5-5", "claude-opus-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"codex", "opencode", "agy"} {
				installFakeAgent(t, kind)
			}
			o, _, fake := newPhase3Test(t, func(c *config.Config) { c.Agents.Allowed = append(c.Agents.Allowed, "agy") })
			noManagedSettings(t, o)
			ctx := context.Background()
			codexDir := t.TempDir()
			t.Setenv("CODEX_HOME", codexDir)
			writeTestFile(t, filepath.Join(codexDir, "models_cache.json"), testCodexCache)
			api := &fakeOpenCodeAPI{}
			o.opencodeAPI = openCodeListWithFamilies(api)
			o.agyModelsCommand = func(context.Context) ([]byte, error) { return []byte(testAgyModels), nil }
			o.providerCatalog = func(context.Context, string) ([]byte, error) { return []byte(testGoModels), nil }
			if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "opencode-go", Method: model.LoginAPIKey, Value: heldGoKey}); err != nil {
				t.Fatal(err)
			}

			task := createModelTask(t, o, tc.kind, tc.choice, false)
			view, err := o.StartTask(ctx, task.ID)
			if err != nil {
				t.Fatalf("StartTask: %v", err)
			}
			if view.Run.AgentModel != tc.want || view.Run.AgentModelChoice != tc.choice {
				t.Fatalf("run model = %q from %q, want %q", view.Run.AgentModel, view.Run.AgentModelChoice, tc.want)
			}
			args := fake.startArgs()
			if len(args) != 1 || argModel(args[0]) != tc.arg {
				t.Fatalf("start args = %q, want model %q", args, tc.arg)
			}
			seen := strings.Join(args[0], "\n")
			for _, env := range fake.workspaceEnvs() {
				for k, v := range env {
					seen += "\n" + k + "=" + v
				}
			}
			if tc.kind == "opencode" {
				body := api.sessionBody(t)
				if ref, _ := body["model"].(map[string]any); ref["id"] != "glm-5.4" || ref["providerID"] != "opencode-go" {
					t.Fatalf("session model = %v", body["model"])
				}
				raw, _ := json.Marshal(body)
				seen += "\n" + string(raw)
			}
			if strings.Contains(seen, ",newest") {
				t.Fatalf("the unresolved family reached the agent:\n%s", seen)
			}
		})
	}
}

// Every place that hands a model to a CLI refuses a family, for each kind, so
// a caller that forgot to resolve it fails instead of starting.
func TestUnresolvedFamilyIsRefusedAtLaunch(t *testing.T) {
	for _, kind := range []string{"codex", "opencode", "agy", "aider"} {
		installFakeAgent(t, kind)
	}
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Allowed = append(c.Agents.Allowed, "agy", "aider")
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "aider")}
	})
	ctx := context.Background()
	called := false
	o.opencodeAPI = func(context.Context, string, ...string) ([]byte, error) {
		called = true
		return nil, errors.New("not expected")
	}
	for kind, mdl := range map[string]string{
		"claude": "claude-opus,newest", "codex": "gpt-sol,newest", "agy": "claude-opus,newest",
		"opencode": "opencode-go/glm,newest", "aider": "claude-opus,newest",
	} {
		task := model.Task{ID: "tsk_x", AgentKind: kind, AgentModel: mdl, RepoPath: t.TempDir()}
		run := model.Run{ID: "run_x", AgentKind: kind}
		if args, err := o.launchArgs(ctx, task, &run); err == nil || !strings.Contains(err.Error(), "was not resolved") {
			t.Errorf("%s launch args = %q, %v", kind, args, err)
		}
	}
	if _, err := o.createOpenCodeSession(ctx, o.localHost(), t.TempDir(), "opencode-go/glm,newest", ""); err == nil || called {
		t.Errorf("OpenCode session with a family: %v, called %v", err, called)
	}
	if _, err := o.runProviderLogin(ctx, "claude", openCodeGo, "glm,newest"); err == nil || !strings.Contains(err.Error(), "was not resolved") {
		t.Errorf("provider sign-in with a family: %v", err)
	}
	if ref, ok := o.opencodeRunModel(ctx, o.localHost(), false, model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm,newest"}, model.Run{}); ok {
		t.Errorf("OpenCode window for a family: %+v", ref)
	}
}

func TestNormalizeFamilyChoice(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) {
		c.Agents.Allowed = append(c.Agents.Allowed, "agy", "aider")
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "aider")}
	})
	for _, tc := range []struct {
		kind, mdl, effort string
		ok                bool
	}{
		{"claude", "claude-opus,newest", "high", true},
		{"claude", "opencode-go/glm,newest", "", true},
		{"codex", "gpt-sol,newest", "xhigh", true},
		{"agy", "claude-opus,newest", "", true},
		{"opencode", "opencode-go/glm,newest", "high", true},
		{"claude", "claude-opus,newest", "ultra", false},
		{"claude", "claude-opus,latest", "", false},
		{"claude", ",newest", "", false},
		{"claude", "claude-opus-5.6,newest", "", false},
		{"claude", "nowhere/glm,newest", "", false},
		{"agy", "opencode-go/glm,newest", "", false},
		{"opencode", "glm,newest", "", false},
		{"opencode", "nowhere/glm,newest", "", false},
		{"aider", "claude-opus,newest", "", false},
	} {
		mdl, _, err := o.normalizeAgentModelFor(tc.kind, " "+tc.mdl+" ", tc.effort)
		if tc.ok && (err != nil || mdl != tc.mdl) {
			t.Errorf("%s %s = %q, %v", tc.kind, tc.mdl, mdl, err)
		}
		if !tc.ok && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s %s %s = %q, %v; want ErrInvalid", tc.kind, tc.mdl, tc.effort, mdl, err)
		}
	}
}

// ResolveModel is the one call for a caller outside a task's start.
func TestResolveModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	codexDir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	o, _ := newTestOrchestrator(t)
	noManagedSettings(t, o)
	ctx := context.Background()
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5")

	got, err := o.ResolveModel(ctx, ModelRequest{Kind: "claude", Model: "claude-opus,newest", Effort: "high"})
	if err != nil || got.ID != "claude-opus-5-6" || got.Choice != "claude-opus,newest" || got.Family != "claude-opus" ||
		got.Version != "5.6" || got.Label != "Opus 5.6" {
		t.Fatalf("resolved = %+v, %v", got, err)
	}
	for _, mdl := range []string{"", "opus", "opus[1m]", "claude-opus-4-1", "something-unknown"} {
		if got, err := o.ResolveModel(ctx, ModelRequest{Kind: "claude", Model: mdl}); err != nil || got.ID != mdl || got.Choice != "" {
			t.Errorf("%q resolved to %+v, %v; want it as it is", mdl, got, err)
		}
	}

	// Codex has not cached its list: the reason is in the message.
	if _, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", Model: "gpt-sol,newest"}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "no version of GPT Sol is available to codex on this server (") {
		t.Fatalf("codex without a list: %v", err)
	}
	// Its list is read again on every resolve, not from the menu's cache.
	writeTestFile(t, filepath.Join(codexDir, "models_cache.json"), testCodexCache)
	if _, err := o.AgentModels(ctx, "codex", "", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", Model: "gpt-sol,newest", Effort: "high"}); err != nil ||
		got.ID != "gpt-6.2-sol" || !slices.Equal(got.Efforts, []string{"low", "high"}) {
		t.Fatalf("codex sol = %+v, %v", got, err)
	}
	writeTestFile(t, filepath.Join(codexDir, "models_cache.json"), strings.ReplaceAll(testCodexCache, "gpt-6.2-sol", "gpt-6.3-sol"))
	if got, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", Model: "gpt-sol,newest"}); err != nil || got.ID != "gpt-6.3-sol" {
		t.Fatalf("codex sol after an update = %+v, %v", got, err)
	}
	// An effort the version does not take.
	if _, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", Model: "gpt-sol,newest", Effort: "xhigh"}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), `gpt-6.3-sol, the newest version of GPT Sol, does not take effort "xhigh": choose one of low, high`) {
		t.Fatalf("effort the version lacks: %v", err)
	}
	// Another family that is there is never used instead.
	if _, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", Model: "gpt-luna,newest"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("family without a version: %v", err)
	}
}

// The menu a picker shows: families in the models' order, with the version
// each means, and models of unknown family by id only.
func TestAgentModelsListFamilies(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	codexDir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	writeTestFile(t, filepath.Join(codexDir, "models_cache.json"), testCodexCache)
	o, _ := newTestOrchestrator(t)
	noManagedSettings(t, o)
	ctx := context.Background()
	o.modelCatalog = claudeCatalog(t, "opus 5.5", "sonnet 5.6", "opus 5.6")
	got, err := o.AgentModels(ctx, "claude", "", "")
	if err != nil || !slices.Equal(got.Families, []AgentModelFamily{
		{Choice: "claude-opus,newest", Label: "Opus", Model: "claude-opus-5-6", Version: "5.6"},
		{Choice: "claude-sonnet,newest", Label: "Sonnet", Model: "claude-sonnet-5-6", Version: "5.6"},
	}) {
		t.Fatalf("claude families = %+v, %v", got, err)
	}
	got, err = o.AgentModels(ctx, "codex", "", "")
	if err != nil || !slices.Equal(got.Families, []AgentModelFamily{
		{Choice: "gpt-sol,newest", Label: "GPT Sol", Model: "gpt-6.2-sol", Version: "6.2"},
		{Choice: "gpt-terra,newest", Label: "GPT Terra", Model: "gpt-6.1-terra", Version: "6.1"},
	}) {
		t.Fatalf("codex families = %+v, %v", got, err)
	}
	if i := slices.IndexFunc(got.Models, func(m AgentModelOption) bool { return m.ID == "codex-next" }); i < 0 || got.Models[i].Family != "" {
		t.Fatalf("model of unknown family = %+v", got.Models)
	}
}

// Agents with their own Codex home that has no list yet see the operator's
// models by id, but no family: it may be another account's list.
func TestCodexOperatorListGivesNoFamily(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	o, _ := newTestOrchestrator(t)
	agentHome := t.TempDir()
	setConfig(o, func(c *config.Config) { c.Container.Enabled, c.Container.Home = true, agentHome })
	writeTestFile(t, filepath.Join(home, ".codex", "models_cache.json"), testCodexCache)
	got := o.codexModelsOn(context.Background(), o.localHost())
	if len(got.Models) != 4 || len(modelFamilies(got.Models)) != 0 {
		t.Fatalf("operator's list = %+v", got)
	}
	writeTestFile(t, filepath.Join(agentHome, ".codex", "models_cache.json"), testCodexCache)
	if got := o.codexModelsOn(context.Background(), o.localHost()); len(modelFamilies(got.Models)) != 2 {
		t.Fatalf("the agents' own list = %+v", got)
	}
}

// A subtask may name a family or an id, and inherits its parent's choice as
// the choice it is.
func TestSubtaskFamilies(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	noManagedSettings(t, o)
	parent := startedTask(t, o, CreateTaskInput{Title: "Lead", Prompt: "lead the work", ProjectID: project.ID, AgentKind: "claude",
		AgentModel: strp("claude-opus,newest")})
	o.captureSubtasks(context.Background(), parent.ID, "run_"+parent.ID,
		subtaskBlock("agent: claude\nkey: family\nmodel: claude-sonnet,newest", "Review the export endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: pin\nmodel: claude-sonnet-5-5", "Review the import endpoint diff.")+"\n"+
			subtaskBlock("agent: claude\nkey: own", "Review the delete endpoint diff."))
	list, err := o.st.ListSubtasks(context.Background(), parent.ID)
	if err != nil || len(list) != 3 {
		t.Fatalf("subtasks = %+v, %v", list, err)
	}
	for i, want := range []string{"claude-sonnet,newest", "claude-sonnet-5-5", "claude-opus,newest"} {
		if list[i].AgentModel != want {
			t.Errorf("subtask %d model = %q, want %q", i, list[i].AgentModel, want)
		}
	}
	conversation := runMessages(t, o, "run_"+parent.ID)
	if !strings.Contains(conversation, "Sonnet (newest)") || strings.Contains(conversation, ",newest") {
		t.Errorf("status line:\n%s", conversation)
	}
	events := payloadsOf(t, o.st, parent.ID, "subtask.created")
	if len(events) != 3 || events[0]["model_choice"] != "claude-sonnet,newest" || events[0]["model"] != nil || events[1]["model"] != "claude-sonnet-5-5" {
		t.Errorf("subtask.created = %v", events)
	}
}

// The task shows the family as its choice; its usage, and the agent it was
// switched from, name the version that ran.
func TestFamilyUsageAndSwitchNameTheVersion(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	noManagedSettings(t, o)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex")
	codexDir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	writeTestFile(t, filepath.Join(codexDir, "models_cache.json"), testCodexCache)
	o.modelCatalog = claudeCatalog(t, "opus 5.6")
	const id = "tsk_family_switch"
	createSwitchRow(t, st, id, func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AgentKind = "claude"
		task.AgentModel = "claude-opus,newest"
	})
	view, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	if err := st.SetRunUsage(ctx, view.Run.ID, model.Usage{Input: 40, Output: 10, CostUSD: 0.5, Model: "claude-opus-5-6"}); err != nil {
		t.Fatal(err)
	}
	view, err = o.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if view.AgentModel != "claude-opus,newest" || view.Run.AgentModel != "claude-opus-5-6" || view.Run.Usage.Model != "claude-opus-5-6" {
		t.Fatalf("task = %q, run = %q, usage = %q", view.AgentModel, view.Run.AgentModel, view.Run.Usage.Model)
	}
	if raw, _ := json.Marshal(view.Usage); !strings.Contains(string(raw), "claude-opus-5-6") || strings.Contains(string(raw), "newest") {
		t.Fatalf("task usage = %s", raw)
	}

	if !o.markUsageLimited(ctx, id, "screen", "You've hit your limit") {
		t.Fatal("could not mark the task usage limited")
	}
	view, err = o.SwitchTask(ctx, id, SwitchTaskInput{AgentKind: "codex", AgentModel: "gpt-sol,newest"})
	if err != nil {
		t.Fatal(err)
	}
	if view.Run.AgentModel != "gpt-6.2-sol" || view.Run.AgentModelChoice != "gpt-sol,newest" {
		t.Fatalf("switched run = %q from %q", view.Run.AgentModel, view.Run.AgentModelChoice)
	}
	got := payloadsOf(t, st, id, "task.switched")
	if len(got) != 1 {
		t.Fatalf("task.switched = %v", got)
	}
	for key, want := range map[string]any{
		"from_model": "claude-opus-5-6", "from_model_choice": "claude-opus,newest",
		"to_model": "", "to_model_choice": "gpt-sol,newest",
		"from": "Claude Code (Default) · claude-opus-5-6", "to": "Codex · GPT Sol (newest)",
	} {
		if got[0][key] != want {
			t.Errorf("task.switched[%s] = %v, want %v", key, got[0][key], want)
		}
	}
}
