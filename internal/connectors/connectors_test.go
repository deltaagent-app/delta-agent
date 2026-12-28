package connectors

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
)

func TestCatalogShape(t *testing.T) {
	categories := map[string]int{}
	for i, c := range Categories() {
		categories[c] = i
	}
	ids := map[string]bool{}
	names := map[string]bool{}
	last := -1
	for _, tpl := range Catalog() {
		if ids[tpl.ID] {
			t.Errorf("template id %q is repeated", tpl.ID)
		}
		ids[tpl.ID] = true
		if names[tpl.ConnectionName] {
			t.Errorf("%s: connection name %q is repeated", tpl.ID, tpl.ConnectionName)
		}
		names[tpl.ConnectionName] = true
		for _, problem := range templateProblems(tpl) {
			t.Errorf("%s", problem)
		}
		pos, ok := categories[tpl.Category]
		if !ok {
			t.Errorf("%s: unknown category %q", tpl.ID, tpl.Category)
		} else if pos < last {
			t.Errorf("%s: category %q is out of display order", tpl.ID, tpl.Category)
		} else {
			last = pos
		}
	}
	if len(Catalog()) < 15 {
		t.Errorf("catalogue has %d templates", len(Catalog()))
	}
}

// The built-in catalogue is for broadly useful services: services a person
// might want to use stay out of it and can be added from a catalogue file.
func TestCatalogExcludesPersonalService(t *testing.T) {
	if tpl, ok := Find("treg"); ok {
		t.Errorf("treg is still in the built-in catalogue: %+v", tpl)
	}
}

func TestRenderFillsAndDropsEntries(t *testing.T) {
	tpl, ok := Find("supabase")
	if !ok {
		t.Fatal("supabase missing")
	}
	m, _ := tpl.Method("")
	if m.ID != "mcp" {
		t.Fatalf("recommended method = %s", m.ID)
	}

	// Defaults: read-only on, no project, no token (sign in instead).
	r, err := m.Render(nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://mcp.supabase.com/mcp?read_only=true" || len(r.Headers) != 0 {
		t.Fatalf("defaults = %+v", r)
	}

	r, err = m.Render(map[string]string{
		"project_ref": " abcdefghijklmnopqrst ", "read_only": "false", "token": "sbp_secret\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://mcp.supabase.com/mcp?project_ref=abcdefghijklmnopqrst" {
		t.Fatalf("url = %s", r.URL)
	}
	if r.Headers["Authorization"] != "Bearer sbp_secret" {
		t.Fatalf("headers = %v", r.Headers)
	}

	pw, _ := Find("playwright")
	m, _ = pw.Method("mcp")
	r, err = m.Render(map[string]string{"headless": "off", "cdp": "http://127.0.0.1:9222/"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-y", "@playwright/mcp@latest", "--cdp-endpoint=http://127.0.0.1:9222"}
	if strings.Join(r.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %q", r.Args)
	}

	gl, _ := Find("gitlab")
	m, _ = gl.Method("cli")
	r, err = m.Render(map[string]string{"token": "glpat-x"})
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://gitlab.com/api/v4" || r.Env["GITLAB_HOST"] != "gitlab.com" ||
		r.Env["GITLAB_TOKEN"] != "glpat-x" || !strings.Contains(r.Description, "GitLab at gitlab.com") {
		t.Fatalf("gitlab = %+v", r)
	}
}

func TestRenderRefusesBadInput(t *testing.T) {
	gl, _ := Find("gitlab")
	m, _ := gl.Method("cli")
	pg, _ := Find("postgres")
	pgm, _ := pg.Method("mcp")
	ha, _ := Find("home-assistant")
	ham, _ := ha.Method("")
	for name, tc := range map[string]struct {
		m      Method
		values map[string]string
	}{
		"missing secret":   {m, map[string]string{}},
		"unknown field":    {m, map[string]string{"token": "x", "nope": "y"}},
		"bad host":         {m, map[string]string{"token": "x", "host": "gitlab.com/evil path"}},
		"multiline":        {m, map[string]string{"token": "a\nb"}},
		"bad select":       {pgm, map[string]string{"dsn": "postgres://x", "mode": "root"}},
		"bad url":          {ham, map[string]string{"token": "x", "url": "ftp://home"}},
		"url without host": {ham, map[string]string{"token": "x", "url": "http://"}},
	} {
		if _, err := tc.m.Render(tc.values); !errors.Is(err, ErrInput) {
			t.Errorf("%s: err = %v, want ErrInput", name, err)
		}
	}
}

func TestMethodLookup(t *testing.T) {
	gh, ok := Find("github")
	if !ok {
		t.Fatal("github missing")
	}
	if m, ok := gh.Method(""); !ok || m.ID != "mcp" {
		t.Fatalf("default method = %+v %v", m.ID, ok)
	}
	if _, ok := gh.Method("nope"); ok {
		t.Fatal("unknown method found")
	}
	if _, ok := Find("nope"); ok {
		t.Fatal("unknown template found")
	}
	// Catalog hands out copies.
	c := Catalog()
	c[0].Methods[0].Label = "changed"
	if again, _ := Find(c[0].ID); again.Methods[0].Label == "changed" {
		t.Fatal("Catalog shares its methods with the package")
	}
}

// Every text a person reads in the setup wizard carries a message of the
// panel's catalogue that words it exactly as the English, with a note for
// the translator, and the walk defines no message it does not serve.
func TestCatalogMessages(t *testing.T) {
	served := map[string]bool{}
	check := func(where, english string, msg *i18n.Msg) {
		t.Helper()
		if english == "" {
			if msg != nil {
				t.Errorf("%s: a message (%s) for an empty text", where, msg.Code)
			}
			return
		}
		if msg == nil {
			t.Errorf("%s: %q has no message", where, english)
			return
		}
		served[msg.Code] = true
		m, ok := i18n.Lookup(msg.Code)
		switch {
		case !ok:
			t.Errorf("%s: %s is not defined", where, msg.Code)
		case !strings.HasPrefix(msg.Code, "server.connectors."):
			t.Errorf("%s: %s is outside server.connectors.", where, msg.Code)
		case len(m.Args()) > 0 || len(msg.Params) > 0:
			t.Errorf("%s: %s takes values %v; a catalogue text has none", where, msg.Code, m.Args())
		case i18n.Render(msg) != english:
			t.Errorf("%s: %s renders %q, want %q", where, msg.Code, i18n.Render(msg), english)
		case m.Note() == "":
			t.Errorf("%s: %s has no translator note", where, msg.Code)
		}
	}
	for _, tpl := range Catalog() {
		check(tpl.ID+" category", tpl.Category, tpl.CategoryMsg)
		check(tpl.ID+" summary", tpl.Summary, tpl.SummaryMsg)
		check(tpl.ID+" about", tpl.About, tpl.AboutMsg)
		for _, m := range tpl.Methods {
			where := tpl.ID + "/" + m.ID
			check(where+" label", m.Label, m.LabelMsg)
			check(where+" summary", m.Summary, m.SummaryMsg)
			check(where+" note", m.Note, m.NoteMsg)
			for _, f := range m.Fields {
				check(where+" "+f.Key+" label", f.Label, f.LabelMsg)
				check(where+" "+f.Key+" hint", f.Hint, f.HintMsg)
				for _, o := range f.Options {
					check(where+" "+f.Key+" option "+o.Value, o.Label, o.LabelMsg)
				}
			}
			for i, s := range m.Steps {
				check(fmt.Sprintf("%s step %d", where, i+1), s.Text, s.TextMsg)
			}
		}
	}
	for _, m := range i18n.All() {
		if strings.HasPrefix(m.Key(), "server.connectors.") && !served[m.Key()] {
			t.Errorf("%s is defined but no catalogue text carries it", m.Key())
		}
	}
}

// The keys are a contract with every translation: they follow the ids.
func TestCatalogMessageKeys(t *testing.T) {
	gh, _ := Find("github")
	mcp, _ := gh.Method("mcp")
	pg, _ := Find("postgres")
	pgm, _ := pg.Method("mcp")
	cf, _ := Find("cloudflare")
	cfm, _ := cf.Method("mcp")
	cfc, _ := cf.Method("cli")
	ha, _ := Find("home-assistant")
	for i, c := range []struct {
		got  *i18n.Msg
		want string
	}{
		{gh.CategoryMsg, "server.connectors.category.code"},
		{gh.SummaryMsg, "server.connectors.github.summary"},
		{gh.AboutMsg, "server.connectors.github.about"},
		{mcp.LabelMsg, "server.connectors.github.mcp.label"},
		{mcp.SummaryMsg, "server.connectors.github.mcp.summary"},
		{mcp.Steps[1].TextMsg, "server.connectors.github.mcp.step2"},
		{mcp.Fields[0].LabelMsg, "server.connectors.github.mcp.token.label"},
		{mcp.Fields[1].HintMsg, "server.connectors.github.mcp.readonly.hint"},
		{pgm.Fields[1].Options[0].LabelMsg, "server.connectors.postgres.mcp.mode.option.restricted"},
		{cfc.Fields[1].HintMsg, "server.connectors.cloudflare.cli.account_id.hint"},
		{cfm.Fields[0].HintMsg, "server.connectors.optionalToken"},
		{ha.Methods[0].NoteMsg, "server.connectors.home-assistant.mcp.note"},
	} {
		if c.got == nil || c.got.Code != c.want {
			t.Errorf("%d: got %+v, want code %s", i, c.got, c.want)
		}
	}
}

// Only the texts a person reads carry a message on the wire: the
// description agents read, program names, names, placeholders and values
// stay English.
func TestCatalogMessageFields(t *testing.T) {
	data, err := json.Marshal(Catalog())
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatal(err)
	}
	worded := map[string]bool{"category": true, "summary": true, "about": true, "label": true, "note": true, "hint": true, "text": true}
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				if base, ok := strings.CutSuffix(k, "_msg"); ok {
					seen[base] = true
					if !worded[base] {
						t.Errorf("%s carries a message; it stays English", base)
					}
					if _, ok := x[base]; !ok {
						t.Errorf("%s has no %s beside it", k, base)
					}
					continue
				}
				walk(e)
			}
		}
	}
	walk(tree)
	for base := range worded {
		if !seen[base] {
			t.Errorf("no %s_msg on the wire", base)
		}
	}
}
