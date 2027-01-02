//go:build unix

package container

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func spec() Spec {
	return Spec{
		Name:    "platform-run_1",
		Labels:  map[string]string{"b": "2", "a": "1"},
		TTY:     true,
		Workdir: "/work",
		Home:    "/data/container-home",
		Env:     []string{"TERM", "X=1"},
		Mounts:  []Mount{{Source: "/work"}, {Source: "/repo/.git/hooks", ReadOnly: true}},
		UID:     1000, GID: 1000,
		UserFile: "/data/container/passwd", GroupFile: "/data/container/group",
		Memory: "6G", MemoryReservation: "4G", MemorySwap: "7516192768",
		CPUs: "2",
	}
}

// A rootful Docker runs the container as the operator's uid with a passwd
// entry for it; options come in a fixed order and labels sorted.
func TestRunOptionsRootfulDocker(t *testing.T) {
	got, err := RunOptions(Runtime{Name: Docker, Binary: "/usr/bin/docker"}, spec())
	if err != nil {
		t.Fatal(err)
	}
	want := "run --rm --init -i -t --name platform-run_1 --label a=1 --label b=2 " +
		"--security-opt no-new-privileges --cap-drop ALL --user 1000:1000 --cpus 2 " +
		"--memory 6G --memory-reservation 4G --memory-swap 7516192768 --workdir /work " +
		"--env HOME=/data/container-home --env TERM --env X=1 " +
		"--mount type=bind,source=/work,target=/work " +
		"--mount type=bind,source=/repo/.git/hooks,target=/repo/.git/hooks,readonly " +
		"--mount type=bind,source=/data/container/passwd,target=/etc/passwd,readonly " +
		"--mount type=bind,source=/data/container/group,target=/etc/group,readonly"
	if strings.Join(got, " ") != want {
		t.Errorf("options =\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
}

// An agent driven over pipes keeps its stdin open without asking for a
// terminal: an engine refuses -t where stdin is none.
func TestRunOptionsStdinWithoutTerminal(t *testing.T) {
	s := spec()
	s.TTY, s.Stdin = false, true
	got, err := RunOptions(Runtime{Name: Docker, Binary: "/usr/bin/docker"}, s)
	if err != nil {
		t.Fatal(err)
	}
	if line := strings.Join(got, " "); !strings.Contains(line, "--init -i --name") {
		t.Errorf("options = %s, want -i and no -t", line)
	}
}

// Podman maps the operator's uid in itself and needs neither --user nor a
// passwd file; a rootless Docker runs as its root, the operator on the host.
func TestRunOptionsPodmanAndRootlessDocker(t *testing.T) {
	s := spec()
	s.Network = NetworkHost
	got, err := RunOptions(Runtime{Name: Podman, Binary: "/usr/bin/podman", Rootless: true}, s)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(got, " ")
	for _, want := range []string{"--userns keep-id", "--security-opt label=disable", "--network host"} {
		if !strings.Contains(line, want) {
			t.Errorf("podman options missing %q: %s", want, line)
		}
	}
	for _, bad := range []string{"--user ", "/etc/passwd"} {
		if strings.Contains(line, bad) {
			t.Errorf("podman options carry %q: %s", bad, line)
		}
	}
	got, err = RunOptions(Runtime{Name: Docker, Binary: "/usr/bin/docker", Rootless: true}, spec())
	if err != nil {
		t.Fatal(err)
	}
	line = strings.Join(got, " ")
	if strings.Contains(line, "--user ") || strings.Contains(line, "/etc/passwd") || strings.Contains(line, "keep-id") {
		t.Errorf("rootless docker options = %s", line)
	}
}

// A container of an image that names the agent's groups runs as the bare
// uid, so the engine gives it the groups the image's files name: on a
// rootful Docker instead of uid:gid, and without Delta Agent's passwd and
// group files, which would hide the image's group names; on Podman next to
// keep-id. A rootless Docker's runs as its root either way, and root's uid
// is never bare.
func TestRunOptionsAgentGroups(t *testing.T) {
	s := spec()
	s.AgentGroups = true
	got, err := RunOptions(Runtime{Name: Docker, Binary: "/usr/bin/docker"}, s)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(got, " ")
	if !strings.Contains(line, " --user 1000 --cpus") || strings.Contains(line, "1000:1000") ||
		strings.Contains(line, "/etc/passwd") || strings.Contains(line, "/etc/group") ||
		!strings.Contains(line, "target=/repo/.git/hooks,readonly") {
		t.Errorf("rootful docker options = %s", line)
	}
	got, err = RunOptions(Runtime{Name: Podman, Binary: "/usr/bin/podman", Rootless: true}, s)
	if err != nil {
		t.Fatal(err)
	}
	line = strings.Join(got, " ")
	if !strings.Contains(line, "--userns keep-id --security-opt label=disable --user 1000 ") || strings.Contains(line, "1000:1000") {
		t.Errorf("podman options = %s", line)
	}
	got, err = RunOptions(Runtime{Name: Docker, Binary: "/usr/bin/docker", Rootless: true}, s)
	if err != nil {
		t.Fatal(err)
	}
	if line = strings.Join(got, " "); strings.Contains(line, "--user ") {
		t.Errorf("rootless docker options = %s", line)
	}
	s.UID, s.GID = 0, 0
	got, err = RunOptions(Runtime{Name: Docker, Binary: "/usr/bin/docker"}, s)
	if err != nil {
		t.Fatal(err)
	}
	if line = strings.Join(got, " "); !strings.Contains(line, " --user 0:0 ") || !strings.Contains(line, "target=/etc/passwd,readonly") {
		t.Errorf("root's rootful docker options = %s", line)
	}
}

// A path neither engine can parse safely in --mount is refused.
func TestRunOptionsRefusesUnsafeMounts(t *testing.T) {
	for _, src := range []string{"/a,b", "relative", "/a\nb", `/a"b`} {
		s := spec()
		s.Mounts = []Mount{{Source: src}}
		if _, err := RunOptions(Runtime{Name: Docker}, s); err == nil {
			t.Errorf("mount %q accepted", src)
		}
	}
}

// stubEngine points Find at a fake engine script that answers --version
// and info.
func stubEngine(t *testing.T, name, version, info string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, name)
	body := "#!/bin/sh\ncase \"$1\" in --version) echo '" + version + "';; info) echo '" + info + "';; esac\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	oldLook := lookPath
	t.Cleanup(func() { lookPath = oldLook })
	lookPath = func(n string) (string, error) {
		p := filepath.Join(dir, n)
		if _, err := os.Stat(p); err != nil {
			return "", exec.ErrNotFound
		}
		return p, nil
	}
	return bin
}

// A `docker` that is Podman's compatibility script is taken as Podman
// itself: the shim would exec podman, and the pane would see "podman".
func TestFindTakesPodmanShimAsPodman(t *testing.T) {
	shim := stubEngine(t, "docker", "podman version 5.4.0", "true")
	podman := filepath.Join(filepath.Dir(shim), "podman")
	if err := os.WriteFile(podman, []byte("#!/bin/sh\ncase \"$1\" in --version) echo 'podman version 5.4.0';; info) echo true;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rt, err := Find(context.Background(), "docker")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Name != Podman || rt.Binary != podman || !rt.Rootless {
		t.Errorf("Find = %+v, want podman at %s, rootless", rt, podman)
	}
}

// Without a preference Find takes podman before docker; a missing engine is
// ErrNotFound.
func TestFindPreference(t *testing.T) {
	stubEngine(t, "docker", "Docker version 29.1.0, build x", `["name=seccomp","name=rootless"]`)
	oldScript := isScript
	t.Cleanup(func() { isScript = oldScript })
	isScript = func(string) bool { return false }
	rt, err := Find(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Name != Docker || !rt.Rootless || !strings.HasPrefix(rt.Version, "Docker version") {
		t.Errorf("Find = %+v", rt)
	}
	if _, err := Find(context.Background(), "podman"); err == nil {
		t.Error("Find(podman) succeeded without podman")
	}
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	if _, err := Find(context.Background(), ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("Find without engines = %v", err)
	}
}

func TestBuiltinImageTag(t *testing.T) {
	tag := BuiltinImage()
	if !strings.HasPrefix(tag, "delta-agent:") || len(tag) != len("delta-agent:")+12 {
		t.Errorf("BuiltinImage = %q", tag)
	}
	for _, want := range []string{"@anthropic-ai/claude-code", "@openai/codex", "@opencode/cli", "https://antigravity.google/cli/install.sh"} {
		if !strings.Contains(BuiltinDockerfile(), want) {
			t.Errorf("Dockerfile does not install %s", want)
		}
	}
	// npm's opencode-ai stopped at OpenCode 1.x, older than Delta Agent supports.
	for line := range strings.Lines(BuiltinDockerfile()) {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, "opencode-ai") {
			t.Errorf("Dockerfile installs opencode-ai, which is OpenCode 1.x: %s", line)
		}
	}
}

// TestBuiltinDockerfileNamesRegistry pins every base of the built-in image
// to a full registry path. Podman refuses a short name on a distribution
// that configures neither an alias for it nor unqualified-search registries.
func TestBuiltinDockerfileNamesRegistry(t *testing.T) {
	bases := 0
	for line := range strings.Lines(BuiltinDockerfile()) {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		bases++
		var image string // the first word after FROM that is not a --flag
		for _, f := range fields[1:] {
			if !strings.HasPrefix(f, "--") {
				image = f
				break
			}
		}
		// The engines' own rule: the first path component is a registry
		// when it has a dot or a port, or is localhost.
		host, _, found := strings.Cut(image, "/")
		if !found || (!strings.ContainsAny(host, ".:") && host != "localhost") {
			t.Errorf("FROM %s names no registry; a short name needs the engine's alias or search configuration", image)
		}
	}
	if bases == 0 {
		t.Fatal("the built-in Dockerfile has no FROM line")
	}
}

func TestSignedIn(t *testing.T) {
	home := t.TempDir()
	if in, ok := SignedIn(home, "claude"); in || !ok {
		t.Errorf("empty home: claude signed in = %v, %v", in, ok)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if in, _ := SignedIn(home, "codex"); !in {
		t.Error("codex auth.json not seen")
	}
	if _, ok := SignedIn(home, "aider"); ok {
		t.Error("a custom agent has a known sign-in file")
	}
	if in, ok := SignedIn(home, "agy"); in || ok {
		t.Errorf("agy sign-in = %v, %v; want unknown", in, ok)
	}
}

// The passwd and group files name the operator's ids with the container
// home, and are rewritten only when they change.
func TestWriteUserFiles(t *testing.T) {
	dir := t.TempDir()
	userFile, groupFile, err := WriteUserFiles(filepath.Join(dir, "container"), "/data/container-home")
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := os.ReadFile(userFile)
	gr, _ := os.ReadFile(groupFile)
	if !strings.HasPrefix(string(pw), "root:x:0:0:") || (os.Getuid() != 0 && !strings.Contains(string(pw), ":/data/container-home:/bin/sh\n")) {
		t.Errorf("passwd =\n%s", pw)
	}
	if !strings.HasPrefix(string(gr), "root:x:0:\n") {
		t.Errorf("group =\n%s", gr)
	}
}

// EnsureHome makes a private home and copies only the operator's git
// identity into it, once.
func TestEnsureHome(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	fake := t.TempDir()
	t.Setenv("HOME", fake)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fake, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(fake, ".gitconfig"))
	if err := os.WriteFile(filepath.Join(fake, ".gitconfig"),
		[]byte("[user]\n\tname = Op Erator\n\temail = op@example.com\n[credential]\n\thelper = store\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "container-home")
	if err := EnsureHome(home); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(home)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("home = %v, %v", info, err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".gitconfig"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, `name = "Op Erator"`) || !strings.Contains(got, `email = "op@example.com"`) || strings.Contains(got, "credential") {
		t.Errorf(".gitconfig =\n%s", got)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureHome(home); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".gitconfig")); string(b) != "mine\n" {
		t.Errorf("an existing .gitconfig was replaced: %q", b)
	}
}

// Codex's browser sign-in calls back to 127.0.0.1:1455, which a container in
// a VM (no host network) never receives: there it signs in with a device
// code. The other agents' commands do not depend on the network.
func TestLoginCommand(t *testing.T) {
	for _, tc := range []struct {
		kind string
		host bool
		want string
	}{
		{"codex", true, "codex login"},
		{"codex", false, "codex login --device-auth"},
		{"opencode", false, "opencode auth login"},
		{"agy", true, "agy login"},
		{"agy", false, "agy login --no-browser"},
		{"claude", false, "claude"},
		{"claude", true, "claude"},
	} {
		if got := strings.Join(LoginCommand(tc.kind, tc.host), " "); got != tc.want {
			t.Errorf("LoginCommand(%s, host network %v) = %q, want %q", tc.kind, tc.host, got, tc.want)
		}
	}
}

// Remove kills at once on both engines: Podman's --force would wait out the
// container's stop timeout for an agent that ignores SIGTERM.
func TestRemoveKillsAtOnce(t *testing.T) {
	old := output
	t.Cleanup(func() { output = old })
	var got []string
	output = func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append(got, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	if err := Remove(context.Background(), Runtime{Name: Podman, Binary: "/usr/bin/podman"}, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := Remove(context.Background(), Runtime{Name: Docker, Binary: "/usr/bin/docker"}, "a"); err != nil {
		t.Fatal(err)
	}
	if err := Remove(context.Background(), Runtime{Name: Docker, Binary: "/usr/bin/docker"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/podman rm -f --time 0 a b", "/usr/bin/docker rm -f a"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// A kept container is there to be asked how it ended, and its volumes go with
// it, as with --rm.
func TestKeptContainer(t *testing.T) {
	for _, keep := range []bool{false, true} {
		args, err := RunOptions(Runtime{Name: Docker}, Spec{Name: "a", Keep: keep})
		if err != nil || slices.Contains(args, "--rm") == keep || !slices.Contains(args, "--init") {
			t.Errorf("keep %v: %q, %v", keep, args, err)
		}
	}
	old := output
	t.Cleanup(func() { output = old })
	var got []string
	answer, failure := "true\n", error(nil)
	output = func(_ context.Context, bin string, args ...string) ([]byte, error) {
		got = append(got, bin+" "+strings.Join(args, " "))
		return []byte(answer), failure
	}
	docker, podman := Runtime{Name: Docker, Binary: "docker"}, Runtime{Name: Podman, Binary: "podman"}
	if killed, err := OOMKilled(t.Context(), docker, "a"); err != nil || !killed {
		t.Errorf("OOMKilled = %v, %v", killed, err)
	}
	answer = "false\n"
	if killed, err := OOMKilled(t.Context(), podman, "a"); err != nil || killed {
		t.Errorf("OOMKilled = %v, %v", killed, err)
	}
	failure = errors.New("no such container")
	if killed, err := OOMKilled(t.Context(), docker, "a"); err == nil || killed {
		t.Errorf("OOMKilled of none = %v, %v", killed, err)
	}
	failure = nil
	if err := errors.Join(RemoveKept(t.Context(), docker, "a"), RemoveKept(t.Context(), podman, "a")); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"docker container inspect --format {{.State.OOMKilled}} a", "podman container inspect --format {{.State.OOMKilled}} a",
		"docker container inspect --format {{.State.OOMKilled}} a", "docker rm -f --volumes a", "podman rm -f --time 0 --volumes a",
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func TestAgentVersionCancellationRemovesProbe(t *testing.T) {
	old := output
	t.Cleanup(func() { output = old })
	var previous string
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		var name string
		removed := false
		output = func(c context.Context, bin string, args ...string) ([]byte, error) {
			switch args[0] {
			case "run":
				for i, arg := range args {
					if arg == "--name" {
						name = args[i+1]
					}
				}
				if !strings.HasPrefix(name, "platform-version-") || name == previous {
					t.Fatalf("probe name %q after %q", name, previous)
				}
				cancel()
				return nil, c.Err()
			case "rm":
				if _, bounded := c.Deadline(); !bounded || c.Err() != nil || strings.Join(args, " ") != "rm -f "+name {
					t.Fatalf("cleanup %q, bounded %v, err %v", args, bounded, c.Err())
				}
				removed = true
			}
			return nil, nil
		}
		_, err := AgentVersionOutput(ctx, Runtime{Name: Docker, Binary: "docker"}, "image", "claude", "test")
		cancel()
		if !errors.Is(err, context.Canceled) || !removed {
			t.Fatalf("probe canceled with %v, removed %v", err, removed)
		}
		previous = name
	}
}
