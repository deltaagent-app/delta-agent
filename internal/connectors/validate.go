package connectors

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	templateIDRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	connectionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	fieldKeyRE       = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// problems collects every rule a template breaks, so tests and a custom
// catalogue file both report all of them at once.
type problems []string

func (p *problems) addf(format string, args ...any) {
	*p = append(*p, fmt.Sprintf(format, args...))
}

// ValidateTemplate checks t against the rules every catalogue template
// follows (the built-in catalogue is held to the same rules by its tests).
func ValidateTemplate(t Template) error {
	if ps := templateProblems(t); len(ps) > 0 {
		return errors.New(strings.Join(ps, "; "))
	}
	return nil
}

// templateProblems lists every rule t breaks, one per string.
func templateProblems(t Template) []string {
	var p problems
	where := t.ID
	if !templateIDRE.MatchString(t.ID) {
		p.addf("template id %q is invalid", t.ID)
	}
	if !connectionNameRE.MatchString(t.ConnectionName) {
		p.addf("%s: connection name %q is invalid", where, t.ConnectionName)
	}
	if t.Name == "" || t.Summary == "" || t.About == "" || len([]rune(t.Mark)) != 2 {
		p.addf("%s: name, summary, about and a two-character mark are required", where)
	}
	if strings.TrimSpace(t.Category) == "" {
		p.addf("%s: category is required", where)
	}
	if !strings.HasPrefix(t.DocsURL, "https://") {
		p.addf("%s: docs url %q must be https", where, t.DocsURL)
	}
	if len(t.Methods) == 0 {
		p.addf("%s: no methods", where)
	}
	recommended := 0
	methodIDs := map[string]bool{}
	for _, m := range t.Methods {
		if m.Recommended {
			recommended++
		}
		if !templateIDRE.MatchString(m.ID) || methodIDs[m.ID] {
			p.addf("%s: method id %q is invalid or repeated", where, m.ID)
		}
		methodIDs[m.ID] = true
		p.addAll(methodProblems(where+"/"+m.ID, m))
	}
	if recommended > 1 {
		p.addf("%s: %d recommended methods, want at most one", where, recommended)
	}
	return p
}

func (p *problems) addAll(more []string) {
	*p = append(*p, more...)
}

// methodProblems lists every rule m breaks, the same checks TestCatalogShape
// applied to the built-in methods before custom catalogue files existed.
func methodProblems(where string, m Method) []string {
	var p problems
	if m.Label == "" || m.Summary == "" || m.Description == "" {
		p.addf("%s: label, summary and description are required", where)
	}
	if m.Fields == nil || m.Steps == nil {
		p.addf("%s: fields and steps must be lists, even empty ones", where)
	}
	switch {
	case m.Kind == KindMCP && m.Transport == TransportStdio:
		if m.Command == "" || m.URL != "" || len(m.Headers) > 0 {
			p.addf("%s: a stdio method has a command, no url and no headers", where)
		}
	case m.Kind == KindMCP && m.Transport == TransportHTTP:
		if m.URL == "" || m.Command != "" || len(m.Args) > 0 || len(m.Env) > 0 {
			p.addf("%s: an http method has a url, no command and no env", where)
		}
	case m.Kind == KindAPI:
		if m.Command != "" || len(m.Args) > 0 || len(m.Headers) > 0 || m.Transport != "" {
			p.addf("%s: an api method has only a url and env", where)
		}
		if m.SignIn {
			p.addf("%s: an api method cannot sign in through the agent", where)
		}
	default:
		p.addf("%s: kind %q transport %q", where, m.Kind, m.Transport)
	}

	fields := map[string]Field{}
	for _, f := range m.Fields {
		if !fieldKeyRE.MatchString(f.Key) {
			p.addf("%s: field key %q", where, f.Key)
		}
		if _, dup := fields[f.Key]; dup {
			p.addf("%s: field %q repeated", where, f.Key)
		}
		fields[f.Key] = f
		if f.Label == "" {
			p.addf("%s: field %s has no label", where, f.Key)
		}
		switch f.Type {
		case FieldSecret, FieldText, FieldURL, FieldToggle:
		case FieldSelect:
			if len(f.Options) < 2 {
				p.addf("%s: select %s needs options", where, f.Key)
			}
		default:
			p.addf("%s: field %s type %q", where, f.Key, f.Type)
		}
		if f.Pattern != "" {
			re, err := regexp.Compile(f.Pattern)
			if err != nil {
				p.addf("%s: field %s pattern: %v", where, f.Key, err)
			} else if f.Default != "" && !re.MatchString(f.Default) {
				p.addf("%s: field %s default %q does not match its pattern", where, f.Key, f.Default)
			}
		}
		if f.Type == FieldSecret && f.Default != "" {
			p.addf("%s: secret %s has a default", where, f.Key)
		}
	}

	// Secrets go only into env and header values: sealed, and never in argv,
	// a URL, a step link or the description agents read.
	nonSecret := func(what, s string, mustBeSet bool) {
		for _, ref := range Refs(s) {
			f, ok := fields[ref]
			switch {
			case !ok:
				p.addf("%s: %s uses unknown field {%s}", where, what, ref)
			case f.Type == FieldSecret:
				p.addf("%s: %s uses secret field {%s}", where, what, ref)
			case mustBeSet && !f.Required && f.Default == "":
				p.addf("%s: %s uses optional field {%s}, which may be empty", where, what, ref)
			}
		}
	}
	nonSecret("url", m.URL, true)
	nonSecret("description", m.Description, true)
	for _, a := range m.Args {
		nonSecret("argument", a.Value, false)
	}
	for _, e := range m.Query {
		nonSecret("query "+e.Name, e.Value, false)
	}
	for _, s := range m.Steps {
		nonSecret("step link", s.URL, true)
		if s.Text == "" {
			p.addf("%s: a step without text", where)
		}
	}
	anyRef := func(what, s string) {
		for _, ref := range Refs(s) {
			if _, ok := fields[ref]; !ok {
				p.addf("%s: %s uses unknown field {%s}", where, what, ref)
			}
		}
	}
	for _, e := range append(append([]Entry(nil), m.Env...), m.Headers...) {
		anyRef(e.Name, e.Value)
	}
	var whens []string
	for _, a := range m.Args {
		whens = append(whens, a.When)
	}
	for _, e := range append(append(append([]Entry(nil), m.Env...), m.Headers...), m.Query...) {
		whens = append(whens, e.When)
	}
	for _, w := range whens {
		if w == "" {
			continue
		}
		if f, ok := fields[w]; !ok || f.Type != FieldToggle {
			p.addf("%s: when %q must name a toggle field", where, w)
		}
	}

	// A method that signs in through the agent does so when the credential
	// is left empty, so none of its secrets may be required.
	if m.SignIn {
		if m.Kind != KindMCP || m.Transport == TransportStdio {
			p.addf("%s: only a remote MCP server signs in through the agent", where)
		}
		for _, f := range m.Fields {
			if f.Type == FieldSecret && f.Required {
				p.addf("%s: signs in through the agent but requires %s", where, f.Key)
			}
		}
	}

	r, err := m.Render(ExampleValues(m))
	if err != nil {
		p.addf("%s: render with sample values: %v", where, err)
		return p
	}
	if r.URL != "" {
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			p.addf("%s: rendered url %q", where, r.URL)
		}
	}
	for _, s := range m.Steps {
		if s.URL == "" {
			continue
		}
		link, _ := expand(s.URL, defaultsOf(m))
		if u, err := url.Parse(link); err != nil || u.Host == "" {
			p.addf("%s: step link %q", where, link)
		}
	}
	return p
}

// defaultsOf is what the wizard shows before the human types anything.
func defaultsOf(m Method) map[string]string {
	out := map[string]string{}
	for _, f := range m.Fields {
		out[f.Key] = f.Default
	}
	return out
}
