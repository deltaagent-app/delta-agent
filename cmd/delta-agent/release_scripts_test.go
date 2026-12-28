//go:build unix

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// The release scripts (scripts/version.sh, scripts/install.sh,
// scripts/release.sh; docs/development.md, "Releasing Delta Agent") run here
// offline, each from a copy in a temporary folder, since they find the
// repository from their own location.

func copyReleaseScript(t *testing.T, root, name string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "scripts", name)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, src, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

func runScript(t *testing.T, dir string, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	// The scripts read the workflow's and the pipeline's own variables, which
	// are set where these tests run in one.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GITHUB_") && !strings.HasPrefix(kv, "CI_") && !strings.HasPrefix(kv, "GH_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestVersionScript(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	script := copyReleaseScript(t, repo, "version.sh")
	git := func(args ...string) {
		t.Helper()
		if out, err := runScript(t, repo, nil, "git", args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	version := func() string {
		t.Helper()
		out, err := runScript(t, repo, nil, "sh", script)
		if err != nil {
			t.Fatalf("version.sh: %v\n%s", err, out)
		}
		return out
	}
	hash := func() string {
		out, _ := runScript(t, repo, nil, "git", "rev-parse", "--short", "HEAD")
		return out
	}

	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "first")
	if got, want := version(), "0.0.0-dev+g"+hash(); got != want {
		t.Errorf("no tag: %q, want %q", got, want)
	}
	git("tag", "v1.4.2")
	if got := version(); got != "1.4.2" {
		t.Errorf("on v1.4.2: %q", got)
	}
	if err := os.WriteFile(script, append(mustReadFile(t, script), "# a change\n"...), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != "1.4.2+dirty" {
		t.Errorf("on v1.4.2 with a change: %q", got)
	}
	git("commit", "-qam", "second")
	git("commit", "-q", "--allow-empty", "-m", "third")
	if got, want := version(), "1.4.3-dev.2+g"+hash(); got != want {
		t.Errorf("two commits after v1.4.2: %q, want %q", got, want)
	}
	git("tag", "v1.5.0-rc.1")
	git("commit", "-q", "--allow-empty", "-m", "fourth")
	if got, want := version(), "1.5.0-rc.1.dev.1+g"+hash(); got != want {
		t.Errorf("a commit after v1.5.0-rc.1: %q, want %q", got, want)
	}
	git("tag", "nightly") // not a version tag: ignored
	if got, want := version(), "1.5.0-rc.1.dev.1+g"+hash(); got != want {
		t.Errorf("with a tag that is no version: %q, want %q", got, want)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeRelease writes one release's files for this machine into dir: an
// archive whose "binary" is a script that reports version, and SHA256SUMS.
func fakeRelease(t *testing.T, dir, version, reports string) {
	t.Helper()
	osName, arch := map[string]string{"Linux": "linux", "Darwin": "darwin"}, ""
	unameS, _ := runScript(t, dir, nil, "uname", "-s")
	unameM, _ := runScript(t, dir, nil, "uname", "-m")
	switch unameM {
	case "x86_64", "amd64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64"
	}
	if osName[unameS] == "" || arch == "" {
		t.Skipf("no release build for %s/%s", unameS, unameM)
	}
	if unameS == "Darwin" && arch == "amd64" {
		if out, _ := runScript(t, dir, nil, "sysctl", "-n", "hw.optional.arm64"); out == "1" {
			arch = "arm64"
		}
	}
	name := "delta-agent_" + version + "_" + osName[unameS] + "_" + arch
	stage := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := "#!/bin/sh\n[ \"$1\" = version ] && echo " + reports + "\n"
	if err := os.WriteFile(filepath.Join(stage, "delta-agent"), []byte(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, name+".tar.gz")
	if out, err := runScript(t, dir, nil, "tar", "-czf", archive, "-C", filepath.Dir(stage), name); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	sum := sha256.Sum256(mustReadFile(t, archive))
	sums := hex.EncodeToString(sum[:]) + "  " + name + ".tar.gz\n"
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallScript(t *testing.T) {
	root := t.TempDir()
	script := copyReleaseScript(t, root, "install.sh")
	bin := filepath.Join(root, "bin")
	install := func(from string, args ...string) (string, error) {
		return runScript(t, root, []string{"DELTA_AGENT_INSTALL_RELEASES=", "HOME=" + root},
			"sh", append([]string{script, "--from", from, "--dir", bin}, args...)...)
	}

	good := filepath.Join(root, "good")
	os.MkdirAll(good, 0o755)
	fakeRelease(t, good, "1.4.2", "1.4.2")
	out, err := install(good)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if got, _ := runScript(t, root, nil, filepath.Join(bin, "delta-agent"), "version"); got != "1.4.2" {
		t.Fatalf("installed delta-agent reports %q\n%s", got, out)
	}

	if out, err := install(good, "--version", "1.4.3"); err == nil || !strings.Contains(out, "holds 1.4.2, not 1.4.3") {
		t.Errorf("another version than the folder holds: err %v\n%s", err, out)
	}

	upgrade := filepath.Join(root, "upgrade")
	os.MkdirAll(upgrade, 0o755)
	fakeRelease(t, upgrade, "1.5.0", "1.5.0")
	if out, err := install(upgrade); err != nil || !strings.Contains(out, "from 1.4.2 to 1.5.0") {
		t.Errorf("upgrade: err %v\n%s", err, out)
	}

	tampered := filepath.Join(root, "tampered")
	os.MkdirAll(tampered, 0o755)
	fakeRelease(t, tampered, "1.6.0", "1.6.0")
	archives, _ := filepath.Glob(filepath.Join(tampered, "*.tar.gz"))
	f, _ := os.OpenFile(archives[0], os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("x")
	f.Close()
	if out, err := install(tampered); err == nil || !strings.Contains(out, "does not match SHA256SUMS") {
		t.Errorf("tampered archive: err %v\n%s", err, out)
	}

	lying := filepath.Join(root, "lying")
	os.MkdirAll(lying, 0o755)
	fakeRelease(t, lying, "1.7.0", "1.6.9")
	if out, err := install(lying); err == nil || !strings.Contains(out, `reports "1.6.9", not 1.7.0`) {
		t.Errorf("binary reporting another version: err %v\n%s", err, out)
	}
	if got, _ := runScript(t, root, nil, filepath.Join(bin, "delta-agent"), "version"); got != "1.5.0" {
		t.Errorf("a refused install replaced the binary: it reports %q", got)
	}

	// The repository's copy names no releases: it needs --from.
	out, err = runScript(t, root, []string{"DELTA_AGENT_INSTALL_RELEASES=", "HOME=" + root}, "sh", script, "--dir", bin)
	if err == nil || !strings.Contains(out, "names no releases") {
		t.Errorf("unfilled install.sh without --from: err %v\n%s", err, out)
	}
}

// releaseServer serves releases the way GitHub does: each one's files under
// download/<tag>/, and latest/download/ redirecting to the release marked as
// the latest, or a 404 while there is none.
func releaseServer(t *testing.T, dir, latest string) string {
	t.Helper()
	const base = "/group/delta-agent/releases/"
	mux := http.NewServeMux()
	mux.Handle(base+"download/", http.StripPrefix(base+"download/", http.FileServer(http.Dir(dir))))
	mux.HandleFunc(base+"latest/download/", func(w http.ResponseWriter, r *http.Request) {
		if latest == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, base+"download/"+latest+"/"+path.Base(r.URL.Path), http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + strings.TrimSuffix(base, "/")
}

// The released install.sh takes the latest stable release from GitHub, never a
// pre-release unless it is named, and requires the signature when it can check.
func TestInstallScriptFromReleases(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	root := t.TempDir()
	script := copyReleaseScript(t, root, "install.sh")
	const signer = "https://github.example/group/delta-agent/.github/workflows/release.yml@refs/tags/"
	filled := strings.NewReplacer("@SIGNER@", signer, "@OIDC_ISSUER@", "https://issuer.example").
		Replace(string(mustReadFile(t, script)))
	if err := os.WriteFile(script, []byte(filled), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestScript(t, root, "stub-bin/cosign", "#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$COSIGN_LOG\"\n")
	cosignLog := filepath.Join(root, "cosign.log")

	files := filepath.Join(root, "files")
	for _, v := range []string{"1.4.2", "1.5.0-rc.1", "1.4.1"} {
		dir := filepath.Join(files, "v"+v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		fakeRelease(t, dir, v, v)
		if v != "1.4.1" {
			writeTestScript(t, dir, "SHA256SUMS.sigstore.json", "{}\n")
		}
	}
	writeTestScript(t, files, "v1.4.2/latest.json", "{\n  \"version\": \"1.4.2\",\n  \"released_at\": \"2026-12-20T10:00:00Z\"\n}\n")
	stable, onlyPre := releaseServer(t, files, "v1.4.2"), releaseServer(t, files, "")

	for _, tc := range []struct {
		name, releases string
		args           []string
		installs, want string // want is in a refusal
	}{
		{"the latest", stable, nil, "1.4.2", ""},
		{"a named pre-release", stable, []string{"--version", "v1.5.0-rc.1"}, "1.5.0-rc.1", ""},
		{"a named pre-release before any stable", onlyPre, []string{"--version", "1.5.0-rc.1"}, "1.5.0-rc.1", ""},
		{"nothing stable yet", onlyPre, nil, "", "A pre-release needs --version"},
		{"an unknown version", stable, []string{"--version", "9.9.9"}, "", "no release 9.9.9"},
		{"a release without a signature", stable, []string{"--version", "1.4.1"}, "", "could not download the signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			os.Remove(cosignLog)
			out, err := runScript(t, root, []string{"DELTA_AGENT_INSTALL_RELEASES=" + tc.releases, "HOME=" + root,
				"COSIGN_LOG=" + cosignLog, "PATH=" + filepath.Join(root, "stub-bin") + ":" + os.Getenv("PATH")},
				"sh", append([]string{script, "--dir", bin}, tc.args...)...)
			if tc.want != "" {
				if err == nil || !strings.Contains(out, tc.want) {
					t.Fatalf("err %v, want a refusal with %q\n%s", err, tc.want, out)
				}
				if _, err := os.Stat(filepath.Join(bin, "delta-agent")); !os.IsNotExist(err) {
					t.Errorf("a refused install left a binary: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("install: %v\n%s", err, out)
			}
			if got, _ := runScript(t, root, nil, filepath.Join(bin, "delta-agent"), "version"); got != tc.installs {
				t.Errorf("installed %q, want %q", got, tc.installs)
			}
			if log := string(mustReadFile(t, cosignLog)); !strings.Contains(log, "--certificate-identity "+signer+"v"+tc.installs+" ") ||
				!strings.Contains(log, "--certificate-oidc-issuer https://issuer.example") {
				t.Errorf("cosign ran as %q", log)
			}
		})
	}
}

const testReleaseURL = "https://github.example/group/delta-agent"

// releaseFixture is a repository with release.sh and stubs of what publish
// calls. gh logs its arguments; DRAFT=true makes it report a draft.
type releaseFixture struct {
	t    *testing.T
	root string
	log  string
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	for _, tool := range []string{"git", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	root := t.TempDir()
	copyReleaseScript(t, root, "release.sh")
	writeTestScript(t, root, "scripts/verify-publication.sh", "#!/bin/sh\nprintf 'verify %s\\n' \"$*\" >>\"$CALLS\"\nexit \"${VERIFY_RC:-0}\"\n")
	writeTestScript(t, root, "stub-bin/gh", `#!/bin/sh
printf 'gh %s\n' "$*" >>"$CALLS"
[ "$2" != view ] || echo "${DRAFT:-false}"
`)
	writeTestScript(t, root, "stub-bin/cosign", `#!/bin/sh
printf 'cosign %s\n' "$*" >>"$CALLS"
[ "$1" != sign-blob ] || echo '{}' >"$4"
[ "$1" != verify-blob ] || exit "${COSIGN_RC:-0}"
`)
	writeTestScript(t, root, "cmd/delta-agent/main.go", "package main\n")
	f := &releaseFixture{t: t, root: root, log: filepath.Join(root, "calls.log")}
	f.git("init", "-q")
	f.git("add", ".")
	f.git("commit", "-qm", "release fixture")
	return f
}

func (f *releaseFixture) git(args ...string) string {
	f.t.Helper()
	out, err := runScript(f.t, f.root, nil, "git", args...)
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// built writes the files `release.sh build` leaves for version.
func (f *releaseFixture) built(version string) {
	f.t.Helper()
	dir := filepath.Join(f.root, "release")
	if err := os.RemoveAll(dir); err != nil {
		f.t.Fatal(err)
	}
	var sums strings.Builder
	for _, name := range []string{"delta-agent_" + version + "_linux_amd64.tar.gz", "install.sh", "delta-agent.rb"} {
		body := name + " " + version + "\n"
		writeTestScript(f.t, dir, name, body)
		sum := sha256.Sum256([]byte(body))
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	writeTestScript(f.t, dir, "SHA256SUMS", sums.String())
	writeTestScript(f.t, dir, "RELEASE_NOTES.md", "Notes.\n")
}

// run calls release.sh as the workflow of tag does and returns its output and
// the calls it made.
func (f *releaseFixture) run(command, tag string, extraEnv ...string) (out, calls string, err error) {
	f.t.Helper()
	if err := os.WriteFile(f.log, nil, 0o644); err != nil {
		f.t.Fatal(err)
	}
	env := append([]string{
		"PATH=" + filepath.Join(f.root, "stub-bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"CALLS=" + f.log, "RELEASE_URL=", "RELEASE_DIR=release", "GH_TOKEN=token",
		"GITHUB_SERVER_URL=https://github.example", "GITHUB_REPOSITORY=group/delta-agent",
		"GITHUB_REF_TYPE=tag", "GITHUB_REF_NAME=" + tag,
		"HOMEBREW_TAP_REPO=", "HOMEBREW_TAP_TOKEN=",
	}, extraEnv...)
	out, err = runScript(f.t, f.root, env, "sh", "scripts/release.sh", command)
	return out, string(mustReadFile(f.t, f.log)), err
}

func TestReleasePublish(t *testing.T) {
	published := func(t *testing.T, tag, version string, tags []string, env ...string) (*releaseFixture, string) {
		t.Helper()
		f := newReleaseFixture(t)
		for _, name := range tags {
			f.git("tag", name)
		}
		f.built(version)
		out, calls, err := f.run("publish", tag, env...)
		if err != nil {
			t.Fatalf("publish: %v\n%s", err, out)
		}
		return f, calls
	}
	wantCalls := func(t *testing.T, calls string, want ...string) {
		t.Helper()
		rest := calls
		for _, w := range want {
			_, after, ok := strings.Cut(rest, w)
			if !ok {
				t.Fatalf("calls lack, in order, %q:\n%s", w, calls)
			}
			rest = after
		}
	}

	t.Run("the highest stable release becomes the latest", func(t *testing.T) {
		f, calls := published(t, "v1.5.0", "1.5.0", []string{"v1.4.2", "v1.5.0", "v1.6.0-rc.1"})
		wantCalls(t, calls,
			"verify package "+testReleaseURL+" v1.5.0\n",
			"cosign sign-blob",
			"cosign verify-blob --bundle release/SHA256SUMS.sigstore.json --certificate-identity "+
				testReleaseURL+"/.github/workflows/release.yml@refs/tags/v1.5.0 --certificate-oidc-issuer https://token.actions.githubusercontent.com",
			"gh release create v1.5.0 --draft --verify-tag --prerelease=false",
			"release/delta-agent_1.5.0_linux_amd64.tar.gz release/install.sh release/delta-agent.rb release/SHA256SUMS release/SHA256SUMS.sigstore.json release/latest.json\n",
			"gh release edit v1.5.0 --draft=false --prerelease=false --latest=true\n")
		if strings.Contains(calls, "release delete") {
			t.Errorf("deleted a release that was not a draft:\n%s", calls)
		}
		var fields map[string]string
		raw := mustReadFile(t, filepath.Join(f.root, "release", "latest.json"))
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("latest.json: %v\n%s", err, raw)
		}
		for key, want := range map[string]string{
			"version":     "1.5.0",
			"released_at": f.git("log", "-1", "--format=%cI"),
			"release_url": testReleaseURL + "/releases/tag/v1.5.0",
			"install_url": testReleaseURL + "/releases/download/v1.5.0/install.sh",
		} {
			if fields[key] != want {
				t.Errorf("latest.json %s = %q, want %q", key, fields[key], want)
			}
		}
	})

	for _, tc := range []struct {
		name, tag, version, pre string
		tags                    []string
	}{
		{"a pre-release", "v1.6.0-rc.1", "1.6.0-rc.1", "true", []string{"v1.5.0", "v1.6.0-rc.1"}},
		{"a pre-release before any stable", "v0.1.0-rc.1", "0.1.0-rc.1", "true", []string{"v0.1.0-rc.1"}},
		{"a fix to an older line", "v1.4.3", "1.4.3", "false", []string{"v1.4.3", "v1.5.0"}},
	} {
		t.Run(tc.name+" is not the latest", func(t *testing.T) {
			f, calls := published(t, tc.tag, tc.version, tc.tags)
			wantCalls(t, calls,
				"gh release create "+tc.tag+" --draft --verify-tag --prerelease="+tc.pre,
				"gh release edit "+tc.tag+" --draft=false --prerelease="+tc.pre+" --latest=false\n")
			if strings.Contains(calls, "latest.json") {
				t.Errorf("attached latest.json:\n%s", calls)
			}
			if _, err := os.Stat(filepath.Join(f.root, "release", "latest.json")); !os.IsNotExist(err) {
				t.Errorf("wrote latest.json: %v", err)
			}
		})
	}

	t.Run("a draft left by a failed run is replaced", func(t *testing.T) {
		_, calls := published(t, "v1.5.0", "1.5.0", []string{"v1.5.0"}, "DRAFT=true")
		wantCalls(t, calls, "gh release delete v1.5.0 --yes\n", "gh release create v1.5.0 --draft")
	})

	for _, tc := range []struct{ name, env, want string }{
		{"a refused publication check", "VERIFY_RC=1", ""},
		{"a signature that does not verify", "COSIGN_RC=1", "does not verify"},
		{"a branch", "GITHUB_REF_TYPE=branch", "version tag"},
		{"no token", "GH_TOKEN=", "needs GH_TOKEN"},
	} {
		t.Run(tc.name+" publishes nothing", func(t *testing.T) {
			f := newReleaseFixture(t)
			f.git("tag", "v1.5.0")
			f.built("1.5.0")
			out, calls, err := f.run("publish", "v1.5.0", tc.env)
			if err == nil || !strings.Contains(out, tc.want) || strings.Contains(calls, "gh ") {
				t.Fatalf("err %v, want a refusal with %q\n%s\n%s", err, tc.want, out, calls)
			}
		})
	}
}

// The tap moves for the highest stable release only.
func TestReleaseTap(t *testing.T) {
	f := newReleaseFixture(t)
	tap := filepath.Join(f.root, "tap.git")
	f.git("init", "-q", "--bare", tap)
	env := []string{"HOMEBREW_TAP_REPO=group/homebrew-delta-agent", "HOMEBREW_TAP_TOKEN=token",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url." + tap + ".insteadOf",
		"GIT_CONFIG_VALUE_0=https://github.com/group/homebrew-delta-agent.git"}
	f.git("tag", "v1.5.0")
	f.git("tag", "v1.6.0-rc.1")

	f.built("1.6.0-rc.1")
	if out, _, err := f.run("tap", "v1.6.0-rc.1", env...); err != nil || !strings.Contains(out, "the tap keeps its formula") {
		t.Fatalf("a pre-release: %v\n%s", err, out)
	}
	f.built("1.5.0")
	if out, _, err := f.run("tap", "v1.5.0"); err != nil || !strings.Contains(out, "the tap is not updated") {
		t.Fatalf("without a tap: %v\n%s", err, out)
	}
	for _, want := range []string{"the tap now installs 1.5.0", "the tap already has 1.5.0"} {
		if out, _, err := f.run("tap", "v1.5.0", env...); err != nil || !strings.Contains(out, want) {
			t.Fatalf("want %q: %v\n%s", want, err, out)
		}
	}
	got := f.git("--git-dir", tap, "log", "--all", "--format=%an <%ae>|%s", "--name-only")
	if want := "Delta Agent maintainers <maintainers@delta-agent.invalid>|delta-agent 1.5.0\n\nFormula/delta-agent.rb"; got != want {
		t.Errorf("tap history = %q, want %q", got, want)
	}
}

func TestReleaseNotesFromChangelog(t *testing.T) {
	root := t.TempDir()
	script := copyReleaseScript(t, root, "release.sh")
	changelog := `# Changelog

Intro text.

## Unreleased

- Not out yet.

## [1.5.0] - 2026-12-20

### Added

- A feature.

### Upgrade notes

- Migrations 0074 and 0075.

## 1.4.2 - 2026-12-01

- A fix.
`
	if err := os.WriteFile(filepath.Join(root, "CHANGELOG.md"), []byte(changelog), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runScript(t, root, nil, "sh", script, "notes", "v1.5.0")
	if err != nil {
		t.Fatalf("notes v1.5.0: %v\n%s", err, out)
	}
	if want := "### Added\n\n- A feature.\n\n### Upgrade notes\n\n- Migrations 0074 and 0075."; out != want {
		t.Errorf("notes v1.5.0 =\n%s\nwant\n%s", out, want)
	}
	if out, err := runScript(t, root, nil, "sh", script, "notes", "v1.4.2"); err != nil || out != "- A fix." {
		t.Errorf("notes v1.4.2 = %q, %v", out, err)
	}
	if out, err := runScript(t, root, nil, "sh", script, "notes", "v1.4.3"); err == nil || !strings.Contains(out, `no section "## 1.4.3"`) {
		t.Errorf("notes of a version without a section: err %v\n%s", err, out)
	}
	if out, err := runScript(t, root, nil, "sh", script, "notes", "1.5.0"); err == nil || !strings.Contains(out, "version tag") {
		t.Errorf("notes without the v: err %v\n%s", err, out)
	}
}

func copyTestTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, name)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func writeTestScript(t *testing.T, root, rel, body string) {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// scripts/release.sh build ships the static documentation site as its own
// versioned archive, built from docs/site.json by cmd/docs and listed in
// SHA256SUMS next to the binary archives.
func TestReleaseBuildShipsDocsSite(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	script := copyReleaseScript(t, root, "release.sh")
	copyReleaseScript(t, root, "install.sh")
	copyReleaseScript(t, root, "version.sh")
	writeTestScript(t, root, "scripts/notices.sh", "#!/bin/sh\nmkdir -p internal/api/dist\nprintf 'notices\\n' > internal/api/dist/THIRD-PARTY-NOTICES.txt\n")
	copyTestTree(t, filepath.Join("..", "..", "internal", "docssite"), filepath.Join(root, "internal", "docssite"))
	copyTestTree(t, filepath.Join("..", "..", "cmd", "docs"), filepath.Join(root, "cmd", "docs"))
	if data, err := os.ReadFile(filepath.Join("..", "..", "go.sum")); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(filepath.Join(root, "go.sum"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"go.mod":                  "module deltaagent.app/delta-agent\n\ngo 1.27.4\n\nrequire github.com/yuin/goldmark v1.8.8\n",
		"cmd/delta-agent/main.go": "package main\n\nvar version = \"dev\"\n\nfunc main() {}\n",
		"web/dist/index.html":     "<!doctype html><title>Delta Agent</title>\n",
		"README.md":               "# Delta Agent\n",
		"LICENSE":                 "EUPL\n",
		"CHANGELOG.md":            "# Changelog\n\n## 1.4.2\n\n- A [change](docs/user/start.md#x), [license](LICENSE), [site](https://example.com/docs/).\n",
		"docs/site.json": `{
  "title": "Delta Agent",
  "tagline": "A local control plane for coding agents.",
  "description": "Test documentation.",
  "repo_url": "https://gitlab.example.com/group/repo",
  "assets": "docs/user/assets",
  "home_source": "docs/user/index.md",
  "install": "echo install",
  "sections": [
    {
      "slug": "start",
      "title": "Start",
      "pages": [
        {"slug": "index", "title": "Start here", "source": "docs/user/start.md"}
      ]
    }
  ]
}`,
		"docs/user/index.md":        "# Delta Agent\n\nWelcome to the documentation.\n",
		"docs/user/start.md":        "# Start here\n\n## Install\n\nRun the installer.\n",
		"docs/user/assets/demo.png": "PNG\n",
		".gitignore":                "/release/\n",
	} {
		name := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git := func(args ...string) string {
		t.Helper()
		out, err := runScript(t, root, nil, "git", args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "Release 1.4.2")
	git("tag", "v1.4.2")

	out, err := runScript(t, root, []string{"TARGETS=linux/amd64", "SKIP_WEB=1", "RELEASE_URL=" + testReleaseURL}, "sh", script, "build", "v1.4.2")
	if err != nil {
		t.Fatalf("release.sh build: %v\n%s", err, out)
	}
	release := filepath.Join(root, "release")
	docsArchive := filepath.Join(release, "delta-agent-docs_1.4.2_static.tar.gz")
	if _, err := os.Stat(docsArchive); err != nil {
		t.Fatalf("missing docs archive: %v\n%s", err, out)
	}
	binArchive := filepath.Join(release, "delta-agent_1.4.2_linux_amd64.tar.gz")
	if _, err := os.Stat(binArchive); err != nil {
		t.Fatalf("missing binary archive: %v", err)
	}
	if files, err := runScript(t, root, nil, "tar", "-tzf", binArchive); err != nil || !strings.Contains(files, "/LICENSE\n") {
		t.Errorf("binary archive lacks LICENSE: %v\n%s", err, files)
	}
	if formula := mustReadFile(t, filepath.Join(release, "delta-agent.rb")); !strings.Contains(string(formula), `license "EUPL-1.2"`) {
		t.Errorf("formula does not name the license:\n%s", formula)
	}
	for name, want := range map[string]string{
		"delta-agent.rb":   `url "` + testReleaseURL + `/releases/download/v1.4.2/delta-agent_1.4.2_linux_amd64.tar.gz"`,
		"install.sh":       `SIGNER="` + testReleaseURL + `/.github/workflows/release.yml@refs/tags/"`,
		"latest.json":      `"version": "1.4.2"`,
		"RELEASE_NOTES.md": "curl -fsSL " + testReleaseURL + "/releases/download/v1.4.2/install.sh | sh -s -- --version 1.4.2",
	} {
		if body := string(mustReadFile(t, filepath.Join(release, name))); !strings.Contains(body, want) {
			t.Errorf("%s lacks %q:\n%s", name, want, body)
		}
	}
	notes := string(mustReadFile(t, filepath.Join(release, "RELEASE_NOTES.md")))
	if want := "- A [change](" + testReleaseURL + "/blob/v1.4.2/docs/user/start.md#x), [license](" + testReleaseURL +
		"/blob/v1.4.2/LICENSE), [site](https://example.com/docs/)."; !strings.Contains(notes, want) {
		t.Errorf("release notes lack %q:\n%s", want, notes)
	}
	listing, err := runScript(t, root, nil, "tar", "-tzf", docsArchive)
	if err != nil {
		t.Fatalf("list docs archive: %v\n%s", err, listing)
	}
	for _, want := range []string{
		"delta-agent-docs_1.4.2_static/index.html",
		"delta-agent-docs_1.4.2_static/start/index.html",
		"delta-agent-docs_1.4.2_static/assets/docs.css",
		"delta-agent-docs_1.4.2_static/assets/docs.js",
		"delta-agent-docs_1.4.2_static/assets/demo.png",
		"delta-agent-docs_1.4.2_static/assets/search-index.js",
	} {
		found := false
		for _, line := range strings.Split(listing, "\n") {
			if strings.TrimPrefix(line, "./") == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("docs archive lacks %s:\n%s", want, listing)
		}
	}

	extract := t.TempDir()
	if out, err := runScript(t, extract, nil, "tar", "-xzf", docsArchive); err != nil {
		t.Fatalf("extract docs archive: %v\n%s", err, out)
	}
	index, err := os.ReadFile(filepath.Join(extract, "delta-agent-docs_1.4.2_static", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(index), "1.4.2") || !strings.Contains(string(index), "Welcome to the documentation") {
		t.Errorf("archived site index is not the versioned documentation:\n%s", index)
	}
	start, err := os.ReadFile(filepath.Join(extract, "delta-agent-docs_1.4.2_static", "start", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(start), `id="install"`) || !strings.Contains(string(start), "Run the installer.") {
		t.Errorf("archived start page is incomplete:\n%s", start)
	}

	sums, err := os.ReadFile(filepath.Join(release, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(mustReadFile(t, docsArchive))
	wantSum := hex.EncodeToString(sum[:]) + "  delta-agent-docs_1.4.2_static.tar.gz\n"
	if !strings.Contains(string(sums), wantSum) {
		t.Errorf("SHA256SUMS does not list the docs archive's sum:\n%s\nwant line: %s", sums, wantSum)
	}
}

// scripts/publish-public.sh publishes the tree of a private history as one
// squashed commit under a neutral identity, and refuses, writing nothing,
// while the tree, the message or the identity names something private.
func TestPublishPublicScript(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	repo, pub := filepath.Join(root, "private"), filepath.Join(root, "public")
	home := filepath.Join(root, "home", "jdoe")
	script := copyReleaseScript(t, repo, "publish-public.sh")
	env := []string{"HOME=" + home,
		"GIT_AUTHOR_NAME=Jane Private", "GIT_AUTHOR_EMAIL=jane@private.example",
		"GIT_COMMITTER_NAME=Jane Private", "GIT_COMMITTER_EMAIL=jane@private.example"}
	neutral := "Delta Agent maintainers <maintainers@delta-agent.invalid>"
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := runScript(t, dir, env, "git", args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(name, body, msg string) {
		t.Helper()
		write(repo, name, body)
		git(repo, "add", "-A")
		git(repo, "commit", "-qm", msg)
	}
	publish := func(args ...string) (string, error) {
		return runScript(t, repo, env, "sh", append([]string{script}, args...)...)
	}

	git(repo, "init", "-q", "-b", "main")
	git(repo, "remote", "add", "origin", "git@git.example.com:janep/delta-agent.git")
	commit("notes.md", "Ask jane@private.example about ABC-12.\n", "Start (ABC-1)")
	git(repo, "rm", "-q", "notes.md")
	commit("README.md", "Delta Agent. Built in "+home+"/src for ABC-12.\n",
		"Merge branch 'x' of git.example.com:janep/delta-agent")

	if out, err := publish(pub); err == nil || !strings.Contains(out, "no deny file") {
		t.Fatalf("without a deny file: err %v\n%s", err, out)
	}
	write(repo, ".git/info/publish-deny", "# this tracker's tickets\n(^|[^A-Za-z0-9])ABC-[0-9]+\n")
	out, err := publish(pub)
	if err == nil || !strings.Contains(out, "README.md:1:") || !strings.Contains(out, "nothing written") ||
		strings.Contains(out, "ABC-12") || strings.Contains(out, home) {
		t.Fatalf("a ticket id and the home path in the tree: err %v\n%s", err, out)
	}
	if _, err := os.Stat(pub); !os.IsNotExist(err) {
		t.Fatalf("a refused publish wrote %s: %v", pub, err)
	}
	for _, leak := range []string{"jane@private.example", "JANE PRIVATE", "git.example.com/janep/x", "git.example.com:janep"} {
		commit("README.md", "Delta Agent. Ask "+leak+".\n", "Try")
		if out, err := publish("-n", pub); err == nil || !strings.Contains(out, "README.md:1:") || strings.Contains(out, leak) {
			t.Errorf("%q in the tree: err %v\n%s", leak, err, out)
		}
	}
	commit("README.md", "Delta Agent. Write to mary.jane@private.example.org.\n", "Clean up (ABC-13)")
	commit("jane-private/x.md", "x\n", "Add")
	if out, err := publish("-n", pub); err == nil || !strings.Contains(out, "a path in main") || strings.Contains(out, "jane-private") {
		t.Errorf("a path naming the author: err %v\n%s", err, out)
	}
	git(repo, "rm", "-rq", "jane-private")
	git(repo, "commit", "-qm", "Drop")
	if out, err := publish("-m", "See ABC-14", pub); err == nil || !strings.Contains(out, "the message") || strings.Contains(out, "ABC-14") {
		t.Errorf("a ticket id in the message: err %v\n%s", err, out)
	}

	// Check the selected Git objects even when the working copy is clean.
	clean := git(repo, "rev-parse", "HEAD")
	commit("testdata/dialog.ansi", "Ask Jane\x1b[0;32m Private\x1b[0m\n", "Capture")
	capture := git(repo, "rev-parse", "HEAD")
	if err := os.Symlink("../ABC-15", filepath.Join(repo, "alias")); err != nil {
		t.Fatal(err)
	}
	commit("testdata/dialog.ansi", "Ready\n", "Link")
	link := git(repo, "rev-parse", "HEAD")
	git(repo, "rm", "-q", "alias")
	commit("testdata/dialog.ansi", "Ready\x00ABC-16\n", "Binary capture")
	binary := git(repo, "rev-parse", "HEAD")
	git(repo, "rm", "-qr", "testdata")
	git(repo, "commit", "-qm", "Remove fixtures")
	git(repo, "replace", binary, clean)
	for _, rev := range []string{capture, link, binary} {
		if out, err := publish("-r", rev, pub); err == nil || !strings.Contains(out, "matches a deny pattern") ||
			strings.Contains(out, "Jane") || strings.Contains(out, "ABC-") {
			t.Errorf("private fixture at %s: err %v\n%s", rev, err, out)
		}
	}
	git(repo, "replace", "-d", binary)
	if _, err := os.Stat(pub); !os.IsNotExist(err) {
		t.Fatalf("a refused fixture wrote %s: %v", pub, err)
	}

	// Even a neutral, pattern-free history must not supply the first parent.
	other := filepath.Join(root, "unrelated")
	git(root, "init", "-q", "-b", "main", other)
	asNeutral := []string{"GIT_AUTHOR_NAME=Delta Agent maintainers", "GIT_AUTHOR_EMAIL=maintainers@delta-agent.invalid",
		"GIT_COMMITTER_NAME=Delta Agent maintainers", "GIT_COMMITTER_EMAIL=maintainers@delta-agent.invalid"}
	if out, err := runScript(t, other, append(append([]string{}, env...), asNeutral...), "git", "commit", "--allow-empty", "-qm", "Other"); err != nil {
		t.Fatal(out)
	}
	if out, err := publish("-f", "-m", "First", other); err == nil || !strings.Contains(out, "first publish") {
		t.Fatalf("first publish onto existing history: err %v\n%s", err, out)
	}
	if out, err := publish("-n", pub); err != nil || !strings.Contains(out, "an orphan commit") {
		t.Fatalf("first dry run: err %v\n%s", err, out)
	}
	if _, err := os.Stat(pub); !os.IsNotExist(err) || git(repo, "for-each-ref", "refs/publish") != "" {
		t.Fatal("dry run wrote a destination or publication ref")
	}
	if out, err := publish(pub); err != nil {
		t.Fatalf("a clean tree: %v\n%s", err, out)
	}
	if got, want := git(pub, "log", "--all", "--format=%an <%ae>|%cn <%ce>|%P|%s"),
		neutral+"|"+neutral+"||Initial public release"; got != want {
		t.Errorf("public log = %q, want %q", got, want)
	}
	if got := git(pub, "rev-list", "--objects", "--all"); strings.Contains(got, "notes.md") {
		t.Errorf("a removed file reached the public repository:\n%s", got)
	}
	if got := git(pub, "fsck", "--no-reflogs", "--unreachable"); got != "" {
		t.Errorf("unexpected objects outside the public history:\n%s", got)
	}
	if got := git(pub, "remote"); got != "" {
		t.Errorf("public remotes = %q", got)
	}
	if got, want := git(pub, "rev-parse", "HEAD^{tree}"), git(repo, "rev-parse", "main^{tree}"); got != want {
		t.Errorf("public tree %s, private %s", got, want)
	}
	first := git(pub, "rev-parse", "HEAD")
	if out, err := publish("-f", "-m", "Again", other); err == nil || !strings.Contains(out, "must descend") {
		t.Fatalf("unrelated main with -f: err %v\n%s", err, out)
	}

	commit("main.go", "package main\n", "Add main (ABC-15)")
	if out, err := publish(pub); err == nil || !strings.Contains(out, "-m is required") {
		t.Errorf("a later publish without -m: err %v\n%s", err, out)
	}
	if out, err := publish("-m", "Add a main package", pub); err != nil {
		t.Fatalf("a later publish: %v\n%s", err, out)
	}
	if got, want := git(pub, "log", "--format=%P|%an <%ae>|%s", "-1"), first+"|"+neutral+"|Add a main package"; got != want {
		t.Errorf("second public commit = %q, want %q", got, want)
	}
	if out, err := publish("-m", "Again", pub); err != nil || !strings.Contains(out, "nothing to publish") {
		t.Errorf("an unchanged tree: err %v\n%s", err, out)
	}

	// A commit made in the public repository is checked like the rest, and
	// never replaced unnoticed.
	write(pub, "CONTRIBUTING.md", "Welcome.\n")
	git(pub, "add", "-A")
	git(pub, "commit", "-qm", "Add a contributing guide")
	head := git(pub, "rev-parse", "HEAD")
	if out, err := publish("-f", "-m", "Add go.mod", pub); err == nil || !strings.Contains(out, "the identity or message of commit "+head) {
		t.Errorf("a public commit by the author: err %v\n%s", err, out)
	}
	if got := git(pub, "rev-parse", "HEAD"); got != head {
		t.Errorf("a refused publish moved the public main to %s", got)
	}
	git(pub, "reset", "-q", "--hard", "HEAD~1")
	write(pub, "CONTRIBUTING.md", "Welcome.\n")
	git(pub, "add", "-A")
	if out, err := runScript(t, pub, append(append([]string{}, env...), asNeutral...), "git", "commit", "-qm", "Add a contributing guide"); err != nil {
		t.Fatalf("public commit: %v\n%s", err, out)
	}
	commit("CONTRIBUTING.md", "Welcome.\n", "Bring in the contributing guide")
	commit("go.mod", "module x\n", "Add go.mod")
	if out, err := publish("-m", "Add go.mod", pub); err == nil || !strings.Contains(out, "bring its changes") {
		t.Errorf("public main moved: err %v\n%s", err, out)
	}
	if out, err := publish("-f", "-m", "Add go.mod", pub); err != nil {
		t.Fatalf("-f: %v\n%s", err, out)
	}
	if got := git(pub, "rev-list", "--count", "main"); got != "4" {
		t.Errorf("public commits = %s, want 4", got)
	}
}

// scripts/check-private.sh refuses a working tree that matches the private
// deny file, names the place without the text, and passes without the file.
func TestCheckPrivateScript(t *testing.T) {
	repo := t.TempDir()
	script := copyReleaseScript(t, repo, "check-private.sh")
	run := func(env ...string) (string, error) {
		t.Helper()
		return runScript(t, repo, append([]string{"PUBLISH_DENY_FILE="}, env...), "sh", script)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runScript(t, repo, nil, "git", "init", "-q"); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	write("notes.md", "Fine.\nSee abc-12.\n")

	if out, err := run(); err != nil || !strings.Contains(out, "skipped") {
		t.Fatalf("without a deny file: err %v\n%s", err, out)
	}
	if out, err := run("PUBLISH_DENY_FILE=" + filepath.Join(repo, "missing")); err == nil {
		t.Fatalf("a named deny file that is missing passed:\n%s", out)
	}

	write(".git/info/publish-deny", "# tickets\r\n\r\n(^|[^A-Za-z0-9])ABC-[0-9]+\r\n")
	// Untracked, then staged: both are checked.
	for _, step := range []string{"untracked", "staged"} {
		out, err := run()
		if err == nil || !strings.Contains(out, "notes.md:2") || strings.Contains(out, "abc-12") {
			t.Fatalf("%s: err %v\n%s", step, err, out)
		}
		if out, err := runScript(t, repo, nil, "git", "add", "-A"); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
	}

	write("notes.md", "Fine.\n")
	if out, err := run(); err != nil || !strings.Contains(out, "check-private: ok") {
		t.Fatalf("clean tree: err %v\n%s", err, out)
	}
	write("ABC-7.md", "Fine.\n")
	if out, err := run(); err == nil || !strings.Contains(out, "a path") || strings.Contains(out, "ABC-7") {
		t.Fatalf("private path: err %v\n%s", err, out)
	}
	write(".git/info/publish-deny", "(\n")
	if out, err := run(); err == nil || !strings.Contains(out, "invalid") {
		t.Fatalf("invalid pattern: err %v\n%s", err, out)
	}
}

// A release needs go-import metadata naming its repository, a public tag and a
// version that is still free; a branch image, which a private project may
// build, needs none of them.
func TestVerifyPublication(t *testing.T) {
	root := t.TempDir()
	script := copyReleaseScript(t, root, "verify-publication.sh")
	writeTestScript(t, root, "go.mod", "module deltaagent.app/delta-agent\n")
	// META is the page the module address serves; empty is a 404. STATUS is
	// GitHub's answer for the tag's release. Anything else is the registry.
	writeTestScript(t, root, "stub-bin/curl", `#!/bin/sh
case "$*" in
*go-get=1*) [ -n "$META" ] || exit 22; printf '%s\n' "$META" ;;
*https://api.github.com/repos/group/delta-agent/releases/tags/v1.4.2) cat >/dev/null; printf '%s' "${STATUS:-404}" ;;
*) exit 22 ;;
esac
`)
	writeTestScript(t, root, "stub-bin/docker", "#!/bin/sh\necho \"${INSPECT:-manifest unknown}\" >&2\nexit 1\n")
	writeTestScript(t, root, "stub-bin/git", "#!/bin/sh\nexit \"${GIT_RC:-0}\"\n")

	meta := func(repo string) string {
		return `<meta name="go-import" content="deltaagent.app/delta-agent git ` + repo + `">`
	}
	const other = "https://github.example/other/delta-agent"
	branch := []string{"image", "registry.example/group/delta-agent", "main", ""}
	release := []string{"image", "registry.example/group/delta-agent", "1.4.2", "v1.4.2"}
	pkg := []string{"package", testReleaseURL, "v1.4.2"}
	for _, tc := range []struct {
		name, meta, env string
		args            []string
		want            string // in the refusal; empty passes
	}{
		{"branch image, no metadata", "", "", branch, ""},
		{"branch image, another repository", meta(other), "", branch, ""},
		{"branch image, registry refuses", "", "INSPECT=denied: access forbidden", branch, "cannot verify image repository access"},
		{"release image, no metadata", "", "", release, "cannot resolve"},
		{"release image, another repository", meta(other), "", release, "does not point to the release repository"},
		{"release image, private repository", meta(testReleaseURL), "GIT_RC=128", release, "is not public"},
		{"release image, this repository", meta(testReleaseURL + ".git"), "", release, ""},
		{"package, no metadata", "", "", pkg, "cannot resolve"},
		{"package, private repository", meta(testReleaseURL), "GIT_RC=128", pkg, "is not public"},
		{"package, already published", meta(testReleaseURL), "STATUS=200", pkg, "already published"},
		{"package, GitHub refuses", meta(testReleaseURL), "STATUS=403", pkg, "HTTP 403"},
		{"package, no token", meta(testReleaseURL), "GH_TOKEN=", pkg, "no GH_TOKEN"},
		{"package, this repository", meta(testReleaseURL), "", pkg, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{
				"PATH=" + filepath.Join(root, "stub-bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
				"META=" + tc.meta, "RELEASE_URL=", "GH_TOKEN=token",
				"GITHUB_SERVER_URL=https://github.example", "GITHUB_REPOSITORY=group/delta-agent",
			}
			if tc.env != "" {
				env = append(env, tc.env)
			}
			out, err := runScript(t, root, env, "sh", append([]string{script}, tc.args...)...)
			if tc.want == "" && err != nil {
				t.Fatalf("refused: %v\n%s", err, out)
			}
			if tc.want != "" && (err == nil || !strings.Contains(out, tc.want)) {
				t.Fatalf("err %v, want a refusal with %q\n%s", err, tc.want, out)
			}
		})
	}
}

// Where each ref's image goes, and which tags it moves.
func TestPublishImageTags(t *testing.T) {
	f := newReleaseFixture(t)
	copyReleaseScript(t, f.root, "publish-image.sh")
	copyReleaseScript(t, f.root, "version.sh")
	f.git("checkout", "-qb", "main")
	f.git("add", ".")
	f.git("commit", "-qm", "scripts")
	f.git("tag", "v1.4.2")
	f.git("tag", "v1.5.0-rc.1")
	github := []string{"GITHUB_REPOSITORY=Group/delta-agent", "GITHUB_SERVER_URL=https://github.com", "GITHUB_REF_TYPE=tag"}
	for _, tc := range []struct {
		name string
		env  []string
		want string
		fail bool
	}{
		{"stable", append([]string{"DRY_RUN=1", "GITHUB_REF_NAME=v1.4.2"}, github...), "--tag ghcr.io/group/delta-agent:1.4.2 --tag ghcr.io/group/delta-agent:1.4 --tag ghcr.io/group/delta-agent:latest --push", false},
		{"pre-release", append([]string{"DRY_RUN=1", "GITHUB_REF_NAME=v1.5.0-rc.1"}, github...), "source=https://github.com/Group/delta-agent --tag ghcr.io/group/delta-agent:1.5.0-rc.1 --push", false},
		{"branch in the private pipeline", []string{"DRY_RUN=1", "CI_REGISTRY_IMAGE=registry.example.com/group/p", "CI_COMMIT_REF_NAME=main"}, "--tag registry.example.com/group/p/delta-agent:main --push", false},
		{"branch by hand", nil, "name the registry of a branch image", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := append([]string{"IMAGE=", "PATH=" + filepath.Join(f.root, "stub-bin") + ":" + os.Getenv("PATH")}, tc.env...)
			out, err := runScript(t, f.root, env, "sh", "scripts/publish-image.sh")
			if (err != nil) != tc.fail || !strings.Contains(out, tc.want) {
				t.Fatalf("err %v, want %q\n%s", err, tc.want, out)
			}
		})
	}
}
