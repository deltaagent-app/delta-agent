package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// fakePauseServer answers the pause routes and records each request.
type fakePauseServer struct {
	mu       sync.Mutex
	requests []string
	bodies   []map[string]any
	auth     []string
	paused   *model.Pause
	preview  orchestrator.StopAllPreview
}

func (f *fakePauseServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		var body map[string]any
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("request body: %v", err)
			}
		}
		f.bodies = append(f.bodies, body)
		state := func() model.PauseState {
			s := model.PauseState{Projects: []model.Pause{}}
			if f.paused != nil {
				p := *f.paused
				s.Global = &p
			}
			return s
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": []model.Project{
				{ID: "prj_atlas", Name: "Atlas", Path: "/work/atlas"},
				{ID: "prj_beta", Name: "Beta", Path: "/work/beta"},
			}})
		case "GET /api/pause":
			_ = json.NewEncoder(w).Encode(state())
		case "POST /api/pause":
			reason, _ := body["reason"].(string)
			f.paused = &model.Pause{PausedAt: time.Now(), Reason: reason, Source: "cli"}
			_ = json.NewEncoder(w).Encode(state())
		case "POST /api/resume":
			f.paused = nil
			_ = json.NewEncoder(w).Encode(state())
		case "GET /api/stop-all":
			_ = json.NewEncoder(w).Encode(f.preview)
		case "POST /api/stop-all":
			f.paused = &model.Pause{PausedAt: time.Now(), Source: "cli"}
			stopped := make([]orchestrator.StopAllTask, 0)
			for _, task := range f.preview.Tasks {
				task.Status = model.TaskStopped
				stopped = append(stopped, task)
			}
			_ = json.NewEncoder(w).Encode(orchestrator.StopAllResult{
				Pause: state(), Stopped: stopped, Failed: []orchestrator.StopAllFailure{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func newPauseCLITest(t *testing.T, env map[string]string) (*fakePauseServer, pauseCLI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	fake := &fakePauseServer{}
	srv := httptest.NewServer(fake.handler(t))
	t.Cleanup(srv.Close)
	var out, errOut bytes.Buffer
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["DELTA_AGENT_URL"]; !ok {
		env["DELTA_AGENT_URL"] = srv.URL
	}
	cli := pauseCLI{
		getenv: func(k string) string { return env[k] },
		out:    &out, errOut: &errOut,
		loadConfig: func(string) (config.Config, error) {
			cfg := config.Defaults()
			cfg.Server.Token = "config-token"
			return cfg, nil
		},
		client: srv.Client(),
	}
	return fake, cli, &out, &errOut
}

func TestPauseCLIPausesResumesAndShowsStatus(t *testing.T) {
	fake, cli, out, errOut := newPauseCLITest(t, map[string]string{"DELTA_AGENT_TOKEN": "env-token"})
	if code := cli.run("pause", []string{"--reason", "cost spike"}); code != 0 {
		t.Fatalf("pause = %d: %s", code, errOut)
	}
	if !strings.Contains(out.String(), "Paused: everything, since") || !strings.Contains(out.String(), "cost spike") {
		t.Fatalf("pause output:\n%s", out)
	}
	if fake.bodies[0]["source"] != "cli" || fake.bodies[0]["reason"] != "cost spike" || fake.bodies[0]["project_id"] != "" {
		t.Fatalf("pause body = %+v", fake.bodies[0])
	}
	// DELTA_AGENT_TOKEN wins over the configured token.
	if fake.auth[0] != "Bearer env-token" {
		t.Fatalf("auth = %q", fake.auth[0])
	}

	out.Reset()
	if code := cli.run("pause", []string{"status"}); code != 0 || !strings.Contains(out.String(), "Paused: everything") {
		t.Fatalf("status = %d:\n%s", code, out)
	}
	// Flags work on either side of the word.
	for _, args := range [][]string{{"status", "--config", "x.toml"}, {"--config", "x.toml", "status"}} {
		out.Reset()
		if code := cli.run("pause", args); code != 0 || !strings.Contains(out.String(), "Paused: everything") {
			t.Fatalf("pause %v = %d:\n%s%s", args, code, out, errOut)
		}
	}
	if code := cli.run("pause", []string{"status", "extra"}); code != 2 {
		t.Fatalf("pause status extra = %d, want 2", code)
	}
	if code := cli.run("resume", []string{"status"}); code != 2 {
		t.Fatalf("resume status = %d, want 2", code)
	}
	out.Reset()
	if code := cli.run("resume", nil); code != 0 || !strings.Contains(out.String(), "Not paused") {
		t.Fatalf("resume = %d:\n%s%s", code, out, errOut)
	}
	if code := cli.run("resume", []string{"--reason", "x"}); code != 2 {
		t.Fatalf("resume takes no reason: %d", code)
	}
}

func TestPauseCLIResolvesProjects(t *testing.T) {
	fake, cli, _, errOut := newPauseCLITest(t, nil)
	if code := cli.run("pause", []string{"--project", "atlas"}); code != 0 {
		t.Fatalf("pause --project atlas = %d: %s", code, errOut)
	}
	if fake.bodies[len(fake.bodies)-1]["project_id"] != "prj_atlas" {
		t.Fatalf("body = %+v", fake.bodies[len(fake.bodies)-1])
	}
	// The configured token is used when DELTA_AGENT_TOKEN is unset.
	if fake.auth[0] != "Bearer config-token" {
		t.Fatalf("auth = %q", fake.auth[0])
	}
	if code := cli.run("resume", []string{"--project", "/work/beta/"}); code != 0 {
		t.Fatalf("resume by path = %d: %s", code, errOut)
	}
	if fake.bodies[len(fake.bodies)-1]["project_id"] != "prj_beta" {
		t.Fatalf("body = %+v", fake.bodies[len(fake.bodies)-1])
	}
	errOut.Reset()
	if code := cli.run("pause", []string{"--project", "nope"}); code != 1 || !strings.Contains(errOut.String(), `no project matches "nope"`) {
		t.Fatalf("unknown project = %d: %s", code, errOut)
	}
}

func TestStopAllCLIAsksFirst(t *testing.T) {
	fake, cli, out, errOut := newPauseCLITest(t, nil)
	fake.preview = orchestrator.StopAllPreview{
		Tasks: []orchestrator.StopAllTask{
			{ID: "tsk_a", Title: "Refactor", Status: model.TaskRunning, ProjectName: "Atlas", AgentKind: "claude"},
		},
		Queued: 2,
	}

	// No terminal and no --yes: nothing is stopped or paused.
	if code := cli.run("stop-all", nil); code != 1 || !strings.Contains(errOut.String(), "pass --yes") {
		t.Fatalf("stop-all without a terminal = %d: %s", code, errOut)
	}
	for _, req := range fake.requests {
		if strings.HasPrefix(req, "POST") {
			t.Fatalf("stop-all posted without consent: %v", fake.requests)
		}
	}
	if !strings.Contains(out.String(), "tsk_a  Refactor (running, Atlas)") || !strings.Contains(out.String(), "2 queued tasks stay queued") {
		t.Fatalf("preview output:\n%s", out)
	}

	// A declined prompt stops nothing.
	asked := ""
	cli.confirm = func(prompt string) (bool, error) { asked = prompt; return false, nil }
	if code := cli.run("stop-all", nil); code != 1 || asked != "Stop 1 task? [y/N] " {
		t.Fatalf("declined stop-all = %d, prompt %q", code, asked)
	}

	out.Reset()
	if code := cli.run("stop-all", []string{"--yes", "--reason", "runaway"}); code != 0 {
		t.Fatalf("stop-all --yes = %d: %s", code, errOut)
	}
	last := fake.bodies[len(fake.bodies)-1]
	if fake.requests[len(fake.requests)-1] != "POST /api/stop-all" || last["reason"] != "runaway" || last["source"] != "cli" {
		t.Fatalf("stop-all request = %v %+v", fake.requests, last)
	}
	if !strings.Contains(out.String(), "Stopped 1 task.") || !strings.Contains(out.String(), "Paused: everything") {
		t.Fatalf("stop-all output:\n%s", out)
	}
}

func TestPauseCLIExplainsRefusals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"human_gate","message":"no"}}`))
	}))
	t.Cleanup(srv.Close)
	var out, errOut bytes.Buffer
	cli := pauseCLI{
		getenv:     func(k string) string { return map[string]string{"DELTA_AGENT_URL": srv.URL}[k] },
		out:        &out,
		errOut:     &errOut,
		loadConfig: func(string) (config.Config, error) { return config.Defaults(), nil },
		client:     srv.Client(),
	}
	if code := cli.run("resume", nil); code != 1 || !strings.Contains(errOut.String(), "an agent's run token cannot") {
		t.Fatalf("human gate = %d: %s", code, errOut.String())
	}
}

func TestPauseServerURL(t *testing.T) {
	none := func(string) string { return "" }
	cfg := config.Defaults()
	for addr, want := range map[string]string{
		"127.0.0.1:8789": "http://127.0.0.1:8789",
		"0.0.0.0:9000":   "http://127.0.0.1:9000",
		"[::]:9000":      "http://127.0.0.1:9000",
		"[::1]:9000":     "http://[::1]:9000",
	} {
		cfg.Server.Addr = addr
		if got := pauseServerURL("", cfg, none); got != want {
			t.Errorf("addr %s: url = %s, want %s", addr, got, want)
		}
	}
	env := func(k string) string { return map[string]string{"DELTA_AGENT_URL": "http://box:1/"}[k] }
	if got := pauseServerURL("", cfg, env); got != "http://box:1" {
		t.Errorf("DELTA_AGENT_URL: %s", got)
	}
	if got := pauseServerURL("http://flag:2", cfg, env); got != "http://flag:2" {
		t.Errorf("--url: %s", got)
	}
}

func TestOfflineControlsRefuseRemoteURL(t *testing.T) {
	_, cli, _, errOut := newPauseCLITest(t, map[string]string{"DELTA_AGENT_URL": "https://control.example.invalid"})
	cli.loadConfig = func(string) (config.Config, error) {
		cfg := config.Defaults()
		cfg.Network.Offline = true
		return cfg, nil
	}
	if code := cli.run("pause", nil); code != 1 || !strings.Contains(errOut.String(), "loopback") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}
