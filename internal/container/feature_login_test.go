//go:build unix

package container

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The credentials of the private registry in these tests. The password is
// long and odd enough that finding it anywhere is no accident.
const (
	privateUser     = "robot$features"
	privatePassword = "ghp_PrivateFeatureToken0123456789abcdef"
)

// cdnHost is where the private registry sends its blobs: another host, so
// a request there must not carry the registry's credentials. The test
// client dials it on the registry's own listener; httptest's certificate
// covers it.
const cdnHost = "example.com"

// seenRequest is one request the private registry answered.
type seenRequest struct {
	host, path, auth string
}

// privateRegistry serves features only to its login: with a Bearer
// challenge whose token service takes the login as Basic credentials (as
// ghcr.io, Docker Hub and GitLab do), or with a Basic challenge on every
// request (a registry behind htpasswd). Its token service's error echoes
// what it was sent, as a careless one might.
type privateRegistry struct {
	*fakeRegistry
	basic bool
	// realm overrides the token service the challenge names.
	realm string
	// cdn is the host blobs are redirected to; empty keeps them on the
	// registry's own host.
	cdn  string
	seen []seenRequest
	mu   sync.Mutex
}

func newPrivateRegistry(t *testing.T, basic bool, features map[string][]byte) *privateRegistry {
	t.Helper()
	reg := &privateRegistry{fakeRegistry: &fakeRegistry{manifests: map[string][]byte{}, blobs: map[string][]byte{}}, basic: basic, cdn: cdnHost}
	for repo, blob := range features {
		reg.add(repo, blob)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(reg.serve))
	t.Cleanup(srv.Close)
	reg.host = strings.TrimPrefix(srv.URL, "https://")
	client := srv.Client()
	tr := client.Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, _, _ := net.SplitHostPort(addr); host == cdnHost {
			addr = reg.host
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	client.Transport = tr
	client.CheckRedirect = newFeatureClient().CheckRedirect
	old := featureClient
	featureClient = client
	t.Cleanup(func() { featureClient = old })
	return reg
}

func basicValue(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func (reg *privateRegistry) serve(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	reg.mu.Lock()
	reg.seen = append(reg.seen, seenRequest{host: r.Host, path: r.URL.Path, auth: auth})
	reg.mu.Unlock()
	login := basicValue(privateUser, privatePassword)
	if strings.HasPrefix(r.URL.Path, "/cdn/") {
		w.Write(reg.blobs[strings.TrimPrefix(r.URL.Path, "/cdn/")])
		return
	}
	if r.URL.Path == "/token" {
		if auth != login || r.URL.Query().Get("account") != privateUser {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"errors":[{"code":"UNAUTHORIZED","message":"bad credentials %s"}]}`, auth)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"token": "private-" + r.URL.Query().Get("scope")})
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v2/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var repo, kind, ref string
	for _, k := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, k); i >= 0 {
			repo, kind, ref = rest[:i], strings.Trim(k, "/"), rest[i+len(k):]
		}
	}
	want := "Bearer private-repository:" + repo + ":pull"
	if reg.basic {
		want = login
	}
	if auth != want {
		if reg.basic {
			w.Header().Set("Www-Authenticate", `Basic realm="private registry"`)
		} else {
			realm := reg.realm
			if realm == "" {
				realm = "https://" + reg.host + "/token"
			}
			w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="%s",service="%s",scope="repository:%s:pull"`, realm, reg.host, repo))
		}
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch kind {
	case "manifests":
		m, ok := reg.manifests[repo]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", ociManifestType)
		w.Write(m)
	case "blobs":
		if _, ok := reg.blobs[ref]; !ok {
			http.NotFound(w, r)
			return
		}
		target := "/cdn/" + ref
		if reg.cdn != "" {
			_, port, _ := net.SplitHostPort(reg.host)
			target = "https://" + reg.cdn + ":" + port + target
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	default:
		http.NotFound(w, r)
	}
}

// requests returns what the registry was sent.
func (reg *privateRegistry) requests() []seenRequest {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]seenRequest{}, reg.seen...)
}

// loginsOf answers every lookup for host with the private login, and
// records which registries were asked for.
func loginsOf(host string, asked *[]string) RegistryLogins {
	return func(_ context.Context, registry string) (*RegistryLogin, error) {
		*asked = append(*asked, registry)
		if registry != strings.ToLower(host) {
			return nil, nil
		}
		return &RegistryLogin{Username: privateUser, Password: privatePassword}, nil
	}
}

// leaks reports where in s the password shows, in any form it is sent in.
func leaks(s string) bool {
	return strings.Contains(s, privatePassword) ||
		strings.Contains(s, base64.StdEncoding.EncodeToString([]byte(privateUser+":"+privatePassword)))
}

func privateFeature(t *testing.T) []byte {
	return featureTar(t, true, map[string]string{
		"devcontainer-feature.json": `{"id": "acme-tools", "version": "1.2.0", "options": {"channel": {"type": "string", "default": "stable"}}}`,
		"install.sh":                "#!/bin/sh\necho installing acme tools from $CHANNEL\n",
	})
}

// A feature on a registry that needs a login installs with the stored
// login, which goes to the registry's token service only: never to the
// blob's CDN, and nowhere in the engine's arguments, the build context, the
// image's label or the build log.
func TestEnsureImageInstallsPrivateFeature(t *testing.T) {
	reg := newPrivateRegistry(t, false, map[string][]byte{"acme/features/tools": privateFeature(t)})
	rt, store, calls := fakeEngine(t)
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": fmt.Sprintf(`{"image": "debian:bookworm",
			"features": {"%s/acme/features/tools:1": {"channel": "beta"}}}`, reg.host),
	})
	ctx := context.Background()
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	var asked []string
	opts := BuildOptions{ScratchDir: filepath.Join(t.TempDir(), "build"), Out: &log, Logins: loginsOf(reg.host, &asked)}
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	// The feature's registry once, and Docker Hub (by its three names)
	// for the base image's pull.
	if want := []string{"docker.io", "index.docker.io", "registry-1.docker.io", reg.host}; strings.Join(asked, " ") != strings.Join(want, " ") {
		t.Errorf("logins asked for %v, want %v", asked, want)
	}
	if !strings.Contains(log.String(), "(with the registry login of "+privateUser+")") {
		t.Errorf("the build log does not say a login was used:\n%s", log.String())
	}

	// Where the credentials went.
	login := basicValue(privateUser, privatePassword)
	var tokenAsked, cdn bool
	for _, r := range reg.requests() {
		switch {
		case r.auth == login && r.path != "/token":
			t.Errorf("the login was sent to %s%s, not the token service", r.host, r.path)
		case strings.HasPrefix(r.host, cdnHost):
			cdn = true
			if r.auth != "" {
				t.Errorf("the CDN was sent Authorization %q", r.auth)
			}
		case r.path == "/token" && r.auth == login:
			tokenAsked = true
		}
	}
	if !tokenAsked || !cdn {
		t.Errorf("requests = %+v", reg.requests())
	}

	// Nothing the engine got carries them.
	if leaks(strings.Join(calls(), "\n")) || leaks(log.String()) {
		t.Errorf("the password reached the engine's arguments or the log:\n%s\n%s", strings.Join(calls(), "\n"), log.String())
	}
	ctxDir := filepath.Join(store, storeKey(plan.FeaturesImage)+".ctx")
	files := 0
	err = filepath.WalkDir(ctxDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(p)
		if err == nil && (leaks(string(b)) || bytes.Contains(b, []byte(privateUser))) {
			t.Errorf("the build context's %s holds the login", p)
		}
		return err
	})
	if err != nil || files == 0 {
		t.Fatalf("build context %s: %d files, %v", ctxDir, files, err)
	}
	if b, _ := os.ReadFile(filepath.Join(store, storeKey(plan.FeaturesImage)+".dockerfile")); leaks(string(b)) || len(b) == 0 {
		t.Errorf("the Dockerfile holds the password:\n%s", b)
	}
	rec, err := ImageFeatures(ctx, rt, plan.FeaturesImage)
	if err != nil || rec == nil || len(rec.Features) != 1 {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	label, _ := json.Marshal(rec)
	if leaks(string(label)) || strings.Contains(string(label), privateUser) ||
		!strings.HasPrefix(rec.Features[0].Resolved, reg.host+"/acme/features/tools@sha256:") {
		t.Errorf("label = %s", label)
	}
	if env, _ := os.ReadFile(filepath.Join(ctxDir, "0-acme-tools", "devcontainer-features.env")); string(env) != "CHANNEL='beta'\n" {
		t.Errorf("options = %q", env)
	}
}

// A registry that asks for Basic credentials on every request gets the
// login on its own requests.
func TestFetchPrivateFeatureBasic(t *testing.T) {
	reg := newPrivateRegistry(t, true, map[string][]byte{"acme/tools": privateFeature(t)})
	var asked []string
	nodes, err := fetchPrivate(t, reg.host+"/acme/tools:1", loginsOf(reg.host, &asked))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].meta.ID != "acme-tools" || nodes[0].got.user != privateUser {
		t.Errorf("nodes = %+v", nodes)
	}
	for _, r := range reg.requests() {
		if strings.HasPrefix(r.host, cdnHost) && r.auth != "" {
			t.Errorf("the CDN was sent Authorization %q", r.auth)
		}
	}
}

// fetchPrivate downloads one feature into a fresh folder.
func fetchPrivate(t *testing.T, ref string, logins RegistryLogins) ([]*featureNode, error) {
	t.Helper()
	f, err := parseFeatureRef(ref, "")
	if err != nil {
		t.Fatal(err)
	}
	f.options = map[string]any{}
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	return fetchFeatures(context.Background(), &featureBuild{features: []Feature{f}}, logins, dir, &bytes.Buffer{})
}

// Without a login, or with a wrong one, the download fails saying what to
// do, and the error never quotes the password, even when the registry's
// answer does.
func TestFetchPrivateFeatureRefused(t *testing.T) {
	for _, basic := range []bool{false, true} {
		reg := newPrivateRegistry(t, basic, map[string][]byte{"acme/tools": privateFeature(t)})
		ref := reg.host + "/acme/tools:1"
		_, err := fetchPrivate(t, ref, nil)
		if err == nil || !strings.Contains(err.Error(), "registry login for "+reg.host) {
			t.Errorf("basic %v: without a login: %v", basic, err)
		}
		// A login for another registry is not sent here.
		var asked []string
		if _, err := fetchPrivate(t, ref, loginsOf("other.example", &asked)); err == nil {
			t.Errorf("basic %v: another registry's login fetched it", basic)
		}
		for _, r := range reg.requests() {
			if r.auth == basicValue(privateUser, privatePassword) {
				t.Errorf("basic %v: another registry's login was sent to %s", basic, r.path)
			}
		}
		wrong := func(_ context.Context, registry string) (*RegistryLogin, error) {
			return &RegistryLogin{Username: privateUser, Password: privatePassword + "-old"}, nil
		}
		_, err = fetchPrivate(t, ref, wrong)
		if err == nil || strings.Contains(err.Error(), privatePassword) ||
			strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte(privateUser+":"+privatePassword+"-old"))) {
			t.Errorf("basic %v: a wrong login: %v", basic, err)
		}
		if !basic && !strings.Contains(err.Error(), "refused the login of "+privateUser) {
			t.Errorf("a wrong login does not say so: %v", err)
		}
		if basic && !strings.Contains(err.Error(), "does not reach") {
			t.Errorf("basic: a wrong login does not say so: %v", err)
		}
	}
}

// A lookup that fails (a locked secrets key) leaves the registry asked
// anonymously: a private feature then fails with the lookup's reason, a
// public one installs.
func TestFetchFeatureLoginLookup(t *testing.T) {
	locked := errors.New("the secrets key is locked")
	failing := func(context.Context, string) (*RegistryLogin, error) { return nil, locked }
	for _, basic := range []bool{false, true} {
		reg := newPrivateRegistry(t, basic, map[string][]byte{"acme/tools": privateFeature(t)})
		_, err := fetchPrivate(t, reg.host+"/acme/tools:1", failing)
		if !errors.Is(err, locked) {
			t.Errorf("basic %v: a failed lookup: %v", basic, err)
		}
	}

	public := newFakeRegistry(t, map[string][]byte{"f/go": featureTar(t, false, map[string]string{
		"devcontainer-feature.json": `{"id": "go"}`, "install.sh": "#!/bin/sh\n",
	})})
	if _, err := fetchPrivate(t, public.host+"/f/go:1", failing); err != nil {
		t.Errorf("a public feature with a failed lookup: %v", err)
	}
	var asked []string
	if _, err := fetchPrivate(t, public.host+"/f/go:1", loginsOf("x.example", &asked)); err != nil {
		t.Fatal(err)
	}
	// The public registry's Bearer challenge asks for the login (there is
	// none for it) and is answered anonymously.
	if len(asked) != 1 || asked[0] != public.host {
		t.Errorf("asked %v", asked)
	}
}

// A token service that is not https is never sent the login.
func TestRegistryLoginOnlyOverHTTPS(t *testing.T) {
	reg := newPrivateRegistry(t, false, map[string][]byte{"acme/tools": privateFeature(t)})
	reg.realm = "http://" + reg.host + "/token"
	var asked []string
	_, err := fetchPrivate(t, reg.host+"/acme/tools:1", loginsOf(reg.host, &asked))
	if err == nil || !strings.Contains(err.Error(), "not an https URL") {
		t.Errorf("an http token service: %v", err)
	}
	for _, r := range reg.requests() {
		if r.path == "/token" {
			t.Errorf("the http token service was asked: %+v", r)
		}
	}
}

func TestRegistryLoginNeverPrints(t *testing.T) {
	l := RegistryLogin{Username: privateUser, Password: privatePassword}
	var out []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		out = append(out, fmt.Sprintf(verb, l), fmt.Sprintf(verb, &l))
	}
	out = append(out, fmt.Sprintf("%v", struct{ L RegistryLogin }{l}))
	b, _ := json.Marshal(l)
	out = append(out, string(b))
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "login", l)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "login", l)
	out = append(out, buf.String())
	for _, s := range out {
		if leaks(s) || !strings.Contains(s, privateUser) {
			t.Errorf("printed as %q", s)
		}
	}
	if got := l.redact("a " + privatePassword + " b " + basicValue(privateUser, privatePassword)); leaks(got) {
		t.Errorf("redact = %q", got)
	}
}

func TestRegistryHost(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io":                     "ghcr.io",
		" GHCR.io ":                   "ghcr.io",
		"https://ghcr.io/":            "ghcr.io",
		"registry.example.com:5000":   "registry.example.com:5000",
		"europe-docker.pkg.dev":       "europe-docker.pkg.dev",
		"http://ghcr.io":              "",
		"ghcr.io/acme":                "",
		"localhost":                   "",
		"user:pass@ghcr.io":           "",
		"":                            "",
		"ghcr.io/v2/acme/tools":       "",
		"https://ghcr.io/acme/tools/": "",
	} {
		got, ok := RegistryHost(in)
		if got != want || ok != (want != "") {
			t.Errorf("RegistryHost(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}
