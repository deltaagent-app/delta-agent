package connectors

import (
	"strings"
	"testing"
)

const customTemplateJSON = `{
  "id": "acme",
  "name": "Acme",
  "mark": "AC",
  "category": "Internal tools",
  "summary": "Search and read Acme records.",
  "about": "Acme's MCP server, signed in with a token.",
  "connection_name": "acme",
  "docs_url": "https://example.com/docs/mcp",
  "methods": [
    {
      "id": "mcp",
      "label": "MCP server",
      "summary": "Acme's hosted MCP server.",
      "recommended": true,
      "kind": "mcp",
      "transport": "http",
      "url": "https://mcp.example.com/mcp",
      "headers": [{"name": "Authorization", "value": "Bearer {token}"}],
      "description": "Acme through its MCP server.",
      "fields": [
        {"key": "token", "label": "Token", "type": "secret", "required": true}
      ],
      "steps": [
        {"text": "Create a token.", "url": "https://example.com/tokens"}
      ]
    }
  ]
}`

func TestParseCustomCatalogAcceptsObjectAndArray(t *testing.T) {
	for name, data := range map[string]string{
		"object": `{"categories":["Internal tools"],"templates":[` + customTemplateJSON + `]}`,
		"array":  `[` + customTemplateJSON + `]`,
	} {
		c, err := ParseCustomCatalog([]byte(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(c.Templates) != 1 || c.Templates[0].ID != "acme" ||
			c.Templates[0].Methods[0].Fields[0].Key != "token" {
			t.Fatalf("%s: parsed = %+v", name, c)
		}
		if name == "object" && (len(c.Categories) != 1 || c.Categories[0] != "Internal tools") {
			t.Fatalf("categories = %v", c.Categories)
		}
	}
}

func TestParseCustomCatalogNormalizesListsAndDropsServerFields(t *testing.T) {
	data := `[{
		"id":"acme","name":"Acme","mark":"AC","category":"Tools",
		"summary":"Sum","summary_msg":{"code":"server.connectors.acme.summary"},
		"about":"About","connection_name":"acme","docs_url":"https://example.com",
		"methods":[{
			"id":"api","label":"API","summary":"Sum","kind":"api","url":"https://api.example.com",
			"description":"Acme API.","agents":["claude"],"note_msg":{"code":"server.connectors.acme.api.note"}
		}]
	}]`
	c, err := ParseCustomCatalog([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	tpl := c.Templates[0]
	m := tpl.Methods[0]
	if tpl.SummaryMsg != nil || m.NoteMsg != nil || m.Agents != nil {
		t.Fatalf("server fields survived: %+v %+v", tpl, m)
	}
	if m.Fields == nil || m.Steps == nil || len(m.Fields) != 0 || len(m.Steps) != 0 {
		t.Fatalf("lists not normalized: fields=%#v steps=%#v", m.Fields, m.Steps)
	}
}

func TestParseCustomCatalogRejectsBadFiles(t *testing.T) {
	replace := func(old, new string) string {
		t.Helper()
		if !strings.Contains(customTemplateJSON, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		return strings.Replace(customTemplateJSON, old, new, 1)
	}
	dupID := strings.Replace(customTemplateJSON, `"id": "acme"`, `"id": "github"`, 1)
	for name, data := range map[string]string{
		"empty":             "",
		"not json":          "nope",
		"unknown field":     `[` + replace(`"name": "Acme"`, `"name": "Acme", "nope": true`) + `]`,
		"no templates":      `{"templates":[]}`,
		"builtin id":        `[` + dupID + `]`,
		"repeated id":       `[` + customTemplateJSON + `,` + customTemplateJSON + `]`,
		"http docs":         `[` + replace("https://example.com/docs/mcp", "http://example.com/docs/mcp") + `]`,
		"secret in url":     `[` + replace("https://mcp.example.com/mcp", "https://mcp.example.com/{token}") + `]`,
		"unknown field ref": `[` + replace("Bearer {token}", "Bearer {nope}") + `]`,
		"bad category list": `{"categories":[""],"templates":[` + customTemplateJSON + `]}`,
		"trailing data":     `[` + customTemplateJSON + `] {}`,
	} {
		if _, err := ParseCustomCatalog([]byte(data)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
