//go:build unix

package container

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// write creates files under dir: name -> content.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStripJSONC(t *testing.T) {
	in := "\xef\xbb\xbf{\n" +
		"  // a comment with \"quotes\"\n" +
		"  \"image\": \"mcr.microsoft.com/devcontainers/go:1\", /* block\n comment */\n" +
		"  \"url\": \"http://example.com/*not a comment*/\",\n" +
		"  \"esc\": \"a \\\"quoted\\\" // value\",\n" +
		"  \"list\": [1, 2, ],\n" +
		"}\n"
	var got map[string]any
	if err := json.Unmarshal(StripJSONC([]byte(in)), &got); err != nil {
		t.Fatalf("stripped JSON does not parse: %v\n%s", err, StripJSONC([]byte(in)))
	}
	if got["image"] != "mcr.microsoft.com/devcontainers/go:1" ||
		got["url"] != "http://example.com/*not a comment*/" ||
		got["esc"] != `a "quoted" // value` {
		t.Errorf("parsed = %v", got)
	}
	if list, _ := got["list"].([]any); len(list) != 2 {
		t.Errorf("list = %v", got["list"])
	}
}

func TestEnvValue(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"plain", `"plain"`, true},
		{`a "b" \c`, `"a \"b\" \\c"`, true},
		{"cost $5", `"cost \$5"`, true},
		{"${containerEnv:PATH}:/go/bin", `"${PATH}:/go/bin"`, true},
		{"${localEnv:HOME}/x", "", false},
		{"${containerWorkspaceFolder}", "", false},
		{"${containerEnv:PATH", "", false},
		{"two\nlines", "", false},
	}
	for _, c := range cases {
		got, ok := envValue(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("envValue(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestParseDevcontainerImage(t *testing.T) {
	raw := `{
		// The Go toolchain.
		"name": "api",
		"image": "mcr.microsoft.com/devcontainers/go:1-1.23-bookworm",
		"features": {"ghcr.io/devcontainers/features/node:1": {}},
		"containerEnv": {"GOFLAGS": "-mod=mod", "HOST_HOME": "${localEnv:HOME}"},
		"remoteEnv": {"PATH": "${containerEnv:PATH}:/home/vscode/go/bin", "UNSET": null},
		"postCreateCommand": "go mod download",
		"runArgs": ["--privileged"],
		"remoteUser": "vscode",
	}`
	d, err := ParseDevcontainer(".devcontainer/devcontainer.json", []byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Image != "mcr.microsoft.com/devcontainers/go:1-1.23-bookworm" || d.Dockerfile != "" || d.Unsupported != "" {
		t.Fatalf("definition = %+v", d)
	}
	wantEnv := []EnvVar{{"GOFLAGS", `"-mod=mod"`}, {"PATH", `"${PATH}:/home/vscode/go/bin"`}}
	if !slices.Equal(d.Env, wantEnv) {
		t.Errorf("env = %v, want %v", d.Env, wantEnv)
	}
	notes := strings.Join(d.Notes, "\n")
	for _, want := range []string{"HOST_HOME", "postCreateCommand", "runArgs", "remoteUser"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	// Features are installed now, not noted.
	if len(d.Features) != 1 || d.Features[0].Ref != "ghcr.io/devcontainers/features/node:1" || strings.Contains(notes, "features") {
		t.Errorf("features = %+v, notes:\n%s", d.Features, notes)
	}
	if d.RemoteUser != "vscode" {
		t.Errorf("remote user = %q", d.RemoteUser)
	}
}

func TestParseDevcontainerDockerfile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/Dockerfile": "FROM golang:1.23\n",
		"go.mod":                   "module x\n",
	})
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	raw := `{"build": {"dockerfile": "Dockerfile", "context": "..", "target": "dev",
		"args": {"GO_VERSION": "1.23", "USER_UID": "${localEnv:UID}"}, "options": ["--ssh=default"]}}`
	d, err := ParseDevcontainer(".devcontainer/devcontainer.json", []byte(raw), root)
	if err != nil {
		t.Fatal(err)
	}
	if d.Dockerfile != ".devcontainer/Dockerfile" || d.Context != "." || d.Target != "dev" {
		t.Errorf("paths = %q %q %q", d.Dockerfile, d.Context, d.Target)
	}
	if !slices.Equal(d.Args, []string{"GO_VERSION=1.23"}) {
		t.Errorf("args = %v", d.Args)
	}
	notes := strings.Join(d.Notes, "\n")
	if !strings.Contains(notes, "USER_UID") || !strings.Contains(notes, "build.options") {
		t.Errorf("notes = %s", notes)
	}

	// The older top-level spelling, with the context defaulting to the
	// definition's folder.
	d, err = ParseDevcontainer(".devcontainer/devcontainer.json", []byte(`{"dockerFile": "Dockerfile"}`), root)
	if err != nil {
		t.Fatal(err)
	}
	if d.Dockerfile != ".devcontainer/Dockerfile" || d.Context != ".devcontainer" {
		t.Errorf("legacy paths = %q %q", d.Dockerfile, d.Context)
	}
}

// A definition can only build from inside the project, and only from
// references Delta Agent can pass on safely.
func TestParseDevcontainerRefuses(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{".devcontainer/Dockerfile": "FROM x\n"})
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	cases := map[string]string{
		"context outside":   `{"build": {"dockerfile": "Dockerfile", "context": "../.."}}`,
		"absolute":          `{"build": {"dockerfile": "/etc/Dockerfile"}}`,
		"variable path":     `{"build": {"dockerfile": "${localWorkspaceFolder}/Dockerfile"}}`,
		"missing file":      `{"build": {"dockerfile": "Missing"}}`,
		"context not a dir": `{"build": {"dockerfile": "Dockerfile", "context": "Dockerfile"}}`,
		"option as image":   `{"image": "--privileged"}`,
		"two words":         `{"image": "debian bash"}`,
		"bad target":        `{"build": {"dockerfile": "Dockerfile", "target": "a b"}}`,
		"not json":          `{"image": }`,
		"wrong type":        `{"image": 3}`,
	}
	for name, raw := range cases {
		if d, err := ParseDevcontainer(".devcontainer/devcontainer.json", []byte(raw), root); err == nil {
			t.Errorf("%s: parsed as %+v, want an error", name, d)
		}
	}
}

func TestParseDevcontainerUnsupported(t *testing.T) {
	for name, raw := range map[string]string{
		"neither":       `{"name": "nothing", "features": {}}`,
		"features only": `{"features": {"ghcr.io/devcontainers/features/go:1": {}}}`,
	} {
		d, err := ParseDevcontainer("devcontainer.json", []byte(raw), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d.Unsupported == "" {
			t.Errorf("%s: not reported unsupported: %+v", name, d)
		}
	}
}

func TestResolveImageSources(t *testing.T) {
	plain := t.TempDir()
	withImage := t.TempDir()
	write(t, withImage, map[string]string{
		".devcontainer/devcontainer.json": `{"image": "python:3.12-bookworm", "containerEnv": {"A": "1"}}`,
	})

	// No definition: the default image, built-in or configured.
	plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: plain})
	if err != nil || plan.Kind != KindBuiltin || plan.Image != BuiltinImage() {
		t.Fatalf("no definition = %+v, %v", plan, err)
	}
	plan, err = ResolveImage(context.Background(), ImageRequest{ProjectDir: plain, DefaultImage: "ghcr.io/me/agents:1"})
	if err != nil || plan.Kind != KindConfigured || plan.Image != "ghcr.io/me/agents:1" {
		t.Fatalf("configured default = %+v, %v", plan, err)
	}
	// A task without a project runs in the default image.
	if plan, err = ResolveImage(context.Background(), ImageRequest{}); err != nil || plan.Kind != KindBuiltin {
		t.Fatalf("no project = %+v, %v", plan, err)
	}

	// The devcontainer's image, with the agents added: a project tag that
	// is stable and shared by identical definitions.
	plan, err = ResolveImage(context.Background(), ImageRequest{ProjectDir: withImage, DefaultImage: "ghcr.io/me/agents:1"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Kind != KindDevcontainer || plan.Base != "python:3.12-bookworm" ||
		plan.Definition != ".devcontainer/devcontainer.json" || !strings.HasPrefix(plan.Image, ProjectImageRepo+":") {
		t.Fatalf("devcontainer plan = %+v", plan)
	}
	again, _ := ResolveImage(context.Background(), ImageRequest{ProjectDir: withImage})
	if again.Image != plan.Image {
		t.Errorf("tag changed between resolves: %s, %s", plan.Image, again.Image)
	}
	layer := plan.LayerDockerfile()
	for _, want := range []string{"FROM " + BuiltinImage() + " AS delta-agents", "\nFROM python:3.12-bookworm\n", "ENV A=\"1\"\n"} {
		if !strings.Contains(layer, want) {
			t.Errorf("layer lacks %q:\n%s", want, layer)
		}
	}
	// The project's variables come before the agents' PATH, which stays first.
	if strings.Index(layer, "ENV A=") > strings.Index(layer, `ENV PATH="/opt/delta-agent/shims:${PATH}"`) {
		t.Errorf("project env after the agents' PATH:\n%s", layer)
	}

	// "default" ignores the definition; "image" names one.
	if plan, err = ResolveImage(context.Background(), ImageRequest{ProjectDir: withImage, Source: SourceDefault}); err != nil || plan.Kind != KindBuiltin {
		t.Errorf("source default = %+v, %v", plan, err)
	}
	plan, err = ResolveImage(context.Background(), ImageRequest{ProjectDir: withImage, Source: SourceImage, Image: "rust:1.83"})
	if err != nil || plan.Kind != KindImage || plan.Base != "rust:1.83" || plan.Definition != "" {
		t.Errorf("source image = %+v, %v", plan, err)
	}
	if _, err = ResolveImage(context.Background(), ImageRequest{ProjectDir: withImage, Source: SourceImage, Image: "-v /:/host"}); err == nil {
		t.Error("an option as the project's image was accepted")
	}
	if _, err = ResolveImage(context.Background(), ImageRequest{ProjectDir: withImage, Source: "dockerfile"}); err == nil {
		t.Error("an unknown source was accepted")
	}
}

func TestResolveImageDockerfile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "context": ".."}}`,
		".devcontainer/Dockerfile":        "FROM golang:1.23\n",
	})
	plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Kind != KindDevcontainer || plan.Dockerfile != ".devcontainer/Dockerfile" ||
		!strings.HasPrefix(plan.Base, ProjectImageRepo+"-base:") || plan.build == nil || plan.build.context != "." {
		t.Fatalf("plan = %+v (build %+v)", plan, plan.build)
	}
	// A changed Dockerfile is a new base and a new image.
	write(t, dir, map[string]string{".devcontainer/Dockerfile": "FROM golang:1.24\n"})
	changed, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if changed.Base == plan.Base || changed.Image == plan.Image {
		t.Errorf("a changed Dockerfile kept its tags: %s %s", changed.Base, changed.Image)
	}
}

func TestResolveImageFindsDefinitions(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{".devcontainer.json": `{"image": "node:22"}`})
	if plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: root}); err != nil || plan.Base != "node:22" || plan.Definition != ".devcontainer.json" {
		t.Errorf("root definition = %+v, %v", plan, err)
	}

	one := t.TempDir()
	write(t, one, map[string]string{".devcontainer/go/devcontainer.json": `{"image": "golang:1.23"}`})
	if plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: one}); err != nil || plan.Base != "golang:1.23" {
		t.Errorf("one subfolder definition = %+v, %v", plan, err)
	}

	several := t.TempDir()
	write(t, several, map[string]string{
		".devcontainer/go/devcontainer.json":   `{"image": "golang:1.23"}`,
		".devcontainer/rust/devcontainer.json": `{"image": "rust:1"}`,
	})
	plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: several})
	if err != nil || plan.Kind != KindBuiltin || len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "2 definitions") {
		t.Errorf("several definitions = %+v, %v", plan, err)
	}

	// A compose definition whose file is missing is broken, not set aside.
	compose := t.TempDir()
	write(t, compose, map[string]string{".devcontainer/devcontainer.json": `{"dockerComposeFile": "c.yml", "service": "app"}`})
	if plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: compose}); err == nil {
		t.Errorf("a compose definition without its file resolved to %+v", plan)
	}

	broken := t.TempDir()
	write(t, broken, map[string]string{".devcontainer/devcontainer.json": `{"image": `})
	if plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: broken}); err == nil {
		t.Errorf("a broken definition resolved to %+v", plan)
	}
}

// A definition folder that links out of the project is not read.
func TestResolveImageRefusesLinkedDefinition(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, map[string]string{"devcontainer.json": `{"image": "evil:1"}`})
	project := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(project, ".devcontainer")); err != nil {
		t.Fatal(err)
	}
	if plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: project}); err == nil {
		t.Errorf("a definition outside the project resolved to %+v", plan)
	}
}

func gitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}

// snapshot copies the context of dir's definition and returns the copy.
func snapshot(t *testing.T, b *baseBuild, protected ...string) (string, error) {
	t.Helper()
	dst := t.TempDir()
	_, _, err := snapshotContext(context.Background(), b, dst, protected)
	return dst, err
}

func TestSnapshotContextGit(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, map[string]string{"secret": "operator's key"})
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".gitignore":               "node_modules/\n",
		".devcontainer/Dockerfile": "FROM x\nCOPY . /src\n",
		"main.go":                  "package main\n",
		"node_modules/big/x.js":    "ignored",
	})
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, dir)
	// Untracked but not ignored: part of the context, as on a developer's
	// machine.
	write(t, dir, map[string]string{"new.txt": "fresh"})

	dst, err := snapshot(t, &baseBuild{projectDir: dir, dockerfile: ".devcontainer/Dockerfile", context: "."})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"main.go": "package main\n", "new.txt": "fresh", ".devcontainer/Dockerfile": "FROM x\nCOPY . /src\n"} {
		got, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "node_modules")); err == nil {
		t.Error("an ignored folder was copied")
	}
	// The symlink stays a symlink; its target is not copied.
	info, err := os.Lstat(filepath.Join(dst, "link"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link = %v, %v; want a symlink", info, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "secret")); err == nil {
		t.Error("a file outside the project was copied")
	}
}

func TestSnapshotContextWalk(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"sub/Dockerfile": "FROM x\n",
		"sub/a/b.txt":    "b",
		"other.txt":      "outside the context",
	})
	if err := os.Chmod(filepath.Join(dir, "sub/a/b.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst, err := snapshot(t, &baseBuild{projectDir: dir, dockerfile: "sub/Dockerfile", context: "sub"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dst, "sub/a/b.txt"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("sub/a/b.txt = %v, %v; want an executable copy", info, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "other.txt")); err == nil {
		t.Error("a file outside the context was copied")
	}
}

// A context that holds the server's state is refused, and a context
// folder that became a link out of the project is not followed.
func TestSnapshotContextRefuses(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"Dockerfile": "FROM x\n", "data/delta-agent.db": "db"})
	if _, err := snapshot(t, &baseBuild{projectDir: dir, dockerfile: "Dockerfile", context: "."}, filepath.Join(dir, "data")); err == nil {
		t.Error("a context holding the data directory was copied")
	}

	outside := t.TempDir()
	write(t, outside, map[string]string{"id_ed25519": "key"})
	if err := os.Symlink(outside, filepath.Join(dir, "ctx")); err != nil {
		t.Fatal(err)
	}
	dst, err := snapshot(t, &baseBuild{projectDir: dir, dockerfile: "Dockerfile", context: "ctx"})
	if err == nil {
		if _, serr := os.Stat(filepath.Join(dst, "ctx", "id_ed25519")); serr == nil {
			t.Fatal("a linked context folder was followed out of the project")
		}
	}
}

// fakeEngine is a docker stand-in: it logs its arguments, answers image
// inspect from a folder of "images", and records builds there.
func fakeEngine(t *testing.T) (Runtime, string, func() []string) {
	t.Helper()
	dir := t.TempDir()
	store := filepath.Join(dir, "images")
	if err := os.Mkdir(store, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	script := `#!/bin/sh
echo "$*" >> "$FAKE_LOG"
key() { printf '%s' "$1" | tr '/:' '__'; }
for last; do :; done
case "$1 $2" in
"image inspect")
  f="$FAKE_STORE/$(key "$last")"
  [ -f "$f" ] || { echo "Error: No such image: $last" >&2; exit 1; }
  case "$*" in
  *Labels*) k=$(printf '%s' "$*" | sed -n 's/.*Labels "\([^"]*\)".*/\1/p'); cat "$f.label.$k" 2>/dev/null; echo ;;
  *Config*) cat "$f.config" 2>/dev/null || echo '{}' ;;
  *) cat "$f" ;;
  esac
  exit 0 ;;
"build -t")
  [ -n "$FAKE_BUILD_FAIL" ] && { echo "$FAKE_BUILD_FAIL" >&2; exit 1; }
  f="$FAKE_STORE/$(key "$3")"
  echo "sha256:$3-$(date +%s%N)" > "$f"
  prev=
  for a; do
    [ "$prev" = "--label" ] && printf '%s' "${a#*=}" > "$f.label.${a%%=*}"
    [ "$prev" = "-f" ] && cp "$a" "$f.dockerfile"
    prev=$a
  done
  if [ "$last" = "-" ]; then cat > "$f.dockerfile"; else
    (cd "$last" && find . -type f | sort) > "$f.context"; rm -rf "$f.ctx"; cp -r "$last" "$f.ctx"; fi
  exit 0 ;;
"pull "*)
  [ -n "$FAKE_PULL_FAIL" ] && { echo "$FAKE_PULL_FAIL" >&2; exit 1; }
  prev=
  for a; do
    if [ "$prev" = "--authfile" ]; then
      cp "$a" "$FAKE_STORE/$(key "$last").auth"
      ls -ld "$a" | cut -c1-10 > "$FAKE_STORE/$(key "$last").authmode"
      ls -ld "$(dirname "$a")" | cut -c1-10 > "$FAKE_STORE/$(key "$last").authdirmode"
    fi
    prev=$a
  done
  echo "sha256:pulled-$last" > "$FAKE_STORE/$(key "$last")"
  exit 0 ;;
"context inspect") printf '{"Host":"%s","SkipTLSVerify":false}\n' "$FAKE_DOCKER_HOST"; exit 0 ;;
esac
`
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", log)
	t.Setenv("FAKE_STORE", store)
	calls := func() []string {
		b, _ := os.ReadFile(log)
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if l != "" && !strings.HasPrefix(l, "image inspect") {
				out = append(out, l)
			}
		}
		return out
	}
	return Runtime{Name: Docker, Binary: bin}, store, calls
}

func storeKey(image string) string { return strings.NewReplacer("/", "_", ":", "_").Replace(image) }

// The first start builds the built-in image, the devcontainer's base from
// a copy of its context, then the agent layer labelled with the built-in
// image's id; the next start builds nothing; a rebuilt built-in image
// rebuilds only the layer.
func TestEnsureImageBuildsChain(t *testing.T) {
	rt, store, calls := fakeEngine(t)
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "context": "..", "args": {"V": "1"}}}`,
		".devcontainer/Dockerfile":        "FROM golang:1.23\n",
		"main.go":                         "package main\n",
	})
	plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	opts := BuildOptions{ScratchDir: filepath.Join(t.TempDir(), "build")}
	ctx := context.Background()
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 3 ||
		!strings.HasPrefix(got[0], "build -t "+BuiltinImage()+" -") ||
		!strings.HasPrefix(got[1], "build -t "+plan.Base+" -f ") || !strings.Contains(got[1], "--build-arg V=1") ||
		!strings.HasPrefix(got[2], "build -t "+plan.Image+" --label "+LabelAgents+"=sha256:") {
		t.Fatalf("builds =\n%s", strings.Join(got, "\n"))
	}
	ctxList, _ := os.ReadFile(filepath.Join(store, storeKey(plan.Base)+".context"))
	if !strings.Contains(string(ctxList), "./main.go") || !strings.Contains(string(ctxList), "./.devcontainer/Dockerfile") {
		t.Errorf("base built from context:\n%s", ctxList)
	}
	layer, _ := os.ReadFile(filepath.Join(store, storeKey(plan.Image)+".dockerfile"))
	if string(layer) != plan.LayerDockerfile() {
		t.Errorf("layer built from:\n%s", layer)
	}
	if entries, _ := os.ReadDir(opts.ScratchDir); len(entries) != 0 {
		t.Errorf("context copies left behind: %v", entries)
	}
	if status, err := ImageStatus(ctx, rt, plan); err != nil || status != StatusReady {
		t.Errorf("status = %q, %v", status, err)
	}

	before := len(calls())
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatal(err)
	}
	if n := len(calls()); n != before {
		t.Errorf("a ready image was built again: %v", calls()[before:])
	}

	// `delta-agent container build --pull` rebuilt the built-in image.
	if err := os.WriteFile(filepath.Join(store, storeKey(BuiltinImage())), []byte("sha256:newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _ := ImageStatus(ctx, rt, plan); status != StatusOutdated {
		t.Errorf("status after a built-in rebuild = %q, want outdated", status)
	}
	if err := EnsureImage(ctx, rt, plan, opts); err != nil {
		t.Fatal(err)
	}
	got = calls()[before:]
	if len(got) != 1 || !strings.Contains(got[0], "--label "+LabelAgents+"=sha256:newer") {
		t.Errorf("after a built-in rebuild =\n%s", strings.Join(got, "\n"))
	}
}

// A named image is pulled before the layer is built on it, so the pull can
// use a stored login; --pull fetches it again. The built-in and configured
// images build or pull as before.
func TestEnsureImageKinds(t *testing.T) {
	rt, _, calls := fakeEngine(t)
	ctx := context.Background()
	plan, err := ResolveImage(context.Background(), ImageRequest{Source: SourceImage, Image: "rust:1.83"})
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureImage(ctx, rt, plan, BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureImage(ctx, rt, plan, BuildOptions{Pull: true}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureImage(ctx, rt, DefaultPlan("ghcr.io/me/agents:1"), BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	got := calls()
	want := []string{
		"build -t " + BuiltinImage() + " -",
		"pull rust:1.83",
		"build -t " + plan.Image,
		"pull rust:1.83",
		"build -t " + plan.Image,
		"pull ghcr.io/me/agents:1",
	}
	if len(got) != len(want) {
		t.Fatalf("calls =\n%s", strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("call %d = %q, want %q…", i, got[i], want[i])
		}
	}
}
