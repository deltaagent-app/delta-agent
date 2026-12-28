//go:build unix

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/transcript"
)

// postOK sends req to the runner's handler and decodes its 200 answer into
// out.
func postOK(t *testing.T, r *Runner, path string, req, out any) {
	t.Helper()
	if status := post(t, r, path, req, out); status != http.StatusOK {
		t.Fatalf("%s: %d", path, status)
	}
}

func setSeam[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// writeProc writes one process of a fake /proc: its command line, its
// start time and its children.
func writeProc(t *testing.T, proc string, pid int, start string, argv []string, children ...int) {
	t.Helper()
	dir := filepath.Join(proc, strconv.Itoa(pid))
	var kids []string
	for _, c := range children {
		kids = append(kids, strconv.Itoa(c))
	}
	for name, body := range map[string]string{
		"cmdline": strings.Join(argv, "\x00") + "\x00",
		"stat":    fmt.Sprintf("%d (opencode) S 1 %d %d 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %s 0 0\n", pid, pid, pid, start),
		"cgroup":  "0::/platform.slice/task.scope\n",
		filepath.Join("task", strconv.Itoa(pid), "children"): strings.Join(kids, " "),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The look at an OpenCode run's server reads this machine's /proc: the TUI
// among the pane's processes, its server among its children, then the TUI
// kept by pid; once the server is gone, the scope's OOM kills.
func TestAgentServerLook(t *testing.T) {
	r := testRunner(t)
	root := t.TempDir()
	proc, cg := filepath.Join(root, "proc"), filepath.Join(root, "cgroup")
	setSeam(t, &procRoot, proc)
	setSeam(t, &cgroupRoot, cg)
	if err := os.MkdirAll(filepath.Join(cg, "platform.slice", "task.scope"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "platform.slice", "task.scope", "memory.events"), []byte("oom_kill 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const bin = "/opt/opencode/bin/opencode"
	tui := []string{bin, "--standalone", "--session", "ses_1"}
	writeProc(t, proc, 200, "5000", tui, 201)
	writeProc(t, proc, 201, "5001", []string{bin, "serve", "--stdio", "--port", "0"})

	var out runnerapi.AgentServerResponse
	postOK(t, r, runnerapi.PathAgentServer, runnerapi.AgentServerRequest{Binary: "opencode", Cmd: "serve"}, &out)
	if !out.NeedPane {
		t.Fatalf("no agent named and no pane: %+v", out)
	}
	pgid := 200
	out = runnerapi.AgentServerResponse{}
	postOK(t, r, runnerapi.PathAgentServer, runnerapi.AgentServerRequest{
		Binary: bin, Cmd: "serve",
		Pane: &runnerapi.PaneProcesses{PGID: &pgid, Processes: []runnerapi.PaneProcess{{PID: 200, Argv: tui}}},
	}, &out)
	if out != (runnerapi.AgentServerResponse{AgentPID: 200, AgentStart: "5000", ChildrenRead: true, ServerPID: 201, OOMKills: -1}) {
		t.Fatalf("healthy run: %+v", out)
	}
	writeProc(t, proc, 200, "5000", tui)
	out = runnerapi.AgentServerResponse{}
	postOK(t, r, runnerapi.PathAgentServer, runnerapi.AgentServerRequest{AgentPID: 200, AgentStart: "5000", Binary: "opencode", Cmd: "serve"}, &out)
	if out != (runnerapi.AgentServerResponse{AgentPID: 200, AgentStart: "5000", ChildrenRead: true, OOMKills: 1}) {
		t.Fatalf("server gone: %+v", out)
	}
	if status, code := call(t, r, runnerapi.PathAgentServer, runnerapi.AgentServerRequest{Binary: "opencode"}); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
		t.Fatalf("no server command: %d %q", status, code)
	}
}

// A scratchpad is cleaned by this machine's cleaner, or with an agent user
// by that account through sudo running this runner's own binary, with the
// reference verdict of the checkout here.
func TestScratchpadClean(t *testing.T) {
	r := testRunner(t)
	workdir := t.TempDir()
	const session = "6f1c7a3e-2b8d-4c55-9a10-3d2e7f6b8c91"
	var asked scratchpad.Request
	setSeam(t, &cleanScratchpad, func(_ context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		asked = req
		return scratchpad.Result{Status: scratchpad.StatusCleaned, Path: "/tmp/claude-1000/x/" + req.SessionID, BytesFreed: 12}, nil
	})
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var out runnerapi.ScratchpadCleanResponse
	postOK(t, r, runnerapi.PathScratchpadClean, runnerapi.ScratchpadCleanRequest{
		Workdir: workdir, RepoPath: workdir, SessionID: session, FirstRunAt: first,
	}, &out)
	if out.Status != string(scratchpad.StatusCleaned) || out.BytesFreed != 12 || !strings.HasSuffix(out.Path, session) {
		t.Fatalf("own tree: %+v", out)
	}
	if asked.Workdir != workdir || asked.RepoPath != workdir || asked.SessionID != session || !asked.FirstRunAt.Equal(first) {
		t.Fatalf("cleaner asked %+v", asked)
	}

	exe := filepath.Join(t.TempDir(), "platform")
	setSeam(t, &ownExecutable, func() (string, error) { return exe, nil })
	var ran scratchpad.Agent
	var remote scratchpad.RemoteRequest
	setSeam(t, &runScratchpadAgent, func(_ context.Context, a scratchpad.Agent, payload []byte) ([]byte, error) {
		ran = a
		if err := json.Unmarshal(payload, &remote); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(scratchpad.RemoteResult{Status: scratchpad.StatusInUse, Path: remote.Path, Processes: []int{77}})
	})
	out = runnerapi.ScratchpadCleanResponse{}
	postOK(t, r, runnerapi.PathScratchpadClean, runnerapi.ScratchpadCleanRequest{
		Workdir: workdir, RepoPath: workdir, SessionID: session,
		Agent: &runnerapi.ScratchpadAgent{Name: "platform-agent", UID: 4242, Sudo: "/usr/bin/sudo"},
	}, &out)
	want := "/tmp/claude-4242/" + strings.ReplaceAll(workdir, "/", "-") + "/" + session
	if out.Status != string(scratchpad.StatusInUse) || out.Path != want || len(out.Processes) != 1 || out.Processes[0] != 77 {
		t.Fatalf("agent tree: %+v, want in use at %s", out, want)
	}
	if ran != (scratchpad.Agent{Name: "platform-agent", UID: 4242, Sudo: "/usr/bin/sudo", Executable: exe}) {
		t.Fatalf("ran as %+v", ran)
	}
	if remote.Path != want || remote.Referenced || remote.ReferenceError != "" {
		t.Fatalf("agent side asked %+v", remote)
	}

	for name, req := range map[string]runnerapi.ScratchpadCleanRequest{
		"a relative workdir": {Workdir: "work", SessionID: session},
		"root as the agent":  {Workdir: workdir, SessionID: session, Agent: &runnerapi.ScratchpadAgent{Name: "root", UID: 0, Sudo: "/usr/bin/sudo"}},
		"sudo by name":       {Workdir: workdir, SessionID: session, Agent: &runnerapi.ScratchpadAgent{Name: "a", UID: 5, Sudo: "sudo"}},
	} {
		if status, _ := call(t, r, runnerapi.PathScratchpadClean, req); status != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, status)
		}
	}
}

// A Claude log is recounted here up to the run's end; a log that is gone
// says so by its code.
func TestClaudeLogRecount(t *testing.T) {
	r := testRunner(t)
	r.tr = transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()})
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	record := func(at time.Time, uuid, msg string, in, out int64) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"assistant","uuid":%q,"requestId":"req_%s","message":{"id":%q,"role":"assistant","model":"claude-test","usage":{"input_tokens":%d,"output_tokens":%d},"content":[{"type":"text","text":"x"}]}}`+"\n",
			at.Format("2006-01-02T15:04:05.000Z"), uuid, msg, msg, in, out)
	}
	log := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(log, []byte(record(t0, "a", "msg_1", 3, 10)+record(t0.Add(time.Hour), "b", "msg_2", 5, 20)), 0o600); err != nil {
		t.Fatal(err)
	}
	var out runnerapi.ClaudeLogRecountResponse
	postOK(t, r, runnerapi.PathClaudeLogRecount, runnerapi.ClaudeLogRecountRequest{Path: log, Until: t0.Add(time.Minute)}, &out)
	if out.Usage.Input != 3 || out.Usage.Output != 10 {
		t.Fatalf("recount up to the first call: %+v", out)
	}
	out = runnerapi.ClaudeLogRecountResponse{}
	postOK(t, r, runnerapi.PathClaudeLogRecount, runnerapi.ClaudeLogRecountRequest{Path: log}, &out)
	if out.Usage.Input != 8 || out.Usage.Output != 30 {
		t.Fatalf("recount of the whole log: %+v", out)
	}
	if status, code := call(t, r, runnerapi.PathClaudeLogRecount, runnerapi.ClaudeLogRecountRequest{Path: filepath.Join(t.TempDir(), "gone.jsonl")}); status != http.StatusNotFound || code != runnerapi.CodeNoTranscript {
		t.Fatalf("a log that is gone: %d %q", status, code)
	}
}

func runnerTestPrices(t *testing.T) *pricing.Catalog {
	t.Helper()
	table, err := pricing.Parse([]byte(`{
		"anthropic": {"models": {"claude-opus-4-5": {"cost": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}}},
		"opencode-go": {"models": {"glm-5.3": {"cost": {"input": 1, "output": 2, "cache_read": 0.1, "cache_write": 1}}}}
	}`))
	if err != nil {
		t.Fatalf("parse test prices: %v", err)
	}
	prices := pricing.NewCatalog()
	prices.Set(table)
	return prices
}

func goClaudeLog(t *testing.T) string {
	t.Helper()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	call := fmt.Sprintf(`{"timestamp":%q,"type":"assistant","uuid":"a-1","requestId":"req_a","message":{"id":"msg_1","role":"assistant","model":"glm-5.3","usage":{"input_tokens":1000,"cache_creation_input_tokens":50,"cache_read_input_tokens":500,"output_tokens":100},"content":[{"type":"text","text":"x"}]}}`+"\n",
		t0.Format("2006-01-02T15:04:05.000Z"))
	state := `{"type":"cost-state","sessionId":"sess","totalCostUSD":9.99,"modelUsage":{"glm-5.3":{"inputTokens":1000,"outputTokens":100,"cacheReadInputTokens":500,"cacheCreationInputTokens":50,"costUSD":9.99}}}` + "\n"
	path := filepath.Join(t.TempDir(), "sess.jsonl")
	if err := os.WriteFile(path, []byte(call+state), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A Claude log recount prices at the request's provider: Go's entries when
// the run is on an OpenCode Go model, Anthropic's cost-state record otherwise.
func TestClaudeLogRecountPricesAtRequestProvider(t *testing.T) {
	r := testRunner(t)
	r.tr = transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir(), Prices: runnerTestPrices(t)})
	log := goClaudeLog(t)
	goCost := (1000*1 + 100*2 + 500*0.1 + 50*1) / 1e6

	var out runnerapi.ClaudeLogRecountResponse
	postOK(t, r, runnerapi.PathClaudeLogRecount, runnerapi.ClaudeLogRecountRequest{Path: log, PricingProvider: "opencode-go"}, &out)
	if math.Abs(out.Usage.CostUSD-goCost) > 1e-12 || out.Recorded != 9.99 {
		t.Fatalf("Go recount = cost %v recorded %v, want cost %v recorded 9.99", out.Usage.CostUSD, out.Recorded, goCost)
	}
	out = runnerapi.ClaudeLogRecountResponse{}
	postOK(t, r, runnerapi.PathClaudeLogRecount, runnerapi.ClaudeLogRecountRequest{Path: log}, &out)
	if out.Usage.CostUSD != 9.99 {
		t.Fatalf("Anthropic recount cost = %v, want the record's 9.99", out.Usage.CostUSD)
	}
}

// The transcript open carries the run's pricing provider into the source, so
// live usage on the runner prices a Go model at Go's entries.
func TestTranscriptOpenCarriesPricingProvider(t *testing.T) {
	r := testRunner(t)
	home := t.TempDir()
	r.home = home
	r.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home, Prices: runnerTestPrices(t)})
	r.logs = logTable{open: make(map[string]*openLog)}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	cfgLog := filepath.Join(home, ".claude", "projects", "-repo", "sess.jsonl")
	if err := os.MkdirAll(filepath.Dir(cfgLog), 0o755); err != nil {
		t.Fatal(err)
	}
	call := fmt.Sprintf(`{"timestamp":%q,"type":"assistant","uuid":"a-1","requestId":"req_a","message":{"id":"msg_1","role":"assistant","model":"glm-5.3","usage":{"input_tokens":1000,"cache_creation_input_tokens":50,"cache_read_input_tokens":500,"output_tokens":100},"content":[{"type":"text","text":"x"}]}}`+"\n",
		t0.Format("2006-01-02T15:04:05.000Z"))
	if err := os.WriteFile(cfgLog, []byte(call), 0o600); err != nil {
		t.Fatal(err)
	}

	var opened runnerapi.TranscriptOpenResponse
	postOK(t, r, runnerapi.PathTranscriptOpen, runnerapi.TranscriptOpenRequest{Ref: runnerapi.RunRef{
		AgentKind: "claude", AgentSessionID: "sess", RepoPath: "/repo", Cwd: "/repo", PricingProvider: "opencode-go",
	}}, &opened)
	if !opened.Found || opened.Handle == "" {
		t.Fatalf("open = %+v, want found with handle", opened)
	}
	var usage runnerapi.TranscriptUsageResponse
	postOK(t, r, runnerapi.PathTranscriptUsage, runnerapi.TranscriptUsageRequest{Handle: opened.Handle}, &usage)
	want := (1000*1 + 100*2 + 500*0.1 + 50*1) / 1e6
	if !usage.Supported || math.Abs(usage.Usage.CostUSD-want) > 1e-12 {
		t.Fatalf("usage = %+v, want Go cost %v", usage, want)
	}
}
