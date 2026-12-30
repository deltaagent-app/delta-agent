package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/userauth"
)

func newUpdatesServer(t *testing.T, mutate func(*config.Config), version string) (*httptest.Server, *orchestrator.Orchestrator, *store.Store) {
	t.Helper()
	installAPIFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Storage.BackupDir = filepath.Join(t.TempDir(), "backups")
	if mutate != nil {
		mutate(&cfg)
	}
	orch := orchestrator.New(orchestrator.Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
		Build:      buildid.Info{Version: version},
	})
	t.Cleanup(orch.Close)
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{UI: testUI}).Handler())
	t.Cleanup(srv.Close)
	return srv, orch, st
}

func waitAPIUpdatesEvent(t *testing.T, ch <-chan events.Event) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == events.UpdatesUpdated {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for updates.updated")
		}
	}
}

func TestUpdatesRoutesAndSettings(t *testing.T) {
	const manifest = `{"version":"1.5.0","released_at":"2026-12-20T10:00:00Z","release_url":"https://example.test/releases/v1.5.0","install_url":"https://example.test/install.sh"}`
	var calls atomic.Int32
	var (
		mu          sync.Mutex
		method      string
		accept      string
		auth        string
		requestPath string
	)
	manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		method, accept, auth, requestPath = r.Method, r.Header.Get("Accept"), r.Header.Get("Authorization"), r.URL.Path
		mu.Unlock()
		_, _ = w.Write([]byte(manifest))
	}))
	defer manifestSrv.Close()

	srv, orch, _ := newUpdatesServer(t, func(c *config.Config) {
		c.Updates.Check = false
		c.Updates.URL = manifestSrv.URL + "/latest.json"
	}, "1.4.2")

	var status model.UpdateStatus
	if code := doJSON(t, "GET", srv.URL+"/api/updates", nil, &status); code != http.StatusOK {
		t.Fatalf("GET updates = %d", code)
	}
	if status.CurrentVersion != "1.4.2" || status.CheckEnabled || status.Offline ||
		!status.ManifestConfigured || status.Available || status.LatestVersion != "" {
		t.Fatalf("initial update status = %+v", status)
	}

	var settings orchestrator.Settings
	if code := doJSON(t, "GET", srv.URL+"/api/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("GET settings = %d", code)
	}
	ed := settings.Editable.UpdatesCheck
	if ed.Value || ed.FileValue || ed.Source != "file" {
		t.Fatalf("settings updates.check = %+v", ed)
	}
	if settings.Updates.CurrentVersion != "1.4.2" || settings.Updates.CheckEnabled {
		t.Fatalf("settings updates status = %+v", settings.Updates)
	}

	var dash model.Dashboard
	if code := doJSON(t, "GET", srv.URL+"/api/dashboard", nil, &dash); code != http.StatusOK {
		t.Fatalf("GET dashboard = %d", code)
	}
	if dash.Updates == nil || dash.Updates.CurrentVersion != "1.4.2" || dash.Updates.CheckEnabled || dash.Updates.Available {
		t.Fatalf("dashboard updates = %+v", dash.Updates)
	}

	settings = orchestrator.Settings{}
	if code := doJSON(t, "PATCH", srv.URL+"/api/settings", map[string]any{"updates.check": true}, &settings); code != http.StatusOK {
		t.Fatalf("PATCH updates.check = %d", code)
	}
	ed = settings.Editable.UpdatesCheck
	if !ed.Value || ed.FileValue || ed.Source != "override" || !settings.Updates.CheckEnabled {
		t.Fatalf("patched updates.check = %+v, status %+v", ed, settings.Updates)
	}

	sub, unsub := orch.Bus().Subscribe()
	defer unsub()
	status = model.UpdateStatus{}
	if code := doJSON(t, "POST", srv.URL+"/api/updates/check", nil, &status); code != http.StatusOK {
		t.Fatalf("POST updates/check = %d", code)
	}
	if calls.Load() != 1 {
		t.Fatalf("manifest requests = %d, want 1", calls.Load())
	}
	mu.Lock()
	if method != http.MethodGet || requestPath != "/latest.json" || accept != "application/json" || auth != "" {
		t.Fatalf("manifest request = %s %s Accept %q Authorization %q", method, requestPath, accept, auth)
	}
	mu.Unlock()
	if !status.Available || status.LatestVersion != "1.5.0" || status.CurrentVersion != "1.4.2" ||
		status.LastError != "" || status.CheckedAt == nil || status.ReleasedAt == nil {
		t.Fatalf("checked status = %+v", status)
	}
	waitAPIUpdatesEvent(t, sub)

	// GET /api/updates reflects the cached result after the check.
	status = model.UpdateStatus{}
	if code := doJSON(t, "GET", srv.URL+"/api/updates", nil, &status); code != http.StatusOK {
		t.Fatalf("GET updates after check = %d", code)
	}
	if !status.Available || status.LatestVersion != "1.5.0" || !status.CheckEnabled {
		t.Fatalf("cached status = %+v", status)
	}
}

func TestUpdatesCheckFailureAndRefusals(t *testing.T) {
	t.Run("fetch failure returns 200 with last_error and recovers", func(t *testing.T) {
		var mode atomic.Int32 // 0: HTTP 500, 1: valid
		manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mode.Load() == 0 {
				http.Error(w, "unavailable", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"version":"1.5.0","released_at":"2026-12-20T10:00:00Z"}`))
		}))
		defer manifestSrv.Close()
		srv, _, _ := newUpdatesServer(t, func(c *config.Config) {
			c.Updates.URL = manifestSrv.URL + "/latest.json"
		}, "1.4.2")

		var status model.UpdateStatus
		if code := doJSON(t, "POST", srv.URL+"/api/updates/check", nil, &status); code != http.StatusOK {
			t.Fatalf("failed check status = %d", code)
		}
		if !strings.Contains(status.LastError, "HTTP 500") || status.CheckedAt == nil || status.Available {
			t.Fatalf("failed check = %+v", status)
		}
		mode.Store(1)
		status = model.UpdateStatus{}
		if code := doJSON(t, "POST", srv.URL+"/api/updates/check", nil, &status); code != http.StatusOK {
			t.Fatalf("recovered check status = %d", code)
		}
		if status.LastError != "" || status.LatestVersion != "1.5.0" || !status.Available {
			t.Fatalf("recovered check = %+v", status)
		}
	})

	t.Run("offline refuses with 409 network_offline and makes no request", func(t *testing.T) {
		var calls atomic.Int32
		manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(`{"version":"1.5.0"}`))
		}))
		defer manifestSrv.Close()
		srv, _, _ := newUpdatesServer(t, func(c *config.Config) {
			c.Network.Offline = true
			c.Updates.Check = true
			c.Updates.URL = manifestSrv.URL + "/latest.json"
		}, "1.4.2")

		code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/updates/check", nil, nil)
		if body := decodeErr(t, raw); code != http.StatusConflict || body.Error.Code != "network_offline" {
			t.Fatalf("offline check = %d %+v", code, body)
		}
		if calls.Load() != 0 {
			t.Fatalf("offline check made %d requests", calls.Load())
		}
		var status model.UpdateStatus
		if code := doJSON(t, "GET", srv.URL+"/api/updates", nil, &status); code != http.StatusOK || !status.Offline {
			t.Fatalf("offline status = %d %+v", code, status)
		}
	})

	t.Run("missing manifest URL refuses with 503 updates_unavailable", func(t *testing.T) {
		srv, _, _ := newUpdatesServer(t, func(c *config.Config) {
			c.Updates.URL = ""
		}, "1.4.2")
		code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/updates/check", nil, nil)
		body := decodeErr(t, raw)
		if code != http.StatusServiceUnavailable || body.Error.Code != "updates_unavailable" ||
			!strings.Contains(body.Error.Message, "no release manifest URL") {
			t.Fatalf("missing manifest check = %d %+v", code, body)
		}
	})
}

// newestChangelogVersion is CHANGELOG.md's first section: the last version
// released, or the one being released.
func newestChangelogVersion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "\n## ")
	if !ok {
		t.Fatal("CHANGELOG.md has no section")
	}
	return strings.Fields(section)[0]
}

func TestUpdatesWhatsNewRoutes(t *testing.T) {
	ctx := context.Background()
	version := newestChangelogVersion(t)
	srv, orch, st := newUpdatesServer(t, nil, version)

	rs, err := st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState: %v", err)
	}
	if rs.LastRunVersion != version || rs.LastSeenVersion != "" {
		t.Fatalf("initial release state = %+v", rs)
	}

	var wn model.WhatsNew
	if code := doJSON(t, "GET", srv.URL+"/api/updates/whats-new", nil, &wn); code != http.StatusOK {
		t.Fatalf("GET whats-new = %d", code)
	}
	if wn.Version != version || wn.Notes == "" || !strings.Contains(wn.Notes, "### ") || !wn.Unseen {
		t.Fatalf("whats-new = %+v", wn)
	}

	sub, unsub := orch.Bus().Subscribe()
	defer unsub()
	wn = model.WhatsNew{}
	if code := doJSON(t, "POST", srv.URL+"/api/updates/whats-new/seen", nil, &wn); code != http.StatusOK {
		t.Fatalf("POST whats-new/seen = %d", code)
	}
	if wn.Unseen || wn.Version != version || wn.Notes == "" {
		t.Fatalf("marked whats-new = %+v", wn)
	}
	waitAPIUpdatesEvent(t, sub)

	wn = model.WhatsNew{}
	if code := doJSON(t, "GET", srv.URL+"/api/updates/whats-new", nil, &wn); code != http.StatusOK || wn.Unseen {
		t.Fatalf("GET whats-new after mark = %d %+v", code, wn)
	}
	rs, err = st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState after mark: %v", err)
	}
	if rs.LastSeenVersion != version {
		t.Fatalf("release state after mark = %+v", rs)
	}
}

func TestUpdatesRouteRolesAndGates(t *testing.T) {
	cases := []struct {
		method, path string
		wantRole     string
		wantGate     bool
	}{
		{http.MethodGet, "/api/updates", userauth.RoleViewer, false},
		{http.MethodPost, "/api/updates/check", userauth.RoleAdmin, true},
		{http.MethodGet, "/api/updates/whats-new", userauth.RoleViewer, false},
		{http.MethodPost, "/api/updates/whats-new/seen", userauth.RoleOperator, false},
	}
	roles := []string{userauth.RoleViewer, userauth.RoleOperator, userauth.RoleAdmin}
	for _, tc := range cases {
		if got := requiredRole(tc.method, tc.path); got != tc.wantRole {
			t.Errorf("requiredRole(%s %s) = %q, want %q", tc.method, tc.path, got, tc.wantRole)
		}
		for _, role := range roles {
			want := userauth.RoleRank(role) >= userauth.RoleRank(tc.wantRole)
			if got := roleAllows(role, tc.method, tc.path); got != want {
				t.Errorf("roleAllows(%q, %s %s) = %v, want %v", role, tc.method, tc.path, got, want)
			}
		}
		if got := humanGate(tc.method, tc.path); got != tc.wantGate {
			t.Errorf("humanGate(%s %s) = %v, want %v", tc.method, tc.path, got, tc.wantGate)
		}
	}
}
