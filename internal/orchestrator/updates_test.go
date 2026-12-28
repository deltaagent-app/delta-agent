package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	"deltaagent.app/delta-agent/internal/store"
)

const testManifest = `{"version":"1.5.0","released_at":"2026-12-20T10:00:00Z","release_url":"https://example.test/releases/v1.5.0","install_url":"https://example.test/install.sh"}`

func stubReleaseNotes(t *testing.T, notes map[string]string) {
	t.Helper()
	old := releaseNotes
	releaseNotes = func(version string) string { return notes[version] }
	t.Cleanup(func() { releaseNotes = old })
}

func newUpdatesOrchestrator(t *testing.T, cfg config.Config, st *store.Store, version string) *Orchestrator {
	t.Helper()
	installFakeAgent(t, "claude")
	if st == nil {
		st = newTestStore(t)
	}
	cfg.Agents.Default = "claude"
	o := New(Deps{Config: cfg, Store: st, Bus: events.New(), Build: buildid.Info{Version: version}})
	stubScratchpadCleanup(o)
	o.codexHelp = func(context.Context, string) ([]byte, error) { return []byte("Usage: codex"), nil }
	t.Cleanup(o.Close)
	return o
}

func waitUpdatesEvent(t *testing.T, ch <-chan events.Event) {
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

func TestUpdatesFreshInstallMarksNotesSeen(t *testing.T) {
	ctx := context.Background()
	stubReleaseNotes(t, map[string]string{"1.5.0": "### Added\n\n- Fresh notes."})
	path := filepath.Join(t.TempDir(), "fresh.db")
	st, err := store.Open(path, store.WithMigrationBackups(0))
	if err != nil {
		t.Fatalf("Open fresh: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	o := newUpdatesOrchestrator(t, config.Defaults(), st, "1.5.0")
	rs, err := st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState: %v", err)
	}
	if rs.LastRunVersion != "1.5.0" || rs.LastSeenVersion != "1.5.0" {
		t.Fatalf("fresh release state = %+v, want both versions 1.5.0", rs)
	}
	wn := o.WhatsNew()
	if wn.Version != "1.5.0" || wn.Notes != "### Added\n\n- Fresh notes." || wn.Unseen {
		t.Fatalf("fresh WhatsNew = %+v, want seen notes", wn)
	}
}

func TestUpdatesUpgradeShowsNewNotesOnce(t *testing.T) {
	ctx := context.Background()
	stubReleaseNotes(t, map[string]string{"1.5.0": "### Added\n\n- New in 1.5.0."})
	path := filepath.Join(t.TempDir(), "existing.db")
	writeTestStoreTemplate(t, path)
	st, err := store.Open(path, store.WithMigrationBackups(0))
	if err != nil {
		t.Fatalf("Open existing: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SaveReleaseState(ctx, model.ReleaseState{
		LastRunVersion:  "1.4.2",
		LastSeenVersion: "1.4.0",
		LatestVersion:   "1.5.0",
		ReleasedAt:      time.Now().UTC().Truncate(time.Millisecond),
		ReleaseURL:      "https://example.test/releases/v1.5.0",
	}); err != nil {
		t.Fatalf("SaveReleaseState: %v", err)
	}

	o := newUpdatesOrchestrator(t, config.Defaults(), st, "1.5.0")
	rs, err := st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState: %v", err)
	}
	if rs.LastRunVersion != "1.5.0" || rs.LastSeenVersion != "1.4.0" || rs.LatestVersion != "1.5.0" {
		t.Fatalf("upgraded release state = %+v", rs)
	}
	wn := o.WhatsNew()
	if !wn.Unseen || wn.Notes == "" || wn.Version != "1.5.0" {
		t.Fatalf("upgraded WhatsNew = %+v, want unseen notes", wn)
	}

	sub, unsub := o.Bus().Subscribe()
	defer unsub()
	seen, err := o.MarkWhatsNewSeen(ctx)
	if err != nil {
		t.Fatalf("MarkWhatsNewSeen: %v", err)
	}
	if seen.Unseen {
		t.Fatalf("WhatsNew after mark = %+v, want seen", seen)
	}
	waitUpdatesEvent(t, sub)
	rs, err = st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState after mark: %v", err)
	}
	if rs.LastSeenVersion != "1.5.0" || rs.LastRunVersion != "1.5.0" {
		t.Fatalf("release state after mark = %+v", rs)
	}
	if again, err := o.MarkWhatsNewSeen(ctx); err != nil || again.Unseen {
		t.Fatalf("second MarkWhatsNewSeen = %+v, %v", again, err)
	}
}

func TestUpdatesWhatsNewVersionCases(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		current    string
		seen       string
		notes      map[string]string
		wantNotes  string
		wantUnseen bool
	}{
		{"newer current unseen", "1.5.0", "1.4.0", map[string]string{"1.5.0": "changes"}, "changes", true},
		{"already seen", "1.5.0", "1.5.0", map[string]string{"1.5.0": "changes"}, "changes", false},
		{"downgrade hidden", "1.5.0", "1.6.0", map[string]string{"1.5.0": "changes"}, "changes", false},
		{"blank last seen unseen", "1.5.0", "", map[string]string{"1.5.0": "changes"}, "changes", true},
		{"no notes", "1.5.0", "1.4.0", map[string]string{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubReleaseNotes(t, tc.notes)
			path := filepath.Join(t.TempDir(), "existing.db")
			writeTestStoreTemplate(t, path)
			st, err := store.Open(path, store.WithMigrationBackups(0))
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			if err := st.SaveReleaseState(ctx, model.ReleaseState{LastSeenVersion: tc.seen}); err != nil {
				t.Fatalf("SaveReleaseState: %v", err)
			}
			o := newUpdatesOrchestrator(t, config.Defaults(), st, tc.current)
			wn := o.WhatsNew()
			if wn.Notes != tc.wantNotes || wn.Unseen != tc.wantUnseen || wn.Version != tc.current {
				t.Fatalf("WhatsNew = %+v, want notes %q unseen %v", wn, tc.wantNotes, tc.wantUnseen)
			}
		})
	}
}

func TestUpdatesManualCheckAndCache(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	var (
		mu          sync.Mutex
		method      string
		accept      string
		auth        string
		requestPath string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		method, accept, auth, requestPath = r.Method, r.Header.Get("Accept"), r.Header.Get("Authorization"), r.URL.Path
		mu.Unlock()
		_, _ = w.Write([]byte(testManifest))
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.Updates.Check = false
	cfg.Updates.URL = srv.URL + "/latest.json"
	o := newUpdatesOrchestrator(t, cfg, nil, "1.4.2")
	sub, unsub := o.Bus().Subscribe()
	defer unsub()

	status, err := o.CheckUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("manifest requests = %d, want 1", calls.Load())
	}
	mu.Lock()
	if method != http.MethodGet || requestPath != "/latest.json" || accept != "application/json" || auth != "" {
		t.Fatalf("manifest request = %s %s Accept %q Authorization %q", method, requestPath, accept, auth)
	}
	mu.Unlock()
	if status.CurrentVersion != "1.4.2" || status.CheckEnabled || status.Offline || !status.ManifestConfigured ||
		!status.Available || status.LatestVersion != "1.5.0" || status.LastError != "" {
		t.Fatalf("status = %+v", status)
	}
	if status.CheckedAt == nil || status.ReleasedAt == nil ||
		!status.ReleasedAt.Equal(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)) ||
		status.ReleaseURL != "https://example.test/releases/v1.5.0" ||
		status.InstallURL != "https://example.test/install.sh" {
		t.Fatalf("status times and links = %+v", status)
	}
	waitUpdatesEvent(t, sub)

	rs, err := o.st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState: %v", err)
	}
	if rs.LatestVersion != "1.5.0" || rs.CheckedAt.IsZero() || rs.LastError != "" {
		t.Fatalf("stored release state = %+v", rs)
	}

	// Automatic checks stay off while [updates] check is false.
	if _, err := o.checkForUpdate(ctx, true); err != nil {
		t.Fatalf("automatic check while disabled: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("automatic check made a request while off: %d", calls.Load())
	}
	// A manual check is an explicit action, so it runs even with the daily
	// check off, and it is not held back by the daily interval.
	if _, err := o.CheckUpdates(ctx); err != nil || calls.Load() != 2 {
		t.Fatalf("manual check again = %v, calls %d", err, calls.Load())
	}
	// The cached result is still reported as available offline.
	setConfig(o, func(c *config.Config) {
		c.Network.Offline = true
		c.Updates.Check = true
	})
	offlineStatus := o.UpdateStatus()
	if !offlineStatus.Offline || !offlineStatus.CheckEnabled || !offlineStatus.Available || offlineStatus.LatestVersion != "1.5.0" {
		t.Fatalf("offline cached status = %+v", offlineStatus)
	}
	if _, err := o.CheckUpdates(ctx); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline manual check err = %v, want ErrOffline", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("offline check made a request: %d", calls.Load())
	}
}

func TestUpdatesOfflineMakesNoRequest(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(testManifest))
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.Network.Offline = true
	cfg.Updates.Check = true
	cfg.Updates.URL = srv.URL + "/latest.json"
	o := newUpdatesOrchestrator(t, cfg, nil, "1.4.2")

	status, err := o.CheckUpdates(ctx)
	if !errors.Is(err, ErrOffline) {
		t.Fatalf("CheckUpdates offline err = %v, want ErrOffline", err)
	}
	if !status.Offline || status.Available || status.CheckedAt != nil {
		t.Fatalf("offline status = %+v", status)
	}
	o.autoCheckUpdates(ctx)
	if calls.Load() != 0 {
		t.Fatalf("offline made %d requests, want 0", calls.Load())
	}
}

func TestUpdatesMissingManifest(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	cfg.Updates.Check = false
	cfg.Updates.URL = ""
	o := newUpdatesOrchestrator(t, cfg, nil, "1.4.2")

	status, err := o.CheckUpdates(ctx)
	if !errors.Is(err, ErrUpdatesUnavailable) {
		t.Fatalf("CheckUpdates without manifest err = %v, want ErrUpdatesUnavailable", err)
	}
	if status.ManifestConfigured {
		t.Fatalf("status = %+v, want no manifest", status)
	}
	if _, err := o.checkForUpdate(ctx, true); err != nil {
		t.Fatalf("automatic check without manifest: %v", err)
	}
}

func TestUpdatesRecordsFetchAndParseErrors(t *testing.T) {
	ctx := context.Background()
	var mode atomic.Int32 // 0: HTTP error, 1: invalid JSON, 2: valid
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			http.Error(w, "nope", http.StatusInternalServerError)
		case 1:
			_, _ = w.Write([]byte(`{not json`))
		default:
			_, _ = w.Write([]byte(testManifest))
		}
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.Updates.URL = srv.URL + "/latest.json"
	o := newUpdatesOrchestrator(t, cfg, nil, "1.4.2")
	sub, unsub := o.Bus().Subscribe()
	defer unsub()

	mode.Store(0)
	status, err := o.CheckUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckUpdates HTTP error returned error: %v", err)
	}
	if !strings.Contains(status.LastError, "HTTP 500") || status.CheckedAt == nil ||
		status.Available || status.LatestVersion != "" {
		t.Fatalf("HTTP error status = %+v", status)
	}
	waitUpdatesEvent(t, sub)

	mode.Store(1)
	status, err = o.CheckUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckUpdates parse error returned error: %v", err)
	}
	if !strings.Contains(status.LastError, "parse release manifest") {
		t.Fatalf("parse error status = %+v", status)
	}
	waitUpdatesEvent(t, sub)

	mode.Store(2)
	status, err = o.CheckUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckUpdates valid: %v", err)
	}
	if status.LastError != "" || status.LatestVersion != "1.5.0" || !status.Available {
		t.Fatalf("recovered status = %+v", status)
	}
	waitUpdatesEvent(t, sub)
	rs, err := o.st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState: %v", err)
	}
	if rs.LastError != "" || rs.LatestVersion != "1.5.0" {
		t.Fatalf("stored release state = %+v", rs)
	}
}

func TestUpdatesAutomaticGating(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(testManifest))
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.Updates.Check = true
	cfg.Updates.URL = srv.URL + "/latest.json"
	o := newUpdatesOrchestrator(t, cfg, nil, "1.4.2")

	status, err := o.checkForUpdate(ctx, true)
	if err != nil || !status.Available || calls.Load() != 1 {
		t.Fatalf("first automatic check = %+v, %v, calls %d", status, err, calls.Load())
	}
	if _, err := o.checkForUpdate(ctx, true); err != nil || calls.Load() != 1 {
		t.Fatalf("recent automatic check ran again: %v, calls %d", err, calls.Load())
	}
	// Once the daily interval has passed, another automatic check runs.
	o.releaseMu.Lock()
	o.release.CheckedAt = time.Now().UTC().Add(-updateInterval - time.Minute)
	o.releaseMu.Unlock()
	if _, err := o.checkForUpdate(ctx, true); err != nil || calls.Load() != 2 {
		t.Fatalf("stale automatic check: %v, calls %d", err, calls.Load())
	}
	setConfig(o, func(c *config.Config) { c.Updates.Check = false })
	if _, err := o.checkForUpdate(ctx, true); err != nil || calls.Load() != 2 {
		t.Fatalf("disabled automatic check ran: %v, calls %d", err, calls.Load())
	}
}

func TestUpdatesSettingsChangeKicksAndStartFetches(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(testManifest))
	}))
	defer srv.Close()

	// A settings change to updates.check wakes the loop.
	cfg := config.Defaults()
	cfg.Updates.URL = srv.URL + "/latest.json"
	st := newTestStore(t)
	o := newUpdatesOrchestrator(t, cfg, st, "1.4.2")
	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyUpdatesCheck: true}))
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if !view.Editable.UpdatesCheck.Value || view.Editable.UpdatesCheck.Source != "override" || !o.UpdateStatus().CheckEnabled {
		t.Fatalf("updates.check setting = %+v", view.Editable.UpdatesCheck)
	}
	select {
	case <-o.updateKick:
	case <-time.After(time.Second):
		t.Fatal("updates.check change did not kick the update loop")
	}
	// Turning offline off also kicks the loop.
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyNetworkOffline: true})); err != nil {
		t.Fatalf("set offline: %v", err)
	}
	select {
	case <-o.updateKick:
	default:
	}
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyNetworkOffline: false})); err != nil {
		t.Fatalf("clear offline: %v", err)
	}
	select {
	case <-o.updateKick:
	case <-time.After(time.Second):
		t.Fatal("leaving offline mode did not kick the update loop")
	}

	// StartUpdates runs an automatic check immediately when enabled.
	cfg2 := config.Defaults()
	cfg2.Updates.Check = true
	cfg2.Updates.URL = srv.URL + "/latest.json"
	st2 := newTestStore(t)
	o2 := newUpdatesOrchestrator(t, cfg2, st2, "1.4.2")
	sub, unsub := o2.Bus().Subscribe()
	defer unsub()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	o2.StartUpdates(runCtx)
	waitUpdatesEvent(t, sub)
	if calls.Load() != 1 {
		t.Fatalf("StartUpdates manifest requests = %d, want 1", calls.Load())
	}
	if status := o2.UpdateStatus(); !status.Available || status.LatestVersion != "1.5.0" {
		t.Fatalf("status after StartUpdates = %+v", status)
	}
}

func TestUpdatesStatusAvailability(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, tc := range []struct {
		name    string
		current string
		latest  string
		want    bool
	}{
		{"newer cached", "1.4.2", "1.5.0", true},
		{"same cached", "1.4.2", "1.4.2", false},
		{"older cached", "1.5.0", "1.4.2", false},
		{"invalid cached", "1.4.2", "dev", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "existing.db")
			writeTestStoreTemplate(t, path)
			st, err := store.Open(path, store.WithMigrationBackups(0))
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			if err := st.SaveReleaseState(ctx, model.ReleaseState{
				LatestVersion: tc.latest, ReleasedAt: now, CheckedAt: now,
				ReleaseURL: "https://example.test/r", InstallURL: "https://example.test/i",
			}); err != nil {
				t.Fatalf("SaveReleaseState: %v", err)
			}
			cfg := config.Defaults()
			cfg.Updates.URL = "https://example.test/latest.json"
			o := newUpdatesOrchestrator(t, cfg, st, tc.current)
			status := o.UpdateStatus()
			if status.Available != tc.want || status.CurrentVersion != tc.current ||
				status.LatestVersion != tc.latest || status.CheckedAt == nil ||
				!status.CheckedAt.Equal(now) {
				t.Fatalf("status = %+v, want available %v", status, tc.want)
			}
		})
	}
}
