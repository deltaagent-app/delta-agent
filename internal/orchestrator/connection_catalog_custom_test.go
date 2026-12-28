package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

const customCatalogue = `{
  "categories": ["Internal tools"],
  "templates": [
    {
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
    }
  ]
}`

func writeCatalogueFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newCatalogueOrchestrator(t *testing.T, path string) *Orchestrator {
	t.Helper()
	installFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Connections.CatalogFile = path
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	stubScratchpadCleanup(o)
	t.Cleanup(o.Close)
	return o
}

func TestCustomConnectionCatalogueFile(t *testing.T) {
	o := newCatalogueOrchestrator(t, writeCatalogueFile(t, customCatalogue))
	if err := o.ConnectionCatalogError(); err != nil {
		t.Fatalf("catalogue error = %v", err)
	}
	catalog := o.ConnectionCatalog()
	foundCategory := false
	for _, category := range catalog.Categories {
		if category == "Internal tools" {
			foundCategory = true
		}
	}
	if !foundCategory {
		t.Fatalf("custom category missing from %v", catalog.Categories)
	}
	var tplID string
	for _, tpl := range catalog.Templates {
		if tpl.ID == "acme" {
			tplID = tpl.ID
			if tpl.Name != "Acme" || tpl.Methods[0].ID != "mcp" ||
				len(tpl.Methods[0].Agents) == 0 || tpl.CategoryMsg != nil {
				t.Fatalf("served template = %+v method = %+v", tpl, tpl.Methods[0])
			}
		}
	}
	if tplID == "" {
		t.Fatal("custom template acme not served")
	}
	created, err := o.CreateConnectionFromTemplate(context.Background(), "acme", ConnectorSetupInput{
		Values: map[string]string{"token": "acme_secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "acme" || created.Template != "acme" ||
		created.Kind != model.ConnectionMCP || created.URL != "https://mcp.example.com/mcp" {
		t.Fatalf("created = %+v", created)
	}
	opened, err := o.loadConnections(context.Background())
	if err != nil || len(opened) != 1 || opened[0].Headers["Authorization"] != "Bearer acme_secret" {
		t.Fatalf("sealed header = %+v, %v", opened, err)
	}
}

func TestCustomConnectionCatalogueFileMissingFailsStart(t *testing.T) {
	o := newCatalogueOrchestrator(t, filepath.Join(t.TempDir(), "absent.json"))
	if o.ConnectionCatalogError() == nil {
		t.Fatal("missing catalogue file did not report an error")
	}
	// The built-in catalogue still answers if anything asks.
	if len(o.ConnectionCatalog().Templates) < 15 {
		t.Fatal("built-in catalogue missing")
	}
}

func TestCustomConnectionCatalogueFileInvalidFailsStart(t *testing.T) {
	for name, body := range map[string]string{
		"bad json":   `{`,
		"builtin id": `[{"id":"github"}]`,
		"secret in url": `[{
			"id":"acme","name":"Acme","mark":"AC","category":"Tools","summary":"S","about":"A",
			"connection_name":"acme","docs_url":"https://example.com",
			"methods":[{"id":"mcp","label":"MCP","summary":"S","kind":"mcp","transport":"http",
				"url":"https://example.com/{token}","description":"D",
				"fields":[{"key":"token","label":"Token","type":"secret","required":true}],
				"steps":[]}]}]`,
	} {
		o := newCatalogueOrchestrator(t, writeCatalogueFile(t, body))
		if o.ConnectionCatalogError() == nil {
			t.Errorf("%s: no catalogue error", name)
		}
	}
}
