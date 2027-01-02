//go:build unix

package orchestrator

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/mcp/mcptest"
	"deltaagent.app/delta-agent/internal/model"
)

// liveToolAPI stands in for the API's routes of connections (internal/api,
// which tests who may call them).
func liveToolAPI(o *Orchestrator) func(string) http.Handler {
	return func(taskID string) http.Handler {
		agent, mux := AgentCaller(taskID), http.NewServeMux()
		fail := func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusForbidden) }
		mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "healthy") })
		mux.HandleFunc("POST /api/tasks/{id}/mcp/{connection}", func(w http.ResponseWriter, r *http.Request) {
			name, b, err := o.TaskTools(r.Context(), agent, r.PathValue("id"), r.PathValue("connection"))
			if err != nil {
				fail(w, err)
				return
			}
			mcp.Serve(w, r, name, b)
		})
		mux.HandleFunc("GET /api/tasks/{id}/connections/{connection}/values/{variable}", func(w http.ResponseWriter, r *http.Request) {
			v, err := o.ReadTaskConnection(r.Context(), agent, r.PathValue("id"), r.PathValue("connection"), r.PathValue("variable"))
			if err != nil {
				fail(w, err)
				return
			}
			_, _ = io.WriteString(w, v)
		})
		return mux
	}
}

// TestLiveSandboxConnections lets a real sandbox use its connections, and
// looks for their tokens in everything it has. The MCP servers are local: one
// over HTTP, and one program, which looks around in the sandbox of its own.
// Engines as for TestLiveSandboxRecipe.
func TestLiveSandboxConnections(t *testing.T) {
	// The pattern does not match itself: the probe is in the environment.
	mark := strings.ToLower(rand.Text()[:12])
	token, programToken, apiToken, oldToken := mark+"-notes", mark+"-files", mark+"-stats", mark+"-older"
	pattern := mark + "[-]"
	const script = `
rpc() { curl -s -H 'Content-Type: application/json' -d "$2" "$DELTA_AGENT_URL/api/tasks/$LIVE_TASK/mcp/$1" | tr '\n' ' '; }
call() { rpc "$1" '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"'"$2"'","arguments":{}}}'; }
echo "list $(rpc $LIVE_NOTES '{"jsonrpc":"2.0","id":1,"method":"tools/list"}')"
echo "good $(call $LIVE_NOTES good)"
echo "bad $(call $LIVE_NOTES bad)"
echo "batch $(rpc $LIVE_NOTES '[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"good"}},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bad"}}]')"
echo "peek $(call $LIVE_FILES peek)"
echo "direct $(curl -s --noproxy '' -m 10 -o /dev/null -w '%{http_code}' http://LIVE_MCP_HOST/)"
echo "loose $(curl -s --noproxy '*' -m 5 -o /dev/null -w '%{http_code}' http://LIVE_MCP_HOST/)"
echo "stats $(curl -s "$DELTA_AGENT_URL/api/tasks/$LIVE_TASK/connections/stats/values/STATS_KEY")"
echo "env $(env | grep -c 'PATTERN')"
echo "procs $(cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n' | grep -c 'PATTERN')"
echo "seen $(ls /proc | grep -c '^[0-9]')"
echo "files $(grep -rIl 'PATTERN' "$HOME" "$PWD" /tmp /run /var /etc /home /root 2>/dev/null | tr '\n' ' ')"
echo "canary $(printf '%s-%s' "$LIVE_MARK" x > "$HOME/canary"; grep -rIl 'PATTERN' "$HOME" 2>/dev/null | wc -l)"
echo "gateways $(find / -xdev -path '*/container/gw/*' -maxdepth 8 2>/dev/null | grep -v "$LIVE_RUN" | head -n 3 | tr '\n' ' ')"
`
	// What the program sees: its own token, and nothing of the task.
	look := `echo "token=$FILES_KEY"; echo "home=$HOME"; echo x > "$HOME/kept" && echo wrote; ` +
		`ls LIVE_REPO >/dev/null 2>&1 && echo sees-the-workspace; ` +
		`curl -s -m 5 --noproxy '' http://127.0.0.1:28789/api/health | grep -q healthy && echo reaches-the-api; ` +
		`curl -s -m 5 --noproxy '' http://LIVE_MCP_HOST/ -o /dev/null -w 'private=%{http_code}'; echo; env | grep -c DELTA_AGENT_TOKEN`
	for _, engine := range liveEngines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			srv := mcptest.New(t, token, mcptest.Tool{Name: "good", Result: "good-done"}, mcptest.Tool{Name: "bad", Result: "bad-done"})
			at, _ := url.Parse(srv.URL)
			probe := strings.NewReplacer("PATTERN", pattern, "LIVE_MCP_HOST", at.Host).Replace(script)
			var notes, files *model.Connection
			runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
			slice := func(c *config.Config) { c.TaskScope.Slice = "platform-test.slice" }
			live := liveSandbox(t, engine, model.PermissionSandbox, probe, false, nil, slice, func(o *Orchestrator, task model.Task, run model.Run) {
				if engine == liveBubblewrap {
					// A program needs the user manager, which liveServer hides.
					// Without one it runs with limits switched off.
					t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
					if run, _ := TaskScopeRunner(); run == "" {
						setConfig(o, func(c *config.Config) { c.TaskScope.Enabled = boolp(false) })
					}
				}
				o.SetContainerAPI(liveToolAPI(o))
				p, err := o.st.CreateProject(ctx, model.Project{Name: "Live", Path: task.RepoPath})
				if err != nil {
					t.Fatal(err)
				}
				// What a project without the sandbox left in the shared home.
				writeTestFile(t, filepath.Join(o.conf().Container.Home, ".local", "state", "platform", "connections", "prj_x", "claude.json"), oldToken)
				notes = mustCreateConnection(t, o, ConnectionInput{Name: ptr("notes"), Kind: ptr("mcp"), Transport: ptr("http"),
					URL: ptr(srv.URL), Headers: map[string]*string{"Authorization": ptr("Bearer " + token)}})
				command, args := mcptest.Program(strings.NewReplacer("LIVE_REPO", task.RepoPath, "LIVE_MCP_HOST", at.Host).Replace(look))
				files = mustCreateConnection(t, o, ConnectionInput{Name: ptr("files"), Kind: ptr("mcp"), Transport: ptr("stdio"),
					Command: &command, Args: &args, Env: map[string]*string{"FILES_KEY": ptr(programToken)}})
				mustCreateConnection(t, o, ConnectionInput{Name: ptr("stats"), Kind: ptr("api"), Env: map[string]*string{"STATS_KEY": ptr(apiToken)}})
				decideTools(t, o, p.ID, notes.ID, ToolSettingInput{Tool: "good", Setting: model.ToolAllow})
				decideTools(t, o, p.ID, files.ID, ToolSettingInput{Tool: "peek", Setting: model.ToolAllow})
				task.ProjectID, task.Title, task.Prompt = p.ID, "x", "x"
				task.Status, task.PermissionMode = model.TaskRunning, model.PermissionSandbox
				run.Attempt, run.Status, run.StartedAt = 1, model.RunRunning, time.Now()
				if err := o.st.CreateTask(ctx, task); err != nil {
					t.Fatal(err)
				}
				if err := o.st.CreateRun(ctx, run); err != nil {
					t.Fatal(err)
				}
			})
			vars := map[string]string{"LIVE_TASK": live.task.ID, "LIVE_RUN": "run_" + live.task.ID, "LIVE_NOTES": notes.ID, "LIVE_FILES": files.ID, "LIVE_MARK": mark}
			names := []string{envPlatformURL, "LIVE_PROBE"}
			for k, v := range vars {
				names = append(names, k)
				live.cmd.Env = append(live.cmd.Env, k+"="+v)
			}
			live.cmd.Env = append(live.cmd.Env, envPlatformAgentEnv+"="+strings.Join(names, ","))
			// What the machine sees of the program while it runs.
			commands := make(chan string, 1)
			stop := make(chan struct{})
			go func() {
				all := ""
				for {
					lines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
					for _, f := range lines {
						if raw, _ := os.ReadFile(f); strings.Contains(string(raw), mark+"-") {
							all += strings.ReplaceAll(string(raw), "\x00", " ") + "\n"
						}
					}
					select {
					case <-stop:
						commands <- all
						return
					case <-time.After(50 * time.Millisecond):
					}
				}
			}()
			out, err := live.cmd.CombinedOutput()
			close(stop)
			t.Logf("\n%s", out)
			if err != nil {
				t.Fatal(err)
			}
			if argv := <-commands; argv != "" {
				t.Errorf("a token in a command line: %s", argv)
			}
			got := liveAnswers(out)
			for name, want := range map[string]string{
				"good": "good-done", "bad": "does not allow the tool bad", "peek": "wrote", "batch": "-32600",
				"direct": "403", "loose": "000", "env": "0", "procs": "0", "canary": "1", "stats": "not allow",
			} {
				if !strings.Contains(got[name], want) {
					t.Errorf("%s = %q, want %q", name, got[name], want)
				}
			}
			for name, never := range map[string][]string{
				"list": {`"bad"`}, "peek": {programToken, "sees-the-workspace", "reaches-the-api", "private=200", "FILES_KEY"},
			} {
				for _, text := range never {
					if got[name] == "" || strings.Contains(got[name], text) {
						t.Errorf("%s = %q, with %q", name, got[name], text)
					}
				}
			}
			for _, name := range []string{"files", "gateways"} {
				if got[name] != "" {
					t.Errorf("%s: %s", name, got[name])
				}
			}
			for _, secret := range []string{token, programToken, apiToken, oldToken} {
				if strings.Contains(string(out), secret) {
					t.Errorf("%s came out of the sandbox", secret)
				}
			}
			if calls := srv.Calls(); len(calls) != 1 || calls[0].Tool != "good" {
				t.Errorf("the server got %+v", calls)
			}
			home, _ := live.o.toolProgramHome(projectOf(t, live.o, live.task.ID), *files)
			if _, err := os.Stat(filepath.Join(home, "kept")); err != nil {
				t.Errorf("the program's home does not stay: %v", err)
			}
			// The program ends with its links.
			live.o.closeTools()
			if running := toolGatewayKeys(live.o); len(running) > 0 {
				t.Errorf("gateways of ended programs: %v", running)
			}
		})
	}
}

func projectOf(t *testing.T, o *Orchestrator, taskID string) string {
	t.Helper()
	task, err := o.st.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	return task.ProjectID
}

func toolGatewayKeys(o *Orchestrator) []string {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	var keys []string
	for key := range o.ctr.gateways {
		if strings.HasPrefix(key, toolGatewayPrefix) {
			keys = append(keys, key)
		}
	}
	return slices.Sorted(slices.Values(keys))
}
