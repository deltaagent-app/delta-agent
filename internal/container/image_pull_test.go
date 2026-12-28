//go:build unix

package container

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// A private base image's registry and its stored login in these tests.
const privateBase = "registry.example.com:5000/acme/base:1"

// fakeDockerd is a Docker daemon's API on a unix socket: it records each
// pull and answers it as mode says, adding the image to the fake
// engine's store when it succeeds.
type fakeDockerd struct {
	sock  string
	store string
	mode  string // "" pulls; "stream" fails in the stream; "status" fails with 404
	mu    sync.Mutex
	pulls []dockerdPull
}

type dockerdPull struct {
	fromImage, tag, auth string
}

func newFakeDockerd(t *testing.T, store string) *fakeDockerd {
	t.Helper()
	d := &fakeDockerd{sock: filepath.Join(t.TempDir(), "docker.sock"), store: store}
	ln, err := net.Listen("unix", d.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(d.serve)}}
	srv.Start()
	t.Cleanup(srv.Close)
	t.Setenv("FAKE_DOCKER_HOST", "unix://"+d.sock)
	return d
}

func (d *fakeDockerd) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/images/create" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	d.mu.Lock()
	d.pulls = append(d.pulls, dockerdPull{q.Get("fromImage"), q.Get("tag"), r.Header.Get("X-Registry-Auth")})
	mode := d.mode
	d.mu.Unlock()
	image := q.Get("fromImage") + ":" + q.Get("tag")
	switch mode {
	case "status":
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"message":"pull access denied for %s, repository does not exist or may require 'docker login'"}`, q.Get("fromImage"))
		return
	case "stream":
		fmt.Fprintf(w, "{\"status\":\"Pulling from %s\",\"id\":\"1\"}\n", q.Get("fromImage"))
		// A careless registry echoes what it was sent.
		fmt.Fprintf(w, "{\"errorDetail\":{\"message\":\"unauthorized: bad credentials %s\"},\"error\":\"unauthorized\"}\n", privatePassword)
		return
	}
	for _, m := range []string{
		`{"status":"Pulling from acme/base","id":"1"}`,
		`{"status":"Downloading","progressDetail":{"current":1,"total":2},"progress":"[=>  ]","id":"abc"}`,
		`{"status":"Pull complete","id":"abc"}`,
		`{"status":"Status: Downloaded newer image for ` + image + `"}`,
	} {
		fmt.Fprintln(w, m)
	}
	os.WriteFile(filepath.Join(d.store, storeKey(image)), []byte("sha256:pulled\n"), 0o644)
}

func (d *fakeDockerd) seen() []dockerdPull {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]dockerdPull{}, d.pulls...)
}

// decodeRegistryAuth reads an X-Registry-Auth header as the daemon does.
func decodeRegistryAuth(t *testing.T, h string) map[string]string {
	t.Helper()
	raw, err := base64.URLEncoding.DecodeString(h)
	if err != nil {
		t.Fatalf("X-Registry-Auth %q: %v", h, err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func withServerUser(t *testing.T, name string) {
	old := serverUser
	serverUser = func() string { return name }
	t.Cleanup(func() { serverUser = old })
}

// A project's named image on a registry with a stored login is pulled by
// the Docker engine itself, asked through its API with the login in that
// request's header only: not in any argument, file or log line. The layer
// is then built on the image already there.
func TestEnsureImagePullsPrivateImageWithLogin(t *testing.T) {
	rt, store, calls := fakeEngine(t)
	d := newFakeDockerd(t, store)
	ctx := context.Background()
	plan, err := ResolveImage(ctx, ImageRequest{Source: SourceImage, Image: privateBase})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	var asked []string
	scratch := filepath.Join(t.TempDir(), "build")
	opts := BuildOptions{Out: &log, ScratchDir: scratch, Logins: loginsOf("registry.example.com:5000", &asked)}
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	pulls := d.seen()
	if len(pulls) != 1 || pulls[0].fromImage != "registry.example.com:5000/acme/base" || pulls[0].tag != "1" {
		t.Fatalf("engine API pulls = %+v", pulls)
	}
	if auth := decodeRegistryAuth(t, pulls[0].auth); auth["username"] != privateUser || auth["password"] != privatePassword ||
		auth["serveraddress"] != "registry.example.com:5000" {
		t.Errorf("X-Registry-Auth = %v", auth)
	}
	got := calls()
	if len(got) != 3 || !strings.HasPrefix(got[0], "build -t "+BuiltinImage()) || got[1] != "context inspect --format {{json .Endpoints.docker}}" ||
		!strings.HasPrefix(got[2], "build -t "+plan.Image) {
		t.Fatalf("engine calls =\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(log.String(), "== pulling "+privateBase+" with the registry login of "+privateUser+" for registry.example.com:5000") ||
		!strings.Contains(log.String(), "abc: Pull complete") || strings.Contains(log.String(), "[=>") {
		t.Errorf("build log:\n%s", log.String())
	}
	if leaks(strings.Join(got, "\n")) || leaks(log.String()) {
		t.Error("the password reached the engine's arguments or the log")
	}
	if entries, _ := os.ReadDir(scratch); len(entries) != 0 {
		t.Errorf("left in the scratch folder: %v", entries)
	}
	if strings.Join(asked, " ") != "registry.example.com:5000" {
		t.Errorf("logins asked for %v", asked)
	}

	// Ready now: nothing is asked again.
	if err := EnsureImage(ctx, rt, plan, opts); err != nil || len(d.seen()) != 1 {
		t.Errorf("second start: %v, pulls %d", err, len(d.seen()))
	}
}

// Docker Hub's login may be stored under any of its names; an image named
// without a registry is Docker Hub's.
func TestPullDockerHubLogin(t *testing.T) {
	rt, store, _ := fakeEngine(t)
	d := newFakeDockerd(t, store)
	logins := func(_ context.Context, registry string) (*RegistryLogin, error) {
		if registry == "index.docker.io" {
			return &RegistryLogin{Username: privateUser, Password: privatePassword}, nil
		}
		return nil, nil
	}
	if err := Pull(context.Background(), rt, "acme/private", BuildOptions{Logins: logins}); err != nil {
		t.Fatal(err)
	}
	pulls := d.seen()
	if len(pulls) != 1 || pulls[0].fromImage != "acme/private" || pulls[0].tag != "latest" {
		t.Fatalf("pulls = %+v", pulls)
	}
	if auth := decodeRegistryAuth(t, pulls[0].auth); auth["serveraddress"] != "https://index.docker.io/v1/" || auth["username"] != privateUser {
		t.Errorf("X-Registry-Auth = %v", auth)
	}
}

// A refused login says so, by username, and the registry's echo of the
// password is taken out of the error.
func TestPullLoginRefused(t *testing.T) {
	for _, mode := range []string{"stream", "status"} {
		t.Run(mode, func(t *testing.T) {
			rt, store, _ := fakeEngine(t)
			d := newFakeDockerd(t, store)
			d.mode = mode
			var asked []string
			err := Pull(context.Background(), rt, privateBase, BuildOptions{Logins: loginsOf("registry.example.com:5000", &asked)})
			if err == nil || !strings.Contains(err.Error(), "the registry registry.example.com:5000 refused the registry login of "+privateUser) {
				t.Fatalf("err = %v", err)
			}
			if leaks(err.Error()) {
				t.Errorf("the error holds the password: %v", err)
			}
		})
	}
}

// What the engine prints during a pull with a login reaches the log
// without the password, even when a registry's answer echoes it.
func TestPullLogRedacted(t *testing.T) {
	rt, _, _ := fakeEngine(t)
	rt.Name = Podman
	t.Setenv("FAKE_PULL_FAIL", "Error: reading manifest: unauthorized: bad credentials "+privateUser+":"+privatePassword)
	var log bytes.Buffer
	var asked []string
	err := Pull(context.Background(), rt, privateBase, BuildOptions{Out: &log, ScratchDir: t.TempDir(), Logins: loginsOf("registry.example.com:5000", &asked)})
	if err == nil || leaks(err.Error()) || leaks(log.String()) || !strings.Contains(log.String(), "bad credentials "+privateUser+":[registry password]") {
		t.Fatalf("err = %v\nlog:\n%s", err, log.String())
	}
}

// Podman gets the login in an auth file of its own for the one pull:
// owner-only, in a private folder, holding only that registry, removed
// afterwards; its arguments name the file, never the login.
func TestPodmanPullWithAuthFile(t *testing.T) {
	rt, store, calls := fakeEngine(t)
	rt.Name = Podman
	var log bytes.Buffer
	var asked []string
	scratch := filepath.Join(t.TempDir(), "build")
	err := Pull(context.Background(), rt, privateBase, BuildOptions{Out: &log, ScratchDir: scratch, Logins: loginsOf("registry.example.com:5000", &asked)})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	got := calls()
	if len(got) != 1 || !strings.HasPrefix(got[0], "pull --authfile "+scratch+"/auth-") || !strings.HasSuffix(got[0], "/auth.json "+privateBase) {
		t.Fatalf("calls = %q", got)
	}
	auth, _ := os.ReadFile(filepath.Join(store, storeKey(privateBase)+".auth"))
	var file struct {
		Auths map[string]struct{ Auth string } `json:"auths"`
	}
	if err := json.Unmarshal(auth, &file); err != nil || len(file.Auths) != 1 ||
		file.Auths["registry.example.com:5000"].Auth != base64.StdEncoding.EncodeToString([]byte(privateUser+":"+privatePassword)) {
		t.Errorf("auth file = %s (%v)", auth, err)
	}
	for suffix, want := range map[string]string{".authmode": "-rw-------", ".authdirmode": "drwx------"} {
		if b, _ := os.ReadFile(filepath.Join(store, storeKey(privateBase)+suffix)); strings.TrimSpace(string(b)) != want {
			t.Errorf("auth file%s = %q, want %s", suffix, b, want)
		}
	}
	if entries, _ := os.ReadDir(scratch); len(entries) != 0 {
		t.Errorf("auth folder left behind: %v", entries)
	}
	if leaks(strings.Join(got, "\n")) || leaks(log.String()) {
		t.Error("the password reached the engine's arguments or the log")
	}
}

// Without a stored login the engine pulls with its own, as before; when
// the registry refuses, the error names it and both ways to give a login,
// as which user.
func TestPullRefusedSaysWhatToDo(t *testing.T) {
	withServerUser(t, "operator")
	for _, engine := range []string{Docker, Podman} {
		t.Run(engine, func(t *testing.T) {
			rt, _, calls := fakeEngine(t)
			rt.Name = engine
			t.Setenv("FAKE_PULL_FAIL", "Error response from daemon: Head \"https://registry.example.com:5000/v2/acme/base/manifests/1\": unauthorized")
			var asked []string
			err := Pull(context.Background(), rt, privateBase, BuildOptions{Logins: loginsOf("ghcr.io", &asked)})
			want := "the image needs a login for registry.example.com:5000 (or is not there): add a registry login for registry.example.com:5000 " +
				"under Settings, Registry logins, or sign the engine in as operator, the user the server runs as: " + engine + " login registry.example.com:5000"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v", err)
			}
			if got := calls(); len(got) != 1 || got[0] != "pull "+privateBase {
				t.Errorf("calls = %q", got)
			}
		})
	}
	// A failure that is not a refusal gets no hint.
	rt, _, _ := fakeEngine(t)
	t.Setenv("FAKE_PULL_FAIL", "Error response from daemon: manifest for acme/base:9 not found: manifest unknown")
	if err := Pull(context.Background(), rt, "acme/base:9", BuildOptions{}); err == nil || strings.Contains(err.Error(), "login") {
		t.Errorf("err = %v", err)
	}
}

// A login that cannot be looked up (a locked secrets key), or given to an
// engine that is not on a unix socket, leaves the pull to the engine's own
// login; the reason is given only if the registry refuses.
func TestPullFallsBackToEngineLogin(t *testing.T) {
	withServerUser(t, "operator")
	locked := errors.New("the registry login for registry.example.com:5000 cannot be opened: secrets locked")
	t.Run("lookup fails", func(t *testing.T) {
		rt, _, calls := fakeEngine(t)
		logins := func(context.Context, string) (*RegistryLogin, error) { return nil, locked }
		if err := Pull(context.Background(), rt, privateBase, BuildOptions{Logins: logins}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_PULL_FAIL", "Error: unauthorized: authentication required")
		err := Pull(context.Background(), rt, privateBase, BuildOptions{Logins: logins})
		if err == nil || !strings.Contains(err.Error(), locked.Error()+"; or sign the engine in as operator, the user the server runs as: docker login registry.example.com:5000") {
			t.Fatalf("err = %v", err)
		}
		if got := calls(); len(got) != 2 || got[1] != "pull "+privateBase {
			t.Errorf("calls = %q", got)
		}
	})
	t.Run("engine not on a unix socket", func(t *testing.T) {
		rt, _, calls := fakeEngine(t)
		t.Setenv("FAKE_DOCKER_HOST", "ssh://build@example.com")
		t.Setenv("FAKE_PULL_FAIL", "Error response from daemon: unauthorized")
		var asked []string
		err := Pull(context.Background(), rt, privateBase, BuildOptions{Logins: loginsOf("registry.example.com:5000", &asked)})
		if err == nil || !strings.Contains(err.Error(), "the stored registry login for registry.example.com:5000 cannot be given to this engine: "+
			"its endpoint ssh://build@example.com is not a unix socket; or sign the engine in as operator") {
			t.Fatalf("err = %v", err)
		}
		if got := calls(); len(got) != 2 || got[1] != "pull "+privateBase {
			t.Errorf("calls = %q", got)
		}
	})
}

// A devcontainer's Dockerfile build: its FROM on a registry with a stored
// login is pulled first with it, so the build finds it; --pull then pulls
// the other bases with the engine's own login and builds without --pull.
// Without a stored login the build runs as before.
func TestBuildBasePullsPrivateFromFirst(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "args": {"TAG": "1"}}}`,
		".devcontainer/Dockerfile": "ARG TAG=0\nFROM registry.example.com:5000/acme/base:${TAG} AS base\n" +
			"FROM golang:1.23 AS tools\nFROM base\nCOPY --from=tools /usr/local/go /usr/local/go\n",
	})
	ctx := context.Background()
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	build := func(t *testing.T, calls []string) string {
		t.Helper()
		for _, c := range calls {
			if strings.HasPrefix(c, "build -t "+plan.Base) {
				return c
			}
		}
		t.Fatalf("no base build in\n%s", strings.Join(calls, "\n"))
		return ""
	}

	t.Run("stored login", func(t *testing.T) {
		rt, store, calls := fakeEngine(t)
		d := newFakeDockerd(t, store)
		var log bytes.Buffer
		var asked []string
		opts := BuildOptions{Out: &log, ScratchDir: filepath.Join(t.TempDir(), "build"), Logins: loginsOf("registry.example.com:5000", &asked)}
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		if pulls := d.seen(); len(pulls) != 1 || pulls[0].fromImage != "registry.example.com:5000/acme/base" || pulls[0].tag != "1" {
			t.Fatalf("pulls = %+v", pulls)
		}
		if b := build(t, calls()); strings.Contains(b, "--pull") {
			t.Errorf("build = %s", b)
		}
		before := len(calls())

		opts.Pull = true
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		if len(d.seen()) != 2 {
			t.Errorf("--pull did not pull the private base again: %+v", d.seen())
		}
		got := calls()[before:]
		var engine []string
		for _, c := range got {
			if strings.HasPrefix(c, "pull ") {
				engine = append(engine, c)
			}
		}
		if len(engine) != 1 || engine[0] != "pull golang:1.23" {
			t.Errorf("engine pulls = %q", engine)
		}
		if b := build(t, got); strings.Contains(b, "--pull") || !strings.Contains(b, "--no-cache") {
			t.Errorf("build = %s", b)
		}
		if leaks(strings.Join(calls(), "\n")) || leaks(log.String()) {
			t.Error("the password reached the engine's arguments or the log")
		}
	})

	t.Run("no stored login", func(t *testing.T) {
		rt, _, calls := fakeEngine(t)
		var asked []string
		opts := BuildOptions{ScratchDir: filepath.Join(t.TempDir(), "build"), Pull: true, Logins: loginsOf("ghcr.io", &asked)}
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatal(err)
		}
		for _, c := range calls() {
			if strings.HasPrefix(c, "pull ") {
				t.Errorf("pulled before the build: %s", c)
			}
		}
		if b := build(t, calls()); !strings.Contains(b, "--pull --no-cache") {
			t.Errorf("build = %s", b)
		}
	})

	t.Run("refused", func(t *testing.T) {
		withServerUser(t, "operator")
		rt, store, _ := fakeEngine(t)
		if err := os.WriteFile(filepath.Join(store, storeKey(BuiltinImage())), []byte("sha256:builtin\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_BUILD_FAIL", "Step 1/4 : FROM registry.example.com:5000/acme/base:1 AS base\n"+
			"pull access denied for registry.example.com:5000/acme/base, repository does not exist or may require 'docker login'")
		err := EnsureImage(ctx, rt, plan, BuildOptions{ScratchDir: filepath.Join(t.TempDir(), "build")})
		want := "a registry refused to let the build pull registry.example.com:5000/acme/base:1: the image needs a login for " +
			"registry.example.com:5000 (or is not there): add a registry login for registry.example.com:5000 under Settings, Registry logins, " +
			"or sign the engine in as operator, the user the server runs as: docker login registry.example.com:5000"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v", err)
		}
	})
}
