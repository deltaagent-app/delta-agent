//go:build unix

package runner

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

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// recipeFor is a recipe with a Git folder of the task's own that lists hosts.
func recipeFor(workspace string, hosts ...string) *model.SandboxRecipe {
	rule := func(now string) model.SandboxRule { return model.SandboxRule{Want: now, Now: now} }
	commits := model.SandboxOwnBranch
	if workspace == model.SandboxRead {
		commits = model.SandboxNone
	}
	return &model.SandboxRecipe{
		Version: model.SandboxRecipeVersion, Mode: model.PermissionAsk,
		Mounts: []model.SandboxMount{
			{Part: model.SandboxWorkspace, Access: workspace}, {Part: model.SandboxGit, Access: workspace},
			{Part: model.SandboxArtifacts, Access: model.SandboxWrite}, {Part: model.SandboxTemp, Access: model.SandboxWrite},
			{Part: model.SandboxHome, Access: model.SandboxWrite, Shared: model.SandboxSharedAgent},
		},
		Hosts:   model.SandboxHosts{List: hosts, Other: rule(model.SandboxAsk)},
		Commits: rule(commits), Push: rule(model.SandboxAgent), API: rule(model.SandboxTask),
		AskSecrets: rule(model.SandboxAsk), Tools: rule(model.SandboxAgent),
	}
}

// gitRepo is a repository with one commit.
func gitRepo(t *testing.T, dir string) string {
	t.Helper()
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

// A check of a run with a recipe gets it on a runner too: no network but its
// own gateway, a home no agent has, the task's Git folder read-only. Without
// that folder, or with a policy for another network, it does not start.
func TestCheckRunGetsTheRecipe(t *testing.T) {
	t.Setenv(container.TransportEnv, container.TransportSocket) // also on a Mac
	r := testRunner(t)
	data, err := os.MkdirTemp("", "rnr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	r.opts.DataDir = data
	t.Cleanup(r.closeGateways)
	engine, repo := checkEngine(t, r, false), gitRepo(t, t.TempDir())
	c := &runnerapi.CheckContainer{
		Policy: runnerapi.ContainerPolicy{DefaultImage: "test-image:1", Home: filepath.Join(data, "container-home"), Network: "allowlist", CPUs: "2", Instance: "inst"},
		Name:   "platform-check-chr_1", Sandbox: &runnerapi.SandboxShot{Recipe: recipeFor(model.SandboxRead, "listed.test"), TaskID: "tsk_a"},
	}
	req := runnerapi.CheckRunRequest{Dir: repo, Command: "true", TimeoutMS: 5000, Container: c}
	refused := func(why string) {
		t.Helper()
		if status, code := call(t, r, runnerapi.PathCheckRun, req); status != http.StatusConflict || code != runnerapi.CodeCheckStart {
			t.Fatalf("%s: status %d code %q", why, status, code)
		}
		if _, err := os.Stat(filepath.Join(engine, "run")); err == nil {
			t.Fatalf("%s: the engine ran it", why)
		}
	}
	refused("a task without its Git folder")
	if _, err := r.guard.TaskRepo(context.Background(), gitguard.TaskSpec{Key: "tsk_a", Dir: repo}); err != nil {
		t.Fatal(err)
	}
	c.Policy.Network = "full"
	refused("the full network")
	c.Policy.Network = "allowlist"
	// The fake has no relay: what runs is its command line.
	runCheck(t, context.Background(), r, req)
	raw, err := os.ReadFile(filepath.Join(engine, "run"))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.ReplaceAll(string(raw), "\x00", " ")
	home, key := taskhome.CheckDir(data, "tsk_a"), container.CheckGatewayKey(c.Name)
	for _, want := range []string{"--network none", "--cpus 2", "--env HOME=" + home, "source=" + repo + ",target=" + repo + ",readonly",
		"target=" + filepath.Join(repo, ".git") + ",readonly", string(filepath.Separator) + key + ","} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %s", want, line)
		}
	}
	for _, never := range []string{c.Policy.Home, sharedGatewayKey + ",", taskhome.AgentDir(data, "claude")} {
		if strings.Contains(line, never) {
			t.Errorf("%q in %s", never, line)
		}
	}
	if r.gateway(key) != nil {
		t.Error("the gateway outlived the check")
	}
}

// TestLiveRunnerCheckSandbox runs a check with a recipe in a real container as
// a runner does, on both transports:
//
//	CONTAINER_LIVE=docker go test -run TestLiveRunnerCheckSandbox ./internal/runner
func TestLiveRunnerCheckSandbox(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to run real containers")
	}
	service := func() string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "reached") }))
		t.Cleanup(srv.Close)
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		return port
	}
	listed, opened, closed := service(), service(), service()
	var port int
	for _, d := range opened {
		port = port*10 + int(d-'0')
	}
	for _, transport := range []string{container.TransportSocket, container.TransportRelay} {
		t.Run(transport, func(t *testing.T) {
			t.Setenv(container.TransportEnv, transport)
			r := testRunner(t)
			data, err := os.MkdirTemp("", "rnr")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(data) })
			r.opts.DataDir, r.opts.ServerURL = data, "http://127.0.0.1:1"
			t.Cleanup(r.closeGateways)
			repo := gitRepo(t, filepath.Join(t.TempDir(), "repo"))
			if _, err := r.guard.TaskRepo(context.Background(), gitguard.TaskSpec{Key: "tsk_live", Dir: repo}); err != nil {
				t.Fatal(err)
			}
			name := "platform-check-live_" + transport
			out := runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
				Dir: repo, TimeoutMS: 60_000, Container: &runnerapi.CheckContainer{
					Policy: runnerapi.ContainerPolicy{Runtime: engine, DefaultImage: os.Getenv("CONTAINER_LIVE_IMAGE"),
						Home: filepath.Join(data, "container-home"), Network: "allowlist", Instance: "live-check"},
					Name: name, Labels: map[string]string{containerLabelInstance: "live-check"},
					Sandbox: &runnerapi.SandboxShot{Recipe: recipeFor(model.SandboxWrite, "127.0.0.1:"+listed), TaskID: "tsk_live",
						Opened: []egress.Opened{{Host: "127.0.0.1", Port: port, Private: true}}},
				},
				Command: `
get() { echo "$1 $(curl -s --noproxy '' -m 20 -o /dev/null -w '%{http_code}' "$2")"; }
get listed http://127.0.0.1:` + listed + `/
get opened http://127.0.0.1:` + opened + `/
get closed http://127.0.0.1:` + closed + `/
get private http://10.255.255.1/
curl -s --noproxy '*' -m 3 http://127.0.0.1:` + closed + `/ && echo "direct yes"
echo "subject $(git log -1 --format=%s)"
git -c user.name=x -c user.email=x@example.com commit -q --allow-empty -m no 2>/dev/null && echo "commits yes"
echo x > written && echo "writes yes"
exit 0`,
			})
			t.Logf("%s %s\n%s", out.Status, out.Reason, out.Output)
			for _, want := range []string{"listed 200\n", "opened 200\n", "closed 403\n", "private 403\n", "subject first\n", "writes yes\n",
				"Delta Agent refused 127.0.0.1:" + closed + ": "} {
				if !strings.Contains(out.Output, want) {
					t.Errorf("no %q", want)
				}
			}
			for _, never := range []string{"direct yes", "commits yes"} {
				if strings.Contains(out.Output, never) {
					t.Errorf("%q", never)
				}
			}
			left, err := exec.Command(engine, "ps", "-aq", "--filter", "label="+containerLabelInstance+"=live-check").Output()
			if err != nil || len(strings.TrimSpace(string(left))) != 0 {
				t.Errorf("containers left: %s %v", left, err)
			}
			if r.gateway(container.CheckGatewayKey(name)) != nil {
				t.Error("the gateway outlived the check")
			}
		})
	}
}
