//go:build unix

package container

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLivePrivateBaseImage builds project images whose base is on a
// registry that wants a login, with the engine on this machine.
// The registry is served here over plain http on 127.0.0.1 (which Docker
// takes as insecure by default; Podman is told so through
// CONTAINERS_REGISTRIES_CONF), holds debian:bookworm-slim as saved from the
// engine at acme/base:1, and grants a Bearer token only to the login, as
// ghcr.io does. Without a stored login the build fails saying what to do;
// with one, a named image and a Dockerfile's FROM build, also with --pull.
// Afterwards the engine has kept no login (a pull without one is refused
// again), its own login files are unchanged, and neither the build log nor
// the images hold the password. Skipped unless CONTAINER_LIVE names the
// engine:
//
//	CONTAINER_LIVE=docker go test -run TestLivePrivateBaseImage -timeout 60m ./internal/container
func TestLivePrivateBaseImage(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to build real images")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()
	rt, err := Find(ctx, engine)
	if err != nil {
		t.Fatal(err)
	}
	const source = "debian:bookworm-slim"
	if ok, err := ImageExists(ctx, rt, source); err != nil {
		t.Fatal(err)
	} else if !ok {
		if err := Pull(ctx, rt, source, BuildOptions{Out: testWriter{t}}); err != nil {
			t.Fatal(err)
		}
	}
	reg := savedRegistry(t, ctx, rt, source)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(reg.serve)}}
	srv.Start()
	defer srv.Close()
	reg.host = ln.Addr().String()
	if rt.Name == Podman {
		conf := filepath.Join(t.TempDir(), "registries.conf")
		write(t, filepath.Dir(conf), map[string]string{"registries.conf": fmt.Sprintf(
			"unqualified-search-registries = [\"docker.io\"]\n\n[[registry]]\nlocation = %q\ninsecure = true\n", reg.host)})
		t.Setenv("CONTAINERS_REGISTRIES_CONF", conf)
	}
	private := reg.host + "/acme/base:1"
	engineOut := func(args ...string) string {
		t.Helper()
		b, err := exec.CommandContext(ctx, rt.Binary, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", rt.Name, strings.Join(args, " "), err, b)
		}
		return string(b)
	}
	var made []string
	rmi := func(images ...string) {
		for _, image := range images {
			exec.Command(rt.Binary, "rmi", "-f", image).Run()
		}
	}
	defer func() { rmi(made...) }()
	loginFiles := engineLoginFiles()

	var log bytes.Buffer
	out := io.MultiWriter(testWriter{t}, &log)
	scratch := filepath.Join(t.TempDir(), "build")
	var asked []string
	withLogin := BuildOptions{Out: out, ScratchDir: scratch, Logins: loginsOf(reg.host, &asked)}
	run := func(image string, argv ...string) string {
		t.Helper()
		args := []string{"run", "--rm"}
		if rt.Name == Podman {
			args = append(args, "--userns", "keep-id")
		}
		return engineOut(append(append(args, image), argv...)...)
	}

	t.Run("named image", func(t *testing.T) {
		plan, err := ResolveImage(ctx, ImageRequest{Source: SourceImage, Image: private})
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, private, plan.Image)
		rmi(private)
		err = EnsureImage(ctx, rt, plan, BuildOptions{Out: out, ScratchDir: scratch})
		if err == nil || !strings.Contains(err.Error(), "add a registry login for "+reg.host+" under Settings, Registry logins") ||
			!strings.Contains(err.Error(), rt.Name+" login "+reg.host) {
			t.Fatalf("without a login: %v", err)
		}
		t.Logf("without a login: %v", err)
		if err := EnsureImage(ctx, rt, plan, withLogin); err != nil {
			t.Fatal(err)
		}
		if got := run(plan.Image, "sh", "-c", "cat /etc/debian_version; command -v claude"); !strings.Contains(got, "/opt/delta-agent/shims/claude") {
			t.Errorf("the image runs %q", got)
		}
		if !strings.Contains(log.String(), "with the registry login of "+privateUser+" for "+reg.host) {
			t.Error("the build log does not say the login was used")
		}
	})

	t.Run("dockerfile FROM", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, map[string]string{
			".devcontainer/devcontainer.json": fmt.Sprintf(`{"build": {"dockerfile": "Dockerfile", "args": {"REGISTRY": %q}}}`, reg.host),
			".devcontainer/Dockerfile":        "ARG REGISTRY\nFROM ${REGISTRY}/acme/base:1\nRUN echo built-on-private > /private-marker\n",
		})
		plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, plan.Base, plan.Image)
		rmi(private)
		if err := EnsureImage(ctx, rt, plan, withLogin); err != nil {
			t.Fatal(err)
		}
		if got := run(plan.Image, "cat", "/private-marker"); got != "built-on-private\n" {
			t.Errorf("marker = %q", got)
		}
		pull := withLogin
		pull.Pull = true
		before := len(reg.requests())
		if err := EnsureImage(ctx, rt, plan, pull); err != nil {
			t.Fatal(err)
		}
		if len(reg.requests()) == before {
			t.Error("--pull did not ask the registry again")
		}
	})

	// Where the login went: to the token service only.
	login := basicValue(privateUser, privatePassword)
	var token, manifest bool
	for _, r := range reg.requests() {
		switch {
		case r.auth == login && r.path != "/token":
			t.Errorf("the login was sent to %s", r.path)
		case r.path == "/token" && r.auth == login:
			token = true
		case strings.Contains(r.path, "/manifests/") && r.auth == "Bearer "+liveToken:
			manifest = true
		}
	}
	if !token || !manifest {
		t.Errorf("requests = %+v", reg.requests())
	}

	// The engine kept no login: without one, a pull is refused again.
	rmi(private)
	if err := Pull(ctx, rt, private, BuildOptions{Out: out}); err == nil || !strings.Contains(err.Error(), "the image needs a login for "+reg.host) {
		t.Errorf("a pull without the login after one with it: %v", err)
	}
	for f, before := range loginFiles {
		if after, _ := os.ReadFile(f); string(after) != before {
			t.Errorf("the engine's login file %s changed", f)
		}
	}
	if entries, _ := os.ReadDir(scratch); len(entries) != 0 {
		t.Errorf("left in the scratch folder: %v", entries)
	}

	// The password is nowhere in the build's output or the images.
	if leaks(log.String()) {
		t.Error("the build output holds the password")
	}
	for _, image := range made {
		if ok, _ := ImageExists(ctx, rt, image); !ok || image == private {
			continue
		}
		if s := engineOut("image", "history", "--no-trunc", image) + engineOut("image", "inspect", image); leaks(s) || strings.Contains(s, privateUser) {
			t.Errorf("the history or configuration of %s holds the login", image)
		}
		grep := exec.CommandContext(ctx, rt.Binary, "run", "--rm", "-i", image, "sh", "-c",
			"cat > /tmp/platform-patterns && grep -rlF -f /tmp/platform-patterns --exclude=platform-patterns "+
				"--exclude-dir=proc --exclude-dir=sys --exclude-dir=dev / ; echo grep-done")
		grep.Stdin = strings.NewReader(privatePassword + "\n" +
			base64.StdEncoding.EncodeToString([]byte(privateUser+":"+privatePassword)) + "\n")
		found, err := grep.CombinedOutput()
		if err != nil || !strings.HasSuffix(strings.TrimSpace(string(found)), "grep-done") {
			t.Fatalf("search %s: %v\n%s", image, err, found)
		}
		if files := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(string(found)), "grep-done")); files != "" {
			t.Errorf("files in %s hold the password:\n%s", image, files)
		}
	}
}

// engineLoginFiles are the engines' own login files and what they hold
// now ("" when missing).
func engineLoginFiles() map[string]string {
	home, _ := os.UserHomeDir()
	files := []string{filepath.Join(home, ".docker", "config.json"), filepath.Join(home, ".config", "containers", "auth.json")}
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		files = append(files, filepath.Join(d, "config.json"))
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		files = append(files, filepath.Join(d, "containers", "auth.json"))
	}
	if f := os.Getenv("REGISTRY_AUTH_FILE"); f != "" {
		files = append(files, f)
	}
	m := map[string]string{}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		m[f] = string(b)
	}
	return m
}

const liveToken = "live-pull-token"

// liveRegistry serves one image, acme/base, to a Bearer token its token
// service grants only to the private login.
type liveRegistry struct {
	host     string
	manifest []byte
	blobs    map[string][]byte
	mu       sync.Mutex
	seen     []seenRequest
}

func (reg *liveRegistry) requests() []seenRequest {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]seenRequest{}, reg.seen...)
}

func (reg *liveRegistry) serve(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	reg.mu.Lock()
	reg.seen = append(reg.seen, seenRequest{host: r.Host, path: r.URL.Path, auth: auth})
	reg.mu.Unlock()
	if r.URL.Path == "/token" {
		if auth != basicValue(privateUser, privatePassword) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"token": liveToken, "access_token": liveToken})
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/v2/") {
		http.NotFound(w, r)
		return
	}
	if auth != "Bearer "+liveToken {
		w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="http://%s/token",service="live",scope="repository:acme/base:pull"`, reg.host))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
		return
	}
	var body []byte
	var mediaType string
	switch p := r.URL.Path; {
	case p == "/v2/":
		body, mediaType = []byte("{}"), "application/json"
	case p == "/v2/acme/base/manifests/1" || p == "/v2/acme/base/manifests/"+digestOf(reg.manifest):
		body, mediaType = reg.manifest, ociManifestType
		w.Header().Set("Docker-Content-Digest", digestOf(reg.manifest))
	case strings.HasPrefix(p, "/v2/acme/base/blobs/"):
		b, ok := reg.blobs[strings.TrimPrefix(p, "/v2/acme/base/blobs/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		body, mediaType = b, "application/octet-stream"
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}`)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// savedRegistry is a registry holding image, as the engine saves it, with
// its layers gzipped.
func savedRegistry(t *testing.T, ctx context.Context, rt Runtime, image string) *liveRegistry {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "image.tar")
	args := []string{"save", "-o", archive}
	if rt.Name == Podman {
		args = append(args, "--format", "docker-archive")
	}
	if b, err := exec.CommandContext(ctx, rt.Binary, append(args, image)...).CombinedOutput(); err != nil {
		t.Fatalf("save %s: %v\n%s", image, err, b)
	}
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	files, links := map[string][]byte{}, map[string]string{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := path.Clean(hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeReg:
			if files[name], err = io.ReadAll(tr); err != nil {
				t.Fatal(err)
			}
		case tar.TypeSymlink:
			links[name] = path.Join(path.Dir(name), hdr.Linkname)
		}
	}
	read := func(name string) []byte {
		name = path.Clean(name)
		if target, ok := links[name]; ok {
			name = target
		}
		b, ok := files[name]
		if !ok {
			t.Fatalf("the saved image has no %s", name)
		}
		return b
	}
	var saved []struct {
		Config string
		Layers []string
	}
	if err := json.Unmarshal(read("manifest.json"), &saved); err != nil || len(saved) != 1 {
		t.Fatalf("manifest.json: %v", err)
	}
	reg := &liveRegistry{blobs: map[string][]byte{}}
	config := read(saved[0].Config)
	reg.blobs[digestOf(config)] = config
	type descriptor struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int    `json:"size"`
	}
	var layers []descriptor
	for _, l := range saved[0].Layers {
		data := read(l)
		if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
			var gz bytes.Buffer
			w, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
			w.Write(data)
			w.Close()
			data = gz.Bytes()
		}
		reg.blobs[digestOf(data)] = data
		layers = append(layers, descriptor{"application/vnd.oci.image.layer.v1.tar+gzip", digestOf(data), len(data)})
	}
	reg.manifest, err = json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": ociManifestType,
		"config": descriptor{"application/vnd.oci.image.config.v1+json", digestOf(config), len(config)},
		"layers": layers,
	})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}
