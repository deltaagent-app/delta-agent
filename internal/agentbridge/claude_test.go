package agentbridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge/fakeclaude"
)

const claudeThread = "11111111-1111-4111-8111-111111111111"

func startClaude(t *testing.T, args ...string) *running {
	t.Helper()
	return startBridgeWith(t, fakeclaude.EnvLog, Spec{
		Agent: AgentClaude, Thread: claudeThread,
		Args: append([]string{"-p", "--input-format", "stream-json", "--session-id", claudeThread}, args...),
	})
}

func say(t *testing.T, c *Client, id, text string) {
	t.Helper()
	if err := c.Call(context.Background(), MethodUser, UserMessage{ID: id, Text: text}, nil); err != nil {
		t.Fatal(err)
	}
}

func atRest(s State) bool { return s.Turn == "" && !s.Active }

func TestClaudeTurn(t *testing.T) {
	for _, plain := range []string{"", "1"} {
		t.Run("plain="+plain, func(t *testing.T) {
			t.Setenv(fakeclaude.EnvPlain, plain)
			c := startClaude(t, "--permission-mode", "acceptEdits").dial(t)
			if s := c.State(); s.Thread != claudeThread || s.Mode != "acceptEdits" || !atRest(s) {
				t.Fatalf("state at the start = %+v", s)
			}
			say(t, c, "m1", "work")
			if s := c.State(); s.Turn != "m1" || !s.Active {
				t.Fatalf("the message is sent and the turn does not run: %+v", s)
			}
			if err := c.Call(context.Background(), "interrupt", nil, nil); err != nil {
				t.Fatal(err)
			}
			if s := await(t, c, atRest); s.Last == nil || s.Last.Status != "interrupted" || s.Last.ID != "result-of-m1" {
				t.Fatalf("last = %+v", s.Last)
			}
			say(t, c, "m2", "hello")
			if s := await(t, c, atRest); s.Last.Status != "completed" || s.Last.ID != "result-of-m2" {
				t.Fatalf("last = %+v", s.Last)
			}
		})
	}
}

// A message sent while a turn runs is part of it, or has the next one. Either
// way the agent never reads as idle in between.
func TestClaudeQueuedMessage(t *testing.T) {
	c := startClaude(t).dial(t)
	say(t, c, "m1", "work")
	say(t, c, "m2", "more work")
	if err := c.Call(context.Background(), "interrupt", nil, nil); err != nil {
		t.Fatal(err)
	}
	s := await(t, c, func(s State) bool { return s.Last != nil })
	if atRest(s) {
		t.Fatalf("at rest with a message waiting: %+v", s)
	}
	say(t, c, "m3", "finish")
	if s := await(t, c, atRest); s.Last.ID != "result-of-m2" || s.Last.Status != "completed" {
		t.Fatalf("last = %+v", s.Last)
	}
}

func TestClaudeRequests(t *testing.T) {
	r := startClaude(t)
	c := r.dial(t)
	ctx := context.Background()
	say(t, c, "m1", "command")
	s := await(t, c, func(s State) bool { return len(s.Requests) == 1 })
	req := s.Requests[0]
	if req.Method != "can_use_tool" || !strings.Contains(string(req.Params), `"command":"go test ./..."`) || s.Turn != "m1" {
		t.Fatalf("request = %+v, turn %q", req, s.Turn)
	}
	// A server that connects later finds it open.
	again := r.dial(t)
	if got := again.State().Requests; len(got) != 1 || string(got[0].ID) != string(req.ID) {
		t.Fatalf("requests after connecting again = %+v", got)
	}
	if err := again.Answer(ctx, req.ID, map[string]any{"behavior": "allow"}); err != nil {
		t.Fatal(err)
	}
	await(t, c, atRest)
	if err := c.Answer(ctx, req.ID, map[string]any{"behavior": "allow"}); err == nil || err.(*RPCError).Code != CodeNotPending {
		t.Fatalf("a second answer: %v", err)
	}

	// An interrupt takes an open request back.
	say(t, c, "m2", "edit")
	await(t, c, func(s State) bool { return len(s.Requests) == 1 })
	if err := c.Call(ctx, "interrupt", nil, nil); err != nil {
		t.Fatal(err)
	}
	if s := await(t, c, atRest); len(s.Requests) != 0 {
		t.Fatalf("requests after the interrupt = %+v", s.Requests)
	}

	// A refusal is an error to Claude.
	say(t, c, "m3", "strange")
	s = await(t, c, func(s State) bool { return len(s.Requests) == 1 })
	if err := c.Refuse(ctx, s.Requests[0].ID, "not known here"); err != nil {
		t.Fatal(err)
	}
	await(t, c, atRest)
	log, err := os.ReadFile(r.log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`{"request_id":"ask-1","response":{"behavior":"allow"},"subtype":"success"}`,
		`{"error":"not known here","request_id":"ask-3","subtype":"error"}`,
	} {
		if !strings.Contains(string(log), want) {
			t.Errorf("claude did not get %s", want)
		}
	}
}

func TestClaudeFailedTurnAndUsage(t *testing.T) {
	c := startClaude(t).dial(t)
	say(t, c, "m1", "limit")
	s := await(t, c, atRest)
	if s.Last.Status != "failed" || s.Last.ErrorKind != "rate_limit" || !strings.Contains(s.Last.Error, "session limit") {
		t.Fatalf("last = %+v", s.Last)
	}
	var usage struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(s.Usage, &usage) != nil || usage.Status != "rejected" {
		t.Fatalf("usage = %s", s.Usage)
	}
	say(t, c, "m2", "hello")
	if s := await(t, c, atRest); s.Last.Status != "completed" || s.Last.ErrorKind != "" {
		t.Fatalf("the next turn kept the error: %+v", s.Last)
	}
}

func TestClaudeClearStartsAnotherConversation(t *testing.T) {
	c := startClaude(t).dial(t)
	say(t, c, "m1", "/clear")
	if s := await(t, c, atRest); s.Thread == claudeThread || s.Thread == "" {
		t.Fatalf("thread = %q", s.Thread)
	}
}

func TestClaudeUnknownSession(t *testing.T) {
	r := startBridgeWith(t, fakeclaude.EnvLog, Spec{
		Agent: AgentClaude, Thread: claudeThread, Exit: filepath.Join(t.TempDir(), "exit"),
		Args: []string{"-p", "--input-format", "stream-json", "--resume", claudeThread},
	})
	select {
	case err := <-r.ended:
		if err == nil || !strings.Contains(err.Error(), "No conversation found") {
			t.Fatalf("ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the bridge goes on without its agent")
	}
}

func TestUnknownAgent(t *testing.T) {
	r := startBridgeWith(t, fakeclaude.EnvLog, Spec{Agent: "other"})
	if err := <-r.ended; err == nil || !strings.Contains(err.Error(), `"other"`) {
		t.Fatalf("ended with %v", err)
	}
}
