//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/updates"
)

type updateTestConfig struct {
	configPath string
	dataDir    string
	dbPath     string
}

func newUpdateTestConfig(t *testing.T, extra string) updateTestConfig {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg-data"))
	env := updateTestConfig{
		configPath: filepath.Join(root, "config.toml"),
		dataDir:    filepath.Join(root, "data"),
		dbPath:     filepath.Join(root, "data", "delta-agent.db"),
	}
	body := fmt.Sprintf("[server]\ndb = %q\n\n[storage]\ndata_dir = %q\n\n%s",
		env.dbPath, env.dataDir, extra)
	writeFile(t, env.configPath, body)
	return env
}

func writeUpdateManifest(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "latest.json")
	writeFile(t, path, body)
	return path
}

func updateManifestJSON(version, releaseURL, installURL string) string {
	raw, _ := json.Marshal(map[string]any{
		"version":     version,
		"released_at": "2026-12-20T10:00:00Z",
		"release_url": releaseURL,
		"install_url": installURL,
	})
	return string(raw)
}

func fakeInstallScriptBinary(t *testing.T, content string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	exe := filepath.Join(dir, "delta-agent")
	if err := os.WriteFile(exe, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	if err := os.WriteFile(filepath.Join(dir, installStampName), []byte(hex.EncodeToString(sum[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, exe
}

func stubBuildInfo(info *debug.BuildInfo, ok bool) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) { return info, ok }
}

func runUpdateForTest(t *testing.T, opts updateOptions, d updateDeps) (string, string, error) {
	t.Helper()
	var out, errOut strings.Builder
	d.in = strings.NewReader("")
	d.out = &out
	d.errOut = &errOut
	err := updateCommand(context.Background(), opts, d)
	return out.String(), errOut.String(), err
}

func TestDetectInstallKinds(t *testing.T) {
	noBuild := stubBuildInfo(nil, false)

	dir, exe := fakeInstallScriptBinary(t, "#!/bin/sh\necho 1.4.2\n")
	if kind, gotDir := detectInstall(exe, noBuild, nil); kind != installScript || gotDir != dir {
		t.Fatalf("install-script detection = %q %q, want %q %q", kind, gotDir, installScript, dir)
	}

	// A stamp that does not match the binary is not an install-script install.
	mismatchDir := t.TempDir()
	mismatchExe := filepath.Join(mismatchDir, "delta-agent")
	if err := os.WriteFile(mismatchExe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(mismatchDir, installStampName), strings.Repeat("0", 64)+"\n")
	if kind, _ := detectInstall(mismatchExe, noBuild, nil); kind != installUnknown {
		t.Fatalf("mismatched stamp detection = %q, want unknown", kind)
	}

	// A symlink beside a matching stamp resolves to the real install folder.
	linkDir := t.TempDir()
	link := filepath.Join(linkDir, "delta-agent")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if kind, gotDir := detectInstall(link, noBuild, nil); kind != installScript || gotDir != dir {
		t.Fatalf("symlink detection = %q %q, want %q %q", kind, gotDir, installScript, dir)
	}

	for _, p := range []string{
		filepath.Join(t.TempDir(), "Cellar", "delta-agent", "1.5.0", "bin", "delta-agent"),
		filepath.Join(t.TempDir(), "opt", "homebrew", "bin", "delta-agent"),
		filepath.Join(t.TempDir(), "linuxbrew", ".linuxbrew", "bin", "delta-agent"),
	} {
		if kind, _ := detectInstall(p, noBuild, nil); kind != installHomebrew {
			t.Errorf("Homebrew detection for %q = %q", p, kind)
		}
	}

	goExe := filepath.Join(t.TempDir(), "delta-agent")
	if err := os.WriteFile(goExe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	info := &debug.BuildInfo{Main: debug.Module{
		Path: "deltaagent.app/delta-agent/cmd/delta-agent", Version: "v1.4.2",
	}}
	if kind, _ := detectInstall(goExe, stubBuildInfo(info, true), nil); kind != installGo {
		t.Fatalf("go install detection = %q, want %q", kind, installGo)
	}
	// A release archive unpacked by hand names the module version as well.
	archive := &debug.BuildInfo{Main: info.Main, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "9b3a1e8"}}}
	if kind, _ := detectInstall(goExe, stubBuildInfo(archive, true), nil); kind != installUnknown {
		t.Fatalf("release archive detection = %q, want %q", kind, installUnknown)
	}
	devel := &debug.BuildInfo{Main: debug.Module{
		Path: "deltaagent.app/delta-agent/cmd/delta-agent", Version: "(devel)",
	}}
	if kind, _ := detectInstall(goExe, stubBuildInfo(devel, true), nil); kind != installUnknown {
		t.Fatalf("devel build detection = %q, want unknown", kind)
	}
	other := &debug.BuildInfo{Main: debug.Module{Path: "example.test/other", Version: "v1.0.0"}}
	if kind, _ := detectInstall(goExe, stubBuildInfo(other, true), nil); kind != installUnknown {
		t.Fatalf("other module detection = %q, want unknown", kind)
	}
	if kind, _ := detectInstall(goExe, noBuild, nil); kind != installUnknown {
		t.Fatalf("unknown install detection = %q", kind)
	}
}

func TestUpdateCommandCheckFromLocalManifest(t *testing.T) {
	manifest := writeUpdateManifest(t, t.TempDir(), updateManifestJSON(
		"1.5.0", "https://example.test/releases/v1.5.0", "https://example.test/install.sh"))
	env := newUpdateTestConfig(t, "[network]\noffline = true\n")
	noInstall := func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("check ran the installer")
		return nil
	}

	out, _, err := runUpdateForTest(t, updateOptions{check: true, manifest: manifest, config: env.configPath}, updateDeps{
		version: "1.4.2", runInstall: noInstall,
	})
	if err != nil {
		t.Fatalf("check available: %v", err)
	}
	for _, want := range []string{
		"Delta Agent 1.5.0 is available (you have 1.4.2).",
		"Release notes: https://example.test/releases/v1.5.0",
		"Upgrade with: delta-agent update",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check output = %q, want %q", out, want)
		}
	}

	out, _, err = runUpdateForTest(t, updateOptions{check: true, manifest: manifest, config: env.configPath}, updateDeps{
		version: "1.5.0", runInstall: noInstall,
	})
	if err != nil || !strings.Contains(out, "Delta Agent 1.5.0 is up to date.") {
		t.Fatalf("check up to date = %q, %v", out, err)
	}

	out, _, err = runUpdateForTest(t, updateOptions{check: true, manifest: manifest, config: env.configPath}, updateDeps{
		version: "1.6.0", runInstall: noInstall,
	})
	if err != nil || !strings.Contains(out, "Delta Agent 1.6.0 is newer than 1.5.0; nothing to do.") {
		t.Fatalf("check older = %q, %v", out, err)
	}

	// An older version asked for by name is not installed, and not a success.
	_, _, err = runUpdateForTest(t, updateOptions{version: "1.5.0", manifest: manifest, config: env.configPath}, updateDeps{
		version: "1.6.0", runInstall: noInstall,
	})
	if err == nil || !strings.Contains(err.Error(), "install.sh --version 1.5.0") {
		t.Fatalf("named older version = %v, want how to go back", err)
	}

	out, _, err = runUpdateForTest(t, updateOptions{check: true, version: "1.4.9", manifest: manifest, config: env.configPath}, updateDeps{
		version: "1.4.2", runInstall: noInstall,
	})
	if err != nil || !strings.Contains(out, "Delta Agent 1.4.9 is available (you have 1.4.2).") {
		t.Fatalf("check pinned version = %q, %v", out, err)
	}
}

func TestUpdateCommandNoManifestURL(t *testing.T) {
	env := newUpdateTestConfig(t, "")
	_, _, err := runUpdateForTest(t, updateOptions{config: env.configPath}, updateDeps{
		version: "1.4.2",
		runInstall: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			t.Fatal("install ran without a manifest")
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "no release manifest URL") ||
		!strings.Contains(err.Error(), "--manifest") {
		t.Fatalf("no manifest error = %v", err)
	}
}

func TestUpdateCommandOfflineRefusesHTTP(t *testing.T) {
	var calls atomic.Int32
	manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(updateManifestJSON("1.5.0", "https://example.test/r", "https://example.test/install.sh")))
	}))
	defer manifestSrv.Close()
	env := newUpdateTestConfig(t, fmt.Sprintf("[network]\noffline = true\n\n[updates]\nurl = %q\n", manifestSrv.URL+"/latest.json"))
	noInstall := func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("install ran offline")
		return nil
	}

	for _, opts := range []updateOptions{
		{check: true, config: env.configPath},
		{config: env.configPath, from: t.TempDir()},
	} {
		_, _, err := runUpdateForTest(t, opts, updateDeps{version: "1.4.2", runInstall: noInstall})
		if !errors.Is(err, errUpdateOffline) {
			t.Fatalf("offline update err = %v, want errUpdateOffline", err)
		}
		if !strings.Contains(err.Error(), "offline mode is on") || !strings.Contains(err.Error(), "Settings › Server") {
			t.Errorf("offline error = %v", err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("offline update made %d requests, want 0", calls.Load())
	}
}

func TestUpdateCommandOfflineRefusesRemoteInstallerAndFrom(t *testing.T) {
	manifest := writeUpdateManifest(t, t.TempDir(), updateManifestJSON(
		"1.5.0", "https://example.test/releases/v1.5.0", "https://example.test/install.sh"))
	env := newUpdateTestConfig(t, "[network]\noffline = true\n")
	_, exe := fakeInstallScriptBinary(t, "#!/bin/sh\necho 1.4.2\n")
	noInstall := func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("offline update ran the installer")
		return nil
	}
	d := updateDeps{
		version: "1.4.2", exePath: exe, buildInfo: stubBuildInfo(nil, false), runInstall: noInstall,
	}

	// The manifest's install_url is remote and no local --from was given.
	if _, _, err := runUpdateForTest(t, updateOptions{manifest: manifest, config: env.configPath}, d); !errors.Is(err, errUpdateOffline) {
		t.Fatalf("offline remote installer err = %v, want errUpdateOffline", err)
	}
	// An HTTP --from is refused before the manifest is even loaded.
	if _, _, err := runUpdateForTest(t, updateOptions{
		manifest: manifest, from: "https://example.test/release", config: env.configPath,
	}, d); !errors.Is(err, errUpdateOffline) {
		t.Fatalf("offline remote --from err = %v, want errUpdateOffline", err)
	}
}

func TestUpdateCommandOfflineFromStoredSetting(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(updateManifestJSON("1.5.0", "https://example.test/r", "https://example.test/install.sh")))
	}))
	defer manifestSrv.Close()
	env := newUpdateTestConfig(t, fmt.Sprintf("[updates]\nurl = %q\n", manifestSrv.URL+"/latest.json"))

	st, err := store.Open(env.dbPath, store.WithMigrationBackups(0))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{{
		Key: config.KeyNetworkOffline, Value: json.RawMessage("true"),
	}}}); err != nil {
		t.Fatalf("ApplySettingsChange: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	_, _, err = runUpdateForTest(t, updateOptions{check: true, config: env.configPath}, updateDeps{
		version: "1.4.2",
		runInstall: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			t.Fatal("install ran offline")
			return nil
		},
	})
	if !errors.Is(err, errUpdateOffline) {
		t.Fatalf("stored offline update err = %v, want errUpdateOffline", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("stored offline update made %d requests, want 0", calls.Load())
	}
}

func TestUpdateCommandLocalInstallOffline(t *testing.T) {
	manifest := writeUpdateManifest(t, t.TempDir(), updateManifestJSON(
		"1.5.0", "https://example.test/releases/v1.5.0", "https://example.test/install.sh"))
	fromDir := t.TempDir()
	installerPath := filepath.Join(fromDir, "install.sh")
	if err := os.WriteFile(installerPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := newUpdateTestConfig(t, "[network]\noffline = true\n")
	installDir, exe := fakeInstallScriptBinary(t, "#!/bin/sh\necho 1.4.2\n")

	var (
		called       int
		gotInstaller string
		gotArgs      []string
	)
	d := updateDeps{
		version:   "1.4.2",
		exePath:   exe,
		buildInfo: stubBuildInfo(nil, false),
		runInstall: func(ctx context.Context, installer string, args []string, in io.Reader, out, errOut io.Writer) error {
			called++
			gotInstaller = installer
			gotArgs = append([]string(nil), args...)
			return nil
		},
	}
	out, _, err := runUpdateForTest(t, updateOptions{
		manifest: manifest, from: fromDir, config: env.configPath,
	}, d)
	if err != nil {
		t.Fatalf("local install offline: %v", err)
	}
	if called != 1 {
		t.Fatalf("installer runs = %d, want 1", called)
	}
	if gotInstaller != installerPath {
		t.Fatalf("installer = %q, want %q", gotInstaller, installerPath)
	}
	wantArgs := []string{"--version", "1.5.0", "--dir", installDir, "--from", fromDir}
	if strings.Join(gotArgs, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("installer args = %q, want %q", gotArgs, wantArgs)
	}
	for _, want := range []string{
		"Installed Delta Agent 1.5.0 in " + installDir + " (was 1.4.2).",
		"Restart the server so it runs the new version",
		"A running server keeps the old version until it is restarted.",
		"built-in terminal host keeps its old code",
		"Upgrade runners separately.",
		"What changed: https://example.test/releases/v1.5.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("install output = %q, want %q", out, want)
		}
	}

	// --dir picks another folder instead of the binary's directory.
	customDir := t.TempDir()
	gotArgs = nil
	called = 0
	if _, _, err := runUpdateForTest(t, updateOptions{
		manifest: manifest, from: fromDir, dir: customDir, config: env.configPath,
	}, d); err != nil {
		t.Fatalf("local install with --dir: %v", err)
	}
	wantArgs = []string{"--version", "1.5.0", "--dir", customDir, "--from", fromDir}
	if called != 1 || strings.Join(gotArgs, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("installer with --dir = %d %q, want %q", called, gotArgs, wantArgs)
	}
}

func TestUpdateCommandHTTPManifestAndInstaller(t *testing.T) {
	const installerScript = "#!/bin/sh\necho installer \"$@\"\n"
	var manifestCalls, installerCalls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			manifestCalls.Add(1)
			_, _ = w.Write([]byte(updateManifestJSON("1.5.0", "https://example.test/releases/v1.5.0", srv.URL+"/install.sh")))
		case "/install.sh":
			installerCalls.Add(1)
			_, _ = w.Write([]byte(installerScript))
		case "/missing-install.sh":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := newUpdateTestConfig(t, fmt.Sprintf("[updates]\nurl = %q\n", srv.URL+"/latest.json"))
	installDir, exe := fakeInstallScriptBinary(t, "#!/bin/sh\necho 1.4.2\n")

	var (
		called       int
		gotInstaller string
		gotContent   string
		gotArgs      []string
	)
	d := updateDeps{
		version:   "1.4.2",
		exePath:   exe,
		buildInfo: stubBuildInfo(nil, false),
		runInstall: func(ctx context.Context, installer string, args []string, in io.Reader, out, errOut io.Writer) error {
			called++
			gotInstaller = installer
			raw, err := os.ReadFile(installer)
			if err != nil {
				return err
			}
			gotContent = string(raw)
			gotArgs = append([]string(nil), args...)
			return nil
		},
	}
	out, _, err := runUpdateForTest(t, updateOptions{config: env.configPath}, d)
	if err != nil {
		t.Fatalf("HTTP install: %v", err)
	}
	if manifestCalls.Load() != 1 || installerCalls.Load() != 1 || called != 1 {
		t.Fatalf("calls manifest=%d installer=%d runInstall=%d", manifestCalls.Load(), installerCalls.Load(), called)
	}
	if filepath.Base(gotInstaller) != "install.sh" || gotContent != installerScript {
		t.Fatalf("downloaded installer = %q %q", gotInstaller, gotContent)
	}
	wantArgs := []string{"--version", "1.5.0", "--dir", installDir}
	if strings.Join(gotArgs, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("installer args = %q, want %q", gotArgs, wantArgs)
	}
	if !strings.Contains(out, "Installed Delta Agent 1.5.0 in "+installDir+" (was 1.4.2).") {
		t.Fatalf("install output = %q", out)
	}

	// A failed installer download is reported before anything runs.
	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest.json" {
			_, _ = w.Write([]byte(updateManifestJSON("1.5.0", "https://example.test/releases/v1.5.0", "http://"+r.Host+"/missing-install.sh")))
			return
		}
		http.NotFound(w, r)
	}))
	defer badServer.Close()
	envBad := newUpdateTestConfig(t, fmt.Sprintf("[updates]\nurl = %q\n", badServer.URL+"/latest.json"))
	called = 0
	_, _, err = runUpdateForTest(t, updateOptions{config: envBad.configPath}, d)
	if err == nil || !strings.Contains(err.Error(), "download installer") || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("failed installer download err = %v", err)
	}
	if called != 0 {
		t.Fatalf("installer ran after a failed download")
	}
}

func TestUpdateCommandManifestErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		code int
		want string
	}{
		{"HTTP error", "", http.StatusInternalServerError, "HTTP 500"},
		{"invalid JSON", "{", http.StatusOK, "parse release manifest"},
		{"invalid manifest", `{"version":"not-semver"}`, http.StatusOK, "manifest version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			env := newUpdateTestConfig(t, fmt.Sprintf("[updates]\nurl = %q\n", srv.URL+"/latest.json"))
			_, _, err := runUpdateForTest(t, updateOptions{check: true, config: env.configPath}, updateDeps{
				version: "1.4.2",
				runInstall: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
					t.Fatal("install ran after manifest failure")
					return nil
				},
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("manifest error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestUpdateCommandInstallGuidance(t *testing.T) {
	manifest := writeUpdateManifest(t, t.TempDir(), updateManifestJSON(
		"1.5.0", "https://example.test/releases/v1.5.0", "https://example.test/install.sh"))
	env := newUpdateTestConfig(t, "[network]\noffline = true\n")
	noInstall := func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("guidance ran the installer")
		return nil
	}
	realExe := filepath.Join(t.TempDir(), "delta-agent")
	if err := os.WriteFile(realExe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("Homebrew", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "Cellar", "delta-agent", "1.4.2", "bin", "delta-agent")
		_, _, err := runUpdateForTest(t, updateOptions{config: env.configPath, manifest: manifest}, updateDeps{
			version: "1.4.2", exePath: exe, buildInfo: stubBuildInfo(nil, false), runInstall: noInstall,
		})
		if err == nil || !strings.Contains(err.Error(), "Homebrew manages") ||
			!strings.Contains(err.Error(), "brew upgrade delta-agent") {
			t.Fatalf("Homebrew guidance err = %v", err)
		}
	})

	t.Run("go install", func(t *testing.T) {
		info := &debug.BuildInfo{Main: debug.Module{
			Path: "deltaagent.app/delta-agent/cmd/delta-agent", Version: "v1.4.2",
		}}
		_, _, err := runUpdateForTest(t, updateOptions{config: env.configPath, manifest: manifest}, updateDeps{
			version: "1.4.2", exePath: realExe, buildInfo: stubBuildInfo(info, true), runInstall: noInstall,
		})
		if err == nil || !strings.Contains(err.Error(), "go install built") ||
			!strings.Contains(err.Error(), "go install deltaagent.app/delta-agent/cmd/delta-agent@v1.5.0") {
			t.Fatalf("go install guidance err = %v", err)
		}
	})

	t.Run("unknown with links", func(t *testing.T) {
		_, _, err := runUpdateForTest(t, updateOptions{config: env.configPath, manifest: manifest}, updateDeps{
			version: "1.4.2", exePath: realExe, buildInfo: stubBuildInfo(nil, false), runInstall: noInstall,
		})
		if err == nil || !strings.Contains(err.Error(), "could not tell how") ||
			!strings.Contains(err.Error(), "install.sh again") ||
			!strings.Contains(err.Error(), "https://example.test/releases/v1.5.0") {
			t.Fatalf("unknown guidance err = %v", err)
		}
	})

	t.Run("unknown without links", func(t *testing.T) {
		bareManifest := writeUpdateManifest(t, t.TempDir(), `{"version":"1.5.0"}`)
		envBare := newUpdateTestConfig(t, "[network]\noffline = true\n")
		_, _, err := runUpdateForTest(t, updateOptions{config: envBare.configPath, manifest: bareManifest}, updateDeps{
			version: "1.4.2", exePath: realExe, buildInfo: stubBuildInfo(nil, false), runInstall: noInstall,
		})
		if err == nil || !strings.Contains(err.Error(), "could not tell how") ||
			!strings.Contains(err.Error(), "replacing the binary from the release page") {
			t.Fatalf("unknown guidance without links err = %v", err)
		}
	})
}

// Before the first stable release the manifest answers 404: a version asked
// for by name still installs, and nothing is picked without one.
func TestUpdateCommandBeforeFirstStableRelease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0.1.0-rc.2/install.sh" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("#!/bin/sh\n"))
	}))
	defer srv.Close()
	env := newUpdateTestConfig(t, fmt.Sprintf("[updates]\nurl = %q\n", srv.URL+"/latest.json"))
	dir := t.TempDir()
	exe := filepath.Join(dir, "delta-agent")
	writeFile(t, exe, "binary")
	sum, err := sha256File(exe)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, installStampName), sum)
	var installed []string
	deps := updateDeps{
		version: "0.1.0-rc.1", exePath: exe,
		runInstall: func(_ context.Context, _ string, args []string, _ io.Reader, _, _ io.Writer) error {
			installed = args
			return nil
		},
		releaseManifest: func(manifestURL, version string) (updates.Manifest, bool) {
			return updates.Manifest{Version: version, InstallURL: srv.URL + "/v" + version + "/install.sh"},
				manifestURL == srv.URL+"/latest.json"
		},
	}
	if _, _, err := runUpdateForTest(t, updateOptions{config: env.configPath}, deps); !errors.Is(err, updates.ErrNoRelease) || installed != nil {
		t.Fatalf("without --version: err %v, installed %v", err, installed)
	}
	if _, _, err := runUpdateForTest(t, updateOptions{config: env.configPath, version: "v0.1.0-rc.2"}, deps); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(installed, " "), "--version 0.1.0-rc.2 --dir "+dir; got != want {
		t.Errorf("installer ran with %q, want %q", got, want)
	}
}
