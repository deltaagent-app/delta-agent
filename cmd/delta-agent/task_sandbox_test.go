package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"deltaagent.app/delta-agent/internal/api"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/store/storetest"
)

// The command line and the MCP tool go past a real server: a person gives a
// new task more or less than its project, an agent only less than its own has.
func TestNewTaskTakesSandboxHostsAndLimits(t *testing.T) {
	ctx := context.Background()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Container.Enabled = true
	cfg.Container.Allow = []string{"github.com"}
	cfg.Container.CPUs, cfg.Container.MaxCPUs, cfg.Container.MaxMemory = "2", "8", "32G"
	cfg.TaskScope.MemoryMax, cfg.TaskScope.MemoryHigh = "8G", "6G"
	st := storetest.Open(t)
	o := serverOn(t, cfg, st)
	srv := httptest.NewServer(api.NewWithOptions(o, nil, "test", api.Options{
		UI: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
	}).Handler())
	t.Cleanup(srv.Close)

	name, repo := "Atlas", t.TempDir()
	project, err := o.CreateProject(ctx, orchestrator.ProjectInput{RunsIn: "host", Name: &name, Path: &repo})
	if err != nil {
		t.Fatal(err)
	}
	// Straight into the store: a move looks for a container engine first.
	if _, err := st.MoveProjectSandbox(ctx, project.ID, func(*store.SandboxFacts) (*store.SandboxWrite, error) {
		return &store.SandboxWrite{Sandbox: true, Settings: model.SandboxSettings{Hosts: []string{"db.internal:5432"}},
			Move:  model.SandboxMove{ProjectID: project.ID, From: model.SandboxStateHost, To: model.SandboxStateOn, At: time.Now().UTC()},
			Event: model.TimelineEvent{Type: "project.sandbox_moved"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// The agent's own task is held down to one host, one CPU and 4G.
	const token = orchestrator.RunTokenPrefix + "sandboxed-agent"
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_agent", ProjectID: project.ID, Title: "a", Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning, PermissionMode: model.PermissionFull,
		Sandbox: &model.TaskSandbox{OnlyHosts: &[]string{"github.com"}, MaxCPUs: "1", MaxMemory: "4G"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{ID: "run_agent", TaskID: "tsk_agent", Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunRunning}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(token))
	if err := st.SetRunAPITokenHash(ctx, "run_agent", hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}

	client := func(token string) (apiCLI, *bytes.Buffer, *bytes.Buffer) {
		var out, errOut bytes.Buffer
		env := map[string]string{"DELTA_AGENT_URL": srv.URL, "DELTA_AGENT_TOKEN": token, "DELTA_AGENT_PROJECT_ID": project.ID}
		return apiCLI{
			getenv: func(k string) string { return env[k] }, in: strings.NewReader(""), out: &out, errOut: &errOut,
			loadConfig: func(string) (config.Config, error) { return config.Defaults(), nil },
			statePath:  func(string) (string, error) { return filepath.Join(t.TempDir(), "cli.json"), nil },
			client:     http.DefaultClient,
		}, &out, &errOut
	}
	// Each returns what the new task changes, or the refusal.
	flags := func(token string, args ...string) (*model.TaskSandbox, string) {
		t.Helper()
		cli, out, errOut := client(token)
		if code := cli.runTask(append([]string{"new", "Demo", "--prompt", "p", "--no-autostart", "--json"}, args...)); code != 0 {
			return nil, errOut.String()
		}
		var task model.TaskView
		if err := json.Unmarshal(out.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		return task.Sandbox, ""
	}
	tool := func(token, sandbox string) (*model.TaskSandbox, string) {
		t.Helper()
		cli, _, _ := client(token)
		msgs, _ := runMCPLines(t, cli, nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_new","arguments":{"title":"Demo","prompt":"p","autostart":false,"sandbox":`+sandbox+`}}}`)
		res, ok := msgs[0]["result"].(map[string]any)
		if !ok {
			t.Fatalf("%s: %+v", sandbox, msgs[0])
		}
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if res["isError"] == true {
			return nil, text
		}
		var task model.TaskView
		if err := json.Unmarshal([]byte(text), &task); err != nil {
			t.Fatal(err)
		}
		return task.Sandbox, ""
	}

	held := &[]string{"github.com"}
	for _, tc := range []struct {
		name, token string
		args        []string
		sandbox     string
		want        *model.TaskSandbox
		refused     string
	}{
		{name: "a person gives more", args: []string{"--hosts", "a.test, b.test:8443", "--hosts", "c.test", "--cpus", "6", "--memory", "16g"},
			sandbox: `{"hosts":["a.test","b.test:8443","c.test"],"cpus":"6","memory":"16g"}`,
			want:    &model.TaskSandbox{Hosts: []string{"a.test", "b.test:8443", "c.test"}, CPUs: "6", Memory: "16G"}},
		{name: "a person gives less", args: []string{"--only-hosts", "github.com"}, sandbox: `{"only_hosts":["github.com"]}`,
			want: &model.TaskSandbox{OnlyHosts: held}},
		{name: "no hosts at all", args: []string{"--only-hosts", ""}, sandbox: `{"only_hosts":[]}`,
			want: &model.TaskSandbox{OnlyHosts: &[]string{}}},
		{name: "above the server's maximum", args: []string{"--cpus", "9"}, sandbox: `{"cpus":"9"}`, refused: "maximum of 8"},
		{name: "an agent within its limits", token: token, args: []string{"--only-hosts", "github.com", "--cpus", "0.5", "--memory", "2G"},
			sandbox: `{"only_hosts":["github.com"],"cpus":"0.5","memory":"2G"}`,
			want:    &model.TaskSandbox{OnlyHosts: held, MaxCPUs: "0.5", MaxMemory: "2G"}},
		{name: "an agent that names a host it has", token: token, args: []string{"--hosts", "github.com"}, sandbox: `{"hosts":["github.com"]}`,
			want: &model.TaskSandbox{Hosts: *held, OnlyHosts: held, MaxCPUs: "1", MaxMemory: "4G"}},
		{name: "an agent wants a host of its project", token: token, args: []string{"--hosts", "db.internal:5432"},
			sandbox: `{"hosts":["db.internal:5432"]}`, refused: "human"},
		{name: "the same as only hosts", token: token, args: []string{"--only-hosts", "github.com,db.internal:5432"},
			sandbox: `{"only_hosts":["github.com","db.internal:5432"]}`, refused: "human"},
		{name: "an agent wants more processors", token: token, args: []string{"--cpus", "2"}, sandbox: `{"cpus":"2"}`, refused: "human"},
		{name: "an agent wants more memory", token: token, args: []string{"--memory", "5G"}, sandbox: `{"memory":"5G"}`, refused: "human"},
	} {
		for how, call := range map[string]func() (*model.TaskSandbox, string){
			"flags": func() (*model.TaskSandbox, string) { return flags(tc.token, tc.args...) },
			"tool":  func() (*model.TaskSandbox, string) { return tool(tc.token, tc.sandbox) },
		} {
			got, refused := call()
			if tc.refused != "" {
				if !strings.Contains(refused, tc.refused) {
					t.Errorf("%s by %s: %+v, %q, want a refusal with %q", tc.name, how, got, refused, tc.refused)
				}
				continue
			}
			if refused != "" || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s by %s: %+v, %q, want %+v", tc.name, how, got, refused, tc.want)
			}
		}
	}
	// Taking a restriction off is no part of the tool.
	cli, _, _ := client("")
	msgs, _ := runMCPLines(t, cli, nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_new","arguments":{"title":"Demo","prompt":"p","sandbox":{"all_hosts":true}}}}`)
	if raw, _ := json.Marshal(msgs[0]); !strings.Contains(string(raw), "all_hosts") {
		t.Errorf("an unknown field: %s", raw)
	}
}
