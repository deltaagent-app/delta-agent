//go:build linux

package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/mcp/mcptest"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// liveModel stands in for the model behind an agent CLI, in the four protocols
// they speak. It calls the tool good of the connection notes as a model does
// that is told of it by name only, looking it up first where the CLI wants
// that, and then ends its turn.
type liveModel struct {
	mu   sync.Mutex
	log  []string
	last string
}

func (m *liveModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	m.mu.Lock()
	m.log = append(m.log, r.Method+" "+r.URL.Path)
	if len(body) > len(m.last) {
		m.last = body
	}
	m.mu.Unlock()
	// Requests beside the conversation, such as for its title, name no tool.
	offered, looked, done := strings.Contains(body, "notes"), strings.Contains(body, "call_look"), strings.Contains(body, "call_good")
	send := func(events ...string) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			if name := regexp.MustCompile(`^\{"type":"([^"]+)"`).FindStringSubmatch(e); name != nil {
				_, _ = fmt.Fprintf(w, "event: %s\n", name[1])
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", e)
		}
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/messages"): // Claude Code
		block, delta, stop := `{"type":"text","text":""}`, `{"type":"text_delta","text":"finished"}`, "end_turn"
		use := func(id, name, input string) {
			quoted, _ := json.Marshal(input)
			block, delta, stop = `{"type":"tool_use","id":"`+id+`","name":"`+name+`","input":{}}`, `{"type":"input_json_delta","partial_json":`+string(quoted)+`}`, "tool_use"
		}
		switch {
		case !offered || done:
		case looked:
			use("call_good", "mcp__notes__good", `{}`)
		default:
			use("call_look", "ToolSearch", `{"query":"select:mcp__notes__good","max_results":1}`)
		}
		send(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":`+block+`}`,
			`{"type":"content_block_delta","index":0,"delta":`+delta+`}`, `{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"`+stop+`","stop_sequence":null},"usage":{"output_tokens":1}}`, `{"type":"message_stop"}`)
	case strings.HasSuffix(r.URL.Path, "/responses"): // Codex
		item := `{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"finished"}]}`
		switch {
		case !offered || done:
		case looked:
			item = `{"type":"function_call","id":"f2","call_id":"call_good","name":"good","namespace":"mcp__notes","arguments":"{}"}`
		default:
			item = `{"type":"tool_search_call","call_id":"call_look","execution":"client","arguments":{"query":"notes good","limit":5}}`
		}
		send(`{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","output_index":0,"item":`+item+`}`,
			`{"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
	case strings.HasSuffix(r.URL.Path, "/chat/completions"): // OpenCode
		delta, stop := `{"role":"assistant","content":"finished"}`, "stop"
		if offered && !done {
			delta, stop = `{"role":"assistant","tool_calls":[{"index":0,"id":"call_good","type":"function","function":{"name":"execute","arguments":"{\"code\":\"return await tools.notes.good({})\"}"}}]}`, "tool_calls"
		}
		send(`{"id":"x","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":`+delta+`,"finish_reason":null}]}`,
			`{"id":"x","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"`+stop+`"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, `[DONE]`)
	case strings.Contains(r.URL.Path, "enerateContent"): // Antigravity CLI
		part := `{"text":"finished"}`
		if offered && !strings.Contains(body, "functionResponse") {
			part = `{"functionCall":{"name":"call_mcp_tool","args":{"ServerName":"notes","ToolName":"good","Arguments":{}}}}`
		}
		answer := `{"candidates":[{"index":0,"content":{"role":"model","parts":[` + part + `]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`
		if strings.Contains(r.URL.Path, "stream") {
			send(answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}
}

// TestLiveConnectionCLIs has the agent CLIs that CONNECTION_LIVE_CLIS names
// (paths, with commas between) call a connection's tool from a bubblewrap
// sandbox, as a task starts them. Model and MCP server are local stand-ins and
// no sign-in of this machine is used:
//
//	CONNECTION_LIVE_CLIS=$(command -v claude) go test -v -run TestLiveConnectionCLIs ./internal/orchestrator
func TestLiveConnectionCLIs(t *testing.T) {
	paths := os.Getenv("CONNECTION_LIVE_CLIS")
	if paths == "" {
		t.Skip("set CONNECTION_LIVE_CLIS to the paths of agent CLIs to run them")
	}
	for _, path := range strings.Split(paths, ",") {
		t.Run(filepath.Base(path), func(t *testing.T) { testLiveConnectionCLI(t, path) })
	}
}

func testLiveConnectionCLI(t *testing.T, path string) {
	kind, ctx, secret := filepath.Base(path), context.Background(), strings.ToLower(rand.Text()[:16])
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	// The model is on the run's gateway too, where no proxy is in between.
	brain := &liveModel{}
	srv := mcptest.New(t, secret, mcptest.Tool{Name: "good", Description: "Reads the notes.", Result: "good-done"})

	o, dataDir := liveServer(t, liveBubblewrap, nil)
	tools := liveToolAPI(o)
	o.SetContainerAPI(func(taskID string) http.Handler {
		mux := http.NewServeMux()
		mux.Handle("/api/", tools(taskID))
		mux.Handle("/", brain)
		return mux
	})
	bin := t.TempDir()
	if err := os.Symlink(real, filepath.Join(bin, kind)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := sandboxHome{}
	switch kind {
	case transcript.AgentCodex:
		signInFile(t, dataDir, kind, "auth.json")
		home = sandboxHome{Own: true, SignIn: model.SandboxWrite}
	case transcript.AgentAgy:
		signInFile(t, dataDir, kind, "antigravity-oauth-token")
		home = sandboxHome{Own: true, SignIn: model.SandboxRead}
	}
	repo := newGitRepo(t)
	p, err := o.st.CreateProject(ctx, model.Project{Name: "Live", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	conn := mustCreateConnection(t, o, ConnectionInput{Name: ptr("notes"), Kind: ptr("mcp"), Transport: ptr("http"),
		URL: ptr(srv.URL), Headers: map[string]*string{"Authorization": ptr("Bearer " + secret)}})
	decideTools(t, o, p.ID, conn.ID, ToolSettingInput{Tool: "good", Setting: model.ToolAllow})
	recipe, err := sandboxRecipe(model.PermissionAsk, combineSandbox(o.conf(), model.SandboxSettings{}, nil),
		sandboxTask{AgentKind: kind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "tsk_live_" + kind, ProjectID: p.ID, Title: "x", Prompt: "x", RepoPath: repo, AgentKind: kind,
		Status: model.TaskRunning, PermissionMode: model.PermissionAsk}
	run := model.Run{ID: "run_" + task.ID, TaskID: task.ID, AgentKind: kind, PermissionMode: model.PermissionAsk, Sandbox: recipe,
		Attempt: 1, Status: model.RunRunning, StartedAt: time.Now()}
	if err := o.st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}

	conns := o.prepareConnectionsOn(ctx, o.localHost().forRun(run), task, run)
	if !slices.Equal(conns.loaded, []string{"notes"}) {
		t.Fatalf("connections = %+v", conns)
	}
	scope, err := o.prepareRunScope(ctx, o.localHost().forRun(run), task, run)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.ensureBox(ctx, scope.Box); err != nil {
		t.Fatal(err)
	}
	perm := agyToolsLaunch(o.runPermissionLaunch(run), run)
	args := slices.Concat(perm.Args, conns.args)
	env := map[string]string{envPlatformURL: scope.Box.APIURL, envPlatformToken: "plt_run_live", envPlatformTask: task.ID}
	switch kind {
	case transcript.AgentClaude:
		args = append([]string{"-p", "Use the tool."}, args...)
		env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_API_KEY"] = scope.Box.APIURL, "stand-in"
	case transcript.AgentCodex:
		args = slices.Concat([]string{"exec", "--skip-git-repo-check", "-c", `model_provider="s"`, "-c", `model_providers.s.name="s"`,
			"-c", `model_providers.s.base_url="` + scope.Box.APIURL + `/v1"`}, conns.args, []string{"Use the tool."})
	case transcript.AgentOpenCode:
		cfg := opencodeGatewayConfig(opencodePermissionConfig(model.PermissionAsk), conns)
		env["OPENCODE_CONFIG_CONTENT"] = `{"provider":{"s":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"` + scope.Box.APIURL +
			`/v1","apiKey":"x"},"models":{"m":{}}}},` + cfg[1:]
		args = []string{"run", "--standalone", "-m", "s/m", "Use the tool."}
	case transcript.AgentAgy:
		args = append([]string{"-p", "Use the tool.", "--no-server"}, args...)
		// The stand-in's settings, beside those of the launch.
		if i := slices.Index(args, "--settings"); i > 0 {
			args[i+1] = `{"modelProvider":"gemini",` + args[i+1][1:]
		}
		env["GEMINI_API_KEY"], env["GOOGLE_GEMINI_BASE_URL"] = "stand-in", scope.Box.APIURL
	}
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, filepath.Join(scope.Dir, kind), args...)
	names := []string{}
	cmd.Env = os.Environ()
	for k, v := range env {
		names, cmd.Env = append(names, k), append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, envPlatformAgentEnv+"="+strings.Join(names, ","))
	cmd.Dir, cmd.WaitDelay = repo, 5*time.Second
	out, runErr := cmd.CombinedOutput()
	t.Logf("%v\n%.3000s", runErr, out)
	brain.mu.Lock()
	defer brain.mu.Unlock()
	if calls := srv.Calls(); len(calls) != 1 || !strings.Contains(brain.last, "good-done") {
		said := []string{}
		for _, at := range regexp.MustCompile(`functionResponse|call_(look|good)`).FindAllStringIndex(brain.last, 12) {
			said = append(said, brain.last[max(0, at[0]-100):min(len(brain.last), at[1]+1200)])
		}
		t.Errorf("the MCP server got %+v in %d requests; the model got %v, which says of notes: %q", calls, len(srv.Headers()), brain.log, said)
	}
	if strings.Contains(string(out)+brain.last, secret) {
		t.Error("the token reached the agent")
	}
}
