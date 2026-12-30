package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runtimebackend"
	"deltaagent.app/delta-agent/internal/store"
)

// setConfig edits the effective configuration of a test orchestrator the way
// a settings change does: copy, edit, swap.
func setConfig(o *Orchestrator, edit func(*config.Config)) {
	next := o.conf().Clone()
	edit(&next)
	o.cfg.Store(&next)
}

// settingsFile is a finalized config.toml stand-in: everything under a temp
// data dir, a legacy webhook_url and one named destination.
func settingsFile(t *testing.T) config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	data := t.TempDir()
	toml := `
[queue]
max_concurrent = 4
max_per_repo = 2

[git]
worktrees = false

[storage]
data_dir = "` + data + `"

[notifications]
webhook_url = "https://hooks.slack.com/services/T0/B0/legacysecret"
webhook_events = ["needs_input", "failed"]

[[notifications.webhooks]]
name = "ops"
url = "https://ops.example.com/hook/opssecret"
format = "generic"
events = ["failed"]
`
	writeFile(t, path, toml)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.Agents.Default = "claude"
	return cfg
}

func newSettingsOrchestrator(t *testing.T, file config.Config, st *store.Store) *Orchestrator {
	t.Helper()
	if st == nil {
		st = newTestStore(t)
	}
	o := New(Deps{Config: file, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)
	return o
}

func patch(t *testing.T, kv map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(kv))
	for k, v := range kv {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = raw
	}
	return out
}

func TestSettingsRuntimeBackendSwitchesLiveAndResets(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)
	built := 0
	o.newRuntimeClient = func(cfg config.Config) (*herdr.Client, error) {
		built++
		if cfg.Runtime.Backend != config.BackendDirect && cfg.Runtime.Backend != config.BackendHerdr {
			t.Errorf("factory backend = %q", cfg.Runtime.Backend)
		}
		client, err := herdr.NewReconnecting(herdr.Config{
			Session: "switch-test", Socket: filepath.Join(t.TempDir(), "missing.sock"),
		})
		if err == nil {
			t.Cleanup(func() { _ = client.Close() })
		}
		return client, err
	}

	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyRuntimeBackend: config.BackendDirect}))
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if built != 1 || !o.conf().Runtime.Direct() || o.client() == nil {
		t.Fatalf("switch: built %d, backend %q, client %p", built, o.conf().Runtime.Backend, o.client())
	}
	ed := view.Editable.RuntimeBackend
	if ed.Value != config.BackendDirect || ed.FileValue != config.BackendHerdr || ed.Source != "override" {
		t.Fatalf("runtime.backend = %+v", ed)
	}
	// The event loop was started for the new client and its generation guards
	// an older reconcile from attaching.
	if o.runtimeGen == 0 {
		t.Fatal("runtime generation was not bumped")
	}

	view, err = o.ResetSettings(ctx, []string{config.KeyRuntimeBackend})
	if err != nil {
		t.Fatalf("ResetSettings: %v", err)
	}
	if built != 2 || o.conf().Runtime.Direct() || view.Editable.RuntimeBackend.Source != "file" {
		t.Fatalf("reset: built %d, backend %q, editable %+v", built, o.conf().Runtime.Backend, view.Editable.RuntimeBackend)
	}
}

func TestStoredRuntimeConfigSelectsTheBootClient(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)
	o.newRuntimeClient = func(config.Config) (*herdr.Client, error) {
		return herdr.NewReconnecting(herdr.Config{
			Session: "boot-switch", Socket: filepath.Join(t.TempDir(), "missing.sock"),
		})
	}
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyRuntimeBackend: config.BackendDirect})); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	got, err := StoredRuntimeConfig(ctx, st, file)
	if err != nil {
		t.Fatalf("StoredRuntimeConfig: %v", err)
	}
	if !got.Runtime.Direct() || file.Runtime.Direct() {
		t.Fatalf("boot runtime = %q, file = %q; the stored override must win", got.Runtime.Backend, file.Runtime.Backend)
	}
}

func TestSettingsRuntimeBackendRefusesWhileActive(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	o := newSettingsOrchestrator(t, file, newTestStore(t))
	o.mu.Lock()
	o.active["tsk_live"] = &activeRun{}
	o.mu.Unlock()
	built := 0
	o.newRuntimeClient = func(config.Config) (*herdr.Client, error) {
		built++
		return nil, nil
	}

	_, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyRuntimeBackend: config.BackendDirect}))
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "active task") {
		t.Fatalf("UpdateSettings error = %v, want ErrConflict naming the active task", err)
	}
	if built != 0 || o.conf().Runtime.Backend != config.BackendHerdr || o.runtimeSwitching {
		t.Fatalf("refused switch changed state: built %d backend %q switching %v",
			built, o.conf().Runtime.Backend, o.runtimeSwitching)
	}
}

func TestSettingsRuntimeBackendKeepsFileOnUnavailableRuntime(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	o := newSettingsOrchestrator(t, file, newTestStore(t))
	o.newRuntimeClient = func(config.Config) (*herdr.Client, error) {
		return nil, runtimebackend.ErrUnsupported
	}
	_, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyRuntimeBackend: config.BackendDirect}))
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Linux") {
		t.Fatalf("UpdateSettings error = %v, want ErrInvalid about Linux", err)
	}
	if o.conf().Runtime.Backend != config.BackendHerdr {
		t.Fatalf("backend = %q after a failed switch", o.conf().Runtime.Backend)
	}
	if o.runtimeSwitching {
		t.Fatal("runtimeSwitching stayed set after a failed switch")
	}
}

func TestSettingsOverridesTakePrecedenceSurviveRestartAndReset(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)

	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{
		config.KeyQueueMaxConcurrent: 6,
		config.KeyGitWorktrees:       true,
		config.KeyUINotifications:    false,
		config.KeyRetentionDays:      9,
		config.KeyQueueMaxPerRepo:    2, // equal to the file: no override
	}))
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	cfg := o.conf()
	if cfg.Queue.MaxConcurrent != 6 || cfg.Queue.MaxPerRepo != 2 || !cfg.Git.Worktrees ||
		cfg.UI.Notifications || cfg.Storage.RetentionDays != 9 {
		t.Fatalf("effective config = %+v %+v %+v %+v", cfg.Queue, cfg.Git, cfg.UI, cfg.Storage)
	}
	if !o.worktreesEnabled() {
		t.Fatal("worktrees were switched on but are not enabled")
	}
	ed := view.Editable
	if ed.MaxConcurrent.Value != 6 || ed.MaxConcurrent.FileValue != 4 || ed.MaxConcurrent.Source != "override" ||
		ed.MaxConcurrent.UpdatedAt == nil {
		t.Fatalf("max_concurrent = %+v", ed.MaxConcurrent)
	}
	if ed.MaxPerRepo.Source != "file" || ed.MaxPerRepo.Value != 2 {
		t.Fatalf("max_per_repo = %+v", ed.MaxPerRepo)
	}
	if !ed.Worktrees.Value || ed.Worktrees.FileValue || ed.Worktrees.Source != "override" {
		t.Fatalf("worktrees = %+v", ed.Worktrees)
	}
	if view.MaxConcurrent != 6 || !view.WorktreesEnabled || view.Notifications {
		t.Fatalf("flat fields = %d %v %v", view.MaxConcurrent, view.WorktreesEnabled, view.Notifications)
	}
	if len(view.History) != 4 {
		t.Fatalf("history = %+v, want 4 changes", view.History)
	}
	for _, e := range view.History {
		if e.TaskID != "" || e.Type != store.SettingsChangedEvent || e.Payload["action"] != "set" {
			t.Fatalf("audit event = %+v", e)
		}
	}
	if !strings.Contains(strings.Join(view.RestartRequired, ","), "server.addr") {
		t.Fatalf("restart_required = %v", view.RestartRequired)
	}

	// A restart layers the stored overrides over the same file.
	o.Close()
	again := newSettingsOrchestrator(t, file, st)
	if c := again.conf(); c.Queue.MaxConcurrent != 6 || !c.Git.Worktrees || c.Storage.RetentionDays != 9 {
		t.Fatalf("after restart = %+v %+v %+v", c.Queue, c.Git, c.Storage)
	}
	// The file is still the base: a changed file value shows through any
	// setting without an override.
	edited := file.Clone()
	edited.Queue.MaxPerRepo = 3
	other := newSettingsOrchestrator(t, edited, st)
	if c := other.conf(); c.Queue.MaxPerRepo != 3 || c.Queue.MaxConcurrent != 6 {
		t.Fatalf("file change under overrides = %+v", c.Queue)
	}

	view, err = again.ResetSettings(ctx, []string{config.KeyQueueMaxConcurrent, config.KeyGitWorktrees})
	if err != nil {
		t.Fatalf("ResetSettings: %v", err)
	}
	if c := again.conf(); c.Queue.MaxConcurrent != 4 || c.Git.Worktrees || again.worktreesEnabled() {
		t.Fatalf("after reset = %+v %+v", c.Queue, c.Git)
	}
	if view.Editable.MaxConcurrent.Source != "file" || view.Editable.RetentionDays.Source != "override" {
		t.Fatalf("sources after reset = %+v", view.Editable)
	}
	if latest := view.History[0]; latest.Payload["action"] != "reset" || latest.Payload["source"] != "file" {
		t.Fatalf("reset event = %+v", latest)
	}
	// Resetting a setting without an override changes nothing.
	before := len(view.History)
	view, err = again.ResetSettings(ctx, []string{config.KeyQueueMaxPerRepo})
	if err != nil || len(view.History) != before {
		t.Fatalf("no-op reset = %v, %d events (was %d)", err, len(view.History), before)
	}
}

func TestSettingsValidationRefusesBadValuesAndRestartKeys(t *testing.T) {
	ctx := context.Background()
	o := newSettingsOrchestrator(t, settingsFile(t), nil)
	cases := []struct {
		name string
		body map[string]json.RawMessage
		want string
	}{
		{"empty", map[string]json.RawMessage{}, "no settings given"},
		{"zero limit", patch(t, map[string]any{config.KeyQueueMaxConcurrent: 0}), "queue.max_concurrent must be >= 1"},
		{"negative per repo", patch(t, map[string]any{config.KeyQueueMaxPerRepo: -3}), "queue.max_per_repo must be >= 1"},
		{"negative retention", patch(t, map[string]any{config.KeyRetentionDays: -1}), "storage.retention_days must be >= 0"},
		{"negative trim", patch(t, map[string]any{config.KeyTrimToolOutputDays: -1}), "storage.trim_tool_output_days must be >= 0"},
		{"fraction", patch(t, map[string]any{config.KeyQueueMaxConcurrent: 2.5}), "must be a whole number"},
		{"string bool", patch(t, map[string]any{config.KeyGitWorktrees: "yes"}), "must be true or false"},
		{"bad backend", patch(t, map[string]any{config.KeyRuntimeBackend: "inproc"}), `must be "herdr" or "direct"`},
		{"null", map[string]json.RawMessage{config.KeyUINotifications: json.RawMessage("null")}, "POST /api/settings/reset"},
		{"restart key", patch(t, map[string]any{"server.addr": "0.0.0.0:1"}), "restart the server"},
		{"herdr session", patch(t, map[string]any{"herdr.session": "x"}), "restart the server"},
		{"unknown key", patch(t, map[string]any{"queue.max": 3}), "not a live setting"},
		{"webhook bad url", patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
			{"name": "new", "url": "ftp://example.com/secretpath"},
		}}), "must use http or https"},
		{"webhook no url", patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
			{"name": "new", "format": "generic"},
		}}), "url is required for a new destination"},
		{"webhook bad event", patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
			{"name": "ops", "events": []string{"started"}},
		}}), `unknown event "started"`},
		{"webhook bad name", patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
			{"name": "Ops Team", "url": "https://example.com/x"},
		}}), "lower-case slug"},
		// One bad value refuses the whole patch.
		{"mixed", patch(t, map[string]any{config.KeyQueueMaxConcurrent: 8, config.KeyQueueMaxPerRepo: 0}), "queue.max_per_repo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := o.UpdateSettings(ctx, tc.body)
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want invalid input containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error echoes a URL: %v", err)
			}
		})
	}
	if c := o.conf(); c.Queue.MaxConcurrent != 4 || c.Queue.MaxPerRepo != 2 {
		t.Fatalf("a refused patch changed the config: %+v", c.Queue)
	}
	if view := o.Settings(ctx); len(view.History) != 0 || view.Editable.MaxConcurrent.Source != "file" {
		t.Fatalf("a refused patch was recorded: %+v", view.History)
	}
	if _, err := o.ResetSettings(ctx, []string{"server.token"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reset server.token = %v, want invalid", err)
	}
	if _, err := o.ResetSettings(ctx, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reset without keys = %v, want invalid", err)
	}
	_, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
		{"name": "nobody", "remove": true},
	}}))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove unknown destination = %v, want not found", err)
	}
}

func TestSettingsWebhookDestinationsEditKeepSecretsAndReset(t *testing.T) {
	ctx := context.Background()
	o := newSettingsOrchestrator(t, settingsFile(t), nil)

	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
		{"name": "ops", "events": []string{"failed", "review"}}, // events only: URL kept
		{"name": "audit", "url": "https://audit.example.com/in/auditsecret", "format": "generic"},
		{"name": "default", "remove": true},
	}}))
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	ops, ok := o.conf().Notifications.WebhookDestination("ops")
	if !ok || ops.URL != "https://ops.example.com/hook/opssecret" || strings.Join(ops.Events, ",") != "failed,review" {
		t.Fatalf("ops = %+v %v", ops, ok)
	}
	if _, ok := o.conf().Notifications.WebhookDestination("default"); ok {
		t.Fatal("removed default destination is still configured")
	}
	// A destination without an events list gets every event there is.
	if audit, ok := o.webhookDestination("audit"); !ok || audit.Format != "generic" ||
		strings.Join(audit.Events, ",") != strings.Join(config.WebhookEventNames(), ",") {
		t.Fatalf("audit = %+v %v", audit, ok)
	}
	byName := map[string]WebhookSettingView{}
	for _, w := range view.WebhookSettings {
		byName[w.Name] = w
	}
	if w := byName["ops"]; w.Source != "override" || !w.InFile || w.File == nil ||
		strings.Join(w.File.Events, ",") != "failed" || w.Endpoint != "https://ops.example.com/…" {
		t.Fatalf("ops setting = %+v", w)
	}
	if w := byName["audit"]; w.Source != "override" || w.InFile || w.File != nil {
		t.Fatalf("audit setting = %+v", w)
	}
	if w := byName["default"]; !w.Removed || !w.InFile || !w.Legacy {
		t.Fatalf("default setting = %+v", w)
	}
	if len(view.WebhookDestinations) != 2 {
		t.Fatalf("effective destinations = %+v", view.WebhookDestinations)
	}
	// The legacy fields report config.toml, with the URL redacted to
	// scheme and host: its path is the credential.
	if view.WebhookURL != "https://hooks.slack.com/…" || !view.WebhookEnabled {
		t.Fatalf("legacy fields = %q %v", view.WebhookURL, view.WebhookEnabled)
	}
	// The module catalogue names "secrets" in its copy; every credential in
	// these URLs ends in "secret", so scan everything but that catalogue.
	scan := *view
	scan.Modules = nil
	if body, _ := json.Marshal(scan); strings.Contains(string(body), "secret") {
		t.Fatalf("settings leak a webhook URL: %s", body)
	}
	// No URL reaches the timeline.
	history, _ := json.Marshal(view.History)
	if strings.Contains(string(history), "secret") {
		t.Fatalf("history leaks a URL: %s", history)
	}
	actions := map[string]any{}
	for _, e := range view.History {
		actions[e.Payload["key"].(string)] = e.Payload["action"]
	}
	if actions["notifications.webhooks.audit"] != "add" || actions["notifications.webhooks.default"] != "remove" ||
		actions["notifications.webhooks.ops"] != "set" {
		t.Fatalf("actions = %v", actions)
	}

	// A new URL is recorded as changed without being written.
	view, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
		{"name": "ops", "url": "https://ops.example.com/hook/rotatedsecret"},
	}}))
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if latest := view.History[0]; latest.Payload["url_changed"] != true {
		t.Fatalf("rotate event = %+v", latest)
	}

	// Editing ops back to its file version clears the override.
	view, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyWebhooks: []map[string]any{
		{"name": "ops", "url": "https://ops.example.com/hook/opssecret", "events": []string{"failed"}},
	}}))
	if err != nil {
		t.Fatalf("back to file: %v", err)
	}
	for _, w := range view.WebhookSettings {
		if w.Name == "ops" && w.Source != "file" {
			t.Fatalf("ops after matching the file = %+v", w)
		}
	}

	// Resetting every destination brings back config.toml's set.
	view, err = o.ResetSettings(ctx, []string{config.KeyWebhooks})
	if err != nil {
		t.Fatalf("reset webhooks: %v", err)
	}
	names := []string{}
	for _, w := range view.WebhookSettings {
		names = append(names, w.Name+":"+w.Source)
	}
	if strings.Join(names, ",") != "default:file,ops:file" {
		t.Fatalf("after reset = %v", names)
	}
}

// TestSettingsLimitChangeAdmitsQueuedWork raises max_concurrent while a
// queued task waits behind a running one: the queued task starts without a
// restart and without the running task ending.
func TestSettingsLimitChangeAdmitsQueuedWork(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_lim_first", t.TempDir(), base, true, "")
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_lim_first", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_lim_first")
	createQueued(t, st, "tsk_lim_second", t.TempDir(), base.Add(time.Minute), true, "")
	wakeQueue(o)
	if task, _ := st.GetTask(ctx, "tsk_lim_second"); task.Status != model.TaskQueued {
		t.Fatalf("second = %s before the change, want queued", task.Status)
	}

	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyQueueMaxConcurrent: 2})); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	deadline := time.Now().Add(1500 * time.Millisecond) // under the 2 s queue tick
	for {
		task, err := st.GetTask(ctx, "tsk_lim_second")
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != model.TaskQueued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("raised limit did not admit the queued task")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if first, _ := st.GetTask(ctx, "tsk_lim_first"); first.Status != model.TaskRunning {
		t.Fatalf("first = %s, want still running", first.Status)
	}
}

// TestSettingsBootSkipsInvalidOverride stores an override that no longer
// validates; the server starts with the file value instead of failing.
func TestSettingsBootSkipsInvalidOverride(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	if err := st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{
		{Key: config.KeyQueueMaxConcurrent, Value: json.RawMessage(`0`)},
		{Key: config.KeyQueueMaxPerRepo, Value: json.RawMessage(`5`)},
		{Key: "server.addr", Value: json.RawMessage(`"0.0.0.0:1"`)},
	}}); err != nil {
		t.Fatal(err)
	}
	o := newSettingsOrchestrator(t, settingsFile(t), st)
	if c := o.conf(); c.Queue.MaxConcurrent != 4 || c.Queue.MaxPerRepo != 5 {
		t.Fatalf("boot with a bad override = %+v", c.Queue)
	}
	view := o.Settings(ctx)
	if view.Editable.MaxConcurrent.Source != "file" || view.Editable.MaxPerRepo.Source != "override" {
		t.Fatalf("sources = %+v", view.Editable)
	}
	// Reset removes the skipped row.
	if _, err := o.ResetSettings(ctx, []string{config.KeyQueueMaxConcurrent}); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.ListSettingOverrides(ctx)
	for _, row := range rows {
		if row.Key == config.KeyQueueMaxConcurrent {
			t.Fatal("reset left the invalid row behind")
		}
	}
}

// TestSettingsSwapIsRaceFree reads the configuration from several goroutines
// while settings change; run with -race.
func TestSettingsSwapIsRaceFree(t *testing.T) {
	ctx := context.Background()
	o := newSettingsOrchestrator(t, settingsFile(t), nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				c := o.conf()
				if c.Queue.MaxConcurrent < 1 {
					t.Error("observed an invalid limit")
					return
				}
				_ = o.webhookDestinations()
				_ = o.worktreesEnabled()
				_ = o.Settings(ctx)
			}
		}()
	}
	for i := 0; i < 20; i++ {
		if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{
			config.KeyQueueMaxConcurrent: 2 + i%3,
			config.KeyUINotifications:    i%2 == 0,
			config.KeyWebhooks:           []map[string]any{{"name": "ops", "events": []string{"failed", "done"}[:1+i%2]}},
		})); err != nil {
			t.Fatalf("UpdateSettings %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
}

// TestSettingsAgentPlatformsAreAddedAndRemovedLive adds and removes agent
// platforms from the settings page: the change applies at once, survives a
// restart, follows the file again when it matches it, and is validated.
func TestSettingsAgentPlatformsAreAddedAndRemovedLive(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	file.Agents.Allowed = []string{"claude"}
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)

	configured := func(o *Orchestrator) []string {
		var out []string
		for _, p := range o.AgentPlatforms() {
			if p.Configured {
				out = append(out, p.Kind)
			}
		}
		return out
	}
	if got := configured(o); strings.Join(got, ",") != "claude" {
		t.Fatalf("configured at boot = %v", got)
	}
	if len(o.AgentPlatforms()) != len(config.BuiltinAgentKinds()) {
		t.Fatalf("platforms = %+v, want every built-in", o.AgentPlatforms())
	}

	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsAllowed: []string{"claude", "codex"}}))
	if err != nil {
		t.Fatalf("add codex: %v", err)
	}
	ed := view.Editable.AgentsAllowed
	if strings.Join(ed.Value, ",") != "claude,codex" || strings.Join(ed.FileValue, ",") != "claude" ||
		ed.Source != "override" || ed.UpdatedAt == nil {
		t.Fatalf("agents.allowed = %+v", ed)
	}
	if strings.Join(view.AllowedAgents, ",") != "claude,codex" || !o.conf().AllowedAgent("codex") {
		t.Fatalf("allowed agents = %v", view.AllowedAgents)
	}
	kinds := make([]string, 0, 2)
	for _, a := range o.Agents() {
		kinds = append(kinds, a.Kind)
	}
	if strings.Join(kinds, ",") != "claude,codex" {
		t.Fatalf("Agents() = %v", kinds)
	}

	// The override is stored and survives a restart.
	again := newSettingsOrchestrator(t, file, st)
	if got := configured(again); strings.Join(got, ",") != "claude,codex" {
		t.Fatalf("configured after restart = %v", got)
	}

	// Removing the default falls back to the first remaining platform.
	view, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsAllowed: []string{"codex"}}))
	if err != nil {
		t.Fatalf("remove claude: %v", err)
	}
	if view.DefaultAgent != "codex" || o.conf().AllowedAgent("claude") {
		t.Fatalf("default = %q, claude allowed = %v", view.DefaultAgent, o.conf().AllowedAgent("claude"))
	}

	// No platform at all is a valid choice; the default kind is then refused.
	view, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsAllowed: []string{}}))
	if err != nil {
		t.Fatalf("remove every platform: %v", err)
	}
	if len(view.AllowedAgents) != 0 || view.Editable.AgentsAllowed.Value == nil {
		t.Fatalf("no platform = %+v", view.Editable.AgentsAllowed)
	}
	if err := errAgentNotEnabled(o.conf().DefaultAgentKind()); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "Settings > Subscriptions") {
		t.Fatalf("refusal = %v", err)
	}

	// The file's kinds in another order need no override.
	file2 := settingsFile(t)
	file2.Agents.Allowed = []string{"claude", "codex"}
	o2 := newSettingsOrchestrator(t, file2, nil)
	view, err = o2.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsAllowed: []string{"codex", "claude"}}))
	if err != nil || view.Editable.AgentsAllowed.Source != "file" {
		t.Fatalf("same kinds as the file = %+v %v", view.Editable.AgentsAllowed, err)
	}

	// Reset returns to config.toml and the history names the lists.
	view, err = o.ResetSettings(ctx, []string{config.KeyAgentsAllowed})
	if err != nil || view.Editable.AgentsAllowed.Source != "file" || !o.conf().AllowedAgent("claude") {
		t.Fatalf("reset = %+v %v", view.Editable.AgentsAllowed, err)
	}
	last := view.History[0].Payload
	if last["key"] != config.KeyAgentsAllowed || last["action"] != "reset" {
		t.Fatalf("history = %+v", last)
	}

	for name, body := range map[string]map[string]json.RawMessage{
		"unknown":  patch(t, map[string]any{config.KeyAgentsAllowed: []string{"cursor"}}),
		"repeated": patch(t, map[string]any{config.KeyAgentsAllowed: []string{"codex", "codex"}}),
		"not list": patch(t, map[string]any{config.KeyAgentsAllowed: "claude"}),
		"null":     {config.KeyAgentsAllowed: json.RawMessage("null")},
	} {
		if _, err := o.UpdateSettings(ctx, body); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: UpdateSettings = %v, want ErrInvalid", name, err)
		}
	}
	if !o.conf().AllowedAgent("claude") || o.conf().AllowedAgent("codex") {
		t.Fatalf("a refused change applied: %v", o.conf().AgentKinds())
	}
}

// TestOtherModelsSetting: the switches are off by default, apply at once,
// survive a restart and reset to config.toml.
func TestOtherModelsSetting(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	file.Agents.Allowed = []string{"claude", "codex"}
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)
	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsOtherModels: []string{"codex", "claude"}}))
	if err != nil {
		t.Fatal(err)
	}
	ed := view.Editable.AgentsOtherModels
	if strings.Join(ed.Value, ",") != "claude,codex" || ed.FileValue == nil || len(ed.FileValue) != 0 || ed.Source != "override" {
		t.Fatalf("agents.other_models = %+v", ed)
	}
	again := newSettingsOrchestrator(t, file, st)
	if !again.conf().OffersOtherModels("claude") || !again.conf().OffersOtherModels("codex") {
		t.Fatalf("after a restart = %v", again.conf().Agents.OtherModels)
	}
	view, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyAgentsOtherModels: []string{}}))
	if err != nil || view.Editable.AgentsOtherModels.Source != "file" || o.conf().OffersOtherModels("claude") {
		t.Fatalf("switched off = %+v, %v", view.Editable.AgentsOtherModels, err)
	}
	for name, body := range map[string]map[string]json.RawMessage{
		"other agent": patch(t, map[string]any{config.KeyAgentsOtherModels: []string{"opencode"}}),
		"not a list":  patch(t, map[string]any{config.KeyAgentsOtherModels: true}),
		"null":        {config.KeyAgentsOtherModels: json.RawMessage("null")},
	} {
		if _, err := o.UpdateSettings(ctx, body); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: UpdateSettings = %v, want ErrInvalid", name, err)
		}
	}
}
