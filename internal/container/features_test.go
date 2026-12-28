//go:build unix

package container

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestParseFeatureRef(t *testing.T) {
	ok := map[string]Feature{
		"ghcr.io/devcontainers/features/go:1": {kind: featureOCI, registry: "ghcr.io", repository: "devcontainers/features/go", tag: "1"},
		"ghcr.io/devcontainers/features/go":   {kind: featureOCI, registry: "ghcr.io", repository: "devcontainers/features/go", tag: "latest"},
		"localhost:5000/f/node@sha256:" + strings.Repeat("a", 64): {kind: featureOCI, registry: "localhost:5000",
			repository: "f/node", digest: "sha256:" + strings.Repeat("a", 64)},
		"https://example.com/devcontainer-feature-go.tgz": {kind: featureTarball, url: "https://example.com/devcontainer-feature-go.tgz"},
		"./local-go": {kind: featureLocal, dir: ".devcontainer/local-go"},
		"../tools/f": {kind: featureLocal, dir: "tools/f"},
	}
	for ref, want := range ok {
		got, err := parseFeatureRef(ref, ".devcontainer")
		if err != nil {
			t.Errorf("%s: %v", ref, err)
			continue
		}
		got.Ref, got.options = "", nil
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %+v, want %+v", ref, got, want)
		}
	}
	for _, ref := range []string{
		"go",                          // a legacy short name
		"devcontainers/features/go@1", // the GitHub release shorthand
		"http://example.com/f.tgz",
		"https://example.com/f'.tgz",
		"https://user:pw@example.com/f.tgz",
		"../../outside",
		"ghcr.io/Devcontainers/Go:1",
		"ghcr.io/x/go:1 --privileged",
		"",
	} {
		if f, err := parseFeatureRef(ref, ".devcontainer"); err == nil {
			t.Errorf("%q parsed as %+v, want an error", ref, f)
		}
	}
	if k := featureKey("ghcr.io/devcontainers/features/common-utils:2", ""); k != "ghcr.io/devcontainers/features/common-utils" {
		t.Errorf("key = %q", k)
	}
}

func TestFeatureOptions(t *testing.T) {
	cases := map[string]struct {
		want    string
		install bool
	}{
		`true`:   {`{}`, true},
		`{}`:     {`{}`, true},
		`null`:   {`{}`, true},
		`"1.22"`: {`{"version":"1.22"}`, true},
		`{"version": "1.22", "installTools": false, "n": 3}`: {`{"installTools":false,"n":3,"version":"1.22"}`, true},
		`false`: {`null`, false},
	}
	for in, c := range cases {
		opts, install, err := featureOptions(json.RawMessage(in))
		got, _ := json.Marshal(opts)
		if err != nil || install != c.install || string(got) != c.want {
			t.Errorf("%s = %s, %v, %v; want %s, %v", in, got, install, err, c.want, c.install)
		}
	}
	for _, in := range []string{`3`, `[]`, `{"x": {"nested": 1}}`} {
		if _, _, err := featureOptions(json.RawMessage(in)); err == nil {
			t.Errorf("%s was accepted", in)
		}
	}
}

func TestSafeOptionName(t *testing.T) {
	for in, want := range map[string]string{
		"version": "VERSION", "installZsh": "INSTALLZSH", "go-version": "GO_VERSION",
		"1abc": "_ABC", "__x": "_X", "a.b c": "A_B_C",
	} {
		if got := safeOptionName(in); got != want {
			t.Errorf("safeOptionName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A changed feature, option, pin or local feature file makes a new image;
// an unchanged definition keeps its tag.
func TestResolveImageFeatures(t *testing.T) {
	dir := t.TempDir()
	def := func(opts string) string {
		return `{"image": "debian:bookworm", "remoteUser": "vscode",
			"features": {"ghcr.io/devcontainers/features/go:1": ` + opts + `, "./local": {}}}`
	}
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json":               def(`{"version": "1.23"}`),
		".devcontainer/local/devcontainer-feature.json": `{"id": "local", "version": "1.0.0"}`,
		".devcontainer/local/install.sh":                "#!/bin/sh\necho hi\n",
	})
	ctx := context.Background()
	resolve := func() ImagePlan {
		t.Helper()
		plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plan := resolve()
	if plan.Base != "debian:bookworm" || !strings.HasPrefix(plan.FeaturesImage, ProjectImageRepo+"-features:") ||
		!slices.Equal(plan.Features, []string{"./local", "ghcr.io/devcontainers/features/go:1"}) {
		t.Fatalf("plan = %+v", plan)
	}
	if !strings.Contains(plan.LayerDockerfile(), "\nFROM "+plan.FeaturesImage+"\n") {
		t.Errorf("the agent layer is not on the features image:\n%s", plan.LayerDockerfile())
	}
	if again := resolve(); again.Image != plan.Image {
		t.Errorf("tag changed between resolves")
	}
	seen := map[string]bool{plan.Image: true}
	for name, change := range map[string]map[string]string{
		"option":       {".devcontainer/devcontainer.json": def(`{"version": "1.24"}`)},
		"local script": {".devcontainer/local/install.sh": "#!/bin/sh\necho changed\n"},
		"lock": {".devcontainer/devcontainer-lock.json": `{"features": {"ghcr.io/devcontainers/features/go:1": {
			"version": "1.3.1", "resolved": "ghcr.io/devcontainers/features/go@sha256:` + strings.Repeat("b", 64) + `",
			"integrity": "sha256:` + strings.Repeat("c", 64) + `"}}}`},
	} {
		write(t, dir, change)
		p := resolve()
		if seen[p.Image] || seen[p.FeaturesImage] {
			t.Errorf("a changed %s kept an image tag", name)
		}
		seen[p.Image], seen[p.FeaturesImage] = true, true
	}

	// A pin to another feature, or a pin that is not a digest, is refused.
	for _, lock := range []string{
		`{"features": {"ghcr.io/devcontainers/features/go:1": {"resolved": "ghcr.io/evil/go@sha256:` + strings.Repeat("b", 64) + `"}}}`,
		`{"features": {"ghcr.io/devcontainers/features/go:1": {"resolved": "ghcr.io/devcontainers/features/go:1"}}}`,
		`{"features": {"ghcr.io/devcontainers/features/go:1": {"integrity": "md5:abc"}}}`,
		`{"features": `,
	} {
		write(t, dir, map[string]string{".devcontainer/devcontainer-lock.json": lock})
		if p, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir}); err == nil {
			t.Errorf("lockfile %s resolved to %+v", lock, p)
		}
	}
	// A local feature without devcontainer-feature.json is broken.
	write(t, dir, map[string]string{
		".devcontainer/devcontainer-lock.json": `{}`,
		".devcontainer/devcontainer.json":      `{"image": "debian", "features": {"./missing": {}}}`,
	})
	if p, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir}); err == nil {
		t.Errorf("a missing local feature resolved to %+v", p)
	}
}

// featureTar packs files into a feature tarball.
func featureTar(t *testing.T, gz bool, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range sortedKeys(files) {
		mode := int64(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: mode, Size: int64(len(files[name])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if !gz {
		return buf.Bytes()
	}
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	zw.Write(buf.Bytes())
	zw.Close()
	return out.Bytes()
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// fakeRegistry serves features the way ghcr.io does: a Bearer challenge,
// an anonymous token, manifests by tag or digest, and blobs through a
// redirect.
type fakeRegistry struct {
	host      string
	manifests map[string][]byte // repository -> manifest
	blobs     map[string][]byte // digest -> content
	mu        sync.Mutex
	requests  []string
}

func newFakeRegistry(t *testing.T, features map[string][]byte) *fakeRegistry {
	t.Helper()
	reg := &fakeRegistry{manifests: map[string][]byte{}, blobs: map[string][]byte{}}
	for repo, blob := range features {
		reg.add(repo, blob)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(reg.serve))
	t.Cleanup(srv.Close)
	reg.host = strings.TrimPrefix(srv.URL, "https://")
	old := featureClient
	featureClient = srv.Client()
	t.Cleanup(func() { featureClient = old })
	return reg
}

// add publishes a feature at repo.
func (reg *fakeRegistry) add(repo string, blob []byte) {
	d := digestOf(blob)
	reg.blobs[d] = blob
	reg.manifests[repo], _ = json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": ociManifestType,
		"config": map[string]any{"mediaType": "application/vnd.devcontainers", "digest": digestOf(nil), "size": 0},
		"layers": []map[string]any{{"mediaType": featureLayerType, "digest": d, "size": len(blob)}},
	})
}

func (reg *fakeRegistry) serve(w http.ResponseWriter, r *http.Request) {
	reg.mu.Lock()
	reg.requests = append(reg.requests, r.URL.Path)
	reg.mu.Unlock()
	if r.URL.Path == "/token" {
		json.NewEncoder(w).Encode(map[string]string{"token": "anon-" + r.URL.Query().Get("scope")})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/cdn/") {
		w.Write(reg.blobs[strings.TrimPrefix(r.URL.Path, "/cdn/")])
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
	if r.Header.Get("Authorization") != "Bearer anon-repository:"+repo+":pull" {
		w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="https://%s/token",service="%s",scope="repository:%s:pull"`, reg.host, reg.host, repo))
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch kind {
	case "manifests":
		m, ok := reg.manifests[repo]
		if !ok || (strings.HasPrefix(ref, "sha256:") && ref != digestOf(m)) {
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
		http.Redirect(w, r, "/cdn/"+ref, http.StatusTemporaryRedirect)
	default:
		http.NotFound(w, r)
	}
}

// The features stage downloads the features (and those they depend on)
// from the registry, installs them in dependency order with their options,
// and records what it installed; the agents go on top.
func TestEnsureImageInstallsFeatures(t *testing.T) {
	reg := newFakeRegistry(t, nil)
	// installsAfter and dependsOn name the registry's own host.
	meta := func(s string) string { return strings.ReplaceAll(s, "REG", reg.host) }
	common := featureTar(t, true, map[string]string{
		"devcontainer-feature.json": `{"id": "common-utils", "version": "2.5.2",
			"options": {"installZsh": {"type": "boolean", "default": true}, "username": {"type": "string", "default": "automatic"}}}`,
		"install.sh": "#!/bin/sh\necho common\n",
	})
	reg.add("devcontainers/features/common-utils", common)
	reg.add("devcontainers/features/go", featureTar(t, false, map[string]string{
		"devcontainer-feature.json": meta(`{"id": "go", "version": "1.3.1", "name": "Go",
			"options": {"version": {"type": "string", "default": "latest"}, "golangciLintVersion": {"type": "string", "default": "latest"}},
			"containerEnv": {"GOROOT": "/usr/local/go", "PATH": "/usr/local/go/bin:${PATH}"},
			"installsAfter": ["REG/devcontainers/features/common-utils"]}`),
		"install.sh": "#!/bin/sh\necho installing go $VERSION\n",
	}))
	reg.add("devcontainers/features/docker-in-docker", featureTar(t, false, map[string]string{
		"devcontainer-feature.json": meta(`{"id": "docker-in-docker", "version": "2.12.0", "privileged": true, "init": true,
			"entrypoint": "/usr/local/share/docker-init.sh", "mounts": [{"source": "dind", "target": "/var/lib/docker", "type": "volume"}],
			"postStartCommand": "echo started",
			"dependsOn": {"REG/devcontainers/features/common-utils:2": {"installZsh": false}}}`),
		"install.sh": "#!/bin/sh\necho dind\n",
	}))

	rt, store, calls := fakeEngine(t)
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": fmt.Sprintf(`{"image": "debian:bookworm", "remoteUser": "vscode",
			"features": {"%[1]s/devcontainers/features/go:1": {"version": "1.23"},
			             "%[1]s/devcontainers/features/docker-in-docker:2": {}}}`, reg.host),
	})
	ctx := context.Background()
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	opts := BuildOptions{ScratchDir: filepath.Join(t.TempDir(), "build"), Out: &log}
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	got := calls()
	if len(got) != 4 || !strings.HasPrefix(got[1], "pull debian:bookworm") ||
		!strings.HasPrefix(got[2], "build -t "+plan.FeaturesImage+" --label "+LabelFeatures+"=") ||
		!strings.HasPrefix(got[3], "build -t "+plan.Image+" --label "+LabelAgents+"=") {
		t.Fatalf("calls =\n%s", strings.Join(got, "\n"))
	}

	// Installed in order: common-utils (docker-in-docker depends on it, go
	// installs after it), then the rest by reference.
	df, _ := os.ReadFile(filepath.Join(store, storeKey(plan.FeaturesImage)+".dockerfile"))
	dockerfile := string(df)
	// Downloaded in reference order (docker-in-docker, go), dependencies after.
	order := []string{"1-go", "0-docker-in-docker", "2-common-utils"}
	installs := []int{}
	for _, folder := range order {
		installs = append(installs, strings.Index(dockerfile, "COPY --chown=0:0 "+folder+" "))
	}
	if !strings.HasPrefix(dockerfile, "# Delta Agent's devcontainer features stage") ||
		!strings.Contains(dockerfile, "\nFROM debian:bookworm\nUSER root\n") ||
		!(installs[2] >= 0 && installs[2] < installs[0] && installs[2] < installs[1] && installs[1] < installs[0]) {
		t.Errorf("install order (common-utils, docker-in-docker, go) wrong:\n%s", dockerfile)
	}
	// go's variables are set before its install and stay in the image.
	envAt := strings.Index(dockerfile, `ENV GOROOT="/usr/local/go" PATH="/usr/local/go/bin:${PATH}"`)
	if envAt < 0 || envAt > installs[0] {
		t.Errorf("go's containerEnv is not set before its install:\n%s", dockerfile)
	}

	ctxDir := filepath.Join(store, storeKey(plan.FeaturesImage)+".ctx")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(ctxDir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		return string(b)
	}
	if env := read("1-go/devcontainer-features.env"); env != "GOLANGCILINTVERSION='latest'\nVERSION='1.23'\n" {
		t.Errorf("go's options = %q", env)
	}
	if env := read("2-common-utils/devcontainer-features.env"); env != "INSTALLZSH='false'\nUSERNAME='automatic'\n" {
		t.Errorf("common-utils' options (from docker-in-docker's dependsOn) = %q", env)
	}
	if b := read("devcontainer-features.builtin.env"); b != "_CONTAINER_USER='root'\n_REMOTE_USER='vscode'\n" {
		t.Errorf("built-in env = %q", b)
	}
	if s := read("1-go/devcontainer-features-install.sh"); !strings.Contains(s, ". ../devcontainer-features.builtin.env") ||
		!strings.Contains(s, "./install.sh") {
		t.Errorf("install wrapper = %s", s)
	}
	if s := read("1-go/install.sh"); s != "#!/bin/sh\necho installing go $VERSION\n" {
		t.Errorf("go's install.sh = %q", s)
	}

	rec, err := ImageFeatures(ctx, rt, plan.FeaturesImage)
	if err != nil || rec == nil || len(rec.Features) != 3 {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	first := rec.Features[0]
	if first.ID != "common-utils" || !first.Dependency || first.Version != "2.5.2" ||
		!strings.HasPrefix(first.Resolved, reg.host+"/devcontainers/features/common-utils@sha256:") ||
		first.Integrity != digestOf(common) {
		t.Errorf("first installed = %+v", first)
	}
	notes := strings.Join(rec.Notes, "\n")
	if !strings.Contains(notes, "docker-in-docker asks for privileged, mounts, entrypoint") ||
		!strings.Contains(notes, "postStartCommand") {
		t.Errorf("notes = %s", notes)
	}
	if entries, _ := os.ReadDir(opts.ScratchDir); len(entries) != 0 {
		t.Errorf("downloads left behind: %v", entries)
	}

	// Ready now: the next start downloads and builds nothing.
	before, requests := len(calls()), len(reg.requests)
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatal(err)
	}
	if len(calls()) != before || len(reg.requests) != requests {
		t.Errorf("a ready image was made again: %v", calls()[before:])
	}
}

// A download that is not what the lockfile or the manifest says is
// refused before anything is unpacked.
func TestFetchFeatureChecksDigests(t *testing.T) {
	blob := featureTar(t, false, map[string]string{
		"devcontainer-feature.json": `{"id": "go", "version": "1.0.0"}`,
		"install.sh":                "#!/bin/sh\n",
	})
	reg := newFakeRegistry(t, map[string][]byte{"f/go": blob})
	ref := reg.host + "/f/go:1"
	f, err := parseFeatureRef(ref, "")
	if err != nil {
		t.Fatal(err)
	}
	f.options = map[string]any{}
	fetch := func(lock map[string]lockPin) error {
		dir, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		_, err = fetchFeatures(context.Background(), &featureBuild{features: []Feature{f}, lock: lock}, nil, dir, &bytes.Buffer{})
		return err
	}
	if err := fetch(nil); err != nil {
		t.Fatalf("unpinned: %v", err)
	}
	manifest := digestOf(reg.manifests["f/go"])
	if err := fetch(map[string]lockPin{ref: {Resolved: reg.host + "/f/go@" + manifest, Integrity: digestOf(blob)}}); err != nil {
		t.Errorf("pinned: %v", err)
	}
	if err := fetch(map[string]lockPin{ref: {Integrity: "sha256:" + strings.Repeat("0", 64)}}); err == nil ||
		!strings.Contains(err.Error(), "devcontainer-lock.json records") {
		t.Errorf("a wrong integrity was accepted: %v", err)
	}
	if err := fetch(map[string]lockPin{ref: {Resolved: reg.host + "/f/go@sha256:" + strings.Repeat("1", 64)}}); err == nil {
		t.Error("a manifest the registry does not have was accepted")
	}
	// A blob that differs from the digest its manifest names.
	reg.blobs[digestOf(blob)] = append([]byte{}, featureTar(t, false, map[string]string{"install.sh": "evil"})...)
	if err := fetch(nil); err == nil || !strings.Contains(err.Error(), "not the") {
		t.Errorf("a tampered layer was accepted: %v", err)
	}
}

func TestUnpackFeatureRefusesEscape(t *testing.T) {
	for name, hdr := range map[string]tar.Header{
		"parent":   {Name: "../evil.sh", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644},
		"absolute": {Name: "/etc/evil", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644},
	} {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&hdr)
		tw.Write([]byte("x"))
		tw.Close()
		dir := t.TempDir()
		root, _ := os.OpenRoot(dir)
		err := unpackFeature(buf.Bytes(), root)
		root.Close()
		if err == nil {
			t.Errorf("%s: unpacked", name)
		}
	}
	// A symlink is skipped, not written.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	tw.Close()
	dir := t.TempDir()
	root, _ := os.OpenRoot(dir)
	defer root.Close()
	if err := unpackFeature(buf.Bytes(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); err == nil {
		t.Error("a symlink was unpacked")
	}
}

func TestRefuseLocalAddress(t *testing.T) {
	for addr, refused := range map[string]bool{
		"127.0.0.1:443":        true,
		"[::1]:443":            true,
		"[::ffff:127.0.0.1]:1": true,
		"169.254.169.254:443":  true,
		"0.0.0.0:443":          true,
		"140.82.112.33:443":    false,
		"10.0.0.5:443":         false, // a registry on the LAN is allowed
	} {
		err := refuseLocalAddress("tcp", addr, nil)
		if (err != nil) != refused {
			t.Errorf("%s: refused = %v, want %v", addr, err != nil, refused)
		}
	}
	// The real client refuses a feature on this machine.
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	_, err := newFeatureClient().Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "local address") {
		t.Errorf("a loopback download = %v", err)
	}
}

func TestOrderFeatures(t *testing.T) {
	node := func(ref string, after ...string) *featureNode {
		f, err := parseFeatureRef(ref, "")
		if err != nil {
			t.Fatal(err)
		}
		return &featureNode{f: f, meta: featureMeta{InstallsAfter: after}}
	}
	a := node("ghcr.io/f/a:1")
	b := node("ghcr.io/f/b:1", "ghcr.io/f/c")
	c := node("ghcr.io/f/c:1")
	d := node("ghcr.io/f/d:1", "ghcr.io/f/missing")
	refs := func(ns []*featureNode) []string {
		var out []string
		for _, n := range ns {
			out = append(out, n.f.Ref)
		}
		return out
	}
	got, err := orderFeatures([]*featureNode{d, c, b, a}, nil)
	if err != nil || !slices.Equal(refs(got), []string{"ghcr.io/f/a:1", "ghcr.io/f/c:1", "ghcr.io/f/d:1", "ghcr.io/f/b:1"}) {
		t.Errorf("order = %v, %v", refs(got), err)
	}
	// overrideFeatureInstallOrder puts d first; b still waits for c.
	got, err = orderFeatures([]*featureNode{d, c, b, a}, []string{"ghcr.io/f/d", "ghcr.io/f/b"})
	if err != nil || !slices.Equal(refs(got), []string{"ghcr.io/f/d:1", "ghcr.io/f/a:1", "ghcr.io/f/c:1", "ghcr.io/f/b:1"}) {
		t.Errorf("override order = %v, %v", refs(got), err)
	}
	x := node("ghcr.io/f/x:1", "ghcr.io/f/y")
	y := node("ghcr.io/f/y:1", "ghcr.io/f/x")
	if _, err := orderFeatures([]*featureNode{x, y}, nil); err == nil {
		t.Error("a circle was ordered")
	}
}

func TestImageUsers(t *testing.T) {
	rt, store, _ := fakeEngine(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(store, storeKey("mcr/base:1")), []byte("sha256:x"), 0o644)
	os.WriteFile(filepath.Join(store, storeKey("mcr/base:1")+".config"),
		[]byte(`{"User":"1000:1000","Labels":{"devcontainer.metadata":"[{\"remoteUser\":\"vscode\"},{\"id\":\"x\"}]"}}`), 0o644)
	cu, ru := imageUsers(ctx, rt, "mcr/base:1", "", "")
	if cu != "1000" || ru != "vscode" {
		t.Errorf("users = %q %q", cu, ru)
	}
	cu, ru = imageUsers(ctx, rt, "mcr/base:1", "root", "dev")
	if cu != "root" || ru != "dev" {
		t.Errorf("definition's users = %q %q", cu, ru)
	}
	if cu, ru = imageUsers(ctx, rt, "missing:1", "", ""); cu != "root" || ru != "root" {
		t.Errorf("default users = %q %q", cu, ru)
	}
}
