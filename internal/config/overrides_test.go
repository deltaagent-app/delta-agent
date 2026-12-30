package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func overrideBase(t *testing.T) Config {
	t.Helper()
	c := Defaults()
	c.Storage.DataDir = t.TempDir()
	c.Notifications.WebhookURL = "https://hooks.slack.com/services/T0/B0/secret"
	c.Notifications.Webhooks = []WebhookDestination{
		{Name: "ops", URL: "https://ops.example.com/hook/secret", Format: "generic", Events: []string{"failed"}},
		{Name: "pager", URL: "https://pager.example.com/p/secret", Format: "generic"},
	}
	out, err := finalize(c)
	if err != nil {
		t.Fatalf("finalize base: %v", err)
	}
	return out
}

func intp(v int) *int    { return &v }
func boolp(v bool) *bool { return &v }

func TestOverridesTakePrecedenceOverFile(t *testing.T) {
	base := overrideBase(t)
	ov := Overrides{
		MaxConcurrent: intp(8),
		MaxPerRepo:    intp(3),
		Worktrees:     boolp(false),
		Notifications: boolp(false),
		RetentionDays: intp(30),
	}
	got, err := ov.Apply(base)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got.Queue.MaxConcurrent != 8 || got.Queue.MaxPerRepo != 3 || got.Git.Worktrees ||
		got.UI.Notifications || got.Storage.RetentionDays != 30 {
		t.Fatalf("applied = queue %+v git %+v ui %+v storage %+v", got.Queue, got.Git, got.UI, got.Storage)
	}
	// File-only settings and the base itself are untouched.
	if !reflect.DeepEqual(got.Server, base.Server) || got.Herdr != base.Herdr || got.Storage.DataDir != base.Storage.DataDir {
		t.Fatal("Apply changed a restart-only setting")
	}
	if base.Queue.MaxConcurrent != 4 || !base.Git.Worktrees || !base.UI.Notifications {
		t.Fatalf("Apply mutated the base: %+v", base.Queue)
	}

	// No overrides: the file values.
	plain, err := Overrides{}.Apply(base)
	if err != nil || !reflect.DeepEqual(plain.Queue, base.Queue) ||
		len(plain.Notifications.WebhookDestinations()) != 3 {
		t.Fatalf("empty Apply = %+v %v", plain.Queue, err)
	}
}

func TestOverridesValidateLikeTheFile(t *testing.T) {
	base := overrideBase(t)
	cases := []struct {
		name string
		ov   Overrides
		want string
	}{
		{"zero concurrency", Overrides{MaxConcurrent: intp(0)}, "queue.max_concurrent must be >= 1"},
		{"negative per repo", Overrides{MaxPerRepo: intp(-1)}, "queue.max_per_repo must be >= 1"},
		{"negative retention", Overrides{RetentionDays: intp(-2)}, "storage.retention_days must be >= 0"},
		{"bad scheme", Overrides{Webhooks: map[string]WebhookOverride{
			"new": {URL: "ftp://files.example.com/drop/secret-token"},
		}}, "must use http or https"},
		{"bad format", Overrides{Webhooks: map[string]WebhookOverride{
			"ops": {URL: "https://ops.example.com/x", Format: "xml"},
		}}, `"xml" must be one of slack, generic, discord, teams, ntfy, email`},
		{"bad event", Overrides{Webhooks: map[string]WebhookOverride{
			"ops": {URL: "https://ops.example.com/x", Events: []string{"started"}},
		}}, `unknown event "started"`},
		{"bad name", Overrides{Webhooks: map[string]WebhookOverride{
			"Ops Team": {URL: "https://ops.example.com/x"},
		}}, "must be a lower-case slug"},
		{"no url", Overrides{Webhooks: map[string]WebhookOverride{
			"new": {Format: "slack"},
		}}, "url is required"},
		{"legacy without url", Overrides{Webhooks: map[string]WebhookOverride{
			LegacyWebhookName: {Format: "slack"},
		}}, "url is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.ov.Apply(base)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Apply error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error echoes the URL: %v", err)
			}
		})
	}
}

func TestWebhookOverridesReplaceHideAndAdd(t *testing.T) {
	base := overrideBase(t)
	ov := Overrides{Webhooks: map[string]WebhookOverride{
		LegacyWebhookName: {URL: "https://hooks.slack.com/services/T0/B0/rotated", Format: "slack", Events: []string{"review"}},
		"ops":             {Removed: true},
		"audit":           {URL: "https://audit.example.com/in", Format: "generic", Events: []string{"done", "DONE"}},
		"gone":            {Removed: true}, // hides nothing: the file has no "gone"
	}}
	got, err := ov.Apply(base)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	dests := got.Notifications.WebhookDestinations()
	names := make([]string, 0, len(dests))
	for _, d := range dests {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "default,pager,audit" {
		t.Fatalf("destinations = %v", names)
	}
	if !dests[0].Legacy || dests[0].URL != "https://hooks.slack.com/services/T0/B0/rotated" ||
		strings.Join(dests[0].Events, ",") != "review" {
		t.Fatalf("legacy = %+v", dests[0])
	}
	if dests[2].Legacy || dests[2].Format != "generic" || strings.Join(dests[2].Events, ",") != "done" {
		t.Fatalf("added = %+v", dests[2])
	}
	// Removing the legacy destination clears webhook_url.
	got, err = Overrides{Webhooks: map[string]WebhookOverride{LegacyWebhookName: {Removed: true}}}.Apply(base)
	if err != nil || got.Notifications.WebhookEnabled() || len(got.Notifications.WebhookDestinations()) != 2 {
		t.Fatalf("legacy removed = %+v %v", got.Notifications.WebhookDestinations(), err)
	}
	if base.Notifications.WebhookURL == "" || len(base.Notifications.Webhooks) != 2 {
		t.Fatal("Apply mutated the base destinations")
	}
	// Without a file webhook_url, "default" is an ordinary added destination.
	bare := base.Clone()
	bare.Notifications.WebhookURL = ""
	got, err = Overrides{Webhooks: map[string]WebhookOverride{
		LegacyWebhookName: {URL: "https://example.com/d"},
	}}.Apply(bare)
	if err != nil {
		t.Fatalf("added default: %v", err)
	}
	if d, ok := got.Notifications.WebhookDestination(LegacyWebhookName); !ok || d.Legacy || d.Format != "slack" {
		t.Fatalf("added default = %+v %v", d, ok)
	}
}

func TestRuntimeBackendOverride(t *testing.T) {
	base := overrideBase(t)
	base.Runtime.Backend = BackendHerdr
	direct := BackendDirect
	got, err := Overrides{RuntimeBackend: &direct}.Apply(base)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !got.Runtime.Direct() || got.Runtime.Backend != BackendDirect {
		t.Fatalf("backend = %q, want direct", got.Runtime.Backend)
	}
	if base.Runtime.Direct() {
		t.Fatal("Apply mutated the base backend")
	}
	bad := "inproc"
	if _, err := (Overrides{RuntimeBackend: &bad}).Apply(base); err == nil ||
		!strings.Contains(err.Error(), "runtime.backend") {
		t.Fatalf("invalid backend error = %v", err)
	}
}

func TestOverridesEncodeDecodeRoundTrip(t *testing.T) {
	backend := BackendDirect
	ov := Overrides{
		MaxConcurrent:  intp(6),
		Worktrees:      boolp(false),
		RetentionDays:  intp(0),
		RuntimeBackend: &backend,
		Webhooks: map[string]WebhookOverride{
			"ops": {URL: "https://ops.example.com/x", Format: "generic", Events: []string{"failed"}},
			"old": {Removed: true},
		},
	}
	keys := ov.Keys()
	want := []string{KeyQueueMaxConcurrent, KeyGitWorktrees, KeyRetentionDays, KeyRuntimeBackend,
		WebhookSettingKey("old"), WebhookSettingKey("ops")}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("Keys = %v, want %v", keys, want)
	}
	var back Overrides
	for _, key := range keys {
		raw, err := ov.Encode(key)
		if err != nil {
			t.Fatalf("Encode %s: %v", key, err)
		}
		if err := back.Decode(key, raw); err != nil {
			t.Fatalf("Decode %s: %v", key, err)
		}
	}
	if !reflect.DeepEqual(back, ov) {
		t.Fatalf("round trip = %+v, want %+v", back, ov)
	}
	if err := back.Decode("server.addr", []byte(`"x"`)); !errors.Is(err, ErrUnknownSetting) {
		t.Fatalf("Decode server.addr = %v, want ErrUnknownSetting", err)
	}
	if err := back.Decode(KeyQueueMaxPerRepo, []byte(`"many"`)); err == nil {
		t.Fatal("a string queue limit was decoded")
	}
	clone := ov.Clone()
	*clone.MaxConcurrent = 9
	clone.Webhooks["ops"] = WebhookOverride{Removed: true}
	if *ov.MaxConcurrent != 6 || ov.Webhooks["ops"].Removed {
		t.Fatal("Clone shares state with the original")
	}
	if err := clone.Clear(KeyWebhooks); err != nil || len(clone.Webhooks) != 0 || clone.Has(WebhookSettingKey("old")) {
		t.Fatalf("Clear webhooks = %v %+v", err, clone.Webhooks)
	}
}

func TestAgentsAllowedOverrideReplacesTheFileList(t *testing.T) {
	base := overrideBase(t)
	base.Agents.Allowed = []string{"claude", "aider"}
	base.Agents.Custom = []CustomAgent{{Kind: "goose", Binary: "goose", Transcripts: "terminal"}}

	kinds := []string{"codex", " claude "}
	got, err := Overrides{AgentsAllowed: &kinds}.Apply(base)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !reflect.DeepEqual(got.Agents.Allowed, []string{"codex", "claude"}) {
		t.Fatalf("allowed = %v", got.Agents.Allowed)
	}
	if !reflect.DeepEqual(got.AgentKinds(), []string{"codex", "claude", "goose"}) {
		t.Fatalf("kinds = %v; custom agents stay configured", got.AgentKinds())
	}
	if !reflect.DeepEqual(base.Agents.Allowed, []string{"claude", "aider"}) {
		t.Fatalf("Apply mutated the base: %v", base.Agents.Allowed)
	}

	// An empty list is an override too: no platform at all.
	empty := []string{}
	got, err = Overrides{AgentsAllowed: &empty}.Apply(base)
	if err != nil || len(got.Agents.Allowed) != 0 || got.AllowedAgent("claude") {
		t.Fatalf("empty override = %v %v", got.Agents.Allowed, err)
	}

	// A kind config.toml lists without a descriptor may come back.
	aider := []string{"aider"}
	if got, err = (Overrides{AgentsAllowed: &aider}).Apply(base); err != nil || !got.AllowedAgent("aider") {
		t.Fatalf("file-listed kind = %v %v", got.Agents.Allowed, err)
	}

	for name, bad := range map[string][]string{
		"unknown":   {"cursor"},
		"repeated":  {"claude", "claude"},
		"empty":     {""},
		"custom":    {"goose"},
		"untrimmed": {"codex", " codex"},
	} {
		list := bad
		if _, err := (Overrides{AgentsAllowed: &list}).Apply(base); err == nil ||
			!strings.Contains(err.Error(), KeyAgentsAllowed) {
			t.Errorf("%s: Apply(%q) = %v, want an agents.allowed error", name, bad, err)
		}
	}
}

func TestAgentsAllowedOverrideRoundTrip(t *testing.T) {
	empty := []string{}
	kinds := []string{"codex"}
	ov := Overrides{MaxPerRepo: intp(3), AgentsAllowed: &kinds,
		Webhooks: map[string]WebhookOverride{"ops": {Removed: true}}}
	want := []string{KeyQueueMaxPerRepo, KeyAgentsAllowed, WebhookSettingKey("ops")}
	if keys := ov.Keys(); !reflect.DeepEqual(keys, want) {
		t.Fatalf("Keys = %v, want %v", keys, want)
	}
	for _, list := range [][]string{kinds, empty} {
		in := Overrides{AgentsAllowed: &list}
		raw, err := in.Encode(KeyAgentsAllowed)
		if err != nil {
			t.Fatal(err)
		}
		var back Overrides
		if err := back.Decode(KeyAgentsAllowed, raw); err != nil {
			t.Fatal(err)
		}
		if back.AgentsAllowed == nil || !reflect.DeepEqual(*back.AgentsAllowed, list) {
			t.Fatalf("round trip of %v (%s) = %v", list, raw, back.AgentsAllowed)
		}
	}
	var null Overrides
	if err := null.Decode(KeyAgentsAllowed, []byte("null")); err != nil || null.AgentsAllowed == nil ||
		len(*null.AgentsAllowed) != 0 {
		t.Fatalf("null decodes to %v %v, want an empty list", null.AgentsAllowed, err)
	}

	clone := ov.Clone()
	(*clone.AgentsAllowed)[0] = "opencode"
	if (*ov.AgentsAllowed)[0] != "codex" {
		t.Fatal("Clone shares the agent list")
	}
	if err := clone.Clear(KeyAgentsAllowed); err != nil || clone.Has(KeyAgentsAllowed) {
		t.Fatalf("Clear = %v", err)
	}
	if !SameAgentKinds([]string{"codex", "claude"}, []string{"claude", " codex"}) ||
		SameAgentKinds([]string{"claude"}, []string{"claude", "codex"}) {
		t.Fatal("SameAgentKinds compares sets")
	}
}

func TestOtherModelsOverride(t *testing.T) {
	base := overrideBase(t)
	if len(base.Agents.OtherModels) != 0 {
		t.Fatalf("default = %v, want every switch off", base.Agents.OtherModels)
	}
	base.Agents.Allowed = []string{"claude"}
	kinds := []string{" codex", "claude", "codex"}
	got, err := Overrides{AgentsOtherModels: &kinds}.Apply(base)
	if err != nil || !reflect.DeepEqual(got.Agents.OtherModels, []string{"claude", "codex"}) {
		t.Fatalf("Apply = %v, %v", got.Agents.OtherModels, err)
	}
	// The switch of an app that may not run offers nothing.
	if !got.OffersOtherModels("claude") || got.OffersOtherModels("codex") || got.OffersOtherModels("opencode") {
		t.Fatalf("offers with allowed %v = %v", got.Agents.Allowed, got.Agents.OtherModels)
	}
	bad := []string{"opencode"}
	if _, err := (Overrides{AgentsOtherModels: &bad}).Apply(base); err == nil || !strings.Contains(err.Error(), KeyAgentsOtherModels) {
		t.Fatalf("opencode = %v, want an agents.other_models error", err)
	}

	ov := Overrides{AgentsOtherModels: &kinds}
	raw, err := ov.Encode(KeyAgentsOtherModels)
	if err != nil {
		t.Fatal(err)
	}
	var back Overrides
	if err := back.Decode(KeyAgentsOtherModels, raw); err != nil || !reflect.DeepEqual(back.AgentsOtherModels, &kinds) {
		t.Fatalf("round trip = %v, %v", back.AgentsOtherModels, err)
	}
	clone := ov.Clone()
	(*clone.AgentsOtherModels)[0] = "claude"
	if kinds[0] != " codex" {
		t.Fatal("Clone shares the list")
	}
	if err := clone.Clear(KeyAgentsOtherModels); err != nil || clone.Has(KeyAgentsOtherModels) || !ov.Has(KeyAgentsOtherModels) {
		t.Fatalf("Clear = %v", err)
	}
}
