package transcript

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

// acpLog is a session's log, filled with lines as the bridge writes them.
type acpLog struct {
	t   *testing.T
	dir string
	src Source
	cur Cursor
}

func newACPLog(t *testing.T) *acpLog {
	l := &acpLog{t: t, dir: t.TempDir()}
	l.add(`{"type":"open","model":"local/test"}`)
	l.src = l.open()
	return l
}

func (l *acpLog) open() Source {
	l.t.Helper()
	src, err := NewRegistry(Deps{HomeDir: l.dir}).For(RunRef{AgentKind: "mine", AgentSessionID: "s1", ACPLogDir: l.dir})
	if err != nil {
		l.t.Fatal(err)
	}
	return src
}

func (l *acpLog) add(lines ...string) {
	l.t.Helper()
	f, err := os.OpenFile(acp.LogPath(l.dir, "s1"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		l.t.Fatal(err)
	}
	defer f.Close()
	for _, line := range lines {
		fmt.Fprintln(f, strings.Replace(line, "{", `{"time":"2027-01-02T10:00:00Z",`, 1))
	}
}

func (l *acpLog) update(lines ...string) {
	for _, line := range lines {
		l.add(`{"type":"update","update":` + line + `}`)
	}
}

// read returns what is new, one line to a message.
func (l *acpLog) read() []string {
	l.t.Helper()
	msgs, cur, err := l.src.Read(context.Background(), l.cur)
	if err != nil {
		l.t.Fatal(err)
	}
	l.cur = cur
	return acpLines(msgs)
}

func acpLines(msgs []model.Message) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s/%s %s: %s", m.Role, m.Kind, m.ToolName, m.Content)))
	}
	return out
}

func (l *acpLog) want(want ...string) {
	l.t.Helper()
	if got := l.read(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		l.t.Fatalf("messages =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (l *acpLog) usage() Usage {
	u, err := l.src.(UsageReader).Usage(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	return u
}

// A turn as OpenCode's ACP server reports it, read while it is written.
func TestACPTranscript(t *testing.T) {
	l := newACPLog(t)
	l.add(`{"type":"user","text":"Run it"}`)
	l.want("user/text : Run it")
	l.update(`{"sessionUpdate":"agent_thought_chunk","messageId":"t1","content":{"type":"text","text":"Let me "}}`)
	l.want()
	l.update(
		`{"sessionUpdate":"agent_thought_chunk","messageId":"t1","content":{"type":"text","text":"see."}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Running "}}`,
		`{"sessionUpdate":"usage_update","used":10,"size":100}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"it."}}`,
	)
	l.want("assistant/thinking : Let me see.")
	// The input of a call comes after the call.
	l.update(`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"shell","title":"shell","kind":"execute","status":"pending","rawInput":{}}`)
	l.want("assistant/text : Running it.")
	l.update(`{"sessionUpdate":"tool_call_update","toolCallId":"c1","title":"ls","rawInput":{"command":"ls"}}`)
	l.want()
	l.add(`{"type":"permission","call":{"toolCallId":"c1"}}`)
	l.want(`assistant/tool_use shell: {"command":"ls"}`)
	l.update(
		`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"a.txt"}}],"rawOutput":{"exit":0}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m2","content":{"type":"text","text":"Done."}}`,
	)
	l.want("tool/tool_result shell: a.txt")
	l.update(`{"sessionUpdate":"usage_update","used":1234,"size":100000,"cost":{"amount":0.25,"currency":"USD"}}`)
	l.add(`{"type":"turn","usage":{"inputTokens":400,"outputTokens":68,"totalTokens":2468,"cachedReadTokens":2000}}`)
	l.want("assistant/text : Done.")
	u := l.usage()
	if u.Input != 400 || u.Output != 68 || u.CacheRead != 2000 || u.CostUSD != 0.25 || u.Model != "local/test" ||
		u.ContextWindow != 100000 || u.Last.Prompt != 1234 || u.Last.At.IsZero() {
		t.Errorf("usage = %+v", u)
	}
	l.want()
}

// Two calls at once, one that fails, one that never said it began, and an id
// used again in the next turn.
func TestACPToolCalls(t *testing.T) {
	l := newACPLog(t)
	l.update(
		`{"sessionUpdate":"tool_call","toolCallId":"a","title":"Read a","kind":"read","status":"pending"}`,
		`{"sessionUpdate":"tool_call","toolCallId":"b","title":"Edit b","kind":"edit","status":"pending","rawInput":{"path":"b"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"b","status":"failed","content":[{"type":"content","content":{"type":"text","text":"no such file"}}]}`,
	)
	l.want()
	l.update(`{"sessionUpdate":"tool_call_update","toolCallId":"a","status":"completed","rawInput":{"path":"a"},"rawOutput":"text of a"}`)
	l.want(
		`assistant/tool_use read: {"path":"a"}`, `assistant/tool_use edit: {"path":"b"}`,
		"tool/error edit: no such file", "tool/tool_result read: text of a",
	)
	l.update(`{"sessionUpdate":"tool_call","toolCallId":"c","title":"Think","kind":"other","status":"pending"}`)
	l.add(`{"type":"turn"}`)
	l.want("assistant/tool_use Think: Think")
	l.update(
		`{"sessionUpdate":"tool_call","toolCallId":"a","title":"Edit x","kind":"edit","status":"completed","content":[{"type":"diff","path":"x","newText":"y"}]}`,
		`{"sessionUpdate":"plan","entries":[{"content":"One","status":"completed"}]}`,
		`{"sessionUpdate":"plan","entries":[{"content":"One","status":"completed"}]}`,
	)
	l.want("assistant/tool_use edit: Edit x", "tool/tool_result edit: x", "assistant/status : - [completed] One")
}

// A reader that starts over, as after a restart of the server, or goes on
// from another reader's cursor, as on a runner, ends with the same messages
// under the same keys, and the same usage.
func TestACPReadAgain(t *testing.T) {
	l := newACPLog(t)
	l.add(`{"type":"user","text":"one"}`)
	l.update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"first"}}`)
	l.add(`{"type":"turn","usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15,"cachedReadTokens":4}}`)
	l.update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"sec"}}`)
	l.want("user/text : one", "assistant/text : first")

	l.src = l.open()
	l.want()
	l.update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ond"}}`)
	l.add(`{"type":"turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`, `{"type":"end"}`)
	l.want("assistant/text : second")
	if u := l.usage(); u.Input != 7 || u.CacheRead != 4 || u.Output != 6 {
		t.Errorf("usage = %+v", u)
	}

	keys := map[string]bool{}
	for range 2 {
		msgs, _, err := l.open().Read(context.Background(), Cursor{})
		if err != nil || len(msgs) != 3 {
			t.Fatalf("from the start: %v, %v", acpLines(msgs), err)
		}
		for _, m := range msgs {
			keys[m.SourceKey] = true
			if m.CreatedAt != time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC) {
				t.Errorf("time = %v", m.CreatedAt)
			}
		}
	}
	if len(keys) != 3 {
		t.Errorf("keys = %v", keys)
	}
}

// A log longer than one Read takes is read in parts, and nothing is lost.
func TestACPLongLog(t *testing.T) {
	l := newACPLog(t)
	long := strings.Repeat("x", 1<<20)
	for i := range 20 {
		l.update(fmt.Sprintf(`{"sessionUpdate":"agent_message_chunk","messageId":"m%d","content":{"type":"text","text":"%d %s"}}`, i, i, long))
	}
	l.add(`{"type":"turn"}`)
	n, reads := 0, 0
	for {
		n += len(l.read())
		reads++
		if !l.src.(BacklogReader).Behind() {
			break
		}
	}
	if n != 20 || reads < 3 {
		t.Fatalf("%d messages in %d reads", n, reads)
	}
	// From the cursor another reader left, only what follows.
	l.src = l.open()
	l.add(`{"type":"user","text":"next"}`)
	var got []string
	for {
		got = append(got, l.read()...)
		if !l.src.(BacklogReader).Behind() {
			break
		}
	}
	if len(got) != 1 || got[0] != "user/text : next" {
		t.Fatalf("after the cursor: %d messages", len(got))
	}
}

func TestACPUsageCounts(t *testing.T) {
	for name, tc := range map[string]struct {
		usage string
		want  Usage
	}{
		// As OpenCode counts: input, cache and output apart.
		"apart": {`{"inputTokens":400,"outputTokens":68,"cachedReadTokens":2000,"totalTokens":2468}`, Usage{Input: 400, Output: 68, CacheRead: 2000}},
		// As the draft of the protocol counts: the cache in the input, the
		// thinking in the output.
		"together":  {`{"inputTokens":2400,"outputTokens":68,"thoughtTokens":8,"cachedReadTokens":1900,"cachedWriteTokens":100,"totalTokens":2468}`, Usage{Input: 400, Output: 60, Reasoning: 8, CacheRead: 1900, CacheWrite: 100}},
		"all apart": {`{"inputTokens":400,"outputTokens":60,"thoughtTokens":8,"cachedReadTokens":2000,"totalTokens":2468}`, Usage{Input: 400, Output: 60, Reasoning: 8, CacheRead: 2000}},
		"no total":  {`{"inputTokens":100,"outputTokens":5,"cachedReadTokens":2000}`, Usage{Input: 100, Output: 5, CacheRead: 2000}},
	} {
		l := newACPLog(t)
		l.add(`{"type":"turn","usage":` + tc.usage + `}`)
		l.read()
		got := l.usage()
		if tc.want.Model = "local/test"; got != tc.want {
			t.Errorf("%s: usage = %+v, want %+v", name, got, tc.want)
		}
	}

	// The cost is the session's, and some agents begin again at nothing when
	// they resume one.
	l := newACPLog(t)
	for _, cost := range []string{"0.5", "0.75", "0.1", "0.2"} {
		l.update(`{"sessionUpdate":"usage_update","used":1,"size":2,"cost":{"amount":` + cost + `,"currency":"USD"}}`)
	}
	l.read()
	if got := l.usage().CostUSD; got < 0.949 || got > 0.951 {
		t.Errorf("cost = %v, want 0.95", got)
	}
}

func TestACPRegistry(t *testing.T) {
	r := NewRegistry(Deps{HomeDir: t.TempDir()})
	if err := r.RegisterSpec(agentadapter.Spec{Kind: "mine", Binary: "mine", Protocol: agentadapter.ProtocolACP}); err != nil {
		t.Fatal(err)
	}
	if !r.Native("mine") || len(r.Capabilities("mine")) == 0 {
		t.Error("an ACP agent has no native conversation")
	}
	if _, err := r.For(RunRef{AgentKind: "mine", AgentSessionID: "s", ACPLogDir: t.TempDir()}); err == nil {
		t.Error("a session without a log opened")
	}
}
