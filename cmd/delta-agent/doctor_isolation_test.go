package main

import (
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/i18n"
)

// rendered is each finding in English.
func rendered(findings []*i18n.Msg) []string {
	out := make([]string, len(findings))
	for i, f := range findings {
		out[i] = i18n.Render(f)
	}
	return out
}

func TestIsolationFindings(t *testing.T) {
	targets := []isolationTarget{
		{"w", "/run/docker.sock", msgRiskDockerSocket, true},
		{"w", "/run/WSL/1_interop", msgRiskWSLInterop, true},
		{"w", "/run/WSL/2_interop", msgRiskWSLInterop, true},
		{"l", "/data", msgRiskDataDir, false},
		{"r", "/data/secrets.key", msgRiskSecretsKey, false},
	}
	out := "w:/run/WSL/1_interop\nw:/run/WSL/2_interop\nl:/data\ng:agent\ng:docker\ns:sudo\ng:docker\n"
	root, exp := isolationFindings(out, targets)
	got := strings.Join(rendered(root), "|")
	if want := "can reach WSL interop (wsl.exe -u root): /run/WSL/1_interop and 1 more|" +
		"member of group docker (mounts / into a container)|sudo works without a password"; got != want {
		t.Errorf("root risks = %q, want %q", got, want)
	}
	if got := rendered(exp); len(got) != 1 || got[0] != "can list the server's data directory: /data" {
		t.Errorf("exposures = %q", got)
	}
	if root, exp := isolationFindings("g:platform-agent\n", targets); len(root)+len(exp) != 0 {
		t.Errorf("clean probe reported %q %q", rendered(root), rendered(exp))
	}
}

// The host's isolation check lists the ways to become root under its
// summary, one per line, and what the agent user reaches in one sentence.
func TestIsolationChecks(t *testing.T) {
	was := hostOS
	t.Cleanup(func() { hostOS = was })
	hostOS = "linux"
	targets := []isolationTarget{
		{"w", "/run/docker.sock", msgRiskDockerSocket, true},
		{"l", "/data", msgRiskDataDir, false},
		{"r", "/data/secrets.key", msgRiskSecretsKey, false},
	}
	root, exp := isolationFindings("w:/run/docker.sock\ng:wheel\nl:/data\nr:/data/secrets.key\n", targets)
	got := printed(isolationChecks("dev", false, root, nil))
	want := "WARN  agent isolation: dev can become root in 2 ways\n" +
		"      - can use a docker socket: /run/docker.sock\n" +
		"      - member of group wheel (sudo with the account's password)\n" +
		"      An agent that can become root can read the server's memory, the opened secrets key included, " +
		"and everything on this machine. Agents run as you.\n" +
		"      fix: Run agents as a separate account: set up the agent user, set [agent_user] name, " +
		"and restart; or turn on [container] isolation: delta-agent agent-user setup\n"
	if got != want {
		t.Errorf("two ways:\n%s\nwant:\n%s", got, want)
	}
	got = printed(isolationChecks("agent", true, root[:1], exp))
	want = "WARN  agent isolation: agent can become root: can use a docker socket: /run/docker.sock\n" +
		"      An agent that can become root can read the server's memory, the opened secrets key included, " +
		"and everything on this machine.\n" +
		"      fix: Remove the agent user's access listed here; setting it up again covers each one: delta-agent agent-user setup\n" +
		"WARN  agent isolation: agent can list the server's data directory: /data; can read the secrets key: /data/secrets.key\n" +
		"      The agent user can read the server's own state, which holds every task and the sealed secrets.\n" +
		"      fix: Set up the agent user, then restart the server: delta-agent agent-user setup\n"
	if got != want {
		t.Errorf("agent user:\n%s\nwant:\n%s", got, want)
	}
	hostOS = "darwin"
	if got := isolationChecks("dev", false, root, nil)[0].Fix.Command; got != "delta-agent config set container.enabled=true" {
		t.Errorf("macOS fix = %q, want containers: the agent user needs Linux", got)
	}
	if got := printed(isolationChecks("dev", false, nil, nil)); got != "OK    agent isolation: dev cannot become root or read the server's state\n" {
		t.Errorf("clean = %q", got)
	}
}

// Under a rootless Docker the agent is the container's root, which is the
// operator on the host: its group root is no risk there, while every other
// finding stays. Any other engine keeps group root as a risk.
func TestContainerRootRisks(t *testing.T) {
	targets := []isolationTarget{{"w", "/run/docker.sock", msgRiskEngineSocket, true}}
	out := "g:root\ng:docker\nw:/run/docker.sock\n"
	for _, tc := range []struct {
		rt        container.Runtime
		groupRoot bool
	}{
		{container.Runtime{Name: container.Docker, Rootless: true}, false},
		{container.Runtime{Name: container.Docker}, true},
		{container.Runtime{Name: container.Podman, Rootless: true}, true},
	} {
		root, _ := isolationFindings(out, targets)
		got := strings.Join(rendered(containerRootRisks(tc.rt, root)), "|")
		if strings.Contains(got, "member of group root ") != tc.groupRoot {
			t.Errorf("%s rootless=%v: risks %q, want group root kept %v", tc.rt.Name, tc.rt.Rootless, got, tc.groupRoot)
		}
		for _, want := range []string{"member of group docker", "can use a container engine's socket"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s rootless=%v: risks %q lost %q", tc.rt.Name, tc.rt.Rootless, got, want)
			}
		}
	}
	got := printed(containerIsolationChecks(containerRootRisks(container.Runtime{Name: container.Docker, Rootless: true},
		func() []*i18n.Msg { r, _ := isolationFindings(out, targets); return r }()), nil))
	want := "WARN  container isolation (inside the container): member of group docker (mounts / into a container)\n" +
		"WARN  container isolation (inside the container): can use a container engine's socket: /run/docker.sock\n"
	if got != want {
		t.Errorf("container isolation:\n%s\nwant:\n%s", got, want)
	}
}
