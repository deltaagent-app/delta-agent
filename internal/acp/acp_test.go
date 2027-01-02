package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Lines as OpenCode's ACP server writes them.
func TestUpdatesAsAgentsSendThem(t *testing.T) {
	read := func(line string) SessionUpdate {
		t.Helper()
		var u SessionUpdate
		if err := json.Unmarshal([]byte(line), &u); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		return u
	}
	if u := read(`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Done"}}`); u.Text() != "Done" || u.MessageID != "m1" {
		t.Errorf("message = %+v", u)
	}
	call := read(`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"shell","title":"shell","kind":"execute","status":"pending","locations":[],"rawInput":{}}`).ToolCall
	later := read(`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","title":"ls","rawInput":{"command":"ls"},"content":[{"type":"content","content":{"type":"text","text":"a.txt"}},{"type":"diff","path":"/r/a","oldText":null,"newText":"x"}]}`)
	call.Merge(later.ToolCall)
	if call.Name != "shell" || call.Title != "ls" || call.Kind != "execute" || call.Status != ToolCompleted || string(call.RawInput) != `{"command":"ls"}` {
		t.Errorf("merged call = %+v", call)
	}
	if c := ToolContents(later.Content); len(c) != 2 || c[0].Content.Text != "a.txt" || c[1].Path != "/r/a" || c[1].NewText != "x" {
		t.Errorf("content = %+v", c)
	}
	if u := read(`{"sessionUpdate":"usage_update","used":1234,"size":100000,"cost":{"amount":0.5,"currency":"USD"}}`); u.Used != 1234 || u.Size != 100000 || u.Cost == nil || u.Cost.Amount != 0.5 {
		t.Errorf("usage = %+v", u)
	}

	var caps InitializeResult
	if err := json.Unmarshal([]byte(`{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"close":{},"resume":{}}}}`), &caps); err != nil {
		t.Fatal(err)
	}
	if !caps.AgentCapabilities.LoadSession || caps.AgentCapabilities.SessionCapabilities.Resume == nil {
		t.Errorf("capabilities = %+v", caps)
	}
	var opened SessionResult
	if err := json.Unmarshal([]byte(`{"sessionId":"s","configOptions":[{"id":"fast","type":"boolean","currentValue":true},{"id":"m","category":"model","currentValue":"local/test"}]}`), &opened); err != nil {
		t.Fatal(err)
	}
	if got := ModelOf(opened.ConfigOptions); got != "local/test" {
		t.Errorf("model = %q", got)
	}
}

func TestLogPathStaysInItsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "acp")
	if got := LogPath(dir, "ses_1-a.b"); got != filepath.Join(dir, "ses_1-a.b.jsonl") {
		t.Errorf("plain id: %s", got)
	}
	seen := map[string]bool{}
	for _, id := range []string{"../../etc/x", "a/b", `a\b`, "..", ".hidden", "a b", "a\x00b", strings.Repeat("x", 300)} {
		got := LogPath(dir, id)
		if filepath.Dir(got) != dir || !strings.HasPrefix(filepath.Base(got), "sha256-") || seen[got] {
			t.Errorf("LogPath(%q) = %s", id, got)
		}
		seen[got] = true
	}
}

func TestEventLogAppendsAndMendsAHalfLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "acp")
	l, err := OpenEventLog(dir, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(LogEntry{Type: LogUser, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	if err := l.Append(LogEntry{Type: LogUser}); err == nil {
		t.Error("a closed log took an entry")
	}
	path := LogPath(dir, "s1")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("log file: %v %v", info, err)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"type":"upd`)
	_ = f.Close()

	if l, err = OpenEventLog(dir, "s1"); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.Append(LogEntry{Type: LogOpen}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var last LogEntry
	if len(lines) != 3 || json.Unmarshal([]byte(lines[2]), &last) != nil || last.Type != LogOpen || last.Time.IsZero() {
		t.Fatalf("log = %q", lines)
	}
	if _, err := OpenEventLog(dir, ""); err == nil {
		t.Error("a session without an id got a log")
	}
}

func TestModelOption(t *testing.T) {
	for _, tt := range []struct{ name, options, id, current, values string }{
		{"flat", `[{"id":"mode","category":"mode","currentValue":"ask"},{"id":"m","category":"model","currentValue":"a","options":[{"value":"a","name":"A"},{"value":"b","name":"B"}]}]`, "m", "a", "a b"},
		{"groups", `[{"id":"model","currentValue":"b","options":[{"group":"g","name":"G","options":[{"value":"a","name":"A"}]},{"group":"h","name":"H","options":[{"value":"b","name":"B"}]}]}]`, "model", "b", "a b"},
		{"no choice", `[{"id":"model","category":"model","currentValue":"a"}]`, "model", "a", ""},
		{"another category", `[{"id":"model","category":"mode","currentValue":"a"}]`, "", "", ""},
		{"none", `[]`, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var options []ConfigOption
			if err := json.Unmarshal([]byte(tt.options), &options); err != nil {
				t.Fatal(err)
			}
			o := ModelOption(options)
			if o == nil {
				o = &ConfigOption{}
			}
			if got := strings.Join(o.Values(), " "); o.ID != tt.id || o.Current() != tt.current || got != tt.values {
				t.Errorf("model option = %q at %q of %q", o.ID, o.Current(), got)
			}
			logged := SessionUpdate{Type: UpdateConfig, ConfigOptions: options}.ForLog()
			for i, l := range logged.ConfigOptions {
				if l.Options != nil || string(l.CurrentValue) != string(options[i].CurrentValue) {
					t.Errorf("logged = %+v", l)
				}
			}
			if tt.values != "" && ModelOption(options).Options == nil {
				t.Error("ForLog changed the update itself")
			}
		})
	}
}
