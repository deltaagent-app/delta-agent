package i18n

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestFormat(t *testing.T) {
	cases := []struct {
		src  string
		args Args
		want string
	}{
		{"Plain text.", nil, "Plain text."},
		{"It''s here", nil, "It's here"},
		{"GitHub's token", nil, "GitHub's token"},
		{"Resumed session {id}.", Args{"id": "abc"}, "Resumed session abc."},
		{"Missing {id}.", nil, "Missing {id}."},
		{"{n, plural, one {# subtask} other {# subtasks}}", Args{"n": 1}, "1 subtask"},
		{"{n, plural, one {# subtask} other {# subtasks}}", Args{"n": 3}, "3 subtasks"},
		{"{n, plural, =0 {none} one {one} other {#}}", Args{"n": 0}, "none"},
		{"{n, plural, one {one} other {# items}}", Args{"n": int64(12)}, "12 items"},
		{"{n, plural, one {one} other {# items}}", Args{"n": 2.5}, "2.5 items"},
		{"{kind, select, claude {Claude Code} other {{kind}}}", Args{"kind": "claude"}, "Claude Code"},
		{"{kind, select, claude {Claude Code} other {{kind}}}", Args{"kind": "aider"}, "aider"},
		{"{n, plural, one {{k, select, a {# A} other {# B}}} other {# many}}", Args{"n": 1, "k": "a"}, "1 A"},
		{"Issue #42 at 5 < 6", nil, "Issue #42 at 5 < 6"},
		{"Settings › Health", nil, "Settings › Health"},
	}
	for _, c := range cases {
		ast, err := parse(c.src)
		if err != nil {
			t.Errorf("parse %q: %v", c.src, err)
			continue
		}
		var b strings.Builder
		format(&b, ast, c.args, nil)
		if got := b.String(); got != c.want {
			t.Errorf("format %q with %v = %q, want %q", c.src, c.args, got, c.want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, src := range []string{
		"open {",
		"close }",
		"{}",
		"{n, number}",
		"{n, plural, one {x}}",
		"{n, plural, single {x} other {y}}",
		"{n, plural, =x {x} other {y}}",
		"{k, select, a {x} a {y} other {z}}",
		"a <b>tag</b>",
		"quoted '{name}'",
		"{n, plural other {x}}",
	} {
		if err := Parse(src); err == nil {
			t.Errorf("Parse(%q) accepted it", src)
		}
	}
}

func TestMsgSendsOnlyItsArgs(t *testing.T) {
	m := Message{key: "server.test.x"}
	m.ast, _ = parse("{a} and {n, plural, one {#} other {#}}")
	got := m.Msg(Args{"a": "x", "n": 2, "extra": "no"})
	want := &Msg{Code: "server.test.x", Params: map[string]any{"a": "x", "n": 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Msg = %#v, want %#v", got, want)
	}
	if m.Text(Args{"a": "x", "n": 2}) != "x and 2" {
		t.Fatalf("Text = %q", m.Text(Args{"a": "x", "n": 2}))
	}
	if names := m.Args(); !reflect.DeepEqual(names, []string{"a", "n"}) {
		t.Fatalf("Args = %v", names)
	}
	plain := Message{key: "server.test.y"}
	plain.ast, _ = parse("Plain.")
	if p := plain.Msg(nil); p.Params != nil {
		t.Fatalf("a message without values sends params %v", p.Params)
	}
	data, _ := json.Marshal(plain.Msg(nil))
	if string(data) != `{"code":"server.test.y"}` {
		t.Fatalf("json = %s", data)
	}
}

func TestDefine(t *testing.T) {
	m := Define("server.i18nTest.define", "Hello {name}.", "A greeting.")
	if m.Text(Args{"name": "Ada"}) != "Hello Ada." {
		t.Fatalf("Text = %q", m.Text(Args{"name": "Ada"}))
	}
	if again := Define("server.i18nTest.define", "Hello {name}.", "A greeting."); again.Key() != m.Key() {
		t.Fatal("the same definition twice is not the same message")
	}
	if got := Render(m.Msg(Args{"name": "Bo"})); got != "Hello Bo." {
		t.Fatalf("Render = %q", got)
	}
	for _, bad := range []func(){
		func() { Define("server.i18nTest.define", "Other text.", "") },
		func() { Define("panel.key", "Text.", "") },
		func() { Define("server.i18nTest.bad", "{", "") },
		func() { Define("server.i18nTest.space", " padded", "") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("Define accepted a bad message")
				}
			}()
			bad()
		}()
	}
}

// The catalogue is written exactly as the panel's tools keep it, so `make
// messages` changes only the server's entries.
func TestCatalogueRoundTrip(t *testing.T) {
	const path = "../../web/src/i18n/messages/en.json"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	entries, err := ReadCatalogue(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := EncodeCatalogue(entries)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, data) {
		a, b := string(data), string(out)
		i := 0
		for i < len(a) && i < len(b) && a[i] == b[i] {
			i++
		}
		lo := max(0, i-80)
		t.Fatalf("re-encoding en.json changes it at byte %d:\nfile: %q\nours: %q", i, a[lo:min(len(a), i+80)], b[lo:min(len(b), i+80)])
	}
}

func TestCatalogueDiff(t *testing.T) {
	m := Message{key: "server.a", english: "A", note: "n"}
	entries := map[string]Entry{
		"panel.x":  {DefaultMessage: "X"},
		"server.a": {DefaultMessage: "old", Description: "n"},
		"server.z": {DefaultMessage: "gone"},
	}
	diffs, updated := CatalogueDiff(entries, []Message{m})
	if len(diffs) != 2 {
		t.Fatalf("diffs = %v", diffs)
	}
	want := map[string]Entry{"panel.x": {DefaultMessage: "X"}, "server.a": {DefaultMessage: "A", Description: "n"}}
	if !reflect.DeepEqual(updated, want) {
		t.Fatalf("updated = %v", updated)
	}
}

// A list is one value: each separator a message, the items as they came.
func TestList(t *testing.T) {
	sep := Define("server.test.list.semicolon", "{first}; {rest}", "test")
	item := Define("server.test.list.item", "can read {what}", "test")
	outer := Define("server.test.list.outer", "the agent {risks}", "test")
	if got := List(sep, []string{}); got != "" {
		t.Fatalf("empty list = %#v", got)
	}
	if got := List(sep, []string{"/a"}); got != "/a" {
		t.Fatalf("one item = %#v", got)
	}
	items := []any{item.Msg(Args{"what": "the key"}), "/b", item.Msg(Args{"what": "the database"})}
	text, msg := outer.Say(Args{"risks": List(sep, items)})
	if want := "the agent can read the key; /b; can read the database"; text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var back Msg
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := Render(&back); got != text {
		t.Fatalf("Render(decoded) = %q, want %q (%s)", got, text, raw)
	}
	if !strings.Contains(string(raw), `"rest":{"code":"server.test.list.semicolon","params":{"first":"/b"`) {
		t.Fatalf("json = %s", raw)
	}
}

// A value may be a message of its own: the English renders it, the Msg
// carries it as {code, params}, and a Msg read back from JSON renders alike.
func TestNestedMessage(t *testing.T) {
	inner := Define("server.test.nested.inner", "{agent} is signed in", "test")
	outer := Define("server.test.nested.outer",
		"{summary}; Delta Agent holds the sign-in for {count, plural, one {# account} other {# accounts}}", "test")
	text, msg := outer.Say(Args{"summary": inner.Msg(Args{"agent": "Codex"}), "count": 2})
	if want := "Codex is signed in; Delta Agent holds the sign-in for 2 accounts"; text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"code":"server.test.nested.outer","params":{"count":2,"summary":{"code":"server.test.nested.inner","params":{"agent":"Codex"}}}}`; string(raw) != want {
		t.Fatalf("json = %s, want %s", raw, want)
	}
	var back Msg
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := Render(&back); got != text {
		t.Fatalf("Render(decoded) = %q, want %q", got, text)
	}
}
