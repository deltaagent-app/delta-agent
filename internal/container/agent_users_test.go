//go:build unix

package container

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runUsersProgram runs the users stage's awk program on passwd and group
// as the Dockerfile runs it, joined into one line, and returns what it
// writes.
func runUsersProgram(t *testing.T, awk string, uid, gid, name, group, home, remote, passwd, group0 string) (string, string, string, error) {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	pw, gr := filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	os.WriteFile(pw, []byte(passwd), 0o644)
	os.WriteFile(gr, []byte(group0), 0o644)
	cmd := exec.Command(awk, "-v", "uid="+uid, "-v", "gid="+gid, "-v", "name="+name, "-v", "group="+group,
		"-v", "chome="+home, "-v", "remote="+remote, "-v", "out="+out, usersProgram(), pw, gr)
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", "", "", &exec.ExitError{ProcessState: cmd.ProcessState, Stderr: b}
	}
	p, _ := os.ReadFile(filepath.Join(out, "passwd"))
	g, _ := os.ReadFile(filepath.Join(out, "group"))
	r, _ := os.ReadFile(filepath.Join(out, "renumber"))
	return string(p), string(g), string(r), nil
}

func lines(s ...string) string { return strings.Join(s, "\n") + "\n" }

// The users stage gives the operator's uid its own gid, the groups of the
// image's user and the container home, and never root's group, however the
// image's files are written. It runs in mawk in the built-in image; this runs it in the awk
// USERS_AWK names, else the host's (TestLiveDevcontainerImages builds with
// the built-in image's).
func TestUsersProgram(t *testing.T) {
	awk := os.Getenv("USERS_AWK")
	if awk == "" {
		var err error
		if awk, err = exec.LookPath("awk"); err != nil {
			t.Skip("no awk here")
		}
	}
	cases := []struct {
		name                         string
		remote, opName, opGroup, gid string
		home                         string
		passwd, group                string
		wantPasswd, wantGroup        string
		wantRenumber                 string
	}{
		{
			// The Go feature on a plain image installs for root:
			// GOPATH is root:golang 2775.
			// Its home is the container home.
			name: "go feature for root", remote: "root", opName: "ops", opGroup: "ops", gid: "1000",
			home:   "/data/container home",
			passwd: lines("root:x:0:0:root:/root:/bin/bash", "daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin"),
			group:  lines("root:x:0:", "daemon:x:1:", "golang:x:999:root"),
			wantPasswd: lines("ops:x:1000:1000:Delta Agent agent:/data/container home:/bin/sh",
				"root:x:0:0:root:/root:/bin/bash", "daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin"),
			wantGroup:    lines("root:x:0:", "daemon:x:1:", "golang:x:999:root,ops", "ops:x:1000:"),
			wantRenumber: "0\n",
		},
		{
			// The image's vscode is the operator's uid: it keeps its name,
			// takes the operator's gid, keeps its former group as a
			// supplementary one, and leaves root's group. Root joins
			// vscode's groups, for a rootless Docker. The container home
			// replaces vscode's own, as $HOME does.
			name: "remote user is the operator's uid", remote: "vscode", opName: "ops", opGroup: "users", gid: "100",
			home:   "/data/container-home",
			passwd: lines("root:x:0:0:root:/root:/bin/bash", "vscode:x:1000:1000::/home/vscode:/bin/bash"),
			group: lines("root:x:0:vscode", "users:x:100:", "vscode:x:1000:", "golang:x:999:vscode",
				"weird:x:abc:vscode"),
			wantPasswd: lines("vscode:x:1000:100::/data/container-home:/bin/bash", "root:x:0:0:root:/root:/bin/bash"),
			wantGroup: lines("root:x:0:", "users:x:100:", "vscode:x:1000:vscode,root", "golang:x:999:vscode,root",
				"weird:x:abc:"),
			wantRenumber: "0\n",
		},
		{
			// The remote user has another uid: its entry is renumbered to
			// the operator's uid and gid, its old uid is reported to chown
			// its files, and the agent joins its groups, its old primary
			// group included. Without a container home it keeps the
			// image's.
			name: "remote user of another uid", remote: "dev", opName: "dev", opGroup: "dev", gid: "1000",
			passwd:     lines("root:x:0:0:root:/root:/bin/bash", "dev:x:1500:1500::/home/dev:/bin/bash"),
			group:      lines("root:x:0:", "dev:x:1500:", "golang:x:999:dev", "nvm:x:998:dev,root"),
			wantPasswd: lines("dev:x:1000:1000::/home/dev:/bin/bash", "root:x:0:0:root:/root:/bin/bash"),
			wantGroup: lines("root:x:0:", "dev:x:1500:dev,root", "golang:x:999:dev,root", "nvm:x:998:root,dev",
				"delta-agent:x:1000:"),
			wantRenumber: "1500\n",
		},
		{
			// A remote user the image does not have: features fall back
			// to root, and so does the agent.
			name: "missing remote user", remote: "vscode", gid: "1000",
			passwd:       lines("root:x:0:0:root:/root:/bin/bash"),
			group:        lines("root:x:0:", "golang:x:999:root"),
			wantPasswd:   lines("agent:x:1000:1000:Delta Agent agent:/:/bin/sh", "root:x:0:0:root:/root:/bin/bash"),
			wantGroup:    lines("root:x:0:", "golang:x:999:root,agent", "agent:x:1000:"),
			wantRenumber: "0\n",
		},
		{
			// A numeric remote user is looked up by uid and renumbered;
			// the container home replaces the home it had.
			name: "numeric remote user", remote: "1500", opName: "ops", gid: "1000", home: "/h",
			passwd:       lines("root:x:0:0:root:/root:/bin/bash", "dev:x:1500:1500::/home/dev:/bin/sh"),
			group:        lines("root:x:0:", "dev:x:1500:", "cargo:x:997:dev", "ops:x:1000:"),
			wantPasswd:   lines("dev:x:1000:1000::/h:/bin/sh", "root:x:0:0:root:/root:/bin/bash"),
			wantGroup:    lines("root:x:0:", "dev:x:1500:dev,root", "cargo:x:997:dev,root", "ops:x:1000:"),
			wantRenumber: "1500\n",
		},
		{
			// Lines an engine reads as the uid with group 0 (a sign, a
			// missing group, trailing blanks) lose to the agent's own,
			// which comes first. Lines it reads as gid 0 (a group id that
			// is not a plain number, a leading zero, one that wraps to 0
			// in 32 bits) never list the agent, however its name is
			// padded; a group is joined only by a plain id.
			name: "hostile lines", remote: "dev", opName: "ops", opGroup: "ops", gid: "1000", home: "/h",
			passwd: lines("evil:x:+1000:0:e:/:/bin/sh", "zed:x:1000   ", "root:x:0:0:root:/root:/bin/sh",
				"dev:x:1500:1500::/home/dev:/bin/sh"),
			group: lines("root:x:0:evil,dev", "zero:x:00:evil", "bad:x:12x:evil\u00a0,dev", "wrap:x:4294967296:dev,evil",
				"tab:x:500:evil\t", "ok:x:501:dev", "x:x"),
			wantPasswd: lines("dev:x:1000:1000::/h:/bin/sh", "root:x:0:0:root:/root:/bin/sh"),
			wantGroup: lines("root:x:0:evil", "zero:x:00:evil", "bad:x:12x:evil\u00a0", "wrap:x:4294967296:evil",
				"tab:x:500:evil\t", "ok:x:501:dev,root", "x:x", "ops:x:1000:"),
			wantRenumber: "1500\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pw, gr, rn, err := runUsersProgram(t, awk, "1000", c.gid, c.opName, c.opGroup, c.home, c.remote, c.passwd, c.group)
			if err != nil {
				t.Fatalf("%v: %s", err, err.(*exec.ExitError).Stderr)
			}
			if pw != c.wantPasswd {
				t.Errorf("passwd =\n%s\nwant\n%s", pw, c.wantPasswd)
			}
			if gr != c.wantGroup {
				t.Errorf("group =\n%s\nwant\n%s", gr, c.wantGroup)
			}
			if rn != c.wantRenumber {
				t.Errorf("renumber = %q, want %q", rn, c.wantRenumber)
			}
		})
	}
}

// A layered image of a non-root operator writes the agent's user, with the
// container home as its home, in a stage of the built-in image and copies
// the files in last; its containers run with the bare uid. Root's image, and every image a plan without the
// operator's ids makes, stays as it was.
func TestAgentLayerUsers(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"image": "debian:bookworm-slim", "remoteUser": "vscode", "containerEnv": {"A": "1"}}`,
	})
	ctx := context.Background()
	const home = "/data/it's home"
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343, Home: home + "/"})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.AgentGroups() {
		t.Fatal("a non-root operator's devcontainer plan does not name the agent's groups")
	}
	layer := plan.LayerDockerfile()
	for _, want := range []string{
		"\nFROM debian:bookworm-slim AS platform-project\n",
		"FROM " + BuiltinImage() + " AS platform-users\nARG " + RemoteUserArg + "\n",
		"COPY --from=platform-project /etc/passwd /etc/group /platform-users/\n",
		"awk -v uid=4242 -v gid=4343 ",
		` -v chome='/data/it'\''s home' -v remote="$` + RemoteUserArg + `"`,
		"chmod 0644 /platform-users/out/passwd /platform-users/out/group /platform-users/out/renumber\n",
		"# Its home is the container home, $HOME in every task container.\n",
		"# The definition names remoteUser vscode and containerUser (none).\n",
		"\nFROM platform-project\n",
		"COPY --from=platform-users /platform-users/out/renumber /opt/delta-agent/renumber\n",
		"RUN /opt/delta-agent/bin/node -e " + shellQuote(agentChownJS) + " /opt/delta-agent/renumber 4242\n",
		"COPY --from=platform-users /platform-users/out/passwd /platform-users/out/group /etc/\nENV A=\"1\"\n",
	} {
		if !strings.Contains(layer, want) {
			t.Errorf("layer lacks %q:\n%s", want, layer)
		}
	}
	// The project image's own tools never touch the files after the copy:
	// the chown runs before them, and nothing runs after.
	tail := layer[strings.LastIndex(layer, "\nFROM platform-project\n"):]
	copyAt := strings.Index(tail, "COPY --from=platform-users /platform-users/out/passwd /platform-users/out/group /etc/\n")
	if copyAt < 0 || strings.Contains(tail[copyAt:], "\nRUN ") {
		t.Errorf("a RUN after the users are copied in or the copy is missing:\n%s", tail)
	}
	if !strings.Contains(tail[:copyAt], " /opt/delta-agent/renumber 4242\n") {
		t.Errorf("the old uid is not chowned before the users are copied in:\n%s", tail)
	}
	// The program survives the Dockerfile's line joining: no line of it
	// starts a comment or is empty, and none holds a quote sh would end.
	for _, l := range usersProgramLines {
		if s := strings.TrimSpace(l); s == "" || strings.HasPrefix(s, "#") || strings.Contains(l, "'") {
			t.Errorf("program line %q breaks the RUN", l)
		}
	}

	// Another operator, home or remoteUser is another image. A home a
	// passwd line cannot hold keeps the image's, as no home does.
	other, _ := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4344, Home: home})
	if other.Image == plan.Image {
		t.Error("another gid gave the same image")
	}
	if same, _ := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343, Home: home}); same.Image != plan.Image {
		t.Error("the same home, cleaned, gave another image")
	}
	none, _ := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343})
	if none.Image == plan.Image || !strings.Contains(none.LayerDockerfile(), " -v chome='' ") ||
		strings.Contains(none.LayerDockerfile(), "Its home") {
		t.Errorf("a plan without a home: %s\n%s", none.Image, none.LayerDockerfile())
	}
	for _, bad := range []string{"data/home", "/data/a:b", `/data/a\nb`, "/data/a\nb", "/data/a\tb"} {
		if p, _ := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343, Home: bad}); p.Image != none.Image {
			t.Errorf("home %q was written into the image", bad)
		}
	}
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"image": "debian:bookworm-slim", "remoteUser": "dev", "containerEnv": {"A": "1"}}`,
	})
	if again, _ := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343, Home: home}); again.Image == plan.Image {
		t.Error("another remoteUser gave the same image")
	}

	// A rootless Docker runs the agent as the container's root, so the
	// same image chowns the remote user's files to 0 instead: another
	// plan and image.
	rooted, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343})
	if err != nil {
		t.Fatal(err)
	}
	asRoot, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343, AgentRoot: true})
	if err != nil {
		t.Fatal(err)
	}
	if asRoot.Image == rooted.Image || !asRoot.AgentGroups() ||
		!strings.Contains(asRoot.LayerDockerfile(), " /opt/delta-agent/renumber 0\n") ||
		strings.Contains(asRoot.LayerDockerfile(), " /opt/delta-agent/renumber 4242\n") ||
		!strings.Contains(rooted.LayerDockerfile(), " /opt/delta-agent/renumber 4242\n") {
		t.Errorf("rootless Docker plan = %+v, layer:\n%s", asRoot, asRoot.LayerDockerfile())
	}

	// Root, and a plan without ids, keep the image's users.
	for _, req := range []ImageRequest{{ProjectDir: dir}, {ProjectDir: dir, UID: 0, GID: 0}, {ProjectDir: dir, UID: 1000}} {
		p, err := ResolveImage(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if p.AgentGroups() || strings.Contains(p.LayerDockerfile(), "platform-users") ||
			!strings.Contains(p.LayerDockerfile(), "\nFROM debian:bookworm-slim\n") {
			t.Errorf("uid %d gid %d: layer =\n%s", req.UID, req.GID, p.LayerDockerfile())
		}
	}

	// An image the project names takes its own user's groups too.
	named, err := ResolveImage(ctx, ImageRequest{Source: SourceImage, Image: "golang:1.23", UID: 4242, GID: 4343})
	if err != nil || !named.AgentGroups() || !strings.Contains(named.LayerDockerfile(), "\nFROM golang:1.23 AS platform-project\n") {
		t.Errorf("named image = %+v, %v", named, err)
	}
	// The built-in and configured images are not layered.
	if p, _ := ResolveImage(ctx, ImageRequest{UID: 4242, GID: 4343}); p.AgentGroups() {
		t.Error("the built-in image names the agent's groups")
	}
}

// The layer's build is told the user the image is made for: the
// definition's, else the base image's (pulled first when missing, as every
// layered plan's base is).
func TestEnsureImagePassesRemoteUser(t *testing.T) {
	rt, store, calls := fakeEngine(t)
	ctx := context.Background()
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"image": "mcr/base:1"}`,
	})
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir, UID: 4242, GID: 4343})
	if err != nil {
		t.Fatal(err)
	}
	// The fake engine's pull leaves the image missing, so its users fall
	// back to root.
	if err := EnsureImage(ctx, rt, plan, BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 3 || got[1] != "pull mcr/base:1" ||
		!strings.Contains(got[2], " --build-arg "+RemoteUserArg+"=root -") {
		t.Fatalf("calls =\n%s", strings.Join(got, "\n"))
	}

	// The base names its remote user in devcontainer.metadata.
	os.WriteFile(filepath.Join(store, storeKey("mcr/base:1")), []byte("sha256:x"), 0o644)
	os.WriteFile(filepath.Join(store, storeKey("mcr/base:1")+".config"),
		[]byte(`{"User":"root","Labels":{"devcontainer.metadata":"[{\"remoteUser\":\"vscode\"}]"}}`), 0o644)
	before := len(calls())
	if err := EnsureImage(ctx, rt, plan, BuildOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	got = calls()[before:]
	if len(got) != 1 || !strings.Contains(got[0], " --build-arg "+RemoteUserArg+"=vscode -") {
		t.Fatalf("calls =\n%s", strings.Join(got, "\n"))
	}

	// Without the operator's ids nothing is passed.
	plain, _ := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	before = len(calls())
	if err := EnsureImage(ctx, rt, plain, BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls()[before:] {
		if strings.Contains(c, RemoteUserArg) {
			t.Errorf("a plan without ids passed the remote user: %s", c)
		}
	}
}
