//go:build unix

package orchestrator

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// TestLiveSandboxRecipe starts one real container per mode from its recipe,
// through the run's own wrapper with a shell in place of the agent, and looks
// at what it can write and reach. It contacts nothing outside this machine.
// It runs only when CONTAINER_LIVE names the engine; the built-in image must
// be there, or CONTAINER_LIVE_IMAGE name one with git, curl and socat:
//
//	CONTAINER_LIVE=docker go test -v -run TestLiveSandboxRecipe ./internal/orchestrator
func TestLiveSandboxRecipe(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to run real containers")
	}
	const probe = `
can() { if sh -c "$2" >/dev/null 2>&1; then echo "$1 yes"; else echo "$1 no"; fi; }
can workspace 'echo x > written'
can artifacts 'mkdir -p ` + artifacts.WorkDir + ` && echo x > ` + artifacts.WorkDir + `/written'
can temp 'echo x > /tmp/written'
can home 'echo x > "$HOME/written"'
can commit 'git commit --allow-empty -qm probe'
can hooks 'echo x > .git/hooks/post-commit'
can move 'mv .git moved'
echo "net $(ls /sys/class/net | tr '\n' ' ')"
echo "api $(curl -s ` + "$DELTA_AGENT_URL" + `/api/health)"
echo "unlisted $(curl -s -o /dev/null -w '%{http_connect}' https://not-listed.invalid/)"
echo "private $(curl -s -o /dev/null -w '%{http_connect}' https://10.255.255.1/)"
echo "own $(curl -s --noproxy '' "http://127.0.0.1:OPEN/")"
echo "ownname $(curl -s --noproxy '' "http://localhost:OPEN/")"
echo "ownother $(curl -s --noproxy '' -o /dev/null -w '%{http_code}' "http://127.0.0.1:CLOSED/")"
echo "metadata $(curl -s -o /dev/null -w '%{http_connect}' https://169.254.169.254/)"
echo "listed $(curl -s -o /dev/null -w '%{http_connect}' https://listed.invalid/)"
`
	// Two services of this machine stand in for the private network: nothing
	// beyond it is contacted. One is listed, with its port. The container's
	// own loopback is not proxied, so curl is told to ask the gateway.
	service := func(text string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	listed, unlisted := service("reached"), service("leaked")
	port := func(addr string) string { _, p, _ := net.SplitHostPort(addr); return p }
	ports := strings.NewReplacer("OPEN", port(listed), "CLOSED", port(unlisted))
	for _, tc := range []struct {
		mode                       string
		writes, commits            string
		unlistedStops, listedStops bool
	}{
		{model.PermissionReadOnly, "no", "no", true, true},
		{model.PermissionAsk, "yes", "yes", true, false},
		{model.PermissionSandbox, "yes", "yes", true, false},
		{model.PermissionFull, "yes", "yes", false, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dataDir, repo := t.TempDir(), newGitRepo(t)
			base := containerConfig(t, dataDir)
			o, _, _ := newPhase3Test(t, func(c *config.Config) {
				base(c)
				c.Container.Runtime = engine
				c.Container.Image = os.Getenv("CONTAINER_LIVE_IMAGE")
				c.Container.Allow = []string{"listed.invalid"}
			})
			o.SetContainerAPI(func(string) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "served") })
			})
			recipe, err := sandboxRecipe(tc.mode, combineSandbox(o.conf(), model.SandboxSettings{Hosts: []string{listed}}, nil),
				sandboxTask{AgentKind: "claude"})
			if err != nil {
				t.Fatal(err)
			}
			task := model.Task{ID: "tsk_live_" + tc.mode, RepoPath: repo, AgentKind: "claude"}
			run := model.Run{ID: "run_live_" + tc.mode, TaskID: task.ID, AgentKind: "claude", PermissionMode: tc.mode, Sandbox: recipe}
			scope, err := o.prepareRunScope(context.Background(), o.localHost(), task, run)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { o.closeContainerGateways() })
			body, err := os.ReadFile(filepath.Join(scope.Dir, "claude"))
			if err != nil {
				t.Fatal(err)
			}
			script := strings.Replace(string(body), `'claude' "$@"`, `/bin/sh -c "$LIVE_PROBE"`, 1)
			script = strings.Replace(script, " '-t'", "", 1)
			if script == string(body) {
				t.Fatalf("no agent to replace in the wrapper:\n%s", body)
			}
			cmd := exec.Command("/bin/sh", "-c", script)
			cmd.Env = append(os.Environ(), "LIVE_PROBE="+ports.Replace(probe), envPlatformURL+"="+scope.Container.APIURL,
				envPlatformAgentEnv+"="+envPlatformURL, "GIT_AUTHOR_NAME=x")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("container: %v\n%s", err, out)
			}
			t.Logf("%s:\n%s", tc.mode, out)
			got := map[string]string{}
			for _, line := range strings.Split(string(out), "\n") {
				if k, v, ok := strings.Cut(line, " "); ok {
					got[k] = strings.TrimSpace(v)
				}
			}
			for k, want := range map[string]string{
				"workspace": tc.writes, "commit": tc.commits, "artifacts": "yes", "temp": "yes", "home": "yes",
				"hooks": "no", "move": "no", "net": "lo", "api": "served",
			} {
				if got[k] != want {
					t.Errorf("%s = %q, want %q", k, got[k], want)
				}
			}
			// The listed address answers, in Read only not even that; the name
			// that leads to it, the other port and a metadata address do not.
			reached := "reached"
			if tc.mode == model.PermissionReadOnly {
				reached = ""
			}
			if !strings.Contains(got["own"], reached) || reached == "" && strings.Contains(got["own"], "reached") {
				t.Errorf("listed address = %q, want %q", got["own"], reached)
			}
			if strings.Contains(got["ownname"], "reached") {
				t.Errorf("localhost = %q without being listed", got["ownname"])
			}
			for _, k := range []string{"private", "ownother", "metadata"} {
				if got[k] != "403" {
					t.Errorf("%s = %q, want a refusal", k, got[k])
				}
			}
			for k, stops := range map[string]bool{"unlisted": tc.unlistedStops, "listed": tc.listedStops} {
				if got[k] == "" || (got[k] == "403") != stops {
					t.Errorf("%s host = %q, refused by the recipe: want %v", k, got[k], stops)
				}
			}
		})
	}
}
