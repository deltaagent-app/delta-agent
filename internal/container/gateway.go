package container

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"

	"os/exec"
	"sort"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// A container reaches its gateway (internal/egress) through a Unix socket in
// a folder mounted at GatewayMount. A relay started before the container's
// command (RelayArgv) listens on the container's own loopback at a port and
// forwards every connection to the socket, so DELTA_AGENT_URL and the proxy
// variables are plain http:// URLs every client takes. The relay is socat,
// which Delta Agent's image carries (Claude Code's sandbox needs it too).
//
// How the socket gets there is the gateway's transport (Transport):
//
//   - TransportSocket, on an engine that runs containers on this machine's
//     kernel: the server listens on the socket itself, in a folder of its
//     own that is bind-mounted. The folder, not the socket, is mounted: a
//     server that restarts listens again at the same path, which a socket
//     mounted on its own would hide behind the old, dead inode.
//   - TransportRelay, on an engine that runs them in a VM (Docker Desktop,
//     a Podman machine), which a Unix socket mounted from this machine does
//     not cross: the server listens on a TCP port on this machine's
//     loopback, and a relay container in the engine (RelayArgs) serves the
//     socket in a named volume, forwarding each connection to that port
//     through the engine's name for this machine (host.docker.internal,
//     host.containers.internal). The task's container mounts the volume
//     instead of a folder and is otherwise the same: on the allowlist
//     network it still has no network, and the relay container, which
//     runs only Delta Agent's socat, is what reaches this machine.

const (
	// GatewayMount is where a container sees its gateway folder.
	GatewayMount = "/run/platform"
	// GatewaySocket is the socket's name in that folder.
	GatewaySocket = "gw.sock"
	// GatewayPort is the relay's port on the container's loopback. It is not
	// Delta Agent's own port, so an agent developing a server that listens on
	// 8789 inside its container does not collide with it.
	GatewayPort = 28789
)

// GatewayURL is the gateway as the container reaches it.
func GatewayURL() string { return "http://127.0.0.1:" + strconv.Itoa(GatewayPort) }

// relayScript starts socat in the background, re-parented to the container's
// init, waits up to five seconds for it to listen, and execs the command in
// "$0" "$@". Without socat in the image it execs the command at once: on the
// full network the agent then has no API, which `delta-agent doctor` and the
// start's probe report; the allowlist network refuses to start instead.
func relayScript() string {
	port := strconv.Itoa(GatewayPort)
	sock := GatewayMount + "/" + GatewaySocket
	return "if command -v socat >/dev/null 2>&1; then " +
		"(socat TCP-LISTEN:" + port + ",bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:" + sock + " >/dev/null 2>&1 &); " +
		"platform_i=0; " +
		"while [ $platform_i -lt 50 ] && ! socat -u /dev/null TCP:127.0.0.1:" + port + " >/dev/null 2>&1; do " +
		"sleep 0.1 2>/dev/null || sleep 1; platform_i=$((platform_i+1)); done; " +
		"unset platform_i; " +
		"fi; " +
		`exec "$0" "$@"`
}

// RelayArgv is argv run after the gateway relay has started, as a container
// command: /bin/sh -c '<relay>; exec "$0" "$@"' argv...
func RelayArgv(argv ...string) []string {
	return append([]string{"/bin/sh", "-c", relayScript()}, argv...)
}

// ProxyEnv are the variables that send a container's HTTP clients through
// its gateway on the allowlist network, in both spellings the tools read,
// with the gateway itself (DELTA_AGENT_URL) reached directly. Node's own fetch
// takes the proxy only with NODE_USE_ENV_PROXY, and Claude Code stops its
// telemetry, error reports and update checks, which the allowlist refuses.
func ProxyEnv() []string {
	url := GatewayURL()
	noProxy := "127.0.0.1,localhost,::1"
	var env []string
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		env = append(env, name+"="+url, strings.ToLower(name)+"="+url)
	}
	return append(env,
		"NO_PROXY="+noProxy, "no_proxy="+noProxy,
		"NODE_USE_ENV_PROXY=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	)
}

// GatewayProbe is the command that proves, inside a container like a task's,
// that the relay can run and the gateway answers: socat is on PATH, and an
// HTTP request on the mounted socket gets an HTTP answer, which on the relay
// transport also proves the relay container reaches this machine. It tries
// for about five seconds, while a relay container that has just started
// creates its socket.
func GatewayProbe() []string {
	sock := GatewayMount + "/" + GatewaySocket
	return []string{"/bin/sh", "-c",
		"command -v socat >/dev/null 2>&1 || { echo 'socat is not in the image' >&2; exit 3; }; " +
			"platform_i=0; " +
			"while [ $platform_i -lt 50 ]; do " +
			"platform_r=$(printf 'GET /api/health HTTP/1.0\\r\\nHost: 127.0.0.1:" + strconv.Itoa(GatewayPort) + "\\r\\n\\r\\n' | " +
			"socat -t5 -T10 - UNIX-CONNECT:" + sock + " 2>/dev/null | head -n 1); " +
			"case \"$platform_r\" in HTTP/*) exit 0;; esac; " +
			"sleep 0.1 2>/dev/null || sleep 1; platform_i=$((platform_i+1)); done; " +
			"echo 'the gateway socket " + sock + " does not answer' >&2; exit 4",
	}
}

// Gateway transports (Transport).
const (
	TransportSocket = "socket"
	TransportRelay  = "relay"
)

// TransportEnv forces a gateway transport: "socket" or "relay". It is a
// seam for trying the relay on a Linux engine, where it otherwise never
// runs; the relay container then shares this machine's network.
const TransportEnv = "DELTA_AGENT_CONTAINER_GATEWAY"

// Transport is how r's containers reach their gateway.
func Transport(r Runtime) string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(TransportEnv))) {
	case TransportSocket:
		return TransportSocket
	case TransportRelay:
		return TransportRelay
	}
	if r.InVM() {
		return TransportRelay
	}
	return TransportSocket
}

// RelayHost is the name r's relay container dials to reach this machine's
// loopback: host.docker.internal or host.containers.internal in a VM, which
// the engine forwards to this machine's 127.0.0.1, else 127.0.0.1 itself on
// this machine's network. A Podman machine's gvproxy (gvisor-tap-vsock)
// resolves host.containers.internal to its host address and NATs that
// address to 127.0.0.1 by default; Docker Desktop's backend makes the
// connection from this machine itself. Should an engine not do this, the
// relay's probe fails and the start says so.
func RelayHost(r Runtime) string {
	_, host := relayTarget(r)
	return host
}

func relayTarget(r Runtime) (network, host string) {
	switch {
	case !r.InVM():
		return NetworkHost, "127.0.0.1"
	case r.Name == Podman:
		return "", "host.containers.internal"
	default:
		return "", "host.docker.internal"
	}
}

// RelayLabelPort is the label that records the port a relay container
// forwards to.
const RelayLabelPort = "dev.platform.gateway.port"

// RelayArgs is the engine's argv (after its binary) that starts the relay
// container name in the background: it serves GatewaySocket in volume,
// which it mounts at GatewayMount, and forwards each connection to port on
// this machine's loopback (RelayHost). It runs image's socat as the
// container's root without capabilities; the socket is open to every uid
// (mode 666), since the task's container runs as the operator's and only
// the containers that mount the volume see it.
func RelayArgs(r Runtime, name, volume, image string, port int, labels map[string]string) ([]string, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("relay port %d is out of range", port)
	}
	network, host := relayTarget(r)
	all := map[string]string{RelayLabelPort: strconv.Itoa(port)}
	for k, v := range labels {
		all[k] = v
	}
	opts, err := RunOptions(r, Spec{
		Name:    name,
		Labels:  all,
		Detach:  true,
		Root:    true,
		Network: network,
		Mounts:  []Mount{{Volume: volume, Target: GatewayMount}},
	})
	if err != nil {
		return nil, err
	}
	return append(append(opts, image),
		"socat",
		"UNIX-LISTEN:"+GatewayMount+"/"+GatewaySocket+",fork,unlink-early,mode=666",
		"TCP:"+net.JoinHostPort(host, strconv.Itoa(port))+",connect-timeout=10",
	), nil
}

// RelayPort is the port the running relay container name forwards to; 0
// when there is no such container or it is not running.
func RelayPort(ctx context.Context, r Runtime, name string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, r.Binary, "container", "inspect", "--format",
		`{{.State.Running}}|{{index .Config.Labels "`+RelayLabelPort+`"}}`, name)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return 0, nil
		}
		return 0, err
	}
	running, port, _ := strings.Cut(strings.TrimSpace(string(out)), "|")
	if running != "true" {
		return 0, nil
	}
	n, _ := strconv.Atoi(strings.TrimSpace(port))
	return n, nil
}

// EnsureVolume creates the named volume with labels unless it exists.
func EnsureVolume(ctx context.Context, r Runtime, name string, labels map[string]string) error {
	if !VolumeNameOK(name) {
		return fmt.Errorf("container volume name %q is not a plain name", name)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if _, err := output(ctx, r.Binary, "volume", "inspect", "--format", "{{.Name}}", name); err == nil {
		return nil
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := []string{"volume", "create"}
	for _, k := range keys {
		args = append(args, "--label", k+"="+labels[k])
	}
	if _, err := output(ctx, r.Binary, append(args, name)...); err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

// Volumes lists the volumes that carry label (k=v).
func Volumes(ctx context.Context, r Runtime, label string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, r.Binary, "volume", "ls", "--filter", "label="+label, "--format", "{{.Name}}")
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

// RemoveVolume removes the named volume. It fails while a container uses
// it; that container is never removed for it.
func RemoveVolume(ctx context.Context, r Runtime, name string) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, err := output(ctx, r.Binary, "volume", "rm", name)
	return err
}

// How a container reaches a listener on this machine, for ListenerReach.
var (
	msgReachVM = i18n.Define("server.health.container.network.reach.vm",
		"the engine runs containers in a VM that forwards {host} to this machine's loopback",
		"Settings › Health: how a task container reaches Delta Agent's own listener. {host} is a host name such as host.docker.internal; the loopback is this machine's 127.0.0.1.")
	msgReachBeyond = i18n.Define("server.health.container.network.reach.beyondLoopback",
		"it listens beyond the loopback, which containers reach through the engine's gateway address",
		"Settings › Health: how a task container reaches Delta Agent's own listener. it is the listener; the loopback is this machine's 127.0.0.1; the engine is Docker or Podman.")
)

// ListenerReach reports whether a container on r's default network reaches
// a server on this machine that listens on addr (host:port), and how, as a
// message (i18n.Render words it in English): an engine in a VM forwards its
// name for this machine to the loopback, and a listener on any address
// beyond the loopback (a wildcard included) is reached through the engine's
// gateway on this machine.
func ListenerReach(r Runtime, addr string) (how *i18n.Msg, reached bool) {
	if r.InVM() {
		return msgReachVM.Msg(i18n.Args{"host": RelayHost(r)}), true
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return nil, false
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil, false
	}
	return msgReachBeyond.Msg(nil), true
}
