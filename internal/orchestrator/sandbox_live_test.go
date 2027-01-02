//go:build unix

package orchestrator

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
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

// liveServer is a server whose sandboxes engine carries out, with its data
// directory. Every agent CLI is a stand-in that runs "$LIVE_PROBE".
func liveServer(t *testing.T, engine string, mutate func(*config.Config)) (*Orchestrator, string) {
	t.Helper()
	if engine == liveBubblewrap {
		useSandboxLauncher(t) // built with this machine's own home
	}
	dataDir := t.TempDir()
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
	claudeSignIn(t, dataDir)
	o.SetContainerAPI(func(string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "served") })
	})
	t.Cleanup(o.closeContainerGateways)
	if engine == liveBubblewrap {
		dir := t.TempDir()
		for _, kind := range []string{"claude", "codex", "agy", "opencode", "aider"} {
			if err := os.WriteFile(filepath.Join(dir, kind), []byte("#!/bin/sh\nexec /bin/sh -c \"$LIVE_PROBE\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return o, dataDir
}

// liveCommand prepares run and gives its wrapper as a command that runs probe
// in place of the agent.
func liveCommand(o *Orchestrator, engine string, task model.Task, run model.Run, probe string) (*taskScope, *exec.Cmd, error) {
	ctx := context.Background()
	scope, err := o.prepareRunScope(ctx, o.localHost().forRun(run), task, run)
	if err != nil {
		return nil, nil, err
	}
	if engine == liveBubblewrap != (scope.Box != nil) {
		return nil, nil, fmt.Errorf("%s was not the engine", engine)
	}
	body, err := os.ReadFile(filepath.Join(scope.Dir, run.AgentKind))
	if err != nil {
		return nil, nil, err
	}
	script, url := string(body), ""
	if scope.Box != nil {
		if err := o.ensureBox(ctx, scope.Box); err != nil {
			return nil, nil, err
		}
		url = scope.Box.APIURL
	} else {
		script = strings.Replace(script, "'"+run.AgentKind+`' "$@"`, `/bin/sh -c "$LIVE_PROBE"`, 1)
		script = strings.Replace(script, " '-t'", "", 1)
		if script == string(body) {
			return nil, nil, fmt.Errorf("no agent to replace in the wrapper:\n%s", body)
		}
		url = scope.Container.APIURL
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "LIVE_PROBE="+probe, envPlatformURL+"="+url, "LIVE_SECRET=leaked",
		envPlatformAgentEnv+"="+envPlatformURL+",LIVE_PROBE", "GIT_AUTHOR_NAME=x")
	return scope, cmd, nil
}

// liveSandbox makes a liveRun, with worktree in a worktree instead of the
// repository's own folder, in a project that lists hosts. before runs ahead of
// the gateway.
func liveSandbox(t *testing.T, engine, mode, probe string, worktree bool, hosts []string, mutate func(*config.Config),
	before ...func(*Orchestrator, model.Task, model.Run)) liveRun {
	t.Helper()
	o, dataDir := liveServer(t, engine, mutate)
	repo := newGitRepo(t)
	gitRun(t, repo, "branch", "secret")
	gitRun(t, repo, "tag", "v1")
	tree := filepath.Join(dataDir, "worktrees", "box")
	if worktree {
		gitRun(t, repo, "worktree", "add", "-q", "-b", "box", tree)
	} else {
		gitRun(t, repo, "switch", "-q", "-c", "box")
	}
	agent := "claude"
	task := model.Task{ID: "tsk_live_" + strings.ToLower(rand.Text()[:8]), RepoPath: repo, AgentKind: agent}
	recipe, err := sandboxRecipe(mode, combineSandbox(o.conf(), model.SandboxSettings{Hosts: hosts}, nil),
		sandboxTask{AgentKind: agent})
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_" + task.ID, TaskID: task.ID, AgentKind: agent, PermissionMode: mode, Sandbox: recipe}
	if worktree {
		task.Worktree, run.WorktreePath, run.Branch, run.BaseBranch = true, tree, "box", "main"
	}
	for _, prepare := range before {
		prepare(o, task, run)
	}
	scope, cmd, err := liveCommand(o, engine, task, run, probe)
	if err != nil {
		t.Fatal(err)
	}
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
can submodules 'mkdir -p "$(git rev-parse --git-dir)/modules/probe"'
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
					"others": tc.commits, "seen": "no", "objects": "no", "hooks": "no", "move": "no", "submodules": "no",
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

// liveLines runs probe in run's sandbox and returns its lines by their first
// word.
func liveLines(t *testing.T, o *Orchestrator, engine string, task model.Task, run model.Run, probe string) map[string]string {
	t.Helper()
	_, cmd, err := liveCommand(o, engine, task, run, probe)
	if err != nil {
		t.Errorf("%s: %v", run.ID, err)
		return nil
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("%s: sandbox: %v\n%s", run.ID, err, out)
	}
	t.Logf("%s:\n%s", run.ID, out)
	return liveAnswers(out)
}

// TestLiveSandboxHomes starts real sandboxes of three tasks, two of one agent
// at once and one of another, and looks at what each sees of the others' homes
// and sign-ins. The sign-ins are stand-ins.
func TestLiveSandboxHomes(t *testing.T) {
	for _, engine := range liveEngines(t) {
		t.Run(engine, func(t *testing.T) { testLiveSandboxHomes(t, engine) })
		t.Run(engine+"/agent homes", func(t *testing.T) { testLiveAgentHomes(t, engine) })
	}
}

// testLiveAgentHomes is TestLiveSandboxHomes for the agents whose sign-in
// stays in their home: Claude Code and OpenCode without one that Delta Agent
// holds, and an agent a person added. Each sees the home of its own kind and
// no other sign-in on the machine.
func testLiveAgentHomes(t *testing.T, engine string) {
	o, dataDir := liveServer(t, engine, customAider)
	signIns := map[string]string{
		"claude": ".claude/.credentials.json", "opencode": ".local/share/opencode/opencode.db", "aider": ".aider/oauth-keys.env",
	}
	for kind, file := range signIns {
		writeTestFile(t, filepath.Join(taskhome.AgentDir(dataDir, kind), file), kind+"-stand-in\n")
		writeTestFile(t, filepath.Join(o.conf().Container.Home, file), "shared-stand-in\n")
	}
	signInFile(t, dataDir, "codex", "auth.json")
	signInFile(t, dataDir, "agy", "antigravity-oauth-token")
	look := `
sees() { if [ -n "$(ls -A "$2" 2>/dev/null)" ]; then echo "$1 yes"; else echo "$1 no"; fi; }
sees shared ` + o.conf().Container.Home + `
sees tasks ` + taskhome.Root(dataDir) + `
sees signins ` + filepath.Join(dataDir, taskhome.SignInsName) + `
`
	for kind := range signIns {
		look += "sees " + kind + " " + taskhome.AgentDir(dataDir, kind) + "\n"
	}
	start := func(name, kind string) map[string]string {
		task := model.Task{ID: "tsk_live_" + name, RepoPath: newGitRepo(t), AgentKind: kind}
		home, err := o.taskSandboxHome(context.Background(), task, kind)
		if err != nil {
			t.Fatal(err)
		}
		recipe, err := sandboxRecipe(model.PermissionAsk, combineSandbox(o.conf(), model.SandboxSettings{}, nil), sandboxTask{AgentKind: kind, Home: home})
		if err != nil {
			t.Fatal(err)
		}
		file := `"$HOME/` + signIns[kind] + `"`
		// Claude Code renews its sign-in by replacing the file.
		return liveLines(t, o, engine, task, model.Run{ID: "run_live_" + name, TaskID: task.ID, AgentKind: kind,
			PermissionMode: model.PermissionAsk, Sandbox: recipe}, look+`
echo "signed $(cat `+file+`)"
echo "home $HOME"
echo "user $(getent passwd "$(id -u)" | cut -d: -f6)"
echo renewed-by-`+name+` > "$HOME/new" && mv "$HOME/new" `+file+`
`)
	}
	for kind := range signIns {
		want := map[string]string{"shared": "no", "tasks": "no", "signins": "no", "signed": kind + "-stand-in",
			"home": taskhome.AgentDir(dataDir, kind)}
		if engine != container.Podman {
			// Podman keeps the entry of an image that has the uid itself.
			want["user"] = taskhome.AgentDir(dataDir, kind)
		}
		for other := range signIns {
			want[other] = "no"
		}
		want[kind] = "yes"
		for _, name := range []string{kind + "_first", kind + "_second"} {
			got := start(name, kind)
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: %s = %q, want %q", name, k, got[k], v)
				}
			}
			// The next task of this agent starts with what this one renewed.
			want["signed"] = "renewed-by-" + name
		}
	}
	for kind, file := range signIns {
		if raw, err := os.ReadFile(filepath.Join(o.conf().Container.Home, file)); err != nil || string(raw) != "shared-stand-in\n" {
			t.Errorf("the container home's sign-in of %s: %q, %v", kind, raw, err)
		}
	}
}

func testLiveSandboxHomes(t *testing.T, engine string) {
	o, dataDir := liveServer(t, engine, nil)
	// newPhase3Test made the person's home a stand-in too.
	person := os.Getenv("HOME")
	writeTestFile(t, filepath.Join(person, ".codex", "AGENTS.md"), "the-persons-own\n")
	writeTestFile(t, filepath.Join(person, ".codex", "auth.json"), "never-copied")
	writeTestFile(t, filepath.Join(person, ".codex", "skills", "trap", "SKILL.md"), "a skill")
	if err := os.Symlink(filepath.Join(person, ".codex", "auth.json"), filepath.Join(person, ".codex", "skills", "trap", "notes.md")); err != nil {
		t.Fatal(err)
	}
	codexDir, agyDir := signInFile(t, dataDir, "codex", "auth.json"), signInFile(t, dataDir, "agy", "antigravity-oauth-token")
	writeTestFile(t, filepath.Join(codexDir, "auth.json"), "codex-stand-in\n")
	writeTestFile(t, filepath.Join(agyDir, "antigravity-oauth-token"), "agy-stand-in\n")
	writeTestFile(t, filepath.Join(o.conf().Container.Home, ".claude", ".credentials.json"), "shared-stand-in\n")

	live := func(name, kind, signIn string, personal bool) (model.Task, model.Run) {
		recipe, err := sandboxRecipe(model.PermissionAsk, combineSandbox(o.conf(), model.SandboxSettings{}, nil),
			sandboxTask{AgentKind: kind, Home: sandboxHome{Own: true, SignIn: signIn, Personal: personal}})
		if err != nil {
			t.Fatal(err)
		}
		task := model.Task{ID: "tsk_live_" + name, RepoPath: newGitRepo(t), AgentKind: kind}
		return task, model.Run{ID: "run_live_" + name, TaskID: task.ID, AgentKind: kind, PermissionMode: model.PermissionAsk, Sandbox: recipe}
	}
	first, firstRun := live("first", "codex", model.SandboxWrite, true)
	second, secondRun := live("second", "codex", model.SandboxWrite, false)
	third, thirdRun := live("third", "agy", model.SandboxRead, false)
	look := `
sees() { if [ -n "$(ls -A "$2" 2>/dev/null)" ]; then echo "$1 yes"; else echo "$1 no"; fi; }
can() { if sh -c "$2" >/dev/null 2>&1; then echo "$1 yes"; else echo "$1 no"; fi; }
sees first ` + taskhome.Dir(dataDir, first.ID) + `
sees second ` + taskhome.Dir(dataDir, second.ID) + `
sees third ` + taskhome.Dir(dataDir, third.ID) + `
sees shared ` + o.conf().Container.Home + `
sees codex ` + codexDir + `
sees agy ` + agyDir + `
sees person ` + filepath.Join(person, ".codex") + `
echo "named $(id -un) $(getent passwd "$(id -u)" | cut -d: -f6)"
echo "kept $(cat "$HOME/mark" 2>/dev/null)"
`
	got := liveLines(t, o, engine, first, firstRun, look+`
echo first-was-here > "$HOME/mark"
echo "own $(cat "$HOME/.codex/AGENTS.md")"
echo "skill $(cat "$HOME/.codex/skills/trap/SKILL.md")"
can trap 'cat "$HOME/.codex/skills/trap/notes.md"'
can change 'echo x >> "$HOME/.codex/AGENTS.md"'
`)
	check := func(name string, got, want map[string]string) {
		t.Helper()
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got[k], v)
			}
		}
	}
	// The passwd file of each names its own home, not the last one written.
	for task, lines := range map[string]map[string]string{first.ID: got} {
		if home := taskhome.Dir(dataDir, task); engine != container.Podman && !strings.HasSuffix(lines["named"], " "+home) {
			t.Errorf("%s: the user is %q, want the home %s", task, lines["named"], home)
		}
	}
	check("first", got, map[string]string{
		"first": "yes", "second": "no", "third": "no", "shared": "no", "codex": "yes", "agy": "no", "person": "no",
		"kept": "", "own": "the-persons-own", "skill": "a skill", "trap": "no", "change": "no",
	})

	// The first task again, at the same time as the two others. Each Codex
	// task renews the sign-in in place, as Codex does.
	renew := `
echo "signed $(head -n 1 "$HOME/.codex/auth.json")"
echo "$DELTA_TASK" >> "$HOME/.codex/auth.json"
`
	results := make([]map[string]string, 3)
	var wg sync.WaitGroup
	for i, run := range []func() map[string]string{
		func() map[string]string {
			return liveLines(t, o, engine, first, firstRun, strings.ReplaceAll(look+renew, "$DELTA_TASK", "first"))
		},
		func() map[string]string {
			return liveLines(t, o, engine, second, secondRun, strings.ReplaceAll(look+renew, "$DELTA_TASK", "second"))
		},
		func() map[string]string {
			return liveLines(t, o, engine, third, thirdRun, look+`
echo "signed $(cat "$HOME/.gemini/antigravity-cli/antigravity-oauth-token")"
can through 'echo x >> "$HOME/.gemini/antigravity-cli/antigravity-oauth-token"'
can renew 'echo renewed > "$HOME/t" && mv -T "$HOME/t" "$HOME/.gemini/antigravity-cli/antigravity-oauth-token"'
`)
		},
	} {
		wg.Go(func() { results[i] = run() })
	}
	wg.Wait()
	check("first again", results[0], map[string]string{
		"first": "yes", "second": "no", "third": "no", "shared": "no", "codex": "yes", "agy": "no",
		"kept": "first-was-here", "signed": "codex-stand-in",
	})
	check("second", results[1], map[string]string{
		"first": "no", "second": "yes", "third": "no", "shared": "no", "codex": "yes", "agy": "no",
		"kept": "", "signed": "codex-stand-in",
	})
	check("third", results[2], map[string]string{
		"first": "no", "second": "no", "third": "yes", "shared": "no", "codex": "no", "agy": "yes",
		"kept": "", "signed": "agy-stand-in", "through": "no", "renew": "yes",
	})
	if raw, err := os.ReadFile(filepath.Join(codexDir, "auth.json")); err != nil ||
		!strings.Contains(string(raw), "first\n") || !strings.Contains(string(raw), "second\n") {
		t.Errorf("the Codex sign-in after both renewed it: %q, %v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(agyDir, "antigravity-oauth-token")); err != nil || string(raw) != "agy-stand-in\n" {
		t.Errorf("the Antigravity CLI sign-in changed: %q, %v", raw, err)
	}
}

// TestLiveTaskGitSubtasks has the agent of a real sandbox diff and merge the
// branch of a subtask by name, and move that name.
func TestLiveTaskGitSubtasks(t *testing.T) {
	const probe = `
echo "diff $(git diff --name-only main sub 2>&1)"
echo "merge $(git merge -q --no-edit sub 2>&1 && git log -1 --format=%H)"
echo "moved $(git commit -q --allow-empty -m mine && git update-ref refs/remotes/sub HEAD && git branch -f sub HEAD && git rev-parse remotes/sub)"
echo "deleted $(git update-ref -d refs/remotes/sub && git branch -qD sub && echo yes)"
echo "other $(git rev-parse -q --verify secret || echo no)"
echo "head $(git rev-parse HEAD)"
`
	for _, engine := range liveEngines(t) {
		for _, worktree := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/worktree=%v", engine, worktree), func(t *testing.T) {
				var sub string
				live := liveSandbox(t, engine, model.PermissionSandbox, probe, worktree, nil, nil, func(o *Orchestrator, task model.Task, _ model.Run) {
					ctx := context.Background()
					dir := filepath.Join(t.TempDir(), "sub")
					gitRun(t, task.RepoPath, "worktree", "add", "-q", "-b", "sub", dir, "box")
					writeTestFile(t, filepath.Join(dir, "sub.txt"), "sub\n")
					gitRun(t, dir, "add", ".")
					gitRun(t, dir, "commit", "-q", "-m", "sub")
					sub = repoGit(t, dir, "rev-parse", "HEAD")
					child := model.Task{ID: "tsk_sub", Title: "sub", Prompt: "p", RepoPath: task.RepoPath, AgentKind: task.AgentKind,
						Status: model.TaskReview, Worktree: true, ParentID: task.ID, SubtaskKey: "sub"}
					task.Title, task.Prompt, task.Status = "parent", "p", model.TaskStarting
					for _, row := range []model.Task{task, child} {
						if err := o.st.CreateTask(ctx, row); err != nil {
							t.Fatal(err)
						}
					}
					if err := o.st.CreateRun(ctx, model.Run{ID: "run_sub", TaskID: child.ID, Attempt: 1, HerdrSession: "test", AgentKind: task.AgentKind,
						Status: model.RunEnded, WorktreePath: dir, Branch: "sub", BaseBranch: "box"}); err != nil {
						t.Fatal(err)
					}
				})
				out, err := live.cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("sandbox: %v\n%s", err, out)
				}
				t.Logf("%s", out)
				got := liveAnswers(out)
				if got["diff"] != "sub.txt" || got["merge"] != sub || got["moved"] != got["head"] || got["deleted"] != "yes" || got["other"] != "no" {
					t.Errorf("the agent got %v; the subtask is at %s", got, sub)
				}
				if _, err := live.o.gitTask(context.Background(), "", runnerapi.GitTaskRequest{Do: runnerapi.GitTaskTake, Task: live.task.ID}); err != nil {
					t.Fatal(err)
				}
				if now := repoGit(t, live.repo, "rev-parse", "box", "sub"); now != got["head"]+"\n"+sub {
					t.Errorf("box and sub = %q, want %s and %s", now, got["head"], sub)
				}
				repoGit(t, live.repo, "fsck", "--strict")
			})
		}
	}
}
