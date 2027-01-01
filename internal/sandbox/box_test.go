package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/container"
)

func testBox(t *testing.T) Box {
	t.Helper()
	dir := t.TempDir()
	b := Box{Home: filepath.Join(dir, "home"), Etc: filepath.Join(dir, "etc"), Self: "/opt/delta-agent", Workdir: filepath.Join(dir, "work")}
	for _, d := range []string{b.Home, b.Etc, b.Workdir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// at is the place of args in the list, or -1.
func at(list []string, args ...string) int {
	for i := range list {
		if i+len(args) <= len(list) && slices.Equal(list[i:i+len(args)], args) {
			return i
		}
	}
	return -1
}

// Whichever of the home and the workspace lies in the other comes last, or
// it would be hidden, and with it what is read-only in it.
func TestBoxHomeAndWorkspaceInEachOther(t *testing.T) {
	b := testBox(t)
	outer, mid, inner := filepath.Dir(b.Home), b.Home, filepath.Join(b.Home, "work")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	b.Workdir = inner
	b.Mounts = []container.Mount{{Source: outer}, {Source: inner}, {Source: filepath.Join(inner, ".git"), ReadOnly: true}}
	args, err := b.Args()
	if err != nil {
		t.Fatal(err)
	}
	got := []int{at(args, "--bind", outer, outer), at(args, "--bind", mid, mid), at(args, "--bind", inner, inner),
		at(args, "--ro-bind", filepath.Join(inner, ".git"), filepath.Join(inner, ".git"))}
	if got[0] < 0 || !slices.IsSorted(got) {
		t.Errorf("places %v in %q", got, args)
	}
}

// Later mounts hide earlier ones, so the order decides what an agent can
// write: tools before the workspace, what goes over the workspace after it,
// and the empty root closed last.
func TestBoxMountsInOrder(t *testing.T) {
	b := testBox(t)
	b.Tools = []container.Mount{{Source: "/opt/tools"}}
	over := filepath.Join(b.Workdir, "over")
	b.Mounts = []container.Mount{{Source: b.Workdir}, {Source: over, ReadOnly: true}, {Source: "/a", Target: "/b"}}
	b.Gateway = "/gw"
	args, err := b.Args()
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, want := range [][]string{
		{"--unshare-all"}, {"--ro-bind", "/usr", "/usr"}, {"--ro-bind", "/opt/tools", "/opt/tools"},
		{"--bind", b.Home, b.Home}, {"--bind", b.Workdir, b.Workdir}, {"--ro-bind", over, over}, {"--bind", "/a", "/b"},
		{"--ro-bind", "/gw", container.GatewayMount}, {"--remount-ro", "/"},
	} {
		i := at(args, want...)
		if i <= last {
			t.Fatalf("%q at %d, after %d:\n%q", want, i, last, args)
		}
		last = i
	}
	for _, never := range []string{"/etc/resolv.conf", "/etc/environment", "/home", "/root", "--share-net"} {
		if slices.Contains(args, never) {
			t.Errorf("the box has %s", never)
		}
	}
	if !slices.Contains(args, "--disable-userns") {
		t.Error("a box can make user namespaces without being asked to")
	}
	b.NestedSandbox = true
	if args, _ = b.Args(); slices.Contains(args, "--disable-userns") {
		t.Error("an agent's own sandbox cannot start")
	}
	b.Home = "home"
	if _, err := b.Args(); err == nil {
		t.Error("a relative home was taken")
	}
}

// Only named variables get into a box, and the box's own win.
func TestSpecEnvironment(t *testing.T) {
	b := testBox(t)
	b.Dirs, b.Gateway = []string{"/opt/tools/bin"}, "/gw"
	spec, err := b.Spec("/x/claude", []string{"TERM", "HOME"}, []string{"IS_SANDBOX=1"}, []string{"claude"})
	if err != nil {
		t.Fatal(err)
	}
	got := spec.environ([]string{"TERM=xterm", "HOME=/home/person", "PATH=/person/bin", "AWS_SECRET=x", "RUN_TOKEN=t",
		EnvListVar + "=RUN_TOKEN,ABSENT"}, EnvListVar)
	for _, want := range []string{"TERM=xterm", "RUN_TOKEN=t", "IS_SANDBOX=1", "HOME=" + b.Home,
		"PATH=/opt/tools/bin:" + boxPath, "HTTPS_PROXY=" + container.GatewayURL()} {
		if !slices.Contains(got, want) {
			t.Errorf("no %s in %q", want, got)
		}
	}
	for _, e := range got {
		if strings.Contains(e, "person") || strings.HasPrefix(e, "AWS_") {
			t.Errorf("%s got in", e)
		}
	}

	path := filepath.Join(t.TempDir(), "box.json")
	if err := spec.Write(path); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("spec file: %v, %v", info, err)
	}
	if back, err := readSpec(path); err != nil || !slices.Equal(back.Args, spec.Args) || !back.Relay {
		t.Errorf("read back %+v, %v", back, err)
	}
	spec.Version++
	if err := spec.Write(path); err != nil {
		t.Fatal(err)
	}
	if _, err := readSpec(path); err == nil || !strings.Contains(err.Error(), "start the task again") {
		t.Errorf("a spec of another build: %v", err)
	}
}

func writeTool(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A CLI brings its own file, its package or its interpreter, never the
// folders around them.
func TestFindProgram(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	link := func(target, name string) string {
		path := filepath.Join(bin, name)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	elf := writeTool(t, filepath.Join(root, "versions", "1.2.3"), "\x7fELF")
	node := writeTool(t, filepath.Join(bin, "node"), "\x7fELF")
	modules := filepath.Join(root, "lib", "node_modules")
	script := writeTool(t, filepath.Join(modules, "@org", "cli", "cli.js"), "#!/usr/bin/env node\n")
	ro := func(source, target string) container.Mount {
		return container.Mount{Source: source, Target: target, ReadOnly: true}
	}
	native, js := link(elf, "native"), link(script, "js")
	for _, tc := range []struct {
		name, path string
		want       Program
	}{
		{"a system program", "/bin/sh", Program{Path: "/bin/sh"}},
		{"a binary behind a link", native, Program{Path: native, Mounts: []container.Mount{ro(elf, native)}, Dirs: []string{bin}}},
		{"a node package", js, Program{Path: script, Mounts: []container.Mount{ro(modules, ""), ro(node, node)}, Dirs: []string{bin}}},
	} {
		got, err := FindProgram(tc.path)
		if err != nil || got.Path != tc.want.Path || !slices.Equal(got.Mounts, tc.want.Mounts) || !slices.Equal(got.Dirs, tc.want.Dirs) {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	if _, err := FindProgram(writeTool(t, filepath.Join(root, "odd"), "#!/usr/bin/env no-such-interpreter\n")); err == nil {
		t.Error("a script without its interpreter was taken")
	}
	// A snap is a link to snapd's own program, for a CLI and for its Node.
	snap, snapd := writeTool(t, filepath.Join(root, "usr", "snap"), "\x7fELF"), writeTool(t, filepath.Join(root, "usr", "snapd"), "\x7fELF")
	link(snap, "codex")
	link(snapd, "opencode")
	if err := os.Remove(node); err != nil {
		t.Fatal(err)
	}
	link(snap, "node")
	for _, path := range []string{filepath.Join(bin, "codex"), filepath.Join(bin, "opencode"), js} {
		if _, err := FindProgram(path); err == nil || !strings.Contains(err.Error(), "is a snap") {
			t.Errorf("%s from a snap: %v", path, err)
		}
	}
}

func TestToolFolders(t *testing.T) {
	root := t.TempDir()
	with, without := filepath.Join(root, "go"), filepath.Join(root, "scripts")
	writeTool(t, filepath.Join(with, "bin", "go"), "x")
	file := writeTool(t, filepath.Join(without, "x"), "x")
	mounts, dirs, err := ToolFolders([]string{with, without})
	if err != nil || len(mounts) != 2 || !mounts[0].ReadOnly || !mounts[1].ReadOnly ||
		!slices.Equal(dirs, []string{filepath.Join(with, "bin"), without}) {
		t.Fatalf("%+v %q %v", mounts, dirs, err)
	}
	for _, bad := range []string{filepath.Join(root, "missing"), file} {
		if _, _, err := ToolFolders([]string{bad}); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}
