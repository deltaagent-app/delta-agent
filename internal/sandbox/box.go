package sandbox

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/container"
)

// Bubblewrap is the sandbox's second engine, for a Linux machine without
// Docker or Podman: the agent runs with the CLIs and tools this machine has,
// in namespaces of its own. A Box is what one process may see there; Args
// turns it into bwrap's arguments and a Spec is what the launcher (Launch)
// starts it from.
//
// What a container engine gives and bubblewrap does not is made up for here
// and in the launcher: a clean environment, no open files but the terminal,
// a system call filter and the gateway relay.

// Paths inside a box that Delta Agent fills.
const (
	// boxSelf is Delta Agent's own program in a box: it starts the relay and
	// then the agent (Enter).
	boxSelf = "/run/delta-agent"
	// boxPath are the system's program folders.
	boxPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// Box is what a process in bubblewrap sees. Everything not named here does
// not exist for it.
type Box struct {
	// Tools are programs beside the system's, always read-only, and Dirs the
	// folders of theirs that go on PATH, in front of the system's.
	Tools []container.Mount
	Dirs  []string
	// Mounts are the workspace, its git folder and what goes over them, in
	// the order they are mounted (Mounts).
	Mounts []container.Mount
	// Home is the agent's home, writable, at its own path.
	Home string
	// OverHome goes right over the home (HideConnections).
	OverHome []container.Mount
	// Etc is a folder WriteEtc filled.
	Etc string
	// Gateway is the run's gateway folder, or "" for no way out at all.
	Gateway string
	// Network gives the box this machine's network instead. Only a sign-in a
	// person is at has it: it needs the provider, and a port of this machine
	// for the browser to come back to.
	Network bool
	Workdir string
	// Self is Delta Agent's own program on this machine.
	Self string
	// NestedSandbox allows user namespaces inside, which an agent CLI's own
	// command sandbox needs.
	NestedSandbox bool
	// Limit is the cgroup the box has to be in before it starts, or nil.
	Limit *Limit
}

// Limit is a cgroup with a memory limit that the launcher checks before it
// starts a box (holdTo). It also reports that cgroup on file descriptor 3, as a
// line of /proc/self/cgroup.
type Limit struct {
	// Unit is the cgroup's name.
	Unit string `json:"unit"`
	// Join is the cgroup's folder when the launcher has to move there itself,
	// "" when it was started in it.
	Join string `json:"join,omitempty"`
	// OOMScoreAdjust ranks everything in the box for the kernel's OOM killer.
	OOMScoreAdjust int `json:"oom_score_adjust"`
}

// boxIsolation is what every box and the probe of this machine share: new
// namespaces of every kind and no capabilities. Without nested no process in
// it can make another user namespace.
func boxIsolation(nested bool) []string {
	args := []string{"--unshare-all", "--unshare-user", "--die-with-parent", "--cap-drop", "ALL", "--hostname", "sandbox"}
	if !nested {
		args = append(args, "--disable-userns")
	}
	return args
}

// etcShared are the files and folders of /etc a program needs and that say
// nothing about the person: libraries, certificates, time, fonts, and the
// agent CLIs' managed settings.
var etcShared = []string{
	"alternatives", "ld.so.cache", "ld.so.conf", "ld.so.conf.d",
	"ssl", "pki", "ca-certificates", "crypto-policies",
	"localtime", "timezone", "locale.conf", "os-release", "debian_version", "lsb-release",
	"fonts", "mime.types", "protocols", "services", "terminfo", "inputrc", "shells",
	"claude-code", "codex",
}

// Args are bwrap's arguments for the box, without the command.
func (b Box) Args() ([]string, error) {
	for _, p := range []string{b.Home, b.Etc, b.Self, b.Workdir} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("the sandbox needs an absolute path, not %q", p)
		}
	}
	args := boxIsolation(b.NestedSandbox)
	if b.Network {
		args = append(args, "--share-net")
	}
	args = append(args, "--ro-bind", "/usr", "/usr")
	for _, dir := range []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"} {
		args = append(args, sharePath(dir)...)
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev",
		"--perms", "1777", "--tmpfs", "/tmp", "--perms", "1777", "--tmpfs", "/var/tmp", "--dir", "/run")
	for _, name := range etcShared {
		args = append(args, sharePath("/etc/"+name)...)
	}
	if b.Network {
		args = append(args, sharePath("/etc/resolv.conf")...)
	}
	for _, name := range etcWritten {
		args = append(args, "--ro-bind", filepath.Join(b.Etc, name), "/etc/"+name)
	}
	for _, m := range b.Tools {
		m.ReadOnly = true
		args = append(args, bindArgs(m)...)
	}
	// What is mounted later covers what is there, so the home comes right
	// after a folder it lies in and before one that lies in it, such as a
	// workspace in the agents' home.
	after := 0
	for i, m := range b.Mounts {
		if under(b.Home, mountTarget(m)) {
			after = i + 1
		}
	}
	for _, m := range slices.Insert(slices.Clone(b.Mounts), after, append([]container.Mount{{Source: b.Home}}, b.OverHome...)...) {
		args = append(args, bindArgs(m)...)
	}
	args = append(args, "--ro-bind", b.Self, boxSelf)
	if b.Gateway != "" {
		args = append(args, "--ro-bind", b.Gateway, container.GatewayMount)
	}
	// Last: the empty root itself, where the folders above were made.
	return append(args, "--remount-ro", "/", "--chdir", b.Workdir), nil
}

func bindArgs(m container.Mount) []string {
	flag := "--bind"
	if m.ReadOnly {
		flag = "--ro-bind"
	}
	return []string{flag, m.Source, mountTarget(m)}
}

// mountTarget is where m is in the box: at its own path unless it names one.
func mountTarget(m container.Mount) string { return cmp.Or(m.Target, m.Source) }

// sharePath shows a system path read-only, or nothing when this machine has
// none. A link into /usr stays a link, as tools read some of them as one.
func sharePath(path string) []string {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil
		}
		if under(real, "/usr") {
			return []string{"--symlink", real, path}
		}
	}
	return []string{"--ro-bind", path, path}
}

// Path is PATH inside the box.
func (b Box) Path() string {
	return strings.Join(append(slices.Clone(b.Dirs), boxPath), ":")
}

// etcWritten are the files of /etc a box gets its own version of.
var etcWritten = []string{"passwd", "group", "hosts", "nsswitch.conf"}

// WriteEtc writes them to dir: the one user, and names that need no DNS,
// which a box does not have unless it has the machine's network (Box.Network).
func WriteEtc(dir, home string, network bool) error {
	if _, _, err := container.WriteUserFiles(dir, home); err != nil {
		return err
	}
	hosts := "files"
	if network {
		hosts = "files dns"
	}
	for name, body := range map[string]string{
		"hosts":         "127.0.0.1 localhost sandbox\n::1 localhost\n",
		"nsswitch.conf": "passwd: files\ngroup: files\nhosts: " + hosts + "\n",
	} {
		path := filepath.Join(dir, name)
		if cur, err := os.ReadFile(path); err == nil && string(cur) == body {
			continue
		}
		if err := writeWhole(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeWhole(path string, body []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(body)
	if err = errors.Join(err, tmp.Chmod(mode), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// under reports whether path is dir or below it. Both are clean.
func under(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// specVersion is the form of Spec. A launcher of another build refuses one it
// does not know.
const specVersion = 1

// Spec is a file the launcher starts a box from (Launch). It names variables
// and never holds a secret's value.
type Spec struct {
	Version int `json:"version"`
	// Bwrap is the program to run: a link to bwrap named after the agent, so
	// the terminal's foreground process carries that name.
	Bwrap string   `json:"bwrap"`
	Args  []string `json:"args"`
	// Keep are the variables taken from the launcher's environment, and Set
	// those with a fixed value ("NAME=value"). Nothing else gets in.
	Keep []string `json:"keep"`
	Set  []string `json:"set"`
	// Relay starts the gateway relay before the command.
	Relay bool `json:"relay"`
	// Command runs in the box, followed by the launcher's own arguments.
	Command []string `json:"command"`
	// Limit is Box.Limit.
	Limit *Limit `json:"limit,omitempty"`
}

// Spec is the box as the launcher takes it, run through bwrap.
func (b Box) Spec(bwrap string, keep, set, command []string) (Spec, error) {
	args, err := b.Args()
	if err != nil {
		return Spec{}, err
	}
	set = append(slices.Clone(set), "HOME="+b.Home, "PATH="+b.Path())
	if b.Gateway != "" {
		set = append(set, container.ProxyEnv()...)
	}
	return Spec{Version: specVersion, Bwrap: bwrap, Args: args, Keep: keep, Set: set,
		Relay: b.Gateway != "", Command: command, Limit: b.Limit}, nil
}

// Write stores the spec at path, for its owner only.
func (s Spec) Write(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeWhole(path, append(raw, '\n'), 0o600)
}

func readSpec(path string) (Spec, error) {
	var s Spec
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.Version != specVersion {
		return s, fmt.Errorf("%s has version %d and this build of Delta Agent takes %d: start the task again", path, s.Version, specVersion)
	}
	if s.Bwrap == "" {
		return s, fmt.Errorf("%s names no bwrap", path)
	}
	return s, nil
}

// environ is the whole environment of the box: of env only the variables the
// spec keeps and those listEnv names, then the spec's own.
func (s Spec) environ(env []string, listEnv string) []string {
	keep := map[string]bool{}
	for _, name := range s.Keep {
		keep[name] = true
	}
	for _, e := range env {
		if name, value, _ := strings.Cut(e, "="); name == listEnv {
			for _, n := range strings.Split(value, ",") {
				keep[n] = true
			}
		}
	}
	set := map[string]bool{}
	for _, e := range s.Set {
		name, _, _ := strings.Cut(e, "=")
		set[name] = true
	}
	var out []string
	for _, e := range env {
		if name, _, _ := strings.Cut(e, "="); keep[name] && !set[name] {
			out = append(out, e)
		}
	}
	return append(out, s.Set...)
}
