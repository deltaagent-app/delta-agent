package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/skillrepo"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

func TestOfflineLiveAndRestart(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)
	if o.Offline() || !o.RefreshPrices() {
		t.Fatal("unexpected defaults")
	}
	snap, err := o.UpdateSettings(ctx, patch(t, map[string]any{"network.offline": true}))
	if err != nil || !snap.Editable.NetworkOffline.Value || o.RefreshPrices() {
		t.Fatalf("offline: %v", err)
	}
	o.Close()
	o = newSettingsOrchestrator(t, file, st)
	if !o.Offline() || o.RefreshPrices() {
		t.Fatal("offline lost at restart")
	}
	if _, err = o.UpdateSettings(ctx, patch(t, map[string]any{"pricing.refresh": false, "network.offline": false})); err != nil || o.Offline() || o.RefreshPrices() {
		t.Fatalf("independent refresh: %v", err)
	}
	if _, err = o.ResetSettings(ctx, []string{"pricing.refresh"}); err != nil || !o.RefreshPrices() {
		t.Fatalf("reset: %v", err)
	}
}

func TestOfflineBlocksOutbound(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer target.Close()
	file := settingsFile(t)
	file.Network.Offline = true
	o := newSettingsOrchestrator(t, file, nil)
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{"network.offline": false})); err == nil || !o.Offline() {
		t.Fatal("file policy bypassed")
	}
	blocked := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrOffline) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := o.TestWebhook(ctx, "ops")
	blocked("test", err)
	blocked("delivery", o.deliver(ctx, destinationChannel(config.WebhookDestination{URL: target.URL}), "generic", []byte("{}")).err)
	_, err = o.TestPushDevice(ctx, Person{}, "device")
	blocked("push", err)
	_, _, err = o.trackerClient(ctx, model.IssueTracker{BaseURL: target.URL})
	blocked("sync", err)
	_, _, err = o.BeginOIDC(ctx, BeginOIDCInput{})
	blocked("sign-in", err)
	_, err = o.CheckOIDC(ctx)
	blocked("discovery", err)
	_, err = o.StartClone(ctx, CloneInput{RunsIn: "host", URL: target.URL})
	blocked("clone", err)
	_, _, _, err = o.fetchSkillRepo(ctx, skillrepo.Repo{}, nil)
	blocked("skills", err)
	git := taskGit{o: o}
	blocked("fetch", git.FetchUpstream(ctx, &worktree.Upstream{Remote: "origin"}))
	_, err = git.OpenPullRequest(ctx, worktree.PullRequestInput{})
	blocked("push", err)
	_, err = o.PullRequestStatus(ctx, "", "", true)
	blocked("status", err)
	_, err = o.readRunnerLimits(ctx, "remote", true)
	blocked("runner", err)
	if calls.Load() != 0 {
		t.Fatal("unexpected HTTP delivery")
	}
}

func TestOfflineStopsRedirect(t *testing.T) {
	o := newSettingsOrchestrator(t, settingsFile(t), nil)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			setConfig(o, func(c *config.Config) { c.Network.Offline = true })
			http.Redirect(w, r, "/next", http.StatusFound)
		}
	}))
	defer server.Close()
	client := &http.Client{Transport: OutboundTransport{Offline: o.Offline}}
	resp, err := client.Get(server.URL)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrOffline) || calls.Load() != 1 {
		t.Fatalf("requests=%d err=%v", calls.Load(), err)
	}
}

func TestOfflineStartupChecksEffectiveSettings(t *testing.T) {
	ctx := t.Context()
	file := settingsFile(t)
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{"network.offline": true})); err != nil {
		t.Fatal(err)
	}
	o.Close()
	if err := st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{{Key: config.KeyQueueMaxConcurrent, Value: []byte("0")}}}); err != nil {
		t.Fatal(err)
	}
	effective, rows, err := StartupSettings(ctx, st, file)
	if err != nil || !effective.Network.Offline || len(rows) != 2 {
		t.Fatalf("startup ignored offline mode: %v", err)
	}
	for _, change := range []func(*config.Config){
		func(c *config.Config) { c.Server.TLS = config.TLSACME },
		func(c *config.Config) { c.Container.Enabled = true },
		func(c *config.Config) { c.Runtime.Backend = config.BackendHerdr; c.Herdr.Remote = "example.org" },
	} {
		cfg := file.Clone()
		change(&cfg)
		if _, _, err := StartupSettings(ctx, st, cfg); err == nil {
			t.Error("incompatible startup accepted")
		}
	}
}
