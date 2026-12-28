package main

import (
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
)

// printed is what doctor prints for checks.
func printed(checks []health.Check) string {
	var b strings.Builder
	for _, c := range checks {
		b.WriteString(health.Format(c))
	}
	return b.String()
}

// The gateway probe's answers become one OK line per proven fact and a
// WARN for each way out that stayed open.
func TestGatewayFindings(t *testing.T) {
	good := map[string]string{
		"health": "HTTP/1.1 200 OK", "api_token": "HTTP/1.1 200 OK", "api_none": "HTTP/1.1 401 Unauthorized",
		"allowed": "HTTP/1.1 200 Connection Established", "blocked": "HTTP/1.1 403 Forbidden",
		"loopback": "HTTP/1.1 403 Forbidden", "direct": "closed", "dns": "fails",
	}
	got := printed(gatewayFindings(good, true, "api.anthropic.com:443", "example.com:443", nil))
	want := "OK    container gateway: from inside a container an agent reaches Delta Agent's API at http://127.0.0.1:28789 " +
		"with its run token (Authorization passes through the relay intact)\n" +
		"OK    container allowlist: example.com:443 is refused (403), as is this machine's loopback; " +
		"a direct connection and DNS fail inside the container\n" +
		"OK    container allowlist: api.anthropic.com:443 is reached through Delta Agent's proxy\n"
	if got != want {
		t.Errorf("all good:\n%s\nwant:\n%s", got, want)
	}
	if checks := gatewayFindings(good, false, "", "", nil); len(checks) != 1 || checks[0].Status != health.OK ||
		checks[0].ID != "container.gateway" {
		t.Errorf("full network = %+v", checks)
	}
	if got := printed(gatewayFindings(good, true, "", "", nil)); !strings.Contains(got, "allowlist: (no host to test) is refused") {
		t.Errorf("no host to test:\n%s", got)
	}

	leaky := map[string]string{}
	for k, v := range good {
		leaky[k] = v
	}
	leaky["blocked"], leaky["direct"], leaky["dns"] = "HTTP/1.1 200 Connection Established", "open", "resolves"
	leaky["allowed"] = "HTTP/1.1 502 Bad Gateway"
	got = printed(gatewayFindings(leaky, true, "api.anthropic.com:443", "example.com:443", nil))
	for _, want := range []string{
		"WARN  container allowlist: example.com:443 through the proxy answered \"HTTP/1.1 200 Connection Established\", want 403\n",
		"WARN  container allowlist: a direct connection to 1.1.1.1:443 succeeded\n",
		"WARN  container allowlist: example.com resolves inside the container\n",
		"WARN  container allowlist: api.anthropic.com:443 through the proxy answered \"HTTP/1.1 502 Bad Gateway\", want 200 (is this machine online?)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("leaky probe lacks %q:\n%s", want, got)
		}
	}

	got = printed(gatewayFindings(map[string]string{}, true, "a:443", "b:443", nil))
	want = "WARN  container gateway: from inside a container the relay to Delta Agent's gateway does not work " +
		"(no answer through the relay; it needs socat in the image and a Unix socket mounted from this machine): " +
		"an agent there could reach nothing, its model API included, and allowlist tasks fail at start\n"
	if got != want {
		t.Errorf("no relay:\n%s\nwant:\n%s", got, want)
	}
	got = printed(gatewayFindings(map[string]string{"health": "HTTP/1.1 200 OK", "api_token": "HTTP/1.1 401 Unauthorized"}, false, "", "", nil))
	want = "WARN  container gateway: the API answered \"HTTP/1.1 401 Unauthorized\" with a run token and \"\" without one; want 200 and 401\n"
	if got != want {
		t.Errorf("token refused:\n%s\nwant:\n%s", got, want)
	}
}

// On the relay transport the OK line and the failure both say how the
// socket gets into the container.
func TestGatewayFindingsRelay(t *testing.T) {
	good := map[string]string{
		"health": "HTTP/1.1 200 OK", "api_token": "HTTP/1.1 200 OK", "api_none": "HTTP/1.1 401 Unauthorized",
	}
	via := gatewayVia(container.Runtime{Name: container.Docker, VM: true}, "127.0.0.1:41234")
	got := printed(gatewayFindings(good, false, "", "", via))
	want := "OK    container gateway: from inside a container an agent reaches Delta Agent's API at http://127.0.0.1:28789 " +
		"with its run token (Authorization passes through the relay intact; relay: docker runs containers in a VM, " +
		"so a relay container serves the gateway's socket in a volume and forwards it through host.docker.internal " +
		"to 127.0.0.1:41234 on this machine)\n"
	if got != want {
		t.Errorf("relay OK:\n%s\nwant:\n%s", got, want)
	}
	// An engine on this machine's kernel, which only Linux has, can be made
	// to use the relay too.
	if (container.Runtime{}).InVM() {
		return
	}
	forced := gatewayVia(container.Runtime{Name: container.Docker}, "127.0.0.1:41234")
	got = printed(gatewayFindings(map[string]string{"health": "HTTP/1.1 502 Bad Gateway"}, false, "", "", forced))
	want = "WARN  container gateway: from inside a container the relay to Delta Agent's gateway does not work " +
		"(answered HTTP/1.1 502 Bad Gateway; it needs socat in the image and a relay container that reaches this machine's loopback; " +
		"relay, forced by " + container.TransportEnv + ": a relay container on this machine's network serves the gateway's socket " +
		"in a volume and forwards it to 127.0.0.1:41234): an agent there would have no Delta Agent API\n"
	if got != want {
		t.Errorf("relay failure:\n%s\nwant:\n%s", got, want)
	}
}

// The full network says what it reaches on the engine, and warns when a
// container would reach Delta Agent's own listener without a token.
func TestContainerNetworkChecks(t *testing.T) {
	vm := container.Runtime{Name: container.Docker, VM: true}
	cfg := config.Defaults()
	cfg.Container.Network = config.ContainerNetworkFull
	cfg.Server.Addr = "127.0.0.1:8789"
	got := printed(containerNetworkChecks(cfg, vm))
	want := "INFO  container network full: agents reach the internet and, since docker runs them in a VM that forwards " +
		"host.docker.internal to this machine's loopback, the services listening there; Delta Agent's API through " +
		"their run's gateway, with their run token\n" +
		"WARN  container network full: a container reaches Delta Agent's own listener 127.0.0.1:8789 (the engine runs " +
		"containers in a VM that forwards host.docker.internal to this machine's loopback), which takes no token, " +
		"so every container start is refused; set [server] token (or token_sha256), or use network = \"allowlist\"\n"
	if got != want {
		t.Errorf("VM engine, no token:\n%s\nwant:\n%s", got, want)
	}
	cfg.Server.Token = "secret"
	if got := printed(containerNetworkChecks(cfg, vm)); strings.Contains(got, "WARN") || !strings.Contains(got, "it takes the token") {
		t.Errorf("VM engine, token:\n%s", got)
	}
	if runtime.GOOS == "linux" {
		cfg.Server.Token = ""
		if got := printed(containerNetworkChecks(cfg, container.Runtime{Name: container.Docker})); strings.Contains(got, "WARN") ||
			strings.Contains(got, "own listener") {
			t.Errorf("local engine, loopback listener:\n%s", got)
		}
	}
	cfg = config.Defaults()
	cfg.Container.Network = config.ContainerNetworkHost
	cfg.Container.Allow = []string{"a.com", "b.com"}
	got = printed(containerNetworkChecks(cfg, vm))
	want = "INFO  container network host: agents share this machine's network, its local services and Delta Agent's API included\n" +
		"INFO  container allow lists 2 host(s), used only with network = \"allowlist\"\n"
	if got != want {
		t.Errorf("host network with allow:\n%s\nwant:\n%s", got, want)
	}
	cfg.Container.Network = config.ContainerNetworkAllowlist
	cfg.Agents.Allowed = []string{"codex"}
	got = printed(containerNetworkChecks(cfg, vm))
	want = "INFO  container network allowlist: agents have no network of their own; Delta Agent's proxy lets them reach only " +
		"their model API (api.openai.com, chatgpt.com, auth.openai.com, opencode.ai) and [container] allow (a.com, b.com), " +
		"and Delta Agent's API with their run token\n"
	if got != want {
		t.Errorf("allowlist:\n%s\nwant:\n%s", got, want)
	}
	cfg.Container.Allow = nil
	if got := printed(containerNetworkChecks(cfg, vm)); !strings.Contains(got, "and [container] allow (none), and") {
		t.Errorf("allowlist without allow:\n%s", got)
	}
}
