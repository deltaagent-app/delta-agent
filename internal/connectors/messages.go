package connectors

import (
	"fmt"

	"deltaagent.app/delta-agent/internal/i18n"
)

// The catalogue's texts as messages of the panel's catalogue, so the setup
// wizard reads in the panel's language. A key is made of the ids that lead
// to its text, kept as they are (dashes and underscores included):
//
//	server.connectors.category.<category>               a category's id in categories
//	server.connectors.<template>.summary                also .about
//	server.connectors.<template>.<method>.label         also .summary and .note
//	server.connectors.<template>.<method>.step<n>       the guide's n-th step, from 1
//	server.connectors.<template>.<method>.<field>.label also .hint
//	server.connectors.<template>.<method>.<field>.option.<value>
//	server.connectors.optionalToken                     the hint optional tokens share
//
// init defines them by walking the catalogue once and puts each text's Msg
// beside it, so Find and Catalog hand out both. A new template, method,
// field, option or step needs no other wiring; `make messages` copies its
// texts into web/src/i18n/messages/en.json.
//
// Every text is a whole message without values. A method's Description,
// Requires, names, marks, URLs, values and placeholders stay English (see
// Template).

var msgOptionalToken = i18n.Define("server.connectors.optionalToken", optionalToken,
	"Hint under an optional credential field in the setup wizard of a service that can sign in "+
		"through the agent: left empty, the person signs in through the agent's CLI (Claude Code, "+
		"Codex or OpenCode) instead.")

// fieldKinds names a field's type in a translator's note.
var fieldKinds = map[string]string{
	FieldSecret: "a credential field",
	FieldText:   "a text field",
	FieldURL:    "an address field",
	FieldToggle: "a checkbox",
	FieldSelect: "a list of choices",
}

func init() {
	categoryMsgs := make(map[string]i18n.Message, len(categories))
	for _, c := range categories {
		categoryMsgs[c.name] = i18n.Define("server.connectors.category."+c.id, c.name,
			"A category of services in the connection catalogue, on a filter button above the service cards.")
	}
	for i := range catalog {
		wordTemplate(&catalog[i], categoryMsgs)
	}
}

// wordTemplate defines a template's texts and sets their Msgs.
func wordTemplate(t *Template, categoryMsgs map[string]i18n.Message) {
	key := "server.connectors." + t.ID
	if c, ok := categoryMsgs[t.Category]; ok {
		t.CategoryMsg = c.Msg(nil)
	}
	t.SummaryMsg = define(key+".summary", t.Summary,
		fmt.Sprintf("One-line summary on the card of %s in the connection catalogue.", t.Name))
	t.AboutMsg = define(key+".about", t.About,
		fmt.Sprintf("Opening paragraph of the setup wizard for %s.", t.Name))
	for i := range t.Methods {
		wordMethod(&t.Methods[i], key+"."+t.Methods[i].ID, t.Name, len(t.Methods) > 1)
	}
}

// wordMethod defines a method's texts, its fields' and its steps', and sets
// their Msgs. choice says whether the wizard offers the method as one of
// several.
func wordMethod(m *Method, key, service string, choice bool) {
	// in places a text: in the setup method “Token for the gh CLI” of GitHub.
	in := fmt.Sprintf("in the setup method “%s” of %s", m.Label, service)
	labelNote := fmt.Sprintf("Name of the setup method (the way to connect) of %s, in its setup wizard.", service)
	if choice {
		labelNote = fmt.Sprintf("Name of a setup method (one way to connect) of %s, a choice in its setup wizard.", service)
	}
	m.LabelMsg = define(key+".label", m.Label, labelNote)
	m.SummaryMsg = define(key+".summary", m.Summary,
		fmt.Sprintf("One line about the setup method “%s” of %s, under its name in the setup wizard.", m.Label, service))
	m.NoteMsg = define(key+".note", m.Note,
		fmt.Sprintf("Caveat about the setup method “%s” of %s, under its name in the setup wizard.", m.Label, service))
	for i := range m.Fields {
		f := &m.Fields[i]
		fkey := key + "." + f.Key
		f.LabelMsg = define(fkey+".label", f.Label,
			fmt.Sprintf("Label of %s %s.", fieldKinds[f.Type], in))
		if f.Hint == optionalToken {
			f.HintMsg = msgOptionalToken.Msg(nil)
		} else {
			f.HintMsg = define(fkey+".hint", f.Hint,
				fmt.Sprintf("Hint under the field “%s” %s.", f.Label, in))
		}
		for j := range f.Options {
			o := &f.Options[j]
			o.LabelMsg = define(fkey+".option."+o.Value, o.Label,
				fmt.Sprintf("A choice of the list “%s” %s.", f.Label, in))
		}
	}
	for i := range m.Steps {
		s := &m.Steps[i]
		s.TextMsg = define(fmt.Sprintf("%s.step%d", key, i+1), s.Text,
			fmt.Sprintf("Step %d of %d of the guide %s. Names of the service's pages, menus "+
				"and permissions are as the service shows them.", i+1, len(m.Steps), in))
	}
}

// define defines one text of the catalogue as a message without values and
// returns its Msg: nil for an empty text, which the panel does not show.
func define(key, english, note string) *i18n.Msg {
	if english == "" {
		return nil
	}
	return i18n.Define(key, english, note).Msg(nil)
}
