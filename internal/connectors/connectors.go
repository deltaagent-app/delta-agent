// Package connectors is the catalogue of standard connections: services
// Delta Agent knows how to connect, each with one or more setup methods that the
// UI walks the human through. A method is a connection template: fixed parts
// (kind, transport, command, URL) plus fields the human fills in (a token, a
// host, a read-only switch), and Render turns the filled-in fields into the
// parts of a connection.
//
// The package is data and pure functions: no I/O, no store. The orchestrator
// serves the catalogue and creates the rendered connection through its normal
// validation, so a template can never produce a connection the API would
// refuse from a human typing it by hand.
package connectors

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// Connection kinds and MCP transports, as model.Connection spells them.
const (
	KindMCP = "mcp"
	KindAPI = "api"

	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// Field types.
const (
	// FieldSecret is a credential. It is never shown again, and a template
	// may put it only into env or header values, never into a URL, an
	// argument or a description, so it stays sealed and out of argv.
	FieldSecret = "secret"
	// FieldText is a one-line value such as a host name or a project id.
	FieldText = "text"
	// FieldURL is an http(s) address; a trailing slash is dropped.
	FieldURL = "url"
	// FieldToggle is a switch: "true" when on, "" when off.
	FieldToggle = "toggle"
	// FieldSelect is one of Options.
	FieldSelect = "select"
)

// ErrInput reports setup values a method cannot use: a missing required
// field, a value of the wrong shape, or a field the method does not have.
var ErrInput = errors.New("invalid setup")

// Template is one service of the catalogue.
//
// Every text a person reads in the setup wizard has a sibling Msg, sent as
// <field>_msg, that the panel words in its own language (messages.go fills
// them in). The rest stays English: names, marks, URLs, values, a method's
// Description and Requires, and a field's Placeholder.
type Template struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Mark is a two-character monogram the UI draws on a plain tile when it
	// has no logo or glyph for the service (web/src/components/ServiceIcon.tsx).
	Mark string `json:"mark"`
	// Category is one of Categories(); the panel filters on this English
	// value and shows CategoryMsg.
	Category    string    `json:"category"`
	CategoryMsg *i18n.Msg `json:"category_msg,omitempty"`
	// Summary is the one line on the catalogue card.
	Summary    string    `json:"summary"`
	SummaryMsg *i18n.Msg `json:"summary_msg,omitempty"`
	// About is the paragraph that opens the setup wizard.
	About    string    `json:"about"`
	AboutMsg *i18n.Msg `json:"about_msg,omitempty"`
	// ConnectionName is the default connection name, which agents see as
	// the MCP server name.
	ConnectionName string   `json:"connection_name"`
	DocsURL        string   `json:"docs_url"`
	Methods        []Method `json:"methods"`
}

// Method is one way to connect a service: an MCP server or an API whose
// credentials reach the agent's shell.
type Method struct {
	ID         string    `json:"id"`
	Label      string    `json:"label"`
	LabelMsg   *i18n.Msg `json:"label_msg,omitempty"`
	Summary    string    `json:"summary"`
	SummaryMsg *i18n.Msg `json:"summary_msg,omitempty"`
	// Recommended marks the method the wizard picks first.
	Recommended bool   `json:"recommended,omitempty"`
	Kind        string `json:"kind"`
	Transport   string `json:"transport,omitempty"`
	Command     string `json:"command,omitempty"`
	Args        []Arg  `json:"args,omitempty"`
	// URL is the MCP endpoint or the API's base URL. Query entries are
	// appended to it.
	URL     string  `json:"url,omitempty"`
	Query   []Entry `json:"query,omitempty"`
	Env     []Entry `json:"env,omitempty"`
	Headers []Entry `json:"headers,omitempty"`
	// Description is the connection's default description, the text every
	// task's context carries about it. It stays English: agents read it, and
	// the human may edit it before the connection is made.
	Description string  `json:"description"`
	Fields      []Field `json:"fields"`
	// Steps guide the human through getting the values the fields ask for.
	Steps []Step `json:"steps"`
	// SignIn marks a remote server that signs the human in with OAuth
	// through the agent CLI when the connection sends no credential.
	SignIn bool `json:"sign_in,omitempty"`
	// Requires names a program the agent's machine needs, such as npx.
	Requires string `json:"requires,omitempty"`
	// Note is a caveat shown beside the method.
	Note    string    `json:"note,omitempty"`
	NoteMsg *i18n.Msg `json:"note_msg,omitempty"`
	// Agents lists the agent kinds that load a connection made this way.
	// The orchestrator fills it in when it serves the catalogue.
	Agents []string `json:"agents"`
}

// Field is one value the human fills in.
type Field struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	LabelMsg *i18n.Msg `json:"label_msg,omitempty"`
	Type     string    `json:"type"`
	Required bool      `json:"required,omitempty"`
	Default  string    `json:"default,omitempty"`
	// Placeholder is an example of the value (a token's prefix, a host
	// name, an address), not words, so it has no Msg.
	Placeholder string    `json:"placeholder,omitempty"`
	Hint        string    `json:"hint,omitempty"`
	HintMsg     *i18n.Msg `json:"hint_msg,omitempty"`
	// Pattern is a regular expression a non-empty value must match. It is
	// written so that Go and JavaScript read it the same way.
	Pattern string   `json:"pattern,omitempty"`
	Options []Option `json:"options,omitempty"`
}

// Option is one choice of a select field.
type Option struct {
	Value    string    `json:"value"`
	Label    string    `json:"label"`
	LabelMsg *i18n.Msg `json:"label_msg,omitempty"`
}

// Step is one instruction of the setup guide, with an optional link. The
// link may use {field} placeholders of non-secret fields.
type Step struct {
	Text    string    `json:"text"`
	TextMsg *i18n.Msg `json:"text_msg,omitempty"`
	URL     string    `json:"url,omitempty"`
}

// Entry is a named value (an env variable, a header or a query parameter).
// Its value may use {field} placeholders. The entry is left out when a field
// it uses is empty, or when When names a field that is empty (off).
type Entry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	When  string `json:"when,omitempty"`
}

// Arg is one command argument, left out like an Entry.
type Arg struct {
	Value string `json:"value"`
	When  string `json:"when,omitempty"`
}

// Rendered is a method with its fields filled in: the parts of a connection.
type Rendered struct {
	Kind        string
	Transport   string
	Command     string
	Args        []string
	URL         string
	Env         map[string]string
	Headers     map[string]string
	Description string
}

var placeholderRE = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)

// Find returns the catalogue entry with id.
func Find(id string) (Template, bool) {
	for _, t := range catalog {
		if t.ID == id {
			return t, true
		}
	}
	return Template{}, false
}

// Catalog returns every template, in display order. The caller gets its own
// copy and may change it.
func Catalog() []Template {
	out := make([]Template, len(catalog))
	for i, t := range catalog {
		t.Methods = append([]Method(nil), t.Methods...)
		out[i] = t
	}
	return out
}

// Method returns the method with id, or the recommended one (the first when
// none is) for an empty id.
func (t Template) Method(id string) (Method, bool) {
	if id == "" {
		for _, m := range t.Methods {
			if m.Recommended {
				return m, true
			}
		}
		if len(t.Methods) > 0 {
			return t.Methods[0], true
		}
		return Method{}, false
	}
	for _, m := range t.Methods {
		if m.ID == id {
			return m, true
		}
	}
	return Method{}, false
}

// Render fills the method in with values, keyed by field. A field missing
// from values takes its default; a toggle sent as anything but true, on, yes
// or 1 is off.
func (m Method) Render(values map[string]string) (Rendered, error) {
	known := make(map[string]bool, len(m.Fields))
	for _, f := range m.Fields {
		known[f.Key] = true
	}
	for k := range values {
		if !known[k] {
			return Rendered{}, fmt.Errorf("%w: this setup has no field %q", ErrInput, k)
		}
	}
	vals := make(map[string]string, len(m.Fields))
	for _, f := range m.Fields {
		raw, sent := values[f.Key]
		v, err := f.normalise(raw, sent)
		if err != nil {
			return Rendered{}, err
		}
		vals[f.Key] = v
	}

	r := Rendered{
		Kind:      m.Kind,
		Transport: m.Transport,
		Command:   m.Command,
		Env:       map[string]string{},
		Headers:   map[string]string{},
	}
	for _, a := range m.Args {
		if v, ok := expandEntry(a.Value, a.When, vals); ok {
			r.Args = append(r.Args, v)
		}
	}
	for _, e := range m.Env {
		if v, ok := expandEntry(e.Value, e.When, vals); ok {
			r.Env[e.Name] = v
		}
	}
	for _, e := range m.Headers {
		if v, ok := expandEntry(e.Value, e.When, vals); ok {
			r.Headers[e.Name] = v
		}
	}
	if m.URL != "" {
		u, ok := expand(m.URL, vals)
		if !ok {
			return Rendered{}, fmt.Errorf("%w: the address needs every field it uses", ErrInput)
		}
		query := url.Values{}
		for _, e := range m.Query {
			if v, ok := expandEntry(e.Value, e.When, vals); ok {
				query.Add(e.Name, v)
			}
		}
		if len(query) > 0 {
			sep := "?"
			if strings.Contains(u, "?") {
				sep = "&"
			}
			u += sep + query.Encode()
		}
		r.URL = u
	}
	r.Description = expandText(m.Description, vals)
	return r, nil
}

// normalise checks one field's value and applies its default.
func (f Field) normalise(raw string, sent bool) (string, error) {
	v := strings.TrimSpace(raw)
	if f.Type == FieldToggle {
		if !sent {
			v = f.Default
		}
		switch strings.ToLower(v) {
		case "true", "on", "yes", "1":
			return "true", nil
		}
		return "", nil
	}
	if v == "" {
		v = f.Default
	}
	if v == "" {
		if f.Required {
			return "", fmt.Errorf("%w: %s is required", ErrInput, f.Label)
		}
		return "", nil
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: %s must be one line", ErrInput, f.Label)
		}
	}
	switch f.Type {
	case FieldURL:
		v = strings.TrimRight(v, "/")
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", fmt.Errorf("%w: %s must be an http or https address", ErrInput, f.Label)
		}
	case FieldSelect:
		ok := false
		for _, o := range f.Options {
			ok = ok || o.Value == v
		}
		if !ok {
			return "", fmt.Errorf("%w: %s must be one of the listed choices", ErrInput, f.Label)
		}
	}
	if f.Pattern != "" && !regexp.MustCompile(f.Pattern).MatchString(v) {
		msg := fmt.Sprintf("%s does not look right", f.Label)
		if f.Placeholder != "" {
			msg += fmt.Sprintf(" (expected something like %s)", f.Placeholder)
		}
		return "", fmt.Errorf("%w: %s", ErrInput, msg)
	}
	return v, nil
}

// expand substitutes every {field}; ok is false when one of them is empty.
func expand(s string, vals map[string]string) (string, bool) {
	ok := true
	out := placeholderRE.ReplaceAllStringFunc(s, func(m string) string {
		v := vals[m[1:len(m)-1]]
		if v == "" {
			ok = false
		}
		return v
	})
	return out, ok
}

// expandEntry expands an entry or argument that is left out when its When
// field is off or a field it uses is empty.
func expandEntry(value, when string, vals map[string]string) (string, bool) {
	if when != "" && vals[when] == "" {
		return "", false
	}
	return expand(value, vals)
}

// expandText substitutes the fields a description uses; an empty one leaves
// its placeholder's spot empty.
func expandText(s string, vals map[string]string) string {
	out, _ := expand(s, vals)
	return out
}

// Refs lists the fields a template string uses.
func Refs(s string) []string {
	var out []string
	for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}
