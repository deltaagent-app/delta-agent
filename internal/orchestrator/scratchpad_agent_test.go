package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/scratchpad"
)

// agentScratchpadOrchestrator is an orchestrator with [agent_user] set and
// the real scratchpad cleaner (no stub).
func agentScratchpadOrchestrator(t *testing.T) *Orchestrator {
	t.Helper()
	cfg := config.Defaults()
	cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: t.TempDir()}
	o := New(Deps{Config: cfg, Store: newTestStore(t), Bus: events.New()})
	t.Cleanup(o.Close)
	return o
}

// needScratchpadCleanup skips a test of the real cleaner where it answers
// "unsupported": it reads /proc to see that nothing uses a scratchpad.
func needScratchpadCleanup(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("scratchpads are cleaned on Linux only")
	}
}

type agentScratchpadCall struct {
	id      *agentIdentity
	exe     string
	request scratchpad.RemoteRequest
}

func stubScratchpadAgent(t *testing.T, reply func(scratchpad.RemoteRequest) ([]byte, error)) *[]agentScratchpadCall {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "bin", "platform")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldExe, oldRun := scratchpadExecutable, scratchpadAgentRun
	t.Cleanup(func() { scratchpadExecutable, scratchpadAgentRun = oldExe, oldRun })
	scratchpadExecutable = func() (string, error) { return exe, nil }
	calls := &[]agentScratchpadCall{}
	scratchpadAgentRun = func(_ context.Context, id *agentIdentity, exe string, payload []byte) ([]byte, error) {
		var req scratchpad.RemoteRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("payload %s: %v", payload, err)
		}
		*calls = append(*calls, agentScratchpadCall{id: id, exe: exe, request: req})
		return reply(req)
	}
	return calls
}

// A session the server's own tree does not hold is cleaned in the agent
// user's tree by the agent-side cleaner, with the server's reference verdict.
func TestAgentScratchpadCleanedAsAgentUser(t *testing.T) {
	needScratchpadCleanup(t)
	stub := stubAgentUser(t, true)
	o := agentScratchpadOrchestrator(t)
	const session = "6f1c7a3e-2b8d-4c55-9a10-3d2e7f6b8c91"
	workdir := t.TempDir()
	want := "/tmp/claude-4242/" + strings.ReplaceAll(workdir, "/", "-") + "/" + session
	calls := stubScratchpadAgent(t, func(req scratchpad.RemoteRequest) ([]byte, error) {
		return json.Marshal(scratchpad.RemoteResult{Status: scratchpad.StatusCleaned, Path: req.Path, BytesFreed: 9})
	})

	result, err := o.scratchpadCleaner()(context.Background(), scratchpad.Request{
		Workdir: workdir, RepoPath: workdir, SessionID: session,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != scratchpad.StatusCleaned || result.BytesFreed != 9 || result.Path != want {
		t.Fatalf("result = %+v, want cleaned %s", result, want)
	}
	if len(*calls) != 1 {
		t.Fatalf("agent runs = %d", len(*calls))
	}
	call := (*calls)[0]
	if call.id.Name != "platform-agent" || call.id.UID != 4242 {
		t.Fatalf("ran as %+v", call.id)
	}
	if call.request.Path != want || call.request.SessionID != session || call.request.Referenced || call.request.ReferenceError != "" {
		t.Fatalf("request = %+v", call.request)
	}
	// The agent user gets traverse on the binary's folder.
	granted := false
	for _, c := range stub.log() {
		if c == "setfacl -m u:platform-agent:--x "+filepath.Dir(call.exe) {
			granted = true
		}
	}
	if !granted {
		t.Fatalf("no traverse grant on %s: %q", filepath.Dir(call.exe), stub.log())
	}
}

func TestAgentScratchpadCarriesProjectReference(t *testing.T) {
	needScratchpadCleanup(t)
	stubAgentUser(t, true)
	o := agentScratchpadOrchestrator(t)
	const session = "6f1c7a3e-2b8d-4c55-9a10-3d2e7f6b8c91"
	workdir := t.TempDir()
	dir := "/tmp/claude-4242/" + strings.ReplaceAll(workdir, "/", "-") + "/" + session
	if err := os.WriteFile(filepath.Join(workdir, "build.sh"), []byte("cp out "+dir+"/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := stubScratchpadAgent(t, func(req scratchpad.RemoteRequest) ([]byte, error) {
		return json.Marshal(scratchpad.RemoteResult{Status: scratchpad.StatusError, Path: req.Path, Error: "referenced"})
	})
	result, _ := o.scratchpadCleaner()(context.Background(), scratchpad.Request{
		Workdir: workdir, RepoPath: workdir, SessionID: session,
	})
	if len(*calls) != 1 || !(*calls)[0].request.Referenced {
		t.Fatalf("calls = %+v", *calls)
	}
	if result.Status != scratchpad.StatusError || result.Err == nil || result.Err.Error() != "referenced" {
		t.Fatalf("result = %+v", result)
	}
}

func TestAgentScratchpadFailuresAreStated(t *testing.T) {
	needScratchpadCleanup(t)
	const session = "6f1c7a3e-2b8d-4c55-9a10-3d2e7f6b8c91"
	cases := map[string]struct {
		reply   func(scratchpad.RemoteRequest) ([]byte, error)
		wantErr string
	}{
		"sudo refused": {
			reply: func(scratchpad.RemoteRequest) ([]byte, error) {
				return nil, errors.New("sudo: a password is required")
			},
			wantErr: "sudo: a password is required",
		},
		"garbled reply": {
			reply:   func(scratchpad.RemoteRequest) ([]byte, error) { return []byte("Usage: platform"), nil },
			wantErr: "read agent-side scratchpad reply",
		},
		"other path": {
			reply: func(scratchpad.RemoteRequest) ([]byte, error) {
				return json.Marshal(scratchpad.RemoteResult{Status: scratchpad.StatusCleaned, Path: "/tmp/elsewhere"})
			},
			wantErr: "agent-side cleanup reported /tmp/elsewhere",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stubAgentUser(t, true)
			o := agentScratchpadOrchestrator(t)
			stubScratchpadAgent(t, tc.reply)
			result, err := o.scratchpadCleaner()(context.Background(), scratchpad.Request{
				Workdir: t.TempDir(), SessionID: session,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != scratchpad.StatusError || result.Err == nil || !strings.Contains(result.Err.Error(), tc.wantErr) {
				t.Fatalf("result = %+v, want error containing %q", result, tc.wantErr)
			}
		})
	}
}

func TestAgentScratchpadMissingAccountIsAnError(t *testing.T) {
	needScratchpadCleanup(t)
	stubAgentUser(t, false)
	o := agentScratchpadOrchestrator(t)
	calls := stubScratchpadAgent(t, func(scratchpad.RemoteRequest) ([]byte, error) {
		t.Fatal("agent side must not run")
		return nil, nil
	})
	result, _ := o.scratchpadCleaner()(context.Background(), scratchpad.Request{
		Workdir: t.TempDir(), SessionID: "6f1c7a3e-2b8d-4c55-9a10-3d2e7f6b8c91",
	})
	if result.Status != scratchpad.StatusError || result.Err == nil || !strings.Contains(result.Err.Error(), "platform-agent") || len(*calls) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

// Without an agent user the local cleaner answers alone.
func TestScratchpadCleanerWithoutAgentUserStaysLocal(t *testing.T) {
	needScratchpadCleanup(t)
	cfg := config.Defaults()
	o := New(Deps{Config: cfg, Store: newTestStore(t), Bus: events.New()})
	t.Cleanup(o.Close)
	calls := stubScratchpadAgent(t, func(scratchpad.RemoteRequest) ([]byte, error) {
		t.Fatal("agent side must not run")
		return nil, nil
	})
	result, _ := o.scratchpadCleaner()(context.Background(), scratchpad.Request{
		Workdir: t.TempDir(), SessionID: "6f1c7a3e-2b8d-4c55-9a10-3d2e7f6b8c91",
	})
	if result.Status != scratchpad.StatusMissing || len(*calls) != 0 {
		t.Fatalf("result = %+v", result)
	}
}
