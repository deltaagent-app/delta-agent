//go:build unix

package orchestrator

import (
	"context"
	"io"
	"net/http"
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
echo "listed $(curl -s -o /dev/null -w '%{http_connect}' https://listed.invalid/)"
`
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
			recipe, err := sandboxRecipe(tc.mode, sandboxProject{Hosts: o.conf().Container.Allow, Limits: sandboxLimits(o.conf())},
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
			cmd.Env = append(os.Environ(), "LIVE_PROBE="+probe, envPlatformURL+"="+scope.Container.APIURL,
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
			for k, stops := range map[string]bool{"unlisted": tc.unlistedStops, "listed": tc.listedStops} {
				if got[k] == "" || (got[k] == "403") != stops {
					t.Errorf("%s host = %q, refused by the recipe: want %v", k, got[k], stops)
				}
			}
		})
	}
}
