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
	"runtime"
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
			"sh", append([]string{script, "--from", from, "--dir", bin, "--no-modify-path"}, args...)...)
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

// A folder that is not on PATH is added once in the startup file of the
// person's shell, which then finds delta-agent; where that file is not known to be
// theirs, the installer only prints the line.
func TestInstallScriptAddsToPath(t *testing.T) {
	root := t.TempDir()
	script := copyReleaseScript(t, root, "install.sh")
	release := filepath.Join(root, "release")
	if err := os.MkdirAll(release, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeRelease(t, release, "1.4.2", "1.4.2")
	onMac := runtime.GOOS == "darwin"
	bashFile := ".bashrc"
	if onMac {
		bashFile = ".profile" // the fixture has one, which a new .bash_profile would hide
	}
	const posix = `export PATH="$HOME/.local/bin:$PATH"`

	for _, tc := range []struct {
		name, shell string
		env, args   []string
		file, line  string // no file: nothing is written
	}{
		{name: "bash", shell: "/bin/bash", file: bashFile, line: posix},
		{name: "zsh", shell: "/usr/bin/zsh", file: ".zshrc", line: posix},
		{name: "fish", shell: "/usr/bin/fish", file: ".config/fish/conf.d/delta-agent.fish", line: `set -gx PATH "$HOME/.local/bin" $PATH`},
		{name: "sh", shell: "/bin/sh", file: ".profile", line: posix},
		{name: "a relative folder", shell: "/usr/bin/zsh", args: []string{"--dir", "home dir/tools"}, file: ".zshrc", line: `export PATH="$HOME/tools:$PATH"`},
		{name: "an unknown shell", shell: "/usr/bin/nu"},
		{name: "no shell"},
		{name: "sudo", shell: "/bin/bash", env: []string{"SUDO_USER=someone"}},
		{name: "the option", shell: "/bin/bash", args: []string{"--no-modify-path"}},
		{name: "the variable", shell: "/bin/bash", env: []string{"DELTA_AGENT_INSTALL_NO_MODIFY_PATH=1"}},
		{name: "a folder a shell would expand", shell: "/bin/bash", args: []string{"--dir", "home dir/$(id)"}},
		{name: "already on PATH", shell: "/bin/bash", env: []string{"PATH=@HOME@/.local/bin:" + os.Getenv("PATH")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Physical, as the script's pwd may print it (/var on a Mac).
			work, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(work, "home dir")
			before := map[string]string{".bashrc": "alias ll=ls", ".zshrc": "alias ll=ls\n", ".profile": "umask 022\n"}
			for name, body := range before {
				writeTestScript(t, home, name, body)
			}
			env := []string{"HOME=" + home, "SHELL=" + tc.shell, "SUDO_USER=", "ZDOTDIR=", "XDG_CONFIG_HOME=",
				"DELTA_AGENT_INSTALL_NO_MODIFY_PATH=", "DELTA_AGENT_INSTALL_DIR="}
			for _, kv := range tc.env {
				env = append(env, strings.ReplaceAll(kv, "@HOME@", home))
			}
			var out string
			for range 2 { // the second install must not add it again
				if out, err = runScript(t, work, env, "sh", append([]string{script, "--from", release}, tc.args...)...); err != nil {
					t.Fatalf("install: %v\n%s", err, out)
				}
			}
			for name, body := range before {
				if got := string(mustReadFile(t, filepath.Join(home, name))); name != tc.file && got != body {
					t.Errorf("%s changed to %q", name, got)
				}
			}
			if tc.file == "" {
				if strings.Contains(out, "Added ") {
					t.Errorf("claims to have changed PATH:\n%s", out)
				}
				if onPath := tc.name == "already on PATH"; strings.Contains(out, "is not on PATH") == onPath {
					t.Errorf("already on PATH %v, but the installer says:\n%s", onPath, out)
				}
				return
			}
			file := filepath.Join(home, tc.file)
			got := string(mustReadFile(t, file))
			if want := before[tc.file]; !strings.HasPrefix(got, want+"\n") || strings.Count(got, "\n"+tc.line+"\n") != 1 {
				t.Errorf("%s = %q, want %q kept and one line %q", tc.file, got, want, tc.line)
			}
			if !strings.Contains(out, " to PATH in "+file) || !strings.Contains(out, "In this terminal, run this first:") {
				t.Errorf("does not say what it changed and what to run now:\n%s", out)
			}
			if tc.name != "fish" {
				if v, err := runScript(t, work, env, "sh", "-c", `. "$1" && delta-agent version`, "sh", file); err != nil || v != "1.4.2" {
					t.Errorf("with %s read, delta-agent version: %v\n%s", tc.file, err, v)
				}
			}
		})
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
				"sh", append([]string{script, "--dir", bin, "--no-modify-path"}, tc.args...)...)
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

// Every change has its own file in changelog.d/, so two branches never edit the
// same lines; scripts/release.sh changelog folds them into CHANGELOG.md.
func TestReleaseChangelogFolds(t *testing.T) {
	root := t.TempDir()
	script := copyReleaseScript(t, root, "release.sh")
	write := func(rel, body string) {
		t.Helper()
		name := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const older = "## 1.4.2 - 2026-12-01\n\n- A fix.\n"
	write("CHANGELOG.md", "# Changelog\n\nIntro text.\n\n"+older)
	write("changelog.d/README.md", "# Not an entry\n")
	if out, err := runScript(t, root, nil, "sh", script, "changelog"); err != nil || out != "" {
		t.Errorf("no entries = %q, %v", out, err)
	}
	if out, err := runScript(t, root, nil, "sh", script, "changelog", "v1.5.0"); err == nil || !strings.Contains(out, "no entries") {
		t.Errorf("a version without entries: err %v\n%s", err, out)
	}

	write("changelog.d/b.md", "### Fixed\n\n- B, with a \\n and an & kept.\n\n  Its second paragraph.\n\n- B2.\n\n### Upgrade notes\n\n- Do B.\n")
	write("changelog.d/a.md", "### Fixed\n- A.") // no blank line, no newline at the end
	write("changelog.d/c.md", "### Added\r\n\r\n- C.\r\n")
	want := "### Added\n\n- C.\n\n### Fixed\n\n- A.\n- B, with a \\n and an & kept.\n\n  Its second paragraph.\n- B2.\n\n### Upgrade notes\n\n- Do B."
	if out, err := runScript(t, root, nil, "sh", script, "changelog"); err != nil || out != want {
		t.Fatalf("changelog = %v\n%s\nwant\n%s", err, out, want)
	}

	// Nothing is written or deleted when the section cannot be made.
	for name, tc := range map[string]struct{ file, body, version, want string }{
		"unknown heading":  {"changelog.d/bad.md", "### Bugs\n\n- X.\n", "v1.5.0", "bad.md"},
		"no heading":       {"changelog.d/bad.md", "- X.\n", "v1.5.0", "before the first"},
		"not a list":       {"changelog.d/bad.md", "### Fixed\n\nX.\n", "v1.5.0", "starts with"},
		"empty heading":    {"changelog.d/bad.md", "### Added\n\n### Fixed\n\n- X.\n", "v1.5.0", "has no entry"},
		"empty file":       {"changelog.d/bad.md", "", "v1.5.0", "is empty"},
		"blank file":       {"changelog.d/bad.md", "\n", "v1.5.0", "no \"### \" heading"},
		"existing section": {"", "", "v1.4.2", "already has a section"},
		"not a version":    {"", "", "1.5.0", "version tag"},
	} {
		if tc.file != "" {
			write(tc.file, tc.body)
		}
		if out, err := runScript(t, root, nil, "sh", script, "changelog", tc.version); err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: err %v, want %q in\n%s", name, err, tc.want, out)
		}
		if tc.file != "" {
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(tc.file))); err != nil {
				t.Fatal(err)
			}
		}
	}

	if out, err := runScript(t, root, nil, "sh", script, "changelog", "v1.5.0"); err != nil {
		t.Fatalf("changelog v1.5.0: %v\n%s", err, out)
	}
	if out, err := runScript(t, root, nil, "sh", script, "notes", "v1.5.0"); err != nil || out != want {
		t.Errorf("notes v1.5.0 = %v\n%s\nwant\n%s", err, out, want)
	}
	body := string(mustReadFile(t, filepath.Join(root, "CHANGELOG.md")))
	if !strings.HasPrefix(body, "# Changelog\n\nIntro text.\n\n## 1.5.0 - ") || !strings.HasSuffix(body, "- Do B.\n\n"+older) {
		t.Errorf("CHANGELOG.md =\n%s", body)
	}
	left, err := filepath.Glob(filepath.Join(root, "changelog.d", "*"))
	if err != nil || len(left) != 1 || filepath.Base(left[0]) != "README.md" {
		t.Errorf("left in changelog.d: %v, %v", left, err)
	}
}

// This repository's own entries fold, and CHANGELOG.md has no Unreleased
// section, where parallel branches would conflict again.
func TestChangelogEntriesAreValid(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(t, root, nil, "sh", filepath.Join(root, "scripts", "release.sh"), "changelog"); err != nil {
		t.Errorf("scripts/release.sh changelog: %v\n%s\nSee changelog.d/README.md.", err, out)
	}
}

// The merge queue squashes a pull request into one ordinary commit, so changes
// lists every first-parent commit since the last tag, not only merge commits.
func TestReleaseChangesListsSquashedPullRequests(t *testing.T) {
	f := newReleaseFixture(t)
	writeTestScript(t, f.root, "internal/store/migrations/0001_init.sql", "SELECT 1;\n")
	f.git("add", "internal")
	f.git("commit", "-qm", "Before the release (#1)")
	f.git("tag", "v1.4.2")
	f.git("commit", "-q", "--allow-empty", "-m", "First squashed change (#2)", "-m", "Its description.")
	f.git("checkout", "-q", "-b", "side")
	f.git("commit", "-q", "--allow-empty", "-m", "A step on a side branch")
	f.git("checkout", "-q", "-")
	f.git("merge", "-q", "--no-ff", "-m", "Merge the side branch", "side")
	f.git("commit", "-q", "--allow-empty", "-m", "Second squashed change (#3)")

	out, err := runScript(t, f.root, nil, "sh", "scripts/release.sh", "changes")
	if err != nil {
		t.Fatalf("changes: %v\n%s", err, out)
	}
	_, got, found := strings.Cut(out, "\nMerged:\n")
	want := "  Second squashed change (#3)\n  Merge the side branch\n  First squashed change (#2)"
	if !found || got != want {
		t.Errorf("merged =\n%s\nwant\n%s\nin\n%s", got, want, out)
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

// scripts/release.sh build makes a release's files for one target, with the
// repository's address and the version filled in and SHA256SUMS over them.
func TestReleaseBuildFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	script := copyReleaseScript(t, root, "release.sh")
	copyReleaseScript(t, root, "install.sh")
	copyReleaseScript(t, root, "version.sh")
	writeTestScript(t, root, "scripts/notices.sh", "#!/bin/sh\nmkdir -p internal/api/dist\nprintf 'notices\\n' > internal/api/dist/THIRD-PARTY-NOTICES.txt\n")
	for rel, body := range map[string]string{
		"go.mod":                  "module deltaagent.app/delta-agent\n\ngo 1.27.4\n",
		"cmd/delta-agent/main.go": "package main\n\nvar version = \"dev\"\n\nfunc main() {}\n",
		"web/dist/index.html":     "<!doctype html><title>Delta Agent</title>\n",
		"README.md":               "# Delta Agent\n",
		"LICENSE":                 "EUPL\n",
		"CHANGELOG.md":            "# Changelog\n\n## 1.4.2\n\n- A [change](docs/user/start.md#x), [license](LICENSE), [site](https://example.com/docs/).\n",
		".gitignore":              "/release/\n",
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

	// An entry left in changelog.d/ would be missing from the release's notes.
	writeTestScript(t, root, "changelog.d/late.md", "### Fixed\n\n- Late.\n")
	git("add", "-A")
	git("commit", "-qm", "A late entry")
	git("tag", "v1.4.2")
	if out, err := runScript(t, root, []string{"TARGETS=linux/amd64", "SKIP_WEB=1"}, "sh", script, "build", "v1.4.2"); err == nil || !strings.Contains(out, "changelog.d/ still has entries") {
		t.Errorf("build with an entry left: err %v\n%s", err, out)
	}
	git("tag", "-d", "v1.4.2")
	git("reset", "-q", "--hard", "HEAD~1")
	git("tag", "v1.4.2")

	out, err := runScript(t, root, []string{"TARGETS=linux/amd64", "SKIP_WEB=1", "RELEASE_URL=" + testReleaseURL}, "sh", script, "build", "v1.4.2")
	if err != nil {
		t.Fatalf("release.sh build: %v\n%s", err, out)
	}
	release := filepath.Join(root, "release")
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
	sums, err := os.ReadFile(filepath.Join(release, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(mustReadFile(t, binArchive))
	wantSum := hex.EncodeToString(sum[:]) + "  delta-agent_1.4.2_linux_amd64.tar.gz\n"
	if !strings.Contains(string(sums), wantSum) {
		t.Errorf("SHA256SUMS does not list the binary archive's sum:\n%s\nwant line: %s", sums, wantSum)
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

// scripts/hooks/pre-push refuses to publish private text or a private history,
// without repeating it, and lets everything else through.
func TestPrePushHook(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "clone")
	hook := copyReleaseScript(t, repo, "hooks/pre-push")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	email := "1+jdoe@users.noreply.github.com"
	run := func(args ...string) (string, error) {
		t.Helper()
		return runScript(t, repo, []string{"PUBLISH_DENY_FILE=",
			"GIT_AUTHOR_NAME=jdoe", "GIT_AUTHOR_EMAIL=" + email,
			"GIT_COMMITTER_NAME=jdoe", "GIT_COMMITTER_EMAIL=" + email}, "git", args...)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "--bare", filepath.Join(root, "origin.git"))
	git("init", "-q", "-b", "main")
	git("config", "core.hooksPath", filepath.Dir(hook))
	git("remote", "add", "origin", filepath.Join(root, "origin.git"))
	write("notes.md", "Fine.\n")
	git("add", "notes.md")
	git("commit", "-q", "-m", "Start")
	git("push", "-q", "origin", "main") // no deny file: nothing to check

	write(".git/info/publish-deny", "# private\n(^|[^A-Za-z0-9])ABC-[0-9]+\njdoe\n")
	refused := func(what, want string) {
		t.Helper()
		out, err := run("push", "origin", "HEAD:refs/heads/work")
		if err == nil || !strings.Contains(out, want) || strings.Contains(out, "ABC-") {
			t.Errorf("%s: err %v, want %q\n%s", what, err, want, out)
		}
		git("checkout", "-q", "-f", "-B", "work", "main")
	}
	git("checkout", "-q", "-b", "work")
	write("notes.md", "Fine.\nSee ABC-12.\n")
	git("commit", "-q", "-am", "Add a note")
	write("notes.md", "Fine.\n")
	git("commit", "-q", "-am", "Take it out again")
	refused("a change that a later commit undoes", "a change in commit")

	git("commit", "-q", "--allow-empty", "-m", "Fix ABC-12")
	refused("a message", "author or message")

	email = "jdoe@private.example"
	git("commit", "-q", "--allow-empty", "-m", "Fine")
	refused("a private address", "author or message")
	email = "1+jdoe@users.noreply.github.com"

	write("ABC-7.md", "Fine.\n")
	git("add", "ABC-7.md")
	git("commit", "-q", "-m", "Add a file")
	refused("a path", "a path in commit")

	git("checkout", "-q", "--orphan", "other")
	git("commit", "-q", "-m", "Another history")
	refused("an unrelated history", "holds a history")

	if out, err := run("push", "origin", "HEAD:refs/heads/fix-ABC-12"); err == nil || !strings.Contains(out, "branch or tag name") {
		t.Errorf("a branch name: err %v\n%s", err, out)
	}
	write("notes.md", "Fine.\nStill fine.\n")
	git("commit", "-q", "-am", "Add a line")
	git("push", "-q", "origin", "work")
	git("push", "-q", "origin", ":work")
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

// delta-agent update runs the installer without touching the startup file.
func TestUpdateLeavesStartupFileAlone(t *testing.T) {
	root := t.TempDir()
	script := copyReleaseScript(t, root, "install.sh")
	fakeRelease(t, root, "1.4.2", "1.4.2")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("ZDOTDIR", "")
	t.Setenv("SUDO_USER", "")
	var out strings.Builder
	args := []string{"--from", root, "--dir", filepath.Join(home, "bin")}
	if err := runUpdateInstaller(t.Context(), script, args, nil, &out, &out); err != nil {
		t.Fatalf("installer: %v\n%s", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
		t.Errorf("update wrote .zshrc: %v\n%s", err, out.String())
	}
}
