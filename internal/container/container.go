// Package container runs task agents in Docker or Podman containers. It
// finds the runtime, builds Delta Agent's own agent image and spells out the
// `run` options; the orchestrator decides what a task's container mounts and
// writes the wrapper that starts it.
//
// A container sees only what it is given: the task's workspace and the
// repository's git directory at their own paths, and a home of its own (the
// agents' sign-ins and transcripts) at the host path the server reads it
// from. Every path the agent writes into a transcript is therefore a host
// path, and the transcript readers need no translation.
package container

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Runtime names.
const (
	Docker = "docker"
	Podman = "podman"
)

// Runtime is the container engine on this machine.
type Runtime struct {
	// Name is Docker or Podman, whichever binary was named.
	Name string
	// Binary is the engine's executable with its symlinks resolved, so a
	// link to it may carry another name (see the orchestrator's wrapper).
	Binary string
	// Rootless reports an engine whose root is the operator's own uid: the
	// container then runs as its root, which is the operator on the host.
	Rootless bool
	// Version is the client's version line.
	Version string
	// VM reports an engine whose containers run on another kernel than
	// this machine's: Docker Desktop for Linux or a remote engine. Off
	// Linux every engine runs them in a VM (InVM).
	VM bool
}

// InVM reports an engine whose containers run in a virtual machine (Docker
// Desktop, a Podman machine) or on another host: a Unix socket mounted from
// this machine does not reach them, and this machine's loopback is reached
// through the engine's name for the host (host.docker.internal).
func (r Runtime) InVM() bool { return r.VM || runtime.GOOS != "linux" }

// Seams for tests.
var (
	lookPath = exec.LookPath
	// output runs a command and returns its stdout; stderr goes into the
	// error.
	output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if len(msg) > 400 {
				msg = msg[:400] + "…"
			}
			if msg != "" {
				return stdout.Bytes(), fmt.Errorf("%w: %s", err, msg)
			}
			return stdout.Bytes(), err
		}
		return stdout.Bytes(), nil
	}
)

// engineEnvNames are the variables that choose which engine a client talks
// to (a daemon's socket, a context, a remote connection) and where it keeps
// its configuration and images. Find asks the engine with the server's
// values; a client started elsewhere, such as in an agent's pane, must use
// the same ones (EngineEnv), or it may run the container on another engine,
// and as another user, than the one Delta Agent probed and built the image on.
var engineEnvNames = []string{
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY",
	"CONTAINER_HOST", "CONTAINER_CONNECTION", "CONTAINER_SSHKEY",
	"CONTAINERS_CONF", "CONTAINERS_STORAGE_CONF",
}

// EngineEnv is how this process sets each variable that chooses the engine:
// "NAME=value" for one that is set, "NAME" for one that is not.
func EngineEnv() []string {
	env := make([]string, 0, len(engineEnvNames))
	for _, name := range engineEnvNames {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		} else {
			env = append(env, name)
		}
	}
	return env
}

// probeTimeout bounds each question Find asks the engine.
const probeTimeout = 15 * time.Second

// ErrNotFound reports that no container engine is installed.
var ErrNotFound = errors.New("no container runtime found")

// hostOS is this machine's system; a variable for tests.
var hostOS = runtime.GOOS

// installEngine and startDocker say what to do without an engine, and with a
// Docker that does not answer.
func installEngine() string {
	if os.Getenv("DELTA_AGENT_IN_CONTAINER") == "1" {
		return "Delta Agent's own image has none; switch [container] off there, and a project's sandbox uses bubblewrap"
	}
	if hostOS == "darwin" {
		return "install and start Docker Desktop or Podman (`podman machine init`, then `podman machine start`)"
	}
	return "install Docker or Podman, or set [container] runtime"
}

func startDocker() string {
	if hostOS == "darwin" {
		return "is Docker Desktop running?"
	}
	return "is the Docker daemon running?"
}

// Find locates the engine: preferred ("docker" or "podman"), or podman, else
// docker, when preferred is empty. It asks the engine about itself, so it
// also fails when the daemon (or Podman's machine on macOS) is not running.
// A `docker` that is Podman's compatibility script is taken as Podman.
func Find(ctx context.Context, preferred string) (Runtime, error) {
	names := []string{Podman, Docker}
	if preferred != "" {
		names = []string{preferred}
	}
	var bin string
	for _, name := range names {
		if p, err := lookPath(name); err == nil {
			bin = p
			break
		}
	}
	if bin == "" {
		if preferred != "" {
			return Runtime{}, fmt.Errorf("container runtime %s not found on PATH: %s", preferred, installEngine())
		}
		return Runtime{}, fmt.Errorf("%w: %s", ErrNotFound, installEngine())
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(pctx, bin, "--version")
	if err != nil {
		return Runtime{}, fmt.Errorf("%s --version: %w", bin, err)
	}
	rt := Runtime{Name: Docker, Version: strings.TrimSpace(string(out))}
	if strings.Contains(strings.ToLower(rt.Version), "podman") {
		rt.Name = Podman
	}
	if isScript(bin) {
		// Podman's docker shim execs podman: the process the pane sees
		// would be named podman, not after the agent. Use podman itself.
		if rt.Name != Podman {
			return Runtime{}, fmt.Errorf("%s is a script, not the container engine; set [container] runtime", bin)
		}
		p, err := lookPath(Podman)
		if err != nil {
			return Runtime{}, fmt.Errorf("%s runs podman, which is not on PATH", bin)
		}
		bin = p
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	if abs, err := filepath.Abs(bin); err == nil {
		bin = abs
	}
	rt.Binary = bin
	if err := rt.about(pctx); err != nil {
		return Runtime{}, err
	}
	return rt, nil
}

// about asks the engine whether it runs without root and which kernel its
// containers run on, setting Rootless and VM. The question also proves the
// daemon or machine answers.
func (r *Runtime) about(ctx context.Context) error {
	if r.Name == Podman {
		out, err := output(ctx, r.Binary, "info", "--format", "{{.Host.Security.Rootless}}|{{.Host.Kernel}}")
		if err != nil {
			if hostOS == "darwin" {
				return fmt.Errorf("podman info (is its machine running? `podman machine start`): %w", err)
			}
			return fmt.Errorf("podman info: %w", err)
		}
		rootless, kernel, _ := strings.Cut(strings.TrimSpace(string(out)), "|")
		r.Rootless, r.VM = rootless == "true", otherKernel(kernel)
		return nil
	}
	out, err := output(ctx, r.Binary, "info", "--format", "{{.KernelVersion}}|{{json .SecurityOptions}}")
	if err != nil {
		return fmt.Errorf("docker info (%s): %w", startDocker(), err)
	}
	kernel, security, ok := strings.Cut(strings.TrimSpace(string(out)), "|")
	if !ok {
		kernel, security = "", kernel
	}
	r.Rootless, r.VM = strings.Contains(security, "rootless"), otherKernel(kernel)
	return nil
}

// localKernel is this machine's kernel release on Linux, else empty; a
// variable for tests.
var localKernel = func() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// otherKernel reports an engine kernel that is not this machine's. An
// answer that cannot be compared counts as this machine's: off Linux InVM
// holds anyway.
func otherKernel(kernel string) bool {
	kernel = strings.TrimSpace(kernel)
	local := localKernel()
	return kernel != "" && local != "" && kernel != local
}

// isScript reports whether path starts with a shebang; a variable so a test
// can fake an engine with a script.
var isScript = startsWithShebang

func startsWithShebang(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 2)
	n, _ := io.ReadFull(f, head)
	return n == 2 && string(head) == "#!"
}

//go:embed agent.Dockerfile
var builtinDockerfile string

// BuiltinDockerfile is the source of Delta Agent's agent image.
func BuiltinDockerfile() string { return builtinDockerfile }

// BuiltinImage is the tag of Delta Agent's agent image. It names the
// Dockerfile's hash, so a Delta Agent release that changes the image builds a
// new one instead of reusing a stale tag.
func BuiltinImage() string {
	sum := sha256.Sum256([]byte(builtinDockerfile))
	return "delta-agent:" + hex.EncodeToString(sum[:])[:12]
}

// ImageExists reports whether image is present locally.
func ImageExists(ctx context.Context, r Runtime, image string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, err := output(ctx, r.Binary, "image", "inspect", "--format", "{{.Id}}", image)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return false, nil
	}
	return false, err
}

// BuildBuiltin builds Delta Agent's agent image from its Dockerfile on stdin
// (the build has no context folder), writing the engine's output to out.
// pull fetches a newer base image and skips the cache, which is how the
// agents' newest releases get in.
func BuildBuiltin(ctx context.Context, r Runtime, pull bool, out io.Writer) error {
	args := []string{"build", "-t", BuiltinImage()}
	if pull {
		args = append(args, "--pull", "--no-cache")
	}
	args = append(args, "-")
	cmd := exec.CommandContext(ctx, r.Binary, args...)
	cmd.Stdin = strings.NewReader(builtinDockerfile)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build %s: %w", BuiltinImage(), err)
	}
	return nil
}

// Spec networks besides the engine's default.
const (
	NetworkHost = "host"
	NetworkNone = "none"
)

// Mount is a bind mount of Source, or with Volume set a mount of the
// engine's named volume; Target defaults to Source.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
	// Volume names a volume of the engine (VolumeNameOK) to mount at
	// Target instead of a folder of this machine.
	Volume string
}

// Spec is one container's options; the image and command follow them.
type Spec struct {
	// Name is the container's name; empty lets the engine pick one.
	Name   string
	Labels map[string]string
	// TTY attaches the pane's terminal (-i -t); without it stdin is closed.
	TTY bool
	// Stdin keeps stdin open without a terminal (-i), for an agent driven
	// over pipes. An engine refuses -t where stdin is no terminal.
	Stdin bool
	// Keep leaves the container there after its command ended, for OOMKilled.
	// The caller removes it with RemoveKept.
	Keep bool
	// Detach starts the container in the background (-d).
	Detach bool
	// Root runs the command as the container's root instead of the
	// operator's uid, without capabilities still: for Delta Agent's own relay
	// (RelayArgs), which creates its socket in a volume the engine owns.
	Root bool
	// Workdir is the command's working directory inside the container.
	Workdir string
	// Home is $HOME inside the container.
	Home string
	// Env are variables: "NAME" copies the client's value (never put a
	// secret value on the command line), "NAME=value" sets one.
	Env    []string
	Mounts []Mount
	// Network is the container's network: empty for the engine's default,
	// NetworkHost to share the host's, NetworkNone for none at all (only
	// the container's own loopback).
	Network string
	// UID and GID are the operator's ids. A rootful Docker runs the
	// container as them; Podman maps them in (keep-id); a rootless Docker
	// runs as its root, which is the operator on the host.
	UID, GID int
	// AgentGroups runs the container as the bare UID, so the engine takes
	// the primary group and supplementary groups from the image's passwd
	// and group files: for an image whose agent layer wrote them
	// (ImagePlan.AgentGroups), which give UID the group GID and the groups
	// of the user the image is made for, never root's group, and the
	// container home as its home. Without it the container runs as UID:GID
	// and the engine adds no group. A Podman container is still mapped
	// with keep-id; a rootless Docker's still runs as its root, whose
	// groups the image's files name either way.
	AgentGroups bool
	// UserFile and GroupFile are files mounted over /etc/passwd and /etc/group
	// when the container runs as UID under a rootful Docker, so the uid has a
	// name (Node's os.userInfo() throws without one). Empty skips them, and
	// so does AgentGroups: that image names the uid itself, and the
	// image's own files keep its group names (golang), which Delta Agent's
	// would turn into numbers.
	UserFile, GroupFile string
	// CPUs, Memory, MemoryReservation and MemorySwap are limits in the
	// engine's syntax ("2", "6G"); MemorySwap is memory plus swap. Empty
	// sets none.
	CPUs              string
	Memory            string
	MemoryReservation string
	MemorySwap        string
	// SandboxProfile, when set, is the seccomp profile (WriteSandboxProfile)
	// of a container whose agent runs its commands in its own bubblewrap
	// sandbox; the container also gets an unmasked /proc
	// (NestedSandboxOptions). Empty keeps the engine's defaults.
	SandboxProfile string
}

// RunOptions is the `run` argument list for s up to, not including, the
// image: the caller appends any further -e options, then the image and the
// command.
func RunOptions(r Runtime, s Spec) ([]string, error) {
	args := []string{"run"}
	if !s.Keep {
		args = append(args, "--rm")
	}
	args = append(args, "--init")
	if s.Detach {
		args = append(args, "-d")
	}
	if s.TTY {
		args = append(args, "-i", "-t")
	} else if s.Stdin {
		args = append(args, "-i")
	}
	if s.Name != "" {
		args = append(args, "--name", s.Name)
	}
	keys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	// The agent never gains privileges inside the container: no setuid
	// binary (sudo, su) can raise it, and it holds no capabilities.
	args = append(args, "--security-opt", "no-new-privileges", "--cap-drop", "ALL")
	if s.SandboxProfile != "" {
		if !filepath.IsAbs(s.SandboxProfile) {
			return nil, fmt.Errorf("seccomp profile %q is not an absolute path", s.SandboxProfile)
		}
		args = append(args, NestedSandboxOptions(r, s.SandboxProfile)...)
	}
	switch {
	case s.Root:
		args = append(args, "--user", "0:0")
		if r.Name == Podman {
			args = append(args, "--security-opt", "label=disable")
		}
	case r.Name == Podman:
		// keep-id runs the container as the operator's uid with a passwd
		// entry Podman adds itself. SELinux labels would otherwise keep
		// the agent off the bind mounts on Fedora; relabelling the
		// operator's checkout (:z) is not Delta Agent's to do.
		args = append(args, "--userns", "keep-id", "--security-opt", "label=disable")
		if s.AgentGroups && s.UID > 0 {
			// keep-id would run it as uid:gid, in no other group.
			args = append(args, "--user", strconv.Itoa(s.UID))
		}
	case r.Rootless:
		// The container's root is the operator on the host.
	default:
		if s.AgentGroups && s.UID > 0 {
			// The image names the uid, its home and its groups; Delta Agent's
			// passwd and group files would hide its group names.
			args = append(args, "--user", strconv.Itoa(s.UID))
			break
		}
		args = append(args, "--user", strconv.Itoa(s.UID)+":"+strconv.Itoa(s.GID))
		if s.UserFile != "" {
			s.Mounts = append(s.Mounts, Mount{Source: s.UserFile, Target: "/etc/passwd", ReadOnly: true})
		}
		if s.GroupFile != "" {
			s.Mounts = append(s.Mounts, Mount{Source: s.GroupFile, Target: "/etc/group", ReadOnly: true})
		}
	}
	switch s.Network {
	case "":
	case NetworkHost, NetworkNone:
		args = append(args, "--network", s.Network)
	default:
		return nil, fmt.Errorf("container network %q is not host, none or empty", s.Network)
	}
	if s.CPUs != "" {
		args = append(args, "--cpus", s.CPUs)
	}
	if s.Memory != "" {
		args = append(args, "--memory", s.Memory)
		if s.MemoryReservation != "" {
			args = append(args, "--memory-reservation", s.MemoryReservation)
		}
		if s.MemorySwap != "" {
			args = append(args, "--memory-swap", s.MemorySwap)
		}
	}
	if s.Workdir != "" {
		args = append(args, "--workdir", s.Workdir)
	}
	if s.Home != "" {
		args = append(args, "--env", "HOME="+s.Home)
	}
	for _, e := range s.Env {
		args = append(args, "--env", e)
	}
	for _, m := range s.Mounts {
		opt, err := mountOption(m)
		if err != nil {
			return nil, err
		}
		args = append(args, "--mount", opt)
	}
	return args, nil
}

// mountOption is m in --mount syntax, which both engines read. Docker reads
// the value as CSV and Podman splits it on commas, so a path with a comma
// cannot be passed safely to both and is refused, as is a relative one.
func mountOption(m Mount) (string, error) {
	if m.Volume != "" {
		if !VolumeNameOK(m.Volume) {
			return "", fmt.Errorf("container volume name %q is not a plain name", m.Volume)
		}
		if !filepath.IsAbs(m.Target) || strings.ContainsAny(m.Target, ",\n\r\"") {
			return "", fmt.Errorf("container volume target %q is not an absolute path without a comma, quote or line break", m.Target)
		}
		opt := "type=volume,source=" + m.Volume + ",target=" + m.Target
		if m.ReadOnly {
			opt += ",readonly"
		}
		return opt, nil
	}
	target := m.Target
	if target == "" {
		target = m.Source
	}
	for _, p := range []string{m.Source, target} {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("container mount %q is not an absolute path", p)
		}
		if strings.ContainsAny(p, ",\n\r\"") {
			return "", fmt.Errorf("container mount %q holds a comma, quote or line break, which the container runtime cannot take", p)
		}
	}
	opt := "type=bind,source=" + m.Source + ",target=" + target
	if m.ReadOnly {
		opt += ",readonly"
	}
	return opt, nil
}

// volumeNameRE is a volume name both engines take.
var volumeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// VolumeNameOK reports a plain volume name: letters, digits and "_.-".
func VolumeNameOK(name string) bool { return volumeNameRE.MatchString(name) }

// Names lists the containers, running or not, that carry label (k=v).
func Names(ctx context.Context, r Runtime, label string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, r.Binary, "ps", "-a", "--filter", "label="+label, "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

// Remove force-removes the named containers at once. Docker's --force kills
// a running one; Podman's stops it first and waits its stop timeout (10 s)
// for a process that ignores SIGTERM, so Podman gets --time 0. A name that
// is gone already is no error on either.
func Remove(ctx context.Context, r Runtime, names ...string) error {
	return remove(ctx, r, nil, names)
}

// RemoveKept is Remove for a container started with Spec.Keep. It takes the
// volumes without a name that the image declares along, as --rm does.
func RemoveKept(ctx context.Context, r Runtime, name string) error {
	return remove(ctx, r, []string{"--volumes"}, []string{name})
}

// OOMKilled reports whether the kernel ended a process of the named container
// for want of memory. Neither engine says whose: the container's own limit or
// the machine. Docker knows it once the container has ended; Podman misses it
// now and then when the container ends with that process.
func OOMKilled(ctx context.Context, r Runtime, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, r.Binary, "container", "inspect", "--format", "{{.State.OOMKilled}}", name)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(strings.TrimSpace(string(out)))
}

func remove(ctx context.Context, r Runtime, options, names []string) error {
	if len(names) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	args := []string{"rm", "-f"}
	if r.Name == Podman {
		args = append(args, "--time", "0")
	}
	_, err := output(ctx, r.Binary, slices.Concat(args, options, names)...)
	return err
}

// SignedIn reports whether home holds the sign-in an agent kind keeps on
// disk: Claude Code's credentials file (or its API key helper settings),
// Codex's auth.json, OpenCode's auth.json. An agent signed in through an
// environment variable (ANTHROPIC_API_KEY, CLAUDE_CODE_OAUTH_TOKEN,
// OPENAI_API_KEY) is not seen. Antigravity CLI's credential is kept in a
// store Delta Agent does not read, so ok is false for it, as for a kind without
// a known file.
func SignedIn(home, kind string) (signedIn, ok bool) {
	var files []string
	switch kind {
	case "claude":
		files = []string{filepath.Join(home, ".claude", ".credentials.json")}
	case "codex":
		files = []string{filepath.Join(home, ".codex", "auth.json")}
	case "opencode":
		files = []string{filepath.Join(home, ".local", "share", "opencode", "auth.json")}
	default:
		return false, false
	}
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return true, true
		}
	}
	return false, true
}

// LoginCommand is the command that signs kind in inside a container: Claude
// Code asks on its first start, Codex, OpenCode and Antigravity CLI have a
// login command. Without hostNetwork (Docker Desktop and Podman machine run
// the container in a VM) a browser sign-in cannot call back to the CLI:
// Codex's sends the browser to 127.0.0.1:1455, which is then the host, not
// the container. Codex then signs in with a device code instead. Claude Code
// shows a code to paste, OpenCode offers a choice of methods, and Antigravity
// CLI prints a sign-in URL and asks for the code back.
func LoginCommand(kind string, hostNetwork bool) []string {
	switch kind {
	case "codex":
		if !hostNetwork {
			return []string{"codex", "login", "--device-auth"}
		}
		return []string{"codex", "login"}
	case "opencode":
		return []string{"opencode", "auth", "login"}
	case "agy":
		if !hostNetwork {
			return []string{"agy", "login", "--no-browser"}
		}
		return []string{"agy", "login"}
	default:
		return []string{kind}
	}
}
