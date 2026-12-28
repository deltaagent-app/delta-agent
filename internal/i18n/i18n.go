// Package i18n is the server's half of translating what it writes for a
// person. The panel speaks the reader's language from its message
// catalogues (web/src/i18n/messages/<locale>.json); text the server words
// itself, such as a setup step, a health check or a status line in a
// conversation, reaches the panel in English. To translate it, the server
// sends a Msg beside the English: the key of the catalogue entry that words
// it and the values that entry asks for. The panel words the Msg in its own
// language and falls back to the English for a key it does not have.
//
// Every such message is defined once, in Go, where it is used:
//
//	var msgResumed = i18n.Define("server.status.resumed",
//		"Resumed the previous agent session {session}.", "{session} is an id.")
//
// The English is an ICU MessageFormat string (a subset: {name}, plural and
// select), so one string serves the CLI, the database and the catalogue.
// web/src/i18n/messages/en.json holds a copy of every server.* message,
// written by `make messages`; TestServerMessages in cmd/delta-agent fails when
// the two differ. A text that stays English (a raw error, a value, text an
// agent reads) is not defined here.
//
// The package is stdlib only, so every other package may use it.
package i18n

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Prefix starts every key the server defines. The panel's own messages
// never use it, so the catalogue tells the two apart.
const Prefix = "server."

// Msg is a text the server wrote, as the panel's catalogue words it: the
// entry's key and the values it asks for (strings and numbers). It travels
// beside the English, in a field named after the text's with a _msg suffix
// ("summary" and "summary_msg").
type Msg struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

// Args are a message's values by name: strings, integers for a plural, or
// a *Msg for a part of the sentence that is itself a message (a check's
// summary inside a longer one), which the panel words in turn.
type Args map[string]any

// Message is one message of the server's catalogue.
type Message struct {
	key     string
	english string
	note    string
	ast     []node
}

var (
	mu       sync.Mutex
	registry = map[string]Message{}
)

// Define adds a message to the server's catalogue and returns it. key starts
// with "server."; english is ICU MessageFormat; note is what a translator
// needs to know (en.json's description), or "". Define panics on a key
// defined twice or a message that does not parse, so a mistake fails every
// test of the package that defines it. Call it from a package-level var.
func Define(key, english, note string) Message {
	if !strings.HasPrefix(key, Prefix) || len(key) == len(Prefix) {
		panic(fmt.Sprintf("i18n: key %q does not start with %q", key, Prefix))
	}
	ast, err := parse(english)
	if err != nil {
		panic(fmt.Sprintf("i18n: %s: %v", key, err))
	}
	if english != strings.TrimSpace(english) {
		panic(fmt.Sprintf("i18n: %s starts or ends with whitespace", key))
	}
	m := Message{key: key, english: english, note: strings.TrimSpace(note), ast: ast}
	mu.Lock()
	defer mu.Unlock()
	if prev, dup := registry[key]; dup {
		if prev.english == m.english && prev.note == m.note {
			// The same text defined again (a catalogue built twice) is the
			// same message.
			return prev
		}
		panic(fmt.Sprintf("i18n: key %q defined twice", key))
	}
	registry[key] = m
	return m
}

// Key is the message's catalogue key.
func (m Message) Key() string { return m.key }

// English is the message's ICU source.
func (m Message) English() string { return m.english }

// Note is the translator's note.
func (m Message) Note() string { return m.note }

// Text is the message in English with args. A value the message asks for
// and args lack is left as {name}.
func (m Message) Text(args Args) string {
	var b strings.Builder
	format(&b, m.ast, args, nil)
	return b.String()
}

// Msg is the message's code and args, for the panel. Only the values the
// message asks for are sent.
func (m Message) Msg(args Args) *Msg {
	out := &Msg{Code: m.key}
	names := argNames(m.ast)
	if len(names) > 0 {
		out.Params = make(map[string]any, len(names))
		for _, name := range names {
			if v, ok := args[name]; ok {
				out.Params[name] = paramValue(v)
			}
		}
	}
	return out
}

// Say is Text and Msg at once, for a pair of fields:
//
//	c.Summary, c.SummaryMsg = msgFound.Say(i18n.Args{"path": path})
func (m Message) Say(args Args) (string, *Msg) {
	return m.Text(args), m.Msg(args)
}

// Args names the values the message asks for, sorted.
func (m Message) Args() []string { return argNames(m.ast) }

// List is items as one value of a message: the first item, joined to the
// rest of the list by sep, a message of {first} and {rest} such as
// "{first}; {rest}", and the rest joined the same way. The panel words each
// separator in its language, and each item that is a *Msg; an item that is
// a string (a name, a path) stays as it is. A list of one item is that
// item, and an empty one is "".
func List[T any](sep Message, items []T) any {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return sep.Msg(Args{"first": items[0], "rest": List(sep, items[1:])})
}

// paramValue keeps numbers as numbers (a plural needs one) and a nested
// message as a message, and turns anything else into its text.
func paramValue(v any) any {
	switch x := v.(type) {
	case string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x
	case *Msg:
		return x
	case Msg:
		return &x
	case map[string]any: // a nested message read back from JSON
		if code, ok := x["code"].(string); ok {
			params, _ := x["params"].(map[string]any)
			return &Msg{Code: code, Params: params}
		}
	case fmt.Stringer:
		return x.String()
	case error:
		return x.Error()
	}
	return fmt.Sprint(v)
}

// All returns every defined message, sorted by key.
func All() []Message {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Message, 0, len(registry))
	for _, m := range registry {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// Lookup returns the message with key.
func Lookup(key string) (Message, bool) {
	mu.Lock()
	defer mu.Unlock()
	m, ok := registry[key]
	return m, ok
}

// Render is the English of a Msg, as the message it names words it; "" for
// a code nothing defines.
func Render(msg *Msg) string {
	if msg == nil {
		return ""
	}
	m, ok := Lookup(msg.Code)
	if !ok {
		return ""
	}
	return m.Text(Args(msg.Params))
}
