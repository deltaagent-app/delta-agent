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
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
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
			t.Cleanup(func() { o.closeContainerGateways() })
			got := liveSandboxRun(t, o, task, run, probe)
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

// liveSandboxRun runs probe in the run's own container in place of its agent
// and returns its lines, by their first word.
func liveSandboxRun(t *testing.T, o *Orchestrator, task model.Task, run model.Run, probe string) map[string]string {
	t.Helper()
	got := map[string]string{}
	scope, err := o.prepareRunScope(context.Background(), o.localHost(), task, run)
	if err != nil {
		t.Errorf("%s: %v", run.ID, err)
		return got
	}
	body, err := os.ReadFile(filepath.Join(scope.Dir, run.AgentKind))
	if err != nil {
		t.Errorf("%s: %v", run.ID, err)
		return got
	}
	script := strings.Replace(string(body), "'"+run.AgentKind+`' "$@"`, `/bin/sh -c "$LIVE_PROBE"`, 1)
	script = strings.Replace(script, " '-t'", "", 1)
	if script == string(body) {
		t.Errorf("no agent to replace in the wrapper:\n%s", body)
		return got
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "LIVE_PROBE="+probe, envPlatformURL+"="+scope.Container.APIURL,
		envPlatformAgentEnv+"="+envPlatformURL, "GIT_AUTHOR_NAME=x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("%s: container: %v\n%s", run.ID, err, out)
	}
	t.Logf("%s:\n%s", run.ID, out)
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok {
			got[k] = strings.TrimSpace(v)
		}
	}
	return got
}

// TestLiveSandboxRecipeHomes starts real containers of three tasks, two of
// one agent at once and one of another, and looks at what each sees of the
// others' homes and sign-ins. The sign-ins are stand-ins.
func TestLiveSandboxRecipeHomes(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to run real containers")
	}
	dataDir := t.TempDir()
	base := containerConfig(t, dataDir)
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		base(c)
		c.Container.Runtime = engine
		c.Container.Image = os.Getenv("CONTAINER_LIVE_IMAGE")
	})
	o.SetContainerAPI(func(string) http.Handler { return http.NotFoundHandler() })
	t.Cleanup(func() { o.closeContainerGateways() })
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
		recipe, err := sandboxRecipe(model.PermissionAsk, sandboxProject{Limits: sandboxLimits(o.conf())},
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
echo "kept $(cat "$HOME/mark" 2>/dev/null)"
`
	got := liveSandboxRun(t, o, first, firstRun, look+`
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
			return liveSandboxRun(t, o, first, firstRun, strings.ReplaceAll(look+renew, "$DELTA_TASK", "first"))
		},
		func() map[string]string {
			return liveSandboxRun(t, o, second, secondRun, strings.ReplaceAll(look+renew, "$DELTA_TASK", "second"))
		},
		func() map[string]string {
			return liveSandboxRun(t, o, third, thirdRun, look+`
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
