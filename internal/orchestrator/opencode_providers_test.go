package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	heldMistralKey = "HeldMistralKey0123456789abcdefgh"
	// heldGeminiKey has the shape of a Gemini API key from Google AI Studio.
	heldGeminiKey = "AIzaHeldGeminiKey0123456789abcdefghijk"
)

// storeOpenCodeCredential makes home's OpenCode store a credential of its
// own for integration, as `opencode auth login` does in OpenCode 2.x.
func storeOpenCodeCredential(t *testing.T, home, integration string) {
	t.Helper()
	dir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS credential (id text PRIMARY KEY, integration_id text, label text NOT NULL,
			value text NOT NULL, connector_id text, method_id text, active integer,
			time_created integer NOT NULL, time_updated integer NOT NULL)`,
		`INSERT INTO credential VALUES ('cred_1', '` + integration + `', 'API key', '{"type":"key","key":"own"}', NULL, NULL, 0, 1, 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// Delta Agent holds a Mistral key for OpenCode as the account "mistral";
// OpenCode's own sign-in stays per runtime, and no other provider is taken.
func TestOpenCodeProviderLogins(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	c := *o.conf()
	c.Agents.Allowed = []string{"claude", "opencode"}
	o.cfg.Store(&c)

	list, err := o.ListAgentLogins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var own, mistral, google *model.AgentLogin
	for i := range list {
		switch {
		case list[i].Kind == "opencode" && list[i].Account == "":
			own = &list[i]
		case list[i].Kind == "opencode" && list[i].Account == "mistral":
			mistral = &list[i]
		case list[i].Kind == "opencode" && list[i].Account == "google":
			google = &list[i]
		}
	}
	if own == nil || len(own.Methods) != 0 || mistral == nil || mistral.Label != "Mistral" ||
		!slices.Equal(mistral.Methods, []string{model.LoginAPIKey}) || mistral.Method != "" ||
		mistral.Runtimes[0].Source != model.LoginSourceFiles || mistral.Runtimes[0].SignedIn {
		t.Fatalf("list = %+v", list)
	}
	if google == nil || google.Label != "Google Gemini" || !slices.Equal(google.Methods, []string{model.LoginAPIKey}) ||
		google.Method != "" || google.UsedBy != nil || google.Runtimes[0].SignedIn {
		t.Fatalf("google = %+v", google)
	}

	for _, in := range []AgentLoginInput{
		{Kind: "opencode", Method: model.LoginAPIKey, Value: heldMistralKey},
		{Kind: "opencode", Account: "openai", Method: model.LoginAPIKey, Value: heldMistralKey},
		{Kind: "opencode", Account: "mistral", Method: model.LoginOAuthToken, Value: heldMistralKey},
		{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: "sk-ant-api03-notmistral"},
	} {
		if _, err := o.SetAgentLogin(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("SetAgentLogin(%+v) = %v, want ErrInvalid", in, err)
		}
	}
	l, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: " " + heldMistralKey + "\n"})
	if err != nil || l.Account != "mistral" || l.Method != model.LoginAPIKey || !l.Runtimes[0].SignedIn ||
		l.Runtimes[0].Source != model.LoginSourcePlatform || l.Runtimes[0].Overridden {
		t.Fatalf("stored = %+v, %v", l, err)
	}
	r, err := st.GetAgentLogin(ctx, "opencode", "mistral")
	if err != nil || strings.Contains(r.Sealed, heldMistralKey) {
		t.Fatalf("record = %+v, %v; want it sealed", r, err)
	}
	if err := o.DeleteAgentLogin(ctx, "opencode", "mistral"); err != nil {
		t.Fatal(err)
	}

	// A Gemini API key is held the same way, as the account "google".
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "google", Method: model.LoginAPIKey, Value: "sk-proj-notgemini"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an OpenAI key as Google's = %v, want ErrInvalid", err)
	}
	g, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "google", Method: model.LoginAPIKey, Value: heldGeminiKey})
	if err != nil || g.Account != "google" || g.Label != "Google Gemini" || !g.Runtimes[0].SignedIn ||
		g.Runtimes[0].Source != model.LoginSourcePlatform {
		t.Fatalf("stored google = %+v, %v", g, err)
	}
	if r, err := st.GetAgentLogin(ctx, "opencode", "google"); err != nil || strings.Contains(r.Sealed, heldGeminiKey) {
		t.Fatalf("google record = %+v, %v; want it sealed", r, err)
	}
}

// OpenCode uses a credential it stores itself before the held key: the
// list says so for the runtime, and so does an unheld provider's row.
func TestOpenCodeProviderRuntimesSeeOwnCredential(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	storeOpenCodeCredential(t, home, "mistral")
	cfg := config.Defaults()
	rts := loginRuntimes(cfg, model.AgentLogin{Kind: "opencode", Account: "mistral"}, "", nil, false)
	if len(rts) != 1 || !rts[0].SignedIn || rts[0].Source != model.LoginSourceFiles || rts[0].Where != home {
		t.Fatalf("unheld runtimes = %+v", rts)
	}
	rts = loginRuntimes(cfg, model.AgentLogin{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey}, "", nil, false)
	if !rts[0].SignedIn || rts[0].Source != model.LoginSourcePlatform || !rts[0].Overridden || rts[0].Where != home {
		t.Fatalf("held runtimes = %+v", rts)
	}
}

// Every OpenCode run gets the held key in the provider's variable, through
// the workspace environment only; the timeline names the provider.
func TestStartOpenCodeWithHeldMistralKey(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	ctx := context.Background()
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: heldMistralKey}); err != nil {
		t.Fatal(err)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode",
		AgentModel: strp("mistral/mistral-large-latest"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	envs := fake.workspaceEnvs()
	if len(envs) != 1 || envs[0]["MISTRAL_API_KEY"] != heldMistralKey {
		t.Fatalf("workspace env = %v", envs)
	}
	if body := api.sessionBody(t); body["model"].(map[string]any)["providerID"] != "mistral" {
		t.Fatalf("session model = %v", body["model"])
	}
	assertNowhere(t, heldMistralKey, st, view.ID, fake, "")
	evs, _ := st.ListEvents(ctx, view.ID, 0)
	found := false
	for _, ev := range evs {
		if ev.Type != "run.starting" || ev.Payload["held_login"] != model.LoginAPIKey {
			continue
		}
		if ps, _ := ev.Payload["held_providers"].([]any); len(ps) == 1 && ps[0] == "mistral" {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not name the held provider: %+v", evs)
	}
}

// A task that chose a Mistral model does not start where OpenCode stores a
// Mistral credential of its own, which it would use instead; a task on
// another model starts with the key all the same.
func TestStartOpenCodeMistralRefusesOwnCredential(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, _, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	home, _ := os.UserHomeDir()
	storeOpenCodeCredential(t, home, "mistral")
	o.opencodeAPI = (&fakeOpenCodeAPI{}).run
	ctx := context.Background()
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: heldMistralKey}); err != nil {
		t.Fatal(err)
	}
	create := func(mdl string) string {
		view, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode", AgentModel: strp(mdl), Autostart: boolp(false),
		})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		return view.ID
	}
	id := create("mistral/mistral-large-latest")
	_, err := o.StartTask(ctx, id)
	if err == nil || !strings.Contains(err.Error(), "opencode auth logout mistral") {
		t.Fatalf("start = %v, want refused for OpenCode's own Mistral sign-in", err)
	}
	if len(fake.workspaceEnvs()) != 0 {
		t.Fatal("a workspace was created")
	}
	if _, err := o.StartTask(ctx, create("opencode-go/glm-5.3")); err != nil {
		t.Fatalf("StartTask (OpenCode Go): %v", err)
	}
	if envs := fake.workspaceEnvs(); len(envs) != 1 || envs[0]["MISTRAL_API_KEY"] != heldMistralKey {
		t.Fatalf("workspace env = %v", envs)
	}
}

// Every OpenCode run gets each key Delta Agent holds, Google's in the variable
// OpenCode's google provider reads, and a task on a Gemini model starts its
// session on that provider.
func TestStartOpenCodeWithHeldGeminiKey(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	api := &fakeOpenCodeAPI{}
	o.opencodeAPI = api.run
	ctx := context.Background()
	for account, key := range map[string]string{"mistral": heldMistralKey, "google": heldGeminiKey} {
		if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: account, Method: model.LoginAPIKey, Value: key}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode",
		AgentModel: strp("google/gemini-4-carbon"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	envs := fake.workspaceEnvs()
	if len(envs) != 1 || envs[0]["GOOGLE_GENERATIVE_AI_API_KEY"] != heldGeminiKey || envs[0]["MISTRAL_API_KEY"] != heldMistralKey {
		t.Fatalf("workspace env = %v", envs)
	}
	body := api.sessionBody(t)
	if m := body["model"].(map[string]any); m["providerID"] != "google" || m["id"] != "gemini-4-carbon" {
		t.Fatalf("session model = %v", body["model"])
	}
	assertNowhere(t, heldGeminiKey, st, view.ID, fake, "")
	evs, _ := st.ListEvents(ctx, view.ID, 0)
	found := false
	for _, ev := range evs {
		if ev.Type != "run.starting" {
			continue
		}
		ps, _ := ev.Payload["held_providers"].([]any)
		if len(ps) == 2 && ps[0] == "google" && ps[1] == "mistral" {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not name both held providers: %+v", evs)
	}
}

// Without a held Gemini key a task on a Gemini model runs on OpenCode's own
// Google sign-in in its runtime (an Ultra plan's, or a key OpenCode stores),
// and gets no Google variable. With one held, OpenCode's own sign-in would win,
// so the start is refused.
func TestStartOpenCodeGeminiOwnSignIn(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, _, fake := newPhase3Test(t, nil)
	t.Setenv("XDG_DATA_HOME", "")
	home, _ := os.UserHomeDir()
	storeOpenCodeCredential(t, home, "google")
	o.opencodeAPI = (&fakeOpenCodeAPI{}).run
	ctx := context.Background()
	create := func() string {
		view, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode",
			AgentModel: strp("google/gemini-3.8-flash"), Autostart: boolp(false),
		})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		return view.ID
	}
	if _, err := o.StartTask(ctx, create()); err != nil {
		t.Fatalf("StartTask on OpenCode's own sign-in: %v", err)
	}
	if envs := fake.workspaceEnvs(); len(envs) != 1 || envs[0]["GOOGLE_GENERATIVE_AI_API_KEY"] != "" {
		t.Fatalf("workspace env = %v", envs)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "google", Method: model.LoginAPIKey, Value: heldGeminiKey}); err != nil {
		t.Fatal(err)
	}
	_, err := o.StartTask(ctx, create())
	if err == nil || !strings.Contains(err.Error(), "opencode auth logout google") || !strings.Contains(err.Error(), "Google Gemini") {
		t.Fatalf("start = %v, want refused for OpenCode's own Google sign-in", err)
	}
	if len(fake.workspaceEnvs()) != 1 {
		t.Fatal("a second workspace was created")
	}
}

// A held key that cannot be opened fails every OpenCode start.
func TestStartOpenCodeFailsWhenHeldKeyCannotOpen(t *testing.T) {
	installFakeAgent(t, "opencode")
	o, st, fake := newPhase3Test(t, nil)
	o.opencodeAPI = (&fakeOpenCodeAPI{}).run
	ctx := context.Background()
	if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{
		Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Sealed: "v1:not-sealed-here",
	}); err != nil {
		t.Fatal(err)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "opencode", Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(ctx, view.ID); err == nil || !strings.Contains(err.Error(), "Mistral API key") {
		t.Fatalf("start = %v, want failed on the held key", err)
	}
	if len(fake.workspaceEnvs()) != 0 {
		t.Fatal("a workspace was created")
	}
}

// Mistral models are offered while Delta Agent holds the key, listed by a
// private OpenCode server since the background service is not signed in.
func TestOpenCodeModelsListHeldProvider(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	api := &fakeOpenCodeAPI{}
	var private [][]string
	o.opencodeAPI = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		if args[0] == "model.list" && slices.Contains(args, opencodeStandaloneFlag) {
			private = append(private, args)
			location, _ := json.Marshal(strings.TrimPrefix(args[len(args)-1], "location[directory]="))
			return []byte(`{"location":{"directory":` + string(location) + `},"data":[
				{"id":"mistral-large-latest","providerID":"mistral","name":"Mistral Large","enabled":true,"status":"active",
				 "variants":[{"id":"low"},{"id":"medium"},{"id":"high"}]},
				{"id":"glm-5.3","providerID":"opencode-go","name":"GLM-5.3","enabled":true,"variants":[]},
				{"id":"plain","providerID":"opencode-go","name":"Plain","enabled":true,"variants":[]}]}`), nil
		}
		return api.run(ctx, dir, args...)
	}
	ctx := context.Background()
	before, err := o.AgentModels(ctx, "opencode", "", "")
	if err != nil || before.Error != "" || len(private) != 0 {
		t.Fatalf("models without a key = %+v, %v; private calls %v", before, err, private)
	}
	for _, m := range before.Models {
		if strings.HasPrefix(m.ID, "mistral/") {
			t.Fatalf("Mistral listed without a key: %+v", before.Models)
		}
	}
	// Storing the key drops the cached list.
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: heldMistralKey}); err != nil {
		t.Fatal(err)
	}
	after, err := o.AgentModels(ctx, "opencode", "", "")
	if err != nil || after.Error != "" || len(private) != 1 {
		t.Fatalf("models with a key = %+v, %v; private calls %v", after, err, private)
	}
	var ids []string
	for _, m := range after.Models {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"mistral/mistral-large-latest", "opencode-go/glm-5.3", "opencode-go/plain"}) {
		t.Fatalf("models = %v", ids)
	}
}

func TestNormalizeOpenCodeProviderModel(t *testing.T) {
	if m, _, err := normalizeAgentModel("opencode", " mistral/mistral-large-latest ", ""); err != nil || m != "mistral/mistral-large-latest" {
		t.Fatalf("mistral model = %q, %v", m, err)
	}
	// OpenAI's models run on OpenCode's own ChatGPT sign-in.
	if m, _, err := normalizeAgentModel("opencode", "openai/gpt-6-luna", ""); err != nil || m != "openai/gpt-6-luna" {
		t.Fatalf("openai model = %q, %v", m, err)
	}
	// Google's models run on the held Gemini key or OpenCode's own sign-in.
	if m, _, err := normalizeAgentModel("opencode", "google/gemini-4-carbon", "high"); err != nil || m != "google/gemini-4-carbon" {
		t.Fatalf("google model = %q, %v", m, err)
	}
	_, _, err := normalizeAgentModel("opencode", "openrouter/openai/gpt-6", "")
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Mistral (mistral/<model>), Google Gemini (google/<model>), OpenAI (openai/<model>)") {
		t.Fatalf("other provider err = %v", err)
	}
	if _, _, err := normalizeAgentModel("opencode", "google-vertex/gemini-4-carbon", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("vertex model err = %v, want ErrInvalid", err)
	}
}
