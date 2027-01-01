package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// The container network check. full, allowlist and host are the
// [container] network setting's values; [container] allow, [server] token
// and token_sha256 are settings: the messages keep them.
var (
	msgNetworkTitle = i18n.Define("server.health.container.network.title", "Container network",
		"Settings › Health: the title of the check of what task containers' network reaches.")
	msgNetworkHost = i18n.Define("server.health.container.network.host",
		"container network host: agents share this machine's network, its local services and Delta Agent's API included",
		"Settings › Health: a check's finding, in lower case like the other findings. host is the network setting's value: keep it.")
	msgNetworkAllowlist = i18n.Define("server.health.container.network.allowlist",
		"container network allowlist: agents have no network of their own; Delta Agent's proxy lets them reach "+
			"only their model API ({models}) and [container] allow ({allow, select, none {none} other {{allow}}}), "+
			"and Delta Agent's API with their run token",
		"Settings › Health: a check's finding. allowlist is the network setting's value and [container] allow a setting: keep them. {models} and {allow} list host names; {allow} is none when the setting lists none.")
	msgNetworkFullVM = i18n.Define("server.health.container.network.fullVM",
		"container network full: agents reach the internet and, since {engine} runs them in a VM that forwards {host} "+
			"to this machine's loopback, the services listening there; Delta Agent's API through their run's gateway, with their run token",
		"Settings › Health: a check's finding. full is the network setting's value: keep it. {engine} is docker or podman; {host} is a host name such as host.docker.internal. A run's gateway is how its container reaches Delta Agent's API.")
	msgNetworkFull = i18n.Define("server.health.container.network.full",
		"container network full: agents reach the internet, not this machine's loopback services; "+
			"Delta Agent's API through their run's gateway, with their run token",
		"Settings › Health: a check's finding. full is the network setting's value: keep it. A run's gateway is how its container reaches Delta Agent's API.")
	msgNetworkOpenListener = i18n.Define("server.health.container.network.openListener",
		"container network full: a container reaches Delta Agent's own listener {addr} ({how}), which takes no token, "+
			"so every container start is refused; set [server] token (or token_sha256), or use network = \"allowlist\"",
		"Settings › Health: a check's finding. {addr} is an address such as 0.0.0.0:8789; {how} says how a container reaches it, worded by its own message. The settings stay as they are.")
	msgNetworkListenerToken = i18n.Define("server.health.container.network.listenerToken",
		"container network full: a container reaches Delta Agent's own listener {addr} ({how}); it takes the token, which agents do not have",
		"Settings › Health: a check's finding. {addr} is an address such as 0.0.0.0:8789; {how} says how a container reaches it, worded by its own message.")
	msgNetworkAllowUnused = i18n.Define("server.health.container.network.allowUnused",
		"container allow lists {count, plural, other {# host(s)}}, used only with network = \"allowlist\"",
		"Settings › Health: a check's finding. container allow is the [container] allow setting; network = \"allowlist\" is a setting: keep both.")
)

// containerNetworkChecks say what the configured network reaches on rt, and
// warn when a full-network container would reach Delta Agent's own listener
// without a token, which makes every container start refuse.
func containerNetworkChecks(cfg config.Config, rt container.Runtime) []health.Check {
	cc := cfg.Container
	var out []health.Check
	add := func(id string, status health.Status, m i18n.Message, args i18n.Args) {
		out = append(out, containerCheck(id, status, msgNetworkTitle, m, args))
	}
	switch cc.Network {
	case config.ContainerNetworkHost:
		add("network", health.Info, msgNetworkHost, nil)
	case config.ContainerNetworkAllowlist:
		var model []string
		for _, kind := range cfg.AgentKinds() {
			for _, h := range egress.AgentHosts(kind) {
				if !containsStr(model, h) {
					model = append(model, h)
				}
			}
		}
		allow := "none"
		if len(cc.Allow) > 0 {
			allow = strings.Join(cc.Allow, ", ")
		}
		add("network", health.Info, msgNetworkAllowlist, i18n.Args{"models": strings.Join(model, ", "), "allow": allow})
	default:
		if rt.InVM() {
			add("network", health.Info, msgNetworkFullVM, i18n.Args{"engine": rt.Name, "host": container.RelayHost(rt)})
		} else {
			add("network", health.Info, msgNetworkFull, nil)
		}
		if how, reached := container.ListenerReach(rt, cfg.Server.Addr); reached {
			args := i18n.Args{"addr": cfg.Server.Addr, "how": how}
			if cfg.Server.Token == "" && cfg.Server.TokenSHA256 == "" {
				add("network.listener", health.Warn, msgNetworkOpenListener, args)
			} else {
				add("network.listener", health.Info, msgNetworkListenerToken, args)
			}
		}
	}
	if len(cc.Allow) > 0 && cc.Network != config.ContainerNetworkAllowlist {
		add("network.allow", health.Info, msgNetworkAllowUnused, i18n.Args{"count": len(cc.Allow)})
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// gatewayProbeScript reports, one key=value line each, what a container
// sees through its gateway: the API without and with a run token, and on
// the allowlist network a CONNECT to an allowed host, to a host not on the
// list and to this machine's loopback, a direct connection and a name
// lookup. It needs only sh and socat, which the relay needs anyway.
const gatewayProbeScript = `
req() {
  printf '%s %s HTTP/1.1\r\nHost: %s\r\n%bConnection: close\r\n\r\n' "$1" "$2" "$3" "$4" |
    socat -t2 -T15 - TCP:127.0.0.1:` + "PORT" + ` 2>/dev/null | head -n 1 | tr -d '\r'
}
i=0
while [ $i -lt 50 ]; do
  health=$(req GET /api/health 127.0.0.1 '')
  case "$health" in HTTP/*) break;; esac
  sleep 0.1 2>/dev/null || sleep 1; i=$((i+1))
done
echo "health=$health"
echo "api_token=$(req GET /api/doctor 127.0.0.1 "Authorization: Bearer $DELTA_AGENT_TOKEN\r\n")"
echo "api_none=$(req GET /api/doctor 127.0.0.1 '')"
if [ -n "$PROBE_ALLOWED" ]; then echo "allowed=$(req CONNECT "$PROBE_ALLOWED" "$PROBE_ALLOWED" '')"; fi
if [ -n "$PROBE_BLOCKED" ]; then
  echo "blocked=$(req CONNECT "$PROBE_BLOCKED" "$PROBE_BLOCKED" '')"
  echo "loopback=$(req CONNECT 127.0.0.1:8789 127.0.0.1:8789 '')"
  if socat -u /dev/null TCP:1.1.1.1:443,connect-timeout=3 >/dev/null 2>&1; then echo direct=open; else echo direct=closed; fi
  if getent hosts example.com >/dev/null 2>&1; then echo dns=resolves; else echo dns=fails; fi
fi
`

// The run gateway probe, inside a container. {error} is a raw error, in
// English; an answer is the first line of an HTTP response, quoted.
var (
	msgGatewayTitle = i18n.Define("server.health.container.gateway.title", "Container gateway",
		"Settings › Health: the title of the check that a task container reaches Delta Agent's API through its run's gateway.")
	msgAllowlistTitle = i18n.Define("server.health.container.allowlist.title", "Container allowlist",
		"Settings › Health: the title of the check that on the allowlist network a task container reaches only the hosts allowed.")
	msgGatewayError = i18n.Define("server.health.container.gateway.error", "container gateway: {error}",
		"Settings › Health: a check's finding when the check itself failed.")
	msgGatewayRelayFailed = i18n.Define("server.health.container.gateway.relayFailed",
		"container gateway: start the relay container: {error} (an agent there would have no Delta Agent API, and allowlist tasks fail at start)",
		"Settings › Health: a check's finding. The relay container forwards a run's gateway into its container; allowlist is a network setting's value.")
	msgGatewayProbeFailed = i18n.Define("server.health.container.gateway.probeFailed",
		"container gateway: the probe container failed: {error}",
		"Settings › Health: a check's finding.")
	msgGatewayViaVM = i18n.Define("server.health.container.gateway.viaVM",
		"relay: {engine} runs containers in a VM, so a relay container serves the gateway's socket in a volume "+
			"and forwards it through {host} to {addr} on this machine",
		"Settings › Health: how a run's gateway reaches its container. {engine} is docker or podman; {host} a host name such as host.docker.internal; {addr} an address.")
	msgGatewayViaForced = i18n.Define("server.health.container.gateway.viaForced",
		"relay, forced by {env}: a relay container on this machine's network serves the gateway's socket "+
			"in a volume and forwards it to {addr}",
		"Settings › Health: how a run's gateway reaches its container. {env} is an environment variable's name; {addr} an address.")
	msgGatewayBroken = i18n.Define("server.health.container.gateway.broken",
		"container gateway: from inside a container the relay to Delta Agent's gateway does not work "+
			"({answer, select, none {no answer through the relay} other {answered {answer}}}; it needs socat in the image and "+
			"{via, select, none {a Unix socket mounted from this machine} other {a relay container that reaches this machine's loopback; {via}}}): "+
			"{allowlist, select, yes {an agent there could reach nothing, its model API included, and allowlist tasks fail at start} "+
			"other {an agent there would have no Delta Agent API}}",
		"Settings › Health: a check's finding. {answer} is the first line of the gateway's HTTP answer, or none; {via} says how the gateway reaches the container, worded by its own message, or none. socat is a program; allowlist is a network setting's value.")
	msgGatewayOK = i18n.Define("server.health.container.gateway.ok",
		"container gateway: from inside a container an agent reaches Delta Agent's API at {url} with its run token "+
			"(Authorization passes through the relay intact{via, select, none {} other {; {via}}})",
		"Settings › Health: a check's finding. {url} is a URL; Authorization is an HTTP header: keep it. {via} says how the gateway reaches the container, worded by its own message, or none.")
	msgGatewayAPIWrong = i18n.Define("server.health.container.gateway.apiWrong",
		"container gateway: the API answered {withToken} with a run token and {withoutToken} without one; want 200 and 401",
		"Settings › Health: a check's finding. {withToken} and {withoutToken} are HTTP answers, quoted; 200 and 401 are HTTP status codes.")
	msgAllowlistBlocked = i18n.Define("server.health.container.allowlist.blocked",
		"container allowlist: {host} through the proxy answered {answer}, want 403",
		"Settings › Health: a check's finding: a host the allowlist does not allow was reached. {host} is host:port; {answer} an HTTP answer, quoted.")
	msgAllowlistLoopback = i18n.Define("server.health.container.allowlist.loopback",
		"container allowlist: this machine's loopback through the proxy answered {answer}, want 403",
		"Settings › Health: a check's finding. {answer} is an HTTP answer, quoted.")
	msgAllowlistDirect = i18n.Define("server.health.container.allowlist.direct",
		"container allowlist: a direct connection to 1.1.1.1:443 succeeded",
		"Settings › Health: a check's finding: a container on the allowlist network connected without the proxy.")
	msgAllowlistDNS = i18n.Define("server.health.container.allowlist.dns",
		"container allowlist: example.com resolves inside the container",
		"Settings › Health: a check's finding: a container on the allowlist network can look names up.")
	msgAllowlistOK = i18n.Define("server.health.container.allowlist.ok",
		"container allowlist: {blocked, select, none {(no host to test)} other {{blocked}}} is refused (403), as is this machine's loopback; "+
			"a direct connection and DNS fail inside the container",
		"Settings › Health: a check's finding. {blocked} is host:port, or none when no host was left to test.")
	msgAllowlistReached = i18n.Define("server.health.container.allowlist.reached",
		"container allowlist: {host} is reached through Delta Agent's proxy",
		"Settings › Health: a check's finding. {host} is host:port.")
	msgAllowlistUnreached = i18n.Define("server.health.container.allowlist.unreached",
		"container allowlist: {host} through the proxy answered {answer}, want 200 (is this machine online?)",
		"Settings › Health: a check's finding. {host} is host:port; {answer} an HTTP answer, quoted.")
)

// checkContainerGateway starts a gateway like a run's in this process, with
// a stand-in for Delta Agent's API, and runs the probe in a container started
// as a task's on the configured network. It proves the relay and the socket
// work there (a task on the full network reaches the API with its run token)
// and, on the allowlist network, that the proxy reaches an allowed host and
// refuses every other way out. On an engine in a VM the gateway listens on
// this machine's loopback and a relay container serves its socket in a
// volume, as for a run (container.TransportRelay).
func checkContainerGateway(cfg config.Config, rt container.Runtime, rep health.Reporter) {
	cc := cfg.Container
	allowlist := cc.Network == config.ContainerNetworkAllowlist
	if !allowlist && cc.Network != config.ContainerNetworkFull {
		return
	}
	fail := func(m i18n.Message, err error) { rep.Check(probeFailed("gateway", msgGatewayTitle, m, err)) }
	dir, err := os.MkdirTemp("", "platform-gw-")
	if err != nil {
		fail(msgGatewayError, err)
		return
	}
	defer os.RemoveAll(dir)
	token := doctorRunToken()
	api := http.NewServeMux()
	api.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	api.HandleFunc("GET /api/doctor", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	gw := &egress.Gateway{API: api, Port: container.GatewayPort}
	var allowed, blocked string
	if allowlist {
		var rules []egress.Rule
		for _, kind := range cfg.AgentKinds() {
			rules = append(rules, egress.AgentRules(kind)...)
		}
		extra, _ := egress.ParseRules(cc.Allow)
		rules = append(rules, extra...)
		gw.Policy = egress.NewPolicy(rules...)
		for _, r := range rules {
			if !r.Wildcard {
				port := r.Port
				if port == 0 {
					port = 443
				}
				allowed = r.Host + ":" + strconv.Itoa(port)
				break
			}
		}
		for _, h := range []string{"example.com", "example.org", "example.net"} {
			if !gw.Policy.Allows(h, 443) {
				blocked = h + ":443"
				break
			}
		}
	}
	image, _ := containerImage(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	mount := container.Mount{Source: dir, Target: container.GatewayMount, ReadOnly: true}
	var via *i18n.Msg
	var srv *egress.Server
	if container.Transport(rt) == container.TransportRelay {
		srv, err = egress.ListenTCP("127.0.0.1:0", gw)
		if err != nil {
			fail(msgGatewayError, err)
			return
		}
		defer srv.Close()
		name, err := startDoctorRelay(ctx, cfg, rt, image, srv.Port())
		if name != "" {
			defer removeDoctorRelay(rt, name)
		}
		if err != nil {
			fail(msgGatewayRelayFailed, err)
			return
		}
		mount = container.Mount{Volume: name, Target: container.GatewayMount, ReadOnly: true}
		via = gatewayVia(rt, srv.Addr())
	} else {
		srv, err = egress.Listen(filepath.Join(dir, container.GatewaySocket), gw)
		if err != nil {
			fail(msgGatewayError, err)
			return
		}
		defer srv.Close()
	}

	spec, err := homeContainerSpec(cfg, rt, sharedCLIHome(cfg))
	if err != nil {
		fail(msgGatewayError, err)
		return
	}
	spec.Mounts = append(spec.Mounts, mount)
	spec.Env = []string{"DELTA_AGENT_TOKEN=" + token, "PROBE_ALLOWED=" + allowed, "PROBE_BLOCKED=" + blocked}
	if allowlist {
		spec.Network = container.NetworkNone
		spec.Env = append(spec.Env, container.ProxyEnv()...)
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		fail(msgGatewayError, err)
		return
	}
	script := strings.ReplaceAll(gatewayProbeScript, "PORT", strconv.Itoa(container.GatewayPort))
	argv := append(append(opts, image), container.RelayArgv("/bin/sh", "-c", script)...)
	cmd := exec.CommandContext(ctx, rt.Binary, argv...)
	out, err := cmd.Output()
	if err != nil {
		fail(msgGatewayProbeFailed, err)
		return
	}
	got := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			got[k] = strings.TrimSpace(v)
		}
	}
	for _, c := range gatewayFindings(got, allowlist, allowed, blocked, via) {
		rep.Check(c)
	}
}

// gatewayVia says how a relay container brings the gateway listening at
// addr into a container of rt: through the engine's VM, or because
// container.TransportEnv forced the relay.
func gatewayVia(rt container.Runtime, addr string) *i18n.Msg {
	if rt.InVM() {
		return msgGatewayViaVM.Msg(i18n.Args{"engine": rt.Name, "host": container.RelayHost(rt), "addr": addr})
	}
	return msgGatewayViaForced.Msg(i18n.Args{"env": container.TransportEnv, "addr": addr})
}

// startDoctorRelay starts a relay container like a run's, forwarding to
// port, in a volume of the same name. It returns the name once there is
// something to remove.
func startDoctorRelay(ctx context.Context, cfg config.Config, rt container.Runtime, image string, port int) (string, error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "platform-gw-doctor-" + hex.EncodeToString(b)
	labels := map[string]string{"dev.platform.instance.cli": container.Instance(cfg.Storage.DataDir)}
	if err := container.EnsureVolume(ctx, rt, name, labels); err != nil {
		return "", err
	}
	args, err := container.RelayArgs(rt, name, name, image, port, labels)
	if err != nil {
		return name, err
	}
	if out, err := exec.CommandContext(ctx, rt.Binary, args...).CombinedOutput(); err != nil {
		return name, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return name, nil
}

// removeDoctorRelay removes the relay container name and its volume.
func removeDoctorRelay(rt container.Runtime, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = container.Remove(ctx, rt, name)
	_ = container.RemoveVolume(ctx, rt, name)
}

// gatewayFindings turns the probe's answers into doctor's checks. via, when
// set, says how the gateway's socket reaches the container (the relay).
func gatewayFindings(got map[string]string, allowlist bool, allowed, blocked string, via *i18n.Msg) []health.Check {
	status := func(key string) string {
		// "HTTP/1.1 403 Forbidden" -> "403"
		f := strings.Fields(got[key])
		if len(f) >= 2 {
			return f[1]
		}
		return ""
	}
	viaArg := any("none")
	if via != nil {
		viaArg = via
	}
	gateway := func(status health.Status, m i18n.Message, args i18n.Args) health.Check {
		return containerCheck("gateway", status, msgGatewayTitle, m, args)
	}
	allowlistCheck := func(status health.Status, m i18n.Message, args i18n.Args) health.Check {
		return containerCheck("allowlist", status, msgAllowlistTitle, m, args)
	}
	if status("health") != "200" {
		answer := "none"
		if got["health"] != "" {
			answer = got["health"]
		}
		return []health.Check{gateway(health.Warn, msgGatewayBroken,
			i18n.Args{"answer": answer, "via": viaArg, "allowlist": yesNo(allowlist)})}
	}
	var out []health.Check
	if status("api_token") == "200" && status("api_none") == "401" {
		out = append(out, gateway(health.OK, msgGatewayOK, i18n.Args{"url": container.GatewayURL(), "via": viaArg}))
	} else {
		out = append(out, gateway(health.Warn, msgGatewayAPIWrong,
			i18n.Args{"withToken": strconv.Quote(got["api_token"]), "withoutToken": strconv.Quote(got["api_none"])}))
	}
	if !allowlist {
		return out
	}
	var bad []health.Check
	if blocked != "" && status("blocked") != "403" {
		bad = append(bad, allowlistCheck(health.Warn, msgAllowlistBlocked, i18n.Args{"host": blocked, "answer": strconv.Quote(got["blocked"])}))
	}
	if status("loopback") != "403" {
		bad = append(bad, allowlistCheck(health.Warn, msgAllowlistLoopback, i18n.Args{"answer": strconv.Quote(got["loopback"])}))
	}
	if got["direct"] != "closed" {
		bad = append(bad, allowlistCheck(health.Warn, msgAllowlistDirect, nil))
	}
	if got["dns"] != "fails" {
		bad = append(bad, allowlistCheck(health.Warn, msgAllowlistDNS, nil))
	}
	if len(bad) > 0 {
		out = append(out, bad...)
	} else {
		if blocked == "" {
			blocked = "none"
		}
		out = append(out, allowlistCheck(health.OK, msgAllowlistOK, i18n.Args{"blocked": blocked}))
	}
	switch {
	case allowed == "":
	case status("allowed") == "200":
		out = append(out, allowlistCheck(health.OK, msgAllowlistReached, i18n.Args{"host": allowed}))
	default:
		out = append(out, allowlistCheck(health.Warn, msgAllowlistUnreached, i18n.Args{"host": allowed, "answer": strconv.Quote(got["allowed"])}))
	}
	return out
}

// doctorRunToken is a stand-in run token for the probe's API.
func doctorRunToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "plt_run_doctor" + hex.EncodeToString(b)
}
