package agentbridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentbridge/fakeacp"
)

type acpTest struct {
	*running
	*Client
	t   *testing.T
	dir string
}

func startACP(t *testing.T) *acpTest {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "log")
	r := startBridgeWith(t, fakeacp.EnvLog, Spec{Agent: AgentACP, Name: "Fake", LogDir: dir, Args: []string{fakeacp.Arg}, ClientName: "delta-agent"})
	return &acpTest{running: r, t: t, dir: dir}
}

func openACP(t *testing.T) *acpTest {
	t.Helper()
	a := startACP(t)
	a.Client = a.dial(t)
	if err := a.Call(context.Background(), acp.MethodSessionNew, acp.SessionParams{Cwd: t.TempDir(), MCPServers: []json.RawMessage{}}, nil); err != nil {
		t.Fatal(err)
	}
	if s := a.State(); s.Thread == "" || !atRest(s) {
		t.Fatalf("state of a new session = %+v", s)
	}
	return a
}

// entries is the log of the session, each entry as its type and what it says.
func (a *acpTest) entries() []string {
	a.t.Helper()
	raw, err := os.ReadFile(acp.LogPath(a.dir, a.State().Thread))
	if err != nil {
		a.t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(string(raw)) {
		var e acp.LogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			a.t.Fatal(err)
		}
		switch what := e.Type; {
		case e.Update != nil:
			out = append(out, strings.TrimSpace(e.Update.Type+" "+e.Update.Text()+e.Update.Status))
		case e.Call != nil:
			out = append(out, what+" "+e.Call.Title)
		default:
			out = append(out, strings.TrimSpace(what+" "+e.Text+e.Model))
		}
	}
	return out
}

func (a *acpTest) sent(part string) bool {
	raw, _ := os.ReadFile(a.log)
	return strings.Contains(string(raw), part)
}

func TestACPTurn(t *testing.T) {
	a := openACP(t)
	var info acp.InitializeResult
	if json.Unmarshal(a.State().Info, &info) != nil || !info.AgentCapabilities.LoadSession {
		t.Errorf("info = %s", a.State().Info)
	}
	say(t, a.Client, "m1", "hello")
	if s := await(t, a.Client, atRest); s.Last == nil || s.Last.ID != "m1" || s.Last.Status != "completed" {
		t.Fatalf("last = %+v", s.Last)
	}
	want := []string{"open fake/model", "user hello", "agent_message_chunk Hello f", "agent_message_chunk rom ACP.", "usage_update", "turn"}
	if got := a.entries(); !slices.Equal(got, want) {
		t.Fatalf("log = %q", got)
	}
	if !a.sent(`{"jsonrpc":"2.0","id":1,"method":"initialize"`) || !a.sent(`"clientCapabilities":{}`) {
		t.Error("the agent did not get a plain JSON-RPC initialize without capabilities")
	}
	thread := a.State().Thread
	a.stop()
	<-a.ended
	raw, _ := os.ReadFile(acp.LogPath(a.dir, thread))
	if !strings.HasSuffix(strings.TrimSpace(string(raw)), `"type":"end"}`) {
		t.Errorf("the log does not say the agent ended: %s", raw)
	}
}

// ACP takes one prompt at a time: a message sent meanwhile has the next turn,
// and the agent never reads as idle in between.
func TestACPInterruptAndQueuedMessage(t *testing.T) {
	a := openACP(t)
	say(t, a.Client, "m1", "work")
	say(t, a.Client, "m2", "more work")
	if s := a.State(); s.Turn != "m1" || !s.Active || a.sent("more work") {
		t.Fatalf("with a message waiting: %+v", s)
	}
	if err := a.Call(context.Background(), acp.MethodSessionCancel, nil, nil); err != nil {
		t.Fatal(err)
	}
	s := await(t, a.Client, func(s State) bool { return s.Last != nil })
	if s.Last.ID != "m1" || s.Last.Status != "interrupted" || s.Turn != "m2" || !s.Active {
		t.Fatalf("after the interrupt: %+v, last %+v", s, s.Last)
	}
	if err := a.Call(context.Background(), acp.MethodSessionCancel, nil, nil); err != nil {
		t.Fatal(err)
	}
	if s := await(t, a.Client, atRest); s.Last.ID != "m2" || s.Last.Status != "interrupted" {
		t.Fatalf("last = %+v", s.Last)
	}
	if err := a.Call(context.Background(), acp.MethodSessionCancel, nil, nil); err != nil {
		t.Fatalf("an interrupt at rest: %v", err)
	}
}

func TestACPPermission(t *testing.T) {
	a := openACP(t)
	ctx := context.Background()
	say(t, a.Client, "m1", "command")
	s := await(t, a.Client, func(s State) bool { return len(s.Requests) == 1 })
	req := s.Requests[0]
	// The request named only the call; the rest was told before.
	var call acp.PermissionCall
	if json.Unmarshal(req.Call, &call) != nil || req.Method != acp.MethodRequestPermission || string(req.ID) != "0" ||
		call.Name != "shell" || call.Kind != "execute" || string(call.RawInput) != `{"command":"go test ./..."}` {
		t.Fatalf("request = %+v, call %s", req, req.Call)
	}
	again := a.dial(t)
	if n := len(again.State().Requests); n != 1 {
		t.Fatalf("a server that connects later finds %d requests", n)
	}
	if err := again.Answer(ctx, req.ID, acp.PermissionResult{Outcome: acp.PermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: "once"}}); err != nil {
		t.Fatal(err)
	}
	var rpc *RPCError
	if err := a.Answer(ctx, req.ID, nil); !errors.As(err, &rpc) || rpc.Code != CodeNotPending {
		t.Errorf("a second answer: %v", err)
	}
	await(t, a.Client, atRest)
	log := strings.Join(a.entries(), "\n")
	if !strings.Contains(log, "permission go test ./...") || !strings.Contains(log, "tool_call_update completed") || !strings.Contains(log, "with once.") {
		t.Errorf("log = %s", log)
	}

	// An interrupt answers what is open: the agent waits for that.
	say(t, a.Client, "m2", "edit")
	s = await(t, a.Client, func(s State) bool { return len(s.Requests) == 1 })
	if json.Unmarshal(s.Requests[0].Call, &call) != nil || !strings.Contains(string(call.Content), `"newText":"b\n"`) {
		t.Errorf("the edit asked about = %s", s.Requests[0].Call)
	}
	if err := a.Call(ctx, acp.MethodSessionCancel, nil, nil); err != nil {
		t.Fatal(err)
	}
	if s := await(t, a.Client, atRest); s.Last.Status != "interrupted" || len(s.Requests) != 0 {
		t.Errorf("after the interrupt: %+v", s)
	}

	// The agent takes back its question itself.
	say(t, a.Client, "m3", "withdraw")
	if s := await(t, a.Client, func(s State) bool { return atRest(s) && s.Last.ID == "m3" }); s.Last.Status != "completed" || len(s.Requests) != 0 {
		t.Errorf("after it withdrew: %+v", s)
	}
}

// Files and terminals would be served outside the run's isolation.
func TestACPOffersNothingElse(t *testing.T) {
	a := openACP(t)
	say(t, a.Client, "m1", "files")
	if s := await(t, a.Client, atRest); s.Last.Status != "completed" {
		t.Fatalf("last = %+v", s.Last)
	}
	if log := strings.Join(a.entries(), ""); !strings.Contains(log, "-32601") {
		t.Errorf("log = %s", log)
	}
}

func TestACPFailedTurns(t *testing.T) {
	a := openACP(t)
	say(t, a.Client, "m1", "limit")
	if s := await(t, a.Client, atRest); s.Last.Status != "failed" || !strings.Contains(s.Last.Error, "Usage limit reached") {
		t.Errorf("last = %+v", s.Last)
	}
	say(t, a.Client, "m2", "refuse")
	if s := await(t, a.Client, func(s State) bool { return atRest(s) && s.Last.ID == "m2" }); s.Last.Status != "failed" || s.Last.ErrorKind != "refusal" {
		t.Errorf("last = %+v", s.Last)
	}
	if err := a.Call(context.Background(), MethodUser, UserMessage{ID: "m3", Text: "crash"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-a.ended; err == nil || !strings.Contains(err.Error(), "fake ACP agent crashed") {
		t.Errorf("ended with %v", err)
	}
}

func TestACPOpensAnEarlierSession(t *testing.T) {
	t.Setenv(fakeacp.EnvSessions, "ses_old")
	for _, method := range []string{acp.MethodSessionLoad, acp.MethodSessionResume} {
		a := startACP(t)
		a.Client = a.dial(t)
		open := func(id string) error {
			return a.Call(context.Background(), method, acp.SessionParams{SessionID: id, Cwd: "/", MCPServers: []json.RawMessage{}}, nil)
		}
		if err := open("ses_gone"); err == nil || !strings.Contains(err.Error(), "session not found") || a.State().Thread != "" {
			t.Errorf("%s of a session that is gone: %v", method, err)
		}
		if err := a.Call(context.Background(), MethodUser, UserMessage{ID: "m0", Text: "hello"}, nil); err == nil {
			t.Error("a message was taken without a session")
		}
		if err := open("ses_old"); err != nil || a.State().Thread != "ses_old" {
			t.Fatalf("%s: %v, %+v", method, err, a.State())
		}
		say(t, a.Client, "m1", "hello")
		await(t, a.Client, atRest)
		if log := strings.Join(a.entries(), "\n"); strings.Contains(log, "replayed") || !strings.Contains(log, "user hello") {
			t.Errorf("%s: log = %s", method, log)
		}
	}
}

func TestACPOtherVersion(t *testing.T) {
	t.Setenv(fakeacp.EnvVersion, "2")
	a := startACP(t)
	select {
	case err := <-a.ended:
		if err == nil || !strings.Contains(err.Error(), "speaks version 2 of the Agent Client Protocol") {
			t.Fatalf("ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the bridge went on with an agent of another version")
	}
}
