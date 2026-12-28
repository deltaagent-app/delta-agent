package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClientHandshakeUpdatesPermissionAndEventLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "acp-session.jsonl")
	el, err := OpenEventLog(logPath)
	if err != nil {
		t.Fatalf("OpenEventLog: %v", err)
	}
	defer el.Close()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer c2sR.Close()

	var (
		mu         sync.Mutex
		updates    []SessionUpdate
		permCalled bool
	)
	client := NewClient(s2cR, c2sW, Options{
		EventLog: el,
		OnUpdate: func(p SessionUpdateParams) {
			mu.Lock()
			updates = append(updates, p.Update)
			mu.Unlock()
		},
		OnPermission: func(_ context.Context, p RequestPermissionParams) (RequestPermissionOutcome, error) {
			mu.Lock()
			permCalled = true
			mu.Unlock()
			for _, o := range p.Options {
				if o.Kind == PermissionAllowOnce {
					return RequestPermissionOutcome{Outcome: OutcomeSelected, OptionID: o.OptionID}, nil
				}
			}
			return RequestPermissionOutcome{Outcome: OutcomeCancelled}, nil
		},
	})
	defer client.Close()

	// Simulated ACP agent goroutine.
	permOutcomeCh := make(chan RequestPermissionOutcome, 1)
	go func() {
		defer s2cW.Close()
		sc := bufio.NewScanner(c2sR)
		write := func(msg RPCMessage) {
			b, _ := json.Marshal(msg)
			_, _ = s2cW.Write(append(b, '\n'))
		}
		for sc.Scan() {
			var msg RPCMessage
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			switch msg.Method {
			case MethodInitialize:
				res, _ := json.Marshal(InitializeResult{
					ProtocolVersion:   ProtocolVersion,
					AgentCapabilities: AgentCapabilities{LoadSession: true},
					AgentInfo:         &Implementation{Name: "mock-acp"},
				})
				write(RPCMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
			case MethodSessionNew:
				res, _ := json.Marshal(SessionNewResult{SessionID: "ses-acp-1"})
				write(RPCMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
			case MethodSessionPrompt:
				// Emit thinking, tool call, permission request, tool result, and reply.
				emit := func(u SessionUpdate) {
					p, _ := json.Marshal(SessionUpdateParams{SessionID: "ses-acp-1", Update: u})
					write(RPCMessage{JSONRPC: "2.0", Method: MethodSessionUpdate, Params: p})
				}
				emit(SessionUpdate{Type: UpdateAgentThought, Content: &ContentBlock{Type: "text", Text: "Checking repo"}})
				emit(SessionUpdate{
					Type:       UpdateToolCall,
					ToolCallID: "tc-1",
					Title:      "Run tests",
					Kind:       "execute",
					RawInput:   json.RawMessage(`{"command":"go test ./..."}`),
				})
				permParams, _ := json.Marshal(RequestPermissionParams{
					SessionID: "ses-acp-1",
					ToolCall: ToolCallSummary{
						ToolCallID: "tc-1",
						Title:      "Run tests",
						Kind:       "execute",
						RawInput:   json.RawMessage(`{"command":"go test ./..."}`),
					},
					Options: []PermissionOption{
						{OptionID: "allow-1", Name: "Allow once", Kind: PermissionAllowOnce},
						{OptionID: "reject-1", Name: "Reject", Kind: PermissionRejectOnce},
					},
				})
				write(RPCMessage{JSONRPC: "2.0", ID: json.RawMessage(`"perm-1"`), Method: MethodRequestPermission, Params: permParams})
				// Wait for client's permission response.
				if sc.Scan() {
					var resp RPCMessage
					_ = json.Unmarshal(sc.Bytes(), &resp)
					var pr RequestPermissionResult
					_ = json.Unmarshal(resp.Result, &pr)
					permOutcomeCh <- pr.Outcome
				}
				emit(SessionUpdate{
					Type:       UpdateToolUpdate,
					ToolCallID: "tc-1",
					Status:     "completed",
					RawOutput:  json.RawMessage(`"ok"`),
				})
				emit(SessionUpdate{Type: UpdateAgentMessage, Content: &ContentBlock{Type: "text", Text: "All tests pass."}})
				res, _ := json.Marshal(PromptResult{
					StopReason: "end_turn",
					Usage:      &Usage{InputTokens: 120, OutputTokens: 45, CostUSD: 0.002},
				})
				write(RPCMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initRes, err := client.Initialize(ctx, InitializeParams{})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.AgentCapabilities.LoadSession || initRes.AgentInfo == nil || initRes.AgentInfo.Name != "mock-acp" {
		t.Fatalf("unexpected init result: %+v", initRes)
	}
	ses, err := client.NewSession(ctx, SessionNewParams{Cwd: dir})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if ses.SessionID != "ses-acp-1" {
		t.Fatalf("session id = %q, want ses-acp-1", ses.SessionID)
	}
	pres, err := client.Prompt(ctx, PromptParams{
		SessionID: ses.SessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "Run the test suite"}},
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if pres.StopReason != "end_turn" || pres.Usage == nil || pres.Usage.InputTokens != 120 {
		t.Fatalf("unexpected prompt result: %+v", pres)
	}
	outcome := <-permOutcomeCh
	if outcome.Outcome != OutcomeSelected || outcome.OptionID != "allow-1" {
		t.Fatalf("permission outcome = %+v, want selected allow-1", outcome)
	}

	mu.Lock()
	gotPerm := permCalled
	gotUpdates := len(updates)
	mu.Unlock()
	if !gotPerm || gotUpdates != 4 {
		t.Fatalf("permCalled=%v updates=%d, want true and 4", gotPerm, gotUpdates)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read event log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 7 {
		t.Fatalf("expected at least 7 event log lines, got %d:\n%s", len(lines), string(data))
	}
}
