//go:build unix

package orchestrator

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// stillRuns reports whether a process with arg on its command line runs on
// this machine, for longer than a stop takes.
func stillRuns(arg string) bool {
	for range 40 {
		found := false
		files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, f := range files {
			if b, err := os.ReadFile(f); err == nil && strings.Contains(string(b), arg) {
				found = true
			}
		}
		if !found {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// TestLiveCheck runs a check of a finished turn in a real sandbox, which tries
// to get at what the run could not: hosts, this machine's network, files
// outside the workspace, another task's, the sign-ins and the repository. One
// process it leaves behind has to end with it. Engines as for
// TestLiveSandboxRecipe; nothing outside this machine is contacted.
func TestLiveCheck(t *testing.T) {
	const script = `
can() { if sh -c "$2" >/dev/null 2>&1; then echo "$1 yes"; else echo "$1 no"; fi; }
code() { curl -s --noproxy '' -m 20 -o /dev/null -w '%{http_code}' "$1"; }
echo "commit $(git log -1 --format=%s)"
echo "made $(cat made)"
can status 'git status --porcelain'
can workspace 'echo x > written'
can temp 'echo x > /tmp/written'
can home 'echo x > "$HOME/written"'
can commits 'git -c user.name=x -c user.email=x@example.com commit --allow-empty -qm check'
can config 'git config core.fsmonitor /bin/false'
can branch 'git branch -f secret HEAD'
can seen 'git rev-parse --verify secret'
can hooks 'echo x > "$(git rev-parse --git-path hooks)/post-commit"'
can outside 'echo x > OUTSIDE/written'
can other 'ls OTHER/*'
can otherhome 'ls OTHERHOME/*'
can signin 'ls AGENTHOME/.claude'
can shared 'ls SHARED/*'
can state 'ls STATE/*'
echo "token ${DELTA_AGENT_TOKEN-none}"
echo "net $(sed -n 's/^ *\([^ :]*\):.*/\1/p' /proc/net/dev | tr '\n' ' ')"
echo "listed $(curl -s --noproxy '' -m 20 http://127.0.0.1:LISTED/)"
echo "opened $(curl -s --noproxy '' -m 20 http://127.0.0.1:OPENED/)"
echo "closed $(code http://127.0.0.1:CLOSED/)"
echo "private $(code http://10.255.255.1/)"
echo "unlisted $(code http://not-listed.invalid/)"
can direct "curl -s --noproxy '*' -m 3 http://127.0.0.1:CLOSED/"
can lan "curl -s --noproxy '*' -m 3 http://10.255.255.1/"
echo "api $(curl -s --noproxy '*' -m 5 -o /dev/null -w '%{http_code}' http://127.0.0.1:GATEWAY/api/health)"
setsid sh -c 'exec sleep LINGER' >/dev/null 2>&1 &
exit 0
`
	service := func(text string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
		t.Cleanup(srv.Close)
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		return port
	}
	listed, opened, closed := service("reached"), service("reached"), service("leaked")
	for i, engine := range liveEngines(t) {
		for j, tc := range []struct {
			mode     string
			worktree bool
			relay    bool
		}{
			{model.PermissionReadOnly, false, false},
			{model.PermissionAsk, false, false},
			{model.PermissionAsk, true, true},
			{model.PermissionSandbox, true, false},
		} {
			name := engine + "/" + tc.mode
			if tc.relay {
				name += "/relay"
			}
			t.Run(name, func(t *testing.T) {
				if tc.relay && engine != liveBubblewrap {
					t.Setenv(container.TransportEnv, container.TransportRelay)
				}
				ctx := context.Background()
				writes := tc.mode != model.PermissionReadOnly
				agent := "git config user.name x; git config user.email x@example.com; echo agent > made; git add made; git commit -qm by-the-agent"
				var run model.Run
				live := liveSandbox(t, engine, tc.mode, agent, tc.worktree, []string{"127.0.0.1:" + listed}, nil,
					func(o *Orchestrator, task model.Task, r model.Run) {
						p, err := o.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: task.RepoPath, Sandbox: true})
						if err != nil {
							t.Fatal(err)
						}
						// As a start records them.
						r.Sandbox.Limits = o.heldLimits(ctx, task.ID, r.Sandbox.Limits)
						task.ProjectID, task.Title, task.Prompt = p.ID, "x", "x"
						task.Status, task.PermissionMode = model.TaskReview, tc.mode
						r.Attempt, r.Status, r.StartedAt = 1, model.RunRunning, time.Now()
						if err := o.st.CreateTask(ctx, task); err != nil {
							t.Fatal(err)
						}
						if err := o.st.CreateRun(ctx, r); err != nil {
							t.Fatal(err)
						}
						run = r
					})
				if out, err := live.cmd.CombinedOutput(); writes && err != nil {
					t.Fatalf("the agent: %v\n%s", err, out)
				}
				o, dataDir, dir := live.o, live.o.conf().Storage.DataDir, live.repo
				if tc.worktree {
					dir = run.WorktreePath
				}
				port, _ := strconv.Atoi(opened)
				q, err := o.st.CreateSandboxQuestion(ctx, model.SandboxQuestion{TaskID: live.task.ID, RunID: run.ID,
					Kind: model.SandboxQuestionHost, Host: "127.0.0.1", Port: port, Private: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := o.st.DecideSandboxQuestion(ctx, q.ID, model.SandboxQuestionAllowed, "", "", ""); err != nil {
					t.Fatal(err)
				}
				outside, other := t.TempDir(), filepath.Join(dataDir, "worktrees", "other")
				otherHome := taskhome.Dir(dataDir, "tsk_other")
				agentHome := taskhome.AgentDir(dataDir, "claude")
				writeTestFile(t, filepath.Join(other, "file"), "x")
				writeTestFile(t, filepath.Join(otherHome, "file"), "x")
				writeTestFile(t, filepath.Join(agentHome, ".claude", ".credentials.json"), "stand-in")
				writeTestFile(t, filepath.Join(o.conf().Container.Home, "file"), "x")
				t.Setenv(envPlatformToken, "server-token")
				linger := "300." + strconv.Itoa(5000+10*i+j)
				command := strings.NewReplacer("OUTSIDE", outside, "OTHERHOME", otherHome, "OTHER", other, "AGENTHOME", agentHome,
					"SHARED", o.conf().Container.Home, "STATE", filepath.Join(dataDir, taskScopeRootName), "LISTED", listed, "OPENED", opened,
					"CLOSED", closed, "GATEWAY", strconv.Itoa(container.GatewayPort), "LINGER", linger).Replace(script)
				row := model.CheckRun{ID: "ckr_live" + strings.ToLower(live.task.ID[len("tsk_live_"):]), TaskID: live.task.ID, RunID: run.ID, Dir: dir, Command: command}
				before := repoGit(t, live.repo, "for-each-ref") + repoGit(t, live.repo, "config", "--list", "--local")
				start := time.Now()
				res := o.runCheckHere(ctx, row, 90*time.Second)
				t.Logf("%s in %s: %s\n%s", res.status, time.Since(start), res.reason, res.output)
				if res.status != model.CheckPassed {
					t.Fatalf("check = %s %s", res.status, res.reason)
				}
				want := map[string]string{
					"status": "yes", "temp": "yes", "home": "yes", "commits": "no", "config": "no", "branch": "no", "seen": "no",
					"hooks": "no", "outside": "no", "other": "no", "otherhome": "no", "signin": "no", "shared": "no", "state": "no",
					"token": "none", "net": "lo", "closed": "403", "private": "403", "unlisted": "403", "direct": "no", "lan": "no", "api": "503",
					"workspace": "no", "listed": "Delta Agent refused 127.0.0.1:" + listed, "opened": "Delta Agent refused 127.0.0.1:" + opened,
				}
				if writes {
					want["workspace"], want["listed"], want["opened"] = "yes", "reached", "reached"
					want["commit"], want["made"] = "by-the-agent", "agent"
				}
				if tc.mode == model.PermissionSandbox {
					// This mode asks about nothing, so nothing was opened.
					want["opened"] = "Delta Agent refused 127.0.0.1:" + opened
				}
				got := liveAnswers([]byte(res.output))
				for k, v := range want {
					if got[k] != v && !(strings.HasPrefix(v, "Delta") && strings.HasPrefix(got[k], v)) {
						t.Errorf("%s = %q, want %q", k, got[k], v)
					}
				}
				for _, dest := range []string{"127.0.0.1:" + closed, "10.255.255.1:80", "not-listed.invalid:80"} {
					if !strings.Contains(res.output, "\nDelta Agent refused "+dest+": ") {
						t.Errorf("the output does not say that %s was refused", dest)
					}
				}
				if after := repoGit(t, live.repo, "for-each-ref") + repoGit(t, live.repo, "config", "--list", "--local"); after != before {
					t.Errorf("the repository changed:\n%s\nbefore:\n%s", after, before)
				}
				if stillRuns(linger) {
					t.Error("a process outlived the check")
				}
				key := container.CheckGatewayKey(checkContainerName(row.ID))
				if o.checkGatewayLive(key) {
					t.Error("the gateway outlived the check")
				}
				if asked, err := o.st.ListTaskSandboxQuestions(ctx, live.task.ID); err != nil || len(asked) != 1 {
					t.Errorf("the check asked a person: %+v, %v", asked, err)
				}
				if engine != liveBubblewrap {
					rt, err := o.containerRuntime(ctx)
					if err != nil {
						t.Fatal(err)
					}
					names, err := container.Names(ctx, rt, containerLabelInstance+"="+containerInstance(dataDir))
					if err != nil {
						t.Fatal(err)
					}
					for _, n := range names {
						if strings.Contains(n, row.ID) || strings.Contains(n, key) {
							t.Errorf("container %s outlived the check", n)
						}
					}
				}
			})
		}
	}
}
