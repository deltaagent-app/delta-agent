package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

type recordedReq struct {
	Method  string
	URI     string
	Path    string
	Auth    string
	Project string
	Body    map[string]any
}

type fakeAPIServer struct {
	mu          sync.Mutex
	requests    []recordedReq
	rubricBlock bool
	dialogStale bool
	humanGate   bool
	imageBytes  []byte
}

func (f *fakeAPIServer) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("invalid JSON request %s %s: %v", r.Method, r.URL.Path, err)
			}
		}
		f.mu.Lock()
		f.requests = append(f.requests, recordedReq{
			Method:  r.Method,
			URI:     r.URL.RequestURI(),
			Path:    r.URL.Path,
			Auth:    r.Header.Get("Authorization"),
			Project: r.Header.Get("X-Platform-Project"),
			Body:    body,
		})
		rubricBlock := f.rubricBlock
		dialogStale := f.dialogStale
		humanGate := f.humanGate
		img := f.imageBytes
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		key := r.Method + " " + r.URL.Path
		switch key {
		case "GET /api/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": []model.Project{
				{ID: "prj_atlas", Name: "Atlas", Path: "/work/atlas"},
				{ID: "prj_borealis", Name: "Borealis", Path: "/work/borealis", Archived: true},
			}})
		case "POST /api/tasks":
			title, _ := body["title"].(string)
			prompt, _ := body["prompt"].(string)
			proj, _ := body["project_id"].(string)
			agent, _ := body["agent_kind"].(string)
			if agent == "" {
				agent = "claude"
			}
			if id, _ := body["profile_id"].(string); id != "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"invalid","message":"named agents were archived and take no new work"}}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.TaskView{
				Task: model.Task{ID: "tsk_new", ProjectID: proj, Title: title, Prompt: prompt, AgentKind: agent, Status: model.TaskQueued},
			})
		case "GET /api/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": []model.TaskSummary{
				{
					ID:        "tsk_1",
					ProjectID: "prj_atlas",
					Title:     "Fix parser",
					AgentKind: "claude",
					Status:    model.TaskNeedsInput,
					Issue:     &model.IssueRef{ID: "iss_1", Identifier: "ATL-7", Title: "Parser bug"},
				},
				{
					ID:        "tsk_2",
					ProjectID: "prj_atlas",
					Title:     "Refactor queue",
					AgentKind: "codex",
					Status:    model.TaskQueued,
					QueueHold: &model.QueueHold{Reason: "usage_exhausted", Kind: "codex"},
				},
			}})
		case "GET /api/tasks/tsk_1":
			_ = json.NewEncoder(w).Encode(model.TaskView{
				Task: model.Task{
					ID:             "tsk_1",
					ProjectID:      "prj_atlas",
					Title:          "Fix parser",
					Prompt:         "Add regression tests.",
					RepoPath:       "/work/atlas",
					AgentKind:      "claude",
					AgentModel:     "sonnet",
					PermissionMode: model.PermissionEdit,
					Status:         model.TaskNeedsInput,
					Rubric:         []string{"Tests pass"},
				},
				Issue:        &model.IssueRef{ID: "iss_1", Identifier: "ATL-7", Title: "Parser bug"},
				RubricChecks: []model.RubricCheck{{Position: 0, State: "open"}},
				Checks:       []model.CheckRun{{Name: "unit", Status: "pass"}},
				Subtasks:     []model.SubtaskSummary{{ID: "tsk_sub", Key: "docs", Title: "Update docs", Status: model.TaskDone}},
				Dialog: &model.Dialog{
					ID:         "dlg_abc",
					Title:      "Bash command",
					Question:   "Proceed?",
					Context:    "go test ./...",
					Cancelable: true,
					Options: []model.DialogOption{
						{Index: 0, Label: "Yes", Hotkey: "y"},
						{Index: 1, Label: "Type feedback", Input: true},
					},
				},
			})
		case "GET /api/tasks/tsk_1/conversation":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []model.Message{{ID: "msg_1", Role: "assistant", Content: "Running tests now."}},
				"cursor":   int64(1),
			})
		case "POST /api/tasks/tsk_1/messages":
			_ = json.NewEncoder(w).Encode(model.TaskView{
				Task: model.Task{ID: "tsk_1", Title: "Fix parser", Status: model.TaskRunning, AgentKind: "claude"},
			})
		case "POST /api/tasks/tsk_1/answer":
			if humanGate {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"human_gate","message":"human decision"}}`))
				return
			}
			if dialogStale {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"dialog_changed","message":"dialog changed"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(model.TaskView{
				Task: model.Task{ID: "tsk_1", Title: "Fix parser", Status: model.TaskRunning, AgentKind: "claude"},
			})
		case "POST /api/tasks/tsk_1/stop":
			_ = json.NewEncoder(w).Encode(model.TaskView{
				Task: model.Task{ID: "tsk_1", Title: "Fix parser", Status: model.TaskStopped, AgentKind: "claude"},
			})
		case "POST /api/tasks/tsk_1/done":
			if humanGate {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"human_gate","message":"human decision"}}`))
				return
			}
			force, _ := body["force"].(bool)
			if rubricBlock && !force {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"rubric_incomplete","message":"rubric open"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(model.TaskView{
				Task: model.Task{ID: "tsk_1", Title: "Fix parser", Status: model.TaskDone, AgentKind: "claude"},
			})
		case "POST /api/issues":
			title, _ := body["title"].(string)
			status, _ := body["status"].(string)
			if status == "" {
				status = string(model.IssueBacklog)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.IssueDetail{
				Issue: model.Issue{ID: "iss_9", Identifier: "ATL-9", Title: title, Status: model.IssueStatus(status)},
			})
		case "GET /api/issues":
			_ = json.NewEncoder(w).Encode(orchestrator.IssueList{
				Issues: []model.Issue{
					{ID: "iss_1", Identifier: "ATL-7", Title: "Parser bug", Status: model.IssueTodo, Priority: model.PriorityHigh, Labels: []string{"bug"}},
				},
				Counts: map[model.IssueStatus]int{model.IssueTodo: 1},
			})
		case "GET /api/artifacts", "GET /api/tasks/tsk_1/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": []model.ArtifactSummary{
				{ID: "art_html", ProjectID: "prj_atlas", Type: model.ArtifactTypeHTML, Title: "Report", Description: "Summary"},
				{ID: "art_img", ProjectID: "prj_atlas", Type: model.ArtifactTypeImage, Title: "Diagram", MIME: "image/png"},
			}})
		case "GET /api/artifacts/art_html":
			_ = json.NewEncoder(w).Encode(model.Artifact{
				ID: "art_html", ProjectID: "prj_atlas", Type: model.ArtifactTypeHTML, Title: "Report", HTML: "<h1>Hello</h1>",
			})
		case "GET /api/artifacts/art_img":
			_ = json.NewEncoder(w).Encode(model.Artifact{
				ID: "art_img", ProjectID: "prj_atlas", Type: model.ArtifactTypeImage, Title: "Diagram", MIME: "image/png", SizeBytes: len(img),
			})
		case "GET /api/artifacts/art_img/raw":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(img)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
		}
	})
}

func (f *fakeAPIServer) last() recordedReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1]
}

func newTestAPICLI(t *testing.T, env map[string]string, stdin string) (*fakeAPIServer, apiCLI, *bytes.Buffer, *bytes.Buffer, string) {
	t.Helper()
	fake := &fakeAPIServer{imageBytes: []byte{0x89, 'P', 'N', 'G'}}
	srv := httptest.NewServer(fake.handler(t))
	t.Cleanup(srv.Close)
	stateFile := filepath.Join(t.TempDir(), "cli.json")
	var out, errOut bytes.Buffer
	e := map[string]string{"DELTA_AGENT_URL": srv.URL}
	for k, v := range env {
		e[k] = v
	}
	cli := apiCLI{
		getenv: func(k string) string { return e[k] },
		in:     strings.NewReader(stdin),
		out:    &out,
		errOut: &errOut,
		loadConfig: func(string) (config.Config, error) {
			cfg := config.Defaults()
			cfg.Server.Token = "cfg-tok"
			return cfg, nil
		},
		statePath: func(string) (string, error) { return stateFile, nil },
		client:    srv.Client(),
	}
	return fake, cli, &out, &errOut, stateFile
}

func TestCLIProjectListAndUse(t *testing.T) {
	fake, cli, out, errOut, stateFile := newTestAPICLI(t, nil, "")

	if code := cli.runProject([]string{"use", "atlas"}); code != 0 {
		t.Fatalf("project use = %d: %s", code, errOut)
	}
	if !strings.Contains(out.String(), "Atlas (prj_atlas)") {
		t.Fatalf("project use output = %q", out.String())
	}
	info, err := os.Stat(stateFile)
	if err != nil {
		t.Fatalf("stat cli.json: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cli.json mode = %o, want 0600", info.Mode().Perm())
	}

	out.Reset()
	if code := cli.runProject([]string{"list", "--archived"}); code != 0 {
		t.Fatalf("project list = %d: %s", code, errOut)
	}
	if !strings.Contains(fake.last().URI, "include_archived=1") {
		t.Fatalf("URI = %q", fake.last().URI)
	}
	if !strings.Contains(out.String(), "*  prj_atlas") || !strings.Contains(out.String(), "Borealis (archived)") {
		t.Fatalf("project list output:\n%s", out.String())
	}

	out.Reset()
	if code := cli.runProject([]string{"use", "--json"}); code != 0 {
		t.Fatalf("project use --json = %d: %s", code, errOut)
	}
	var cur map[string]any
	if err := json.Unmarshal(out.Bytes(), &cur); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cur["project_id"] != "prj_atlas" || cur["source"] != "saved" {
		t.Fatalf("current = %+v", cur)
	}

	// Saved project does not leak to a different server URL.
	out.Reset()
	if code := cli.runProject([]string{"use", "--url", "http://other.example:8789", "--json"}); code != 0 {
		t.Fatalf("project use other url = %d: %s", code, errOut)
	}
	if err := json.Unmarshal(out.Bytes(), &cur); err != nil || cur["project_id"] != "" {
		t.Fatalf("other url current = %+v, err=%v", cur, err)
	}

	out.Reset()
	if code := cli.runProject([]string{"use", "--clear"}); code != 0 {
		t.Fatalf("project use --clear = %d: %s", code, errOut)
	}
	if !strings.Contains(out.String(), "Cleared default project") {
		t.Fatalf("clear output = %q", out.String())
	}
}

func TestCLITaskWorkflow(t *testing.T) {
	fake, cli, out, errOut, stateFile := newTestAPICLI(t, map[string]string{"DELTA_AGENT_TOKEN": "env-tok"}, "Brief from stdin\n")
	if err := saveCLIState(stateFile, cliState{ByServer: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if code := cli.runProject([]string{"use", "prj_atlas"}); code != 0 {
		t.Fatalf("project use = %d: %s", code, errOut)
	}

	// task new with positional title, stdin prompt, and flags.
	out.Reset()
	if code := cli.runTask([]string{
		"new", "Add CLI tests", "--prompt", "-", "--agent", "codex",
		"--no-autostart", "--no-worktree", "--issue", "ATL-7", "--artifact", "art_html,art_img", "--json",
	}); code != 0 {
		t.Fatalf("task new = %d: %s", code, errOut)
	}
	req := fake.last()
	if req.Auth != "Bearer env-tok" || req.Project != "prj_atlas" {
		t.Fatalf("auth/project = %q / %q", req.Auth, req.Project)
	}
	if req.Body["prompt"] != "Brief from stdin\n" || req.Body["autostart"] != false || req.Body["worktree"] != false || req.Body["issue_id"] != "ATL-7" {
		t.Fatalf("task new body = %+v", req.Body)
	}
	var created model.TaskView
	if err := json.Unmarshal(out.Bytes(), &created); err != nil || created.ID != "tsk_new" {
		t.Fatalf("task new json = %s (%v)", out.String(), err)
	}

	// task list --all clears saved project header.
	out.Reset()
	if code := cli.runTask([]string{"list", "--status", "needs_input,queued", "-q", "parser", "--limit", "10", "--sort", "asc", "--all"}); code != 0 {
		t.Fatalf("task list = %d: %s", code, errOut)
	}
	req = fake.last()
	if req.Project != "" {
		t.Fatalf("task list --all sent project header %q", req.Project)
	}
	if !strings.Contains(req.URI, "status=needs_input%2Cqueued") || !strings.Contains(req.URI, "q=parser") || !strings.Contains(req.URI, "limit=10") || !strings.Contains(req.URI, "sort=asc") {
		t.Fatalf("task list URI = %q", req.URI)
	}
	if !strings.Contains(out.String(), "ATL-7 Fix parser") || !strings.Contains(out.String(), "held: usage_exhausted") {
		t.Fatalf("task list output:\n%s", out.String())
	}

	// task show displays dialog_id, options, rubric, checks, subtasks and messages.
	out.Reset()
	if code := cli.runTask([]string{"show", "tsk_1", "--messages"}); code != 0 {
		t.Fatalf("task show = %d: %s", code, errOut)
	}
	for _, want := range []string{"Dialog (dlg_abc):", "[0] Yes (key:y)", "delta-agent task approve tsk_1 --dialog dlg_abc --option 0", "[open] Tests pass", "[pass] unit", "Update docs", "Running tests now."} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("task show missing %q:\n%s", want, out.String())
		}
	}

	// task reply with interspersed --json after positional args.
	out.Reset()
	if code := cli.runTask([]string{"reply", "tsk_1", "Please", "rebase", "--json"}); code != 0 {
		t.Fatalf("task reply = %d: %s", code, errOut)
	}
	if fake.last().Body["text"] != "Please rebase" {
		t.Fatalf("reply body = %+v", fake.last().Body)
	}

	// task approve validation.
	errOut.Reset()
	if code := cli.runTask([]string{"approve", "tsk_1", "--option", "0"}); code != 2 || !strings.Contains(errOut.String(), "--dialog is required") {
		t.Fatalf("approve without dialog = %d: %s", code, errOut)
	}
	errOut.Reset()
	if code := cli.runTask([]string{"approve", "tsk_1", "--dialog", "dlg_abc", "--option", "0", "--cancel"}); code != 2 {
		t.Fatalf("approve conflicting choices = %d: %s", code, errOut)
	}

	// task approve option 0.
	if code := cli.runTask([]string{"approve", "tsk_1", "--dialog", "dlg_abc", "--option", "0"}); code != 0 {
		t.Fatalf("approve option 0 = %d: %s", code, errOut)
	}
	if fake.last().Body["dialog_id"] != "dlg_abc" || fake.last().Body["option"] != float64(0) {
		t.Fatalf("approve option body = %+v", fake.last().Body)
	}

	// task approve empty multi-select sends [] rather than omitting selected.
	if code := cli.runTask([]string{"approve", "tsk_1", "--dialog", "dlg_abc", "--selected", ""}); code != 0 {
		t.Fatalf("approve selected empty = %d: %s", code, errOut)
	}
	sel, ok := fake.last().Body["selected"].([]any)
	if !ok || len(sel) != 0 {
		t.Fatalf("approve empty selected body = %+v", fake.last().Body)
	}

	// task stop.
	out.Reset()
	if code := cli.runTask([]string{"stop", "tsk_1"}); code != 0 || !strings.Contains(out.String(), "[stopped]") {
		t.Fatalf("task stop = %d: %s / %s", code, out.String(), errOut)
	}

	// task done respects rubric_incomplete and only sends force with --force.
	fake.mu.Lock()
	fake.rubricBlock = true
	fake.mu.Unlock()
	errOut.Reset()
	if code := cli.runTask([]string{"done", "tsk_1"}); code != 1 || !strings.Contains(errOut.String(), "--force") {
		t.Fatalf("task done rubric blocked = %d: %s", code, errOut)
	}
	if fake.last().Body != nil {
		t.Fatalf("task done without --force sent body %+v", fake.last().Body)
	}
	out.Reset()
	if code := cli.runTask([]string{"done", "tsk_1", "--force"}); code != 0 || !strings.Contains(out.String(), "[done]") {
		t.Fatalf("task done --force = %d: %s / %s", code, out.String(), errOut)
	}
	if fake.last().Body["force"] != true {
		t.Fatalf("task done --force body = %+v", fake.last().Body)
	}
}

// TestNamedAgentIsNeverDropped: a script that still names an agent gets the
// server's refusal. Leaving the flag or the argument out would start the work
// without the agent it asked for.
func TestNamedAgentIsNeverDropped(t *testing.T) {
	fake, cli, _, errOut, _ := newTestAPICLI(t, map[string]string{"DELTA_AGENT_TOKEN": "env-tok"}, "")
	if code := cli.runTask([]string{"new", "Demo", "--project", "prj_atlas", "--prompt", "p", "--profile", "prf_old"}); code == 0 ||
		!strings.Contains(errOut.String(), "archived") {
		t.Fatalf("task new --profile = %d: %s", code, errOut)
	}
	if got := fake.last().Body["profile_id"]; got != "prf_old" {
		t.Fatalf("the CLI sent profile_id %v", got)
	}
	msgs, _ := runMCPLines(t, cli, nil,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_new","arguments":{"title":"Demo","prompt":"p","project":"prj_atlas","profile_id":"prf_old"}}}`)
	res := msgs[0]["result"].(map[string]any)
	if txt := res["content"].([]any)[0].(map[string]any)["text"].(string); res["isError"] != true || !strings.Contains(txt, "archived") {
		t.Fatalf("task_new with profile_id = %+v", res)
	}
}

func TestCLIIssueWorkflowAndRunTokenSourceTask(t *testing.T) {
	runTok := orchestrator.RunTokenPrefix + "fake"
	fake, cli, out, errOut, _ := newTestAPICLI(t, map[string]string{
		"DELTA_AGENT_TOKEN":      runTok,
		"DELTA_AGENT_PROJECT_ID": "prj_atlas",
		"DELTA_AGENT_TASK_ID":    "tsk_agent",
	}, "Detailed description")

	if code := cli.runIssue([]string{"new", "Follow-up", "--description", "-", "--priority", "high", "--label", "bug,cli", "--label", "dx", "--json"}); code != 0 {
		t.Fatalf("issue new = %d: %s", code, errOut)
	}
	req := fake.last()
	if req.Project != "prj_atlas" || req.Body["source_task_id"] != "tsk_agent" || req.Body["priority"] != float64(model.PriorityHigh) {
		t.Fatalf("issue new req = %+v", req)
	}
	if req.Body["description"] != "Detailed description" {
		t.Fatalf("issue description = %+v", req.Body["description"])
	}

	// Human token does not stamp source_task_id even if DELTA_AGENT_TASK_ID is set.
	humanFake, humanCLI, _, errOut2, _ := newTestAPICLI(t, map[string]string{
		"DELTA_AGENT_TOKEN":      "human-tok",
		"DELTA_AGENT_PROJECT_ID": "prj_atlas",
		"DELTA_AGENT_TASK_ID":    "tsk_stale",
	}, "")
	if code := humanCLI.runIssue([]string{"new", "Human issue"}); code != 0 {
		t.Fatalf("human issue new = %d: %s", code, errOut2)
	}
	if _, exists := humanFake.last().Body["source_task_id"]; exists {
		t.Fatalf("human token stamped source_task_id: %+v", humanFake.last().Body)
	}

	out.Reset()
	if code := cli.runIssue([]string{"list", "--status", "todo", "--priority", "high,3", "--parent", "none", "-q", "parser"}); code != 0 {
		t.Fatalf("issue list = %d: %s", code, errOut)
	}
	req = fake.last()
	if !strings.Contains(req.URI, "status=todo") || !strings.Contains(req.URI, "priority=2%2C3") || !strings.Contains(req.URI, "parent_id=none") || !strings.Contains(req.URI, "q=parser") {
		t.Fatalf("issue list URI = %q", req.URI)
	}
	if !strings.Contains(out.String(), "ATL-7") || !strings.Contains(out.String(), "high") {
		t.Fatalf("issue list output:\n%s", out.String())
	}

	// Human gate refusal passes through from the server.
	fake.mu.Lock()
	fake.humanGate = true
	fake.mu.Unlock()
	errOut.Reset()
	if code := cli.runTask([]string{"done", "tsk_1"}); code != 1 || !strings.Contains(errOut.String(), "human_gate") {
		t.Fatalf("human gate done = %d: %s", code, errOut)
	}
}

func TestCLISessionRefreshAndOfflineGuard(t *testing.T) {
	var mintCalls atomic.Int32
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		auth := r.Header.Get("Authorization")
		if n == 1 && auth == "Bearer sess-1" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"expired"}}`))
			return
		}
		if auth != "Bearer sess-2" {
			t.Errorf("req %d auth = %q, want Bearer sess-2", n, auth)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects":[]}`))
	}))
	t.Cleanup(srv.Close)

	var out, errOut bytes.Buffer
	cli := apiCLI{
		getenv: func(string) string { return "" },
		out:    &out,
		errOut: &errOut,
		loadConfig: func(string) (config.Config, error) {
			cfg := config.Defaults()
			cfg.Server.Addr = strings.TrimPrefix(srv.URL, "http://")
			cfg.Server.TokenSHA256 = "hash-present"
			return cfg, nil
		},
		statePath: func(string) (string, error) { return filepath.Join(t.TempDir(), "cli.json"), nil },
		client:    srv.Client(),
		signIn: func(config.Config, time.Duration) (string, error) {
			if mintCalls.Add(1) == 1 {
				return "sess-1", nil
			}
			return "sess-2", nil
		},
	}
	if code := cli.runProject([]string{"list"}); code != 0 {
		t.Fatalf("project list with session refresh = %d: %s", code, errOut.String())
	}
	if mintCalls.Load() != 2 {
		t.Fatalf("mint calls = %d, want 2", mintCalls.Load())
	}

	// Offline mode refuses non-loopback target.
	_, offCLI, _, offErr, _ := newTestAPICLI(t, map[string]string{"DELTA_AGENT_URL": "https://remote.example.invalid"}, "")
	offCLI.loadConfig = func(string) (config.Config, error) {
		cfg := config.Defaults()
		cfg.Network.Offline = true
		return cfg, nil
	}
	if code := offCLI.runTask([]string{"list"}); code != 1 || !strings.Contains(offErr.String(), "loopback") {
		t.Fatalf("offline remote = %d: %s", code, offErr)
	}

	// Explicit DELTA_AGENT_TOKEN never invokes signIn.
	signedIn := false
	_, tokCLI, _, _, _ := newTestAPICLI(t, map[string]string{
		"DELTA_AGENT_URL":   "",
		"DELTA_AGENT_TOKEN": orchestrator.RunTokenPrefix + "abc",
	}, "")
	tokCLI.signIn = func(config.Config, time.Duration) (string, error) {
		signedIn = true
		return "should-not-happen", nil
	}
	conn, err := tokCLI.connect("", "", "", false)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if conn.client.refresh != nil || signedIn || !conn.isRunToken {
		t.Fatalf("explicit run token escalated: refresh=%v signedIn=%v isRunToken=%v", conn.client.refresh != nil, signedIn, conn.isRunToken)
	}
	if err := conn.client.do(context.Background(), http.MethodGet, "/api/projects", nil, nil); err == nil {
		t.Log("unexpectedly succeeded against unset addr")
	}
}

func TestSessionMinterCachesAndRefreshes(t *testing.T) {
	now := time.Now()
	calls := 0
	m := newSessionMinter(10*time.Minute, func() (string, error) {
		calls++
		return "tok", nil
	})
	m.now = func() time.Time { return now }

	if _, err := m.get(false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	if _, err := m.get(false); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls within TTL = %d, want 1", calls)
	}
	now = now.Add(4*time.Minute + 30*time.Second)
	if _, err := m.get(false); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls near expiry = %d, want 2", calls)
	}
}
