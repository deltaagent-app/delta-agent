package container

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

// An agent CLI's own command sandbox runs inside the container too: Claude
// Code's (Delta Agent's Sandboxed mode) and Codex's (every mode but Full auto)
// are bubblewrap on Linux. bubblewrap creates user, mount, PID and network
// namespaces and mounts a fresh /proc in them, which a container refuses by
// default twice over:
//
//   - the engines' default seccomp profiles refuse namespace creation and
//     mount(2) to a container without CAP_SYS_ADMIN, and the agent has no
//     capabilities;
//   - the engines mask parts of /proc (kcore, keys, timer_list, sysrq-trigger,
//     …) with bind mounts, and the kernel refuses a new proc mount while the
//     container's /proc is partly hidden ("Can't mount proc on
//     /newroot/proc"). Codex manages without a fresh /proc; Claude Code does
//     not.
//
// A container that runs such a CLI therefore gets NestedSandboxOptions: the
// seccomp profile below instead of the engine's default, and an unmasked
// /proc. Everything else stays: no capabilities, no-new-privileges, the same
// mounts, user and network. Containers whose agent does not sandbox its
// commands keep the engine's defaults.
//
// One capability comes back under a rootless Docker, whose agent is the
// container's root. Since Linux 5.12 a process may map uid 0 into a new user
// namespace only while it holds CAP_SETFCAP (verify_root_map), so bubblewrap
// run as that root fails with "setting up uid map: Operation not permitted".
// CAP_SETFCAP there belongs to the engine's own user namespace, whose root is
// the operator: file capabilities it writes are bound to that namespace and
// mean nothing on the host, and no-new-privileges keeps the agent from
// gaining any on exec. Podman's keep-id and a rootful Docker run the agent
// as the operator's uid, which bubblewrap maps without it.

// sandboxSeccomp is the seccomp profile of a container whose agent runs its
// commands in bubblewrap. It allows every system call except the ones the
// engines' default profiles refuse an unprivileged container that the
// kernel would allow it without a capability (the key ring, BPF, perf
// events, userfaultfd, io_uring, file handles, kcmp, syslog), plus module
// loading, kexec, clocks, swap and quotas for good measure. What it allows
// beyond the default is exactly what bubblewrap needs: unshare and clone
// into new namespaces, and mount, umount2 and pivot_root inside them.
//
//go:embed sandbox-seccomp.json
var sandboxSeccomp []byte

// SandboxProfileName is the profile's file name in the folder
// WriteSandboxProfile writes it to.
const SandboxProfileName = "sandbox-seccomp.json"

// SandboxSeccompProfile is the profile's JSON.
func SandboxSeccompProfile() []byte { return append([]byte(nil), sandboxSeccomp...) }

// WriteSandboxProfile writes the profile into dir (created 0700) unless it
// is already there, and returns its path. The engine's client reads the
// file when it starts a container, so it must stay in place.
func WriteSandboxProfile(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, SandboxProfileName)
	if cur, err := os.ReadFile(path); err == nil && string(cur) == string(sandboxSeccomp) {
		return path, nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, sandboxSeccomp, 0o644); err != nil {
		return "", fmt.Errorf("write seccomp profile: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("write seccomp profile: %w", err)
	}
	return path, nil
}

// NestedSandboxOptions are the `run` options that let bubblewrap run inside
// a container of r: the seccomp profile at profile, /proc unmasked
// (Docker's systempaths=unconfined, Podman's unmask=ALL), and under a
// rootless Docker CAP_SETFCAP, without which its root cannot map itself
// into bubblewrap's user namespace.
func NestedSandboxOptions(r Runtime, profile string) []string {
	unmask := "systempaths=unconfined"
	if r.Name == Podman {
		unmask = "unmask=ALL"
	}
	opts := []string{"--security-opt", "seccomp=" + profile, "--security-opt", unmask}
	if r.AgentIsRoot() {
		opts = append(opts, "--cap-add", "SETFCAP")
	}
	return opts
}

// SandboxProbe is the command that tells whether Claude Code's sandbox can
// run in an image: bubblewrap and socat are installed (Claude Code checks
// only that much at its start) and bubblewrap sets up the namespaces and
// the /proc it uses. It prints bubblewrap's own error when it cannot.
func SandboxProbe() []string {
	return []string{"/bin/sh", "-c", `for t in bwrap socat; do
  command -v "$t" >/dev/null 2>&1 || { echo "$t is not installed in the image" >&2; exit 1; }
done
exec bwrap --unshare-all --die-with-parent --ro-bind / / --proc /proc --dev /dev true`}
}
