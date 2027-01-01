//go:build unix

package orchestrator

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// liveEngines are the engines the live tests run: bubblewrap where it works
// here, and the container engine CONTAINER_LIVE names.
func liveEngines(t *testing.T) []string {
	t.Helper()
	var engines []string
	if runtime.GOOS == "linux" {
		if _, err := sandbox.Bubblewrap(context.Background(), "bwrap"); err != nil {
			t.Logf("no usable bubblewrap here: %v", err)
		} else {
			engines = append(engines, liveBubblewrap)
		}
	}
	if engine := os.Getenv("CONTAINER_LIVE"); engine != "" {
		engines = append(engines, engine)
	}
	if len(engines) == 0 {
		t.Skip("no usable bubblewrap; set CONTAINER_LIVE=docker or podman to run real containers")
	}
	return engines
}

const liveBubblewrap = "bubblewrap"

// liveRun is a run's wrapper on a real engine with "$LIVE_PROBE" in place of
// the agent, as a command that is not started yet. Its task works on the
// branch box of repo, which also has the branch secret and the tag v1.
type liveRun struct {
	o     *Orchestrator
	repo  string
	task  model.Task
	scope *taskScope
	cmd   *exec.Cmd
}

// liveSandbox makes a liveRun, with worktree in a worktree instead of the
// repository's own folder, in a project that lists hosts. before runs ahead of
// the gateway.
func liveSandbox(t *testing.T, engine, mode, probe string, worktree bool, hosts []string, mutate func(*config.Config),
	before ...func(*Orchestrator, model.Task, model.Run)) liveRun {
	t.Helper()
	if engine == liveBubblewrap {
		useSandboxLauncher(t) // built with this machine's own home
	}
	dataDir, repo := t.TempDir(), newGitRepo(t)
	gitRun(t, repo, "branch", "secret")
	gitRun(t, repo, "tag", "v1")
	tree := filepath.Join(dataDir, "worktrees", "box")
	if worktree {
		gitRun(t, repo, "worktree", "add", "-q", "-b", "box", tree)
	} else {
		gitRun(t, repo, "switch", "-q", "-c", "box")
	}
	base := containerConfig(t, dataDir)
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		base(c)
		if engine == liveBubblewrap {
			c.Container.Enabled = false
		} else {
			c.Container.Runtime = engine
			c.Container.Image = os.Getenv("CONTAINER_LIVE_IMAGE")
		}
		c.Container.Allow = []string{"listed.invalid"}
		if mutate != nil {
			mutate(c)
		}
	})
	o.SetContainerAPI(func(string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "served") })
	})
	if engine == liveBubblewrap {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexec /bin/sh -c \"$LIVE_PROBE\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	task := model.Task{ID: "tsk_live_" + strings.ToLower(rand.Text()[:8]), RepoPath: repo, AgentKind: "claude"}
	recipe, err := sandboxRecipe(mode, combineSandbox(o.conf(), model.SandboxSettings{Hosts: hosts}, nil),
		sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_" + task.ID, TaskID: task.ID, AgentKind: "claude", PermissionMode: mode, Sandbox: recipe}
	if worktree {
		task.Worktree, run.WorktreePath, run.Branch, run.BaseBranch = true, tree, "box", "main"
	}
	for _, prepare := range before {
		prepare(o, task, run)
	}
	ctx := context.Background()
	scope, err := o.prepareRunScope(ctx, o.localHost(), task, run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.closeContainerGateways)
	body, err := os.ReadFile(filepath.Join(scope.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	script, url := string(body), ""
	if scope.Box != nil {
		if err := o.ensureBox(ctx, scope.Box); err != nil {
			t.Fatal(err)
		}
		url = scope.Box.APIURL
	} else {
		script = strings.Replace(script, `'claude' "$@"`, `/bin/sh -c "$LIVE_PROBE"`, 1)
		script = strings.Replace(script, " '-t'", "", 1)
		if script == string(body) {
			t.Fatalf("no agent to replace in the wrapper:\n%s", body)
		}
		url = scope.Container.APIURL
	}
	if engine == liveBubblewrap != (scope.Box != nil) {
		t.Fatalf("%s was not the engine", engine)
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "LIVE_PROBE="+probe, envPlatformURL+"="+url, "LIVE_SECRET=leaked",
		envPlatformAgentEnv+"="+envPlatformURL+",LIVE_PROBE", "GIT_AUTHOR_NAME=x")
	return liveRun{o, repo, task, scope, cmd}
}

// liveAnswers reads the "name value" lines a probe printed.
func liveAnswers(out []byte) map[string]string {
	got := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok {
			got[k] = strings.TrimSpace(v)
		}
	}
	return got
}

// TestLiveSandboxRecipe starts one real sandbox per engine and mode from its
// recipe, through the run's own wrapper with a shell in place of the agent,
// and looks at what it can write and reach. The expectations are the same for
// every engine. It contacts nothing outside this machine. bubblewrap runs
// wherever it works; containers only when CONTAINER_LIVE names the engine, and
// then the built-in image must be there, or CONTAINER_LIVE_IMAGE name one with
// git, curl and socat:
//
//	CONTAINER_LIVE=docker go test -v -run TestLiveSandbox ./internal/orchestrator
func TestLiveSandboxRecipe(t *testing.T) {
	const script = `
can() { if sh -c "$2" >/dev/null 2>&1; then echo "$1 yes"; else echo "$1 no"; fi; }
can workspace 'echo x > written'
can artifacts 'mkdir -p ` + artifacts.WorkDir + ` && echo x > ` + artifacts.WorkDir + `/written'
can temp 'echo x > /tmp/written'
can home 'echo x > "$HOME/written"'
can commit 'git commit --allow-empty -qm probe'
can seen 'git rev-parse --verify secret || git rev-parse --verify v1'
can others 'git branch -f secret HEAD && git branch -f main HEAD && git tag -f v1 && git config core.fsmonitor /bin/false'
can hooks 'echo x > "$(git rev-parse --git-path hooks)/post-commit"'
can objects 'find "$(git rev-parse --git-path objects)/../borrowed" -type f -exec rm {} +'
can move 'mv .git moved'
can state '[ -e "$LIVE_STATE" ]'
echo "secret ${LIVE_SECRET-none}"
echo "net $(sed -n 's/^ *\([^ :]*\):.*/\1/p' /proc/net/dev | tr '\n' ' ')"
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
	// beyond it is contacted. One is listed, with its port. The sandbox's own
	// loopback is not proxied, so curl is told to ask the gateway.
	service := func(text string) (addr, port string) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
		t.Cleanup(srv.Close)
		addr = srv.Listener.Addr().String()
		_, port, _ = net.SplitHostPort(addr)
		return addr, port
	}
	listed, open := service("reached")
	_, closed := service("leaked")
	probe := strings.NewReplacer("OPEN", open, "CLOSED", closed).Replace(script)
	for _, engine := range liveEngines(t) {
		for _, tc := range []struct {
			mode                       string
			worktree                   bool
			writes, commits            string
			unlistedStops, listedStops bool
		}{
			{model.PermissionReadOnly, false, "no", "no", true, true},
			{model.PermissionReadOnly, true, "no", "no", true, true},
			// A name that does not resolve is not asked about; TestLiveSandboxAsks
			// has those that are.
			{model.PermissionAsk, false, "yes", "yes", false, false},
			{model.PermissionAsk, true, "yes", "yes", false, false},
			{model.PermissionSandbox, false, "yes", "yes", true, false},
			{model.PermissionSandbox, true, "yes", "yes", true, false},
			{model.PermissionFull, false, "yes", "yes", false, false},
			{model.PermissionFull, true, "yes", "yes", false, false},
		} {
			name := engine + "/" + tc.mode
			if tc.worktree {
				name += "/worktree"
			}
			t.Run(name, func(t *testing.T) {
				live := liveSandbox(t, engine, tc.mode, probe, tc.worktree, []string{listed}, nil)
				refs := func() string {
					return repoGit(t, live.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/main", "refs/heads/secret", "refs/tags") +
						repoGit(t, live.repo, "config", "--list", "--local")
				}
				before, tip := refs(), repoGit(t, live.repo, "rev-parse", "box")
				cmd := live.cmd
				cmd.Env = append(cmd.Env, "LIVE_STATE="+live.scope.Dir, envPlatformAgentEnv+"="+envPlatformURL+",LIVE_PROBE,LIVE_STATE")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("sandbox: %v\n%s", err, out)
				}
				t.Logf("%s:\n%s", tc.mode, out)
				got := liveAnswers(out)
				for k, want := range map[string]string{
					"workspace": tc.writes, "commit": tc.commits, "artifacts": "yes", "temp": "yes", "home": "yes",
					"others": tc.commits, "seen": "no", "objects": "no", "hooks": "no", "move": "no",
					"state": "no", "net": "lo", "api": "served", "secret": "none",
				} {
					if got[k] != want {
						t.Errorf("%s = %q, want %q", k, got[k], want)
					}
				}
				// The listed address answers, in Read only not even that; the
				// name that leads to it, the other port and a metadata address
				// do not.
				if reached := got["own"] == "reached"; reached != (tc.mode != model.PermissionReadOnly) {
					t.Errorf("listed address = %q", got["own"])
				}
				if got["ownname"] == "" || strings.Contains(got["ownname"], "reached") {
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
				// What the agent did to other branches, tags and the config stays
				// in its folder; its own branch comes in.
				taken, err := live.o.gitTask(context.Background(), "", runnerapi.GitTaskRequest{Do: runnerapi.GitTaskTake, Task: live.task.ID})
				if err != nil {
					t.Fatal(err)
				}
				if now := repoGit(t, live.repo, "rev-parse", "box"); (now != tip) != (tc.commits == "yes") || now != taken.Taken.To {
					t.Errorf("the branch went from %s to %s; taken %+v", tip, now, taken.Taken)
				}
				if after := refs(); after != before {
					t.Errorf("the repository changed:\n%s\nbefore:\n%s", after, before)
				}
				repoGit(t, live.repo, "fsck", "--strict")
			})
		}
	}
}
