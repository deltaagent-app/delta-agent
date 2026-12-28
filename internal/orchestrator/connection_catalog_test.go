package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/connectors"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Every method of the catalogue renders into a connection the normal
// validation accepts, and records the template it came from.
func TestConnectionCatalogEveryMethodCreates(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	catalog := o.ConnectionCatalog()
	if len(catalog.Categories) == 0 || len(catalog.Templates) == 0 {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, tpl := range catalog.Templates {
		if tpl.SummaryMsg == nil || tpl.CategoryMsg == nil {
			t.Errorf("%s: served without its messages", tpl.ID)
		}
		for _, m := range tpl.Methods {
			if len(m.Agents) == 0 {
				t.Errorf("%s/%s: no agents", tpl.ID, m.ID)
			}
			if m.LabelMsg == nil {
				t.Errorf("%s/%s: served without its messages", tpl.ID, m.ID)
			}
			c, err := o.CreateConnectionFromTemplate(ctx, tpl.ID, ConnectorSetupInput{
				Method: m.ID, Values: connectors.ExampleValues(m),
			})
			if err != nil {
				t.Errorf("%s/%s: %v", tpl.ID, m.ID, err)
				continue
			}
			if c.Template != tpl.ID || string(c.Kind) != m.Kind || !c.Enabled || c.AutoApproveTools {
				t.Errorf("%s/%s: created %+v", tpl.ID, m.ID, c)
			}
			if c.Kind == model.ConnectionMCP && c.Transport != m.Transport {
				t.Errorf("%s/%s: transport %s, want %s", tpl.ID, m.ID, c.Transport, m.Transport)
			}
			if !strings.HasPrefix(c.Name, tpl.ConnectionName) || c.Description == "" {
				t.Errorf("%s/%s: name %q description %q", tpl.ID, m.ID, c.Name, c.Description)
			}
			if strings.Contains(c.Description, "{") {
				t.Errorf("%s/%s: description keeps a placeholder: %s", tpl.ID, m.ID, c.Description)
			}
		}
	}
}

func TestCreateConnectionFromTemplate(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const token = "github_pat_catalog_secret"

	c, err := o.CreateConnectionFromTemplate(ctx, "github", ConnectorSetupInput{
		Values: map[string]string{"token": token, "readonly": "true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "github" || c.Kind != model.ConnectionMCP || c.Transport != model.TransportHTTP ||
		c.URL != "https://api.githubcopilot.com/mcp/" || c.Template != "github" {
		t.Fatalf("github = %+v", c)
	}
	if strings.Join(c.HeaderKeys, ",") != "Authorization,X-MCP-Readonly" {
		t.Fatalf("header keys = %v", c.HeaderKeys)
	}
	opened, err := o.loadConnections(ctx)
	if err != nil || len(opened) != 1 || opened[0].Headers["Authorization"] != "Bearer "+token {
		t.Fatalf("sealed header = %+v, %v", opened, err)
	}

	// A second one takes the next free default name; an explicit name, a
	// description, sharing and auto-approval pass through.
	second, err := o.CreateConnectionFromTemplate(ctx, "github", ConnectorSetupInput{
		Method: "cli", Values: map[string]string{"token": token},
	})
	if err != nil || second.Name != "github-2" || second.Kind != model.ConnectionAPI || second.EnvKeys[0] != "GH_TOKEN" {
		t.Fatalf("second = %+v, %v", second, err)
	}
	named, err := o.CreateConnectionFromTemplate(ctx, "playwright", ConnectorSetupInput{
		Name: sp("browser"), Description: sp("The test browser."),
		AutoApproveTools: bp(true), Enabled: bp(false),
		Values: map[string]string{"headless": "false"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if named.Name != "browser" || named.Description != "The test browser." || !named.AutoApproveTools ||
		named.Enabled || strings.Join(named.Args, " ") != "-y @playwright/mcp@latest" {
		t.Fatalf("named = %+v", named)
	}

	// Editing keeps the template.
	edited, err := o.UpdateConnection(ctx, named.ID, ConnectionInput{Description: sp("Renamed.")})
	if err != nil || edited.Template != "playwright" {
		t.Fatalf("edited = %+v, %v", edited, err)
	}

	if _, err := o.CreateConnectionFromTemplate(ctx, "nope", ConnectorSetupInput{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown template err = %v", err)
	}
	for name, in := range map[string]ConnectorSetupInput{
		"unknown method": {Method: "carrier-pigeon", Values: map[string]string{"token": "x"}},
		"missing token":  {},
		"unknown field":  {Values: map[string]string{"token": "x", "colour": "red"}},
		"bad name":       {Name: sp("Bad Name"), Values: map[string]string{"token": "x"}},
	} {
		if _, err := o.CreateConnectionFromTemplate(ctx, "github", in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	var dup *DuplicateNameError
	if _, err := o.CreateConnectionFromTemplate(ctx, "github", ConnectorSetupInput{
		Name: sp("github"), Values: map[string]string{"token": "x"},
	}); !errors.As(err, &dup) {
		t.Fatalf("explicit taken name err = %v", err)
	}

	// The audit trail names the template, never a value.
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	templated := 0
	for _, e := range events {
		if e.Type != "connection.changed" {
			continue
		}
		b, _ := json.Marshal(e.Payload)
		if strings.Contains(string(b), token) {
			t.Fatalf("timeline carries a value: %s", b)
		}
		if strings.Contains(string(b), `"template":"github"`) {
			templated++
		}
	}
	if templated != 2 {
		t.Fatalf("created events naming the github template = %d, want 2", templated)
	}
}

// A connection set up from the catalogue loads like any other.
func TestTemplateConnectionLoadsIntoClaude(t *testing.T) {
	o, p := launchFixture(t)
	ctx := context.Background()
	conns, _ := o.ListConnections(ctx)
	for _, c := range conns {
		if err := o.DeleteConnection(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := o.CreateConnectionFromTemplate(ctx, "linear", ConnectorSetupInput{
		Values: map[string]string{"key": "lin_api_secret"},
	}); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "tsk_tpl", ProjectID: p.ID, AgentKind: transcript.AgentClaude}
	rc := o.prepareConnections(ctx, task, launchRun(transcript.AgentClaude))
	if len(rc.args) != 1 {
		t.Fatalf("args = %v", rc.args)
	}
	doc := assertPrivateFile(t, strings.TrimPrefix(rc.args[0], "--mcp-config="))
	linear := doc["mcpServers"].(map[string]any)["linear"].(map[string]any)
	if linear["url"] != "https://mcp.linear.app/mcp" ||
		linear["headers"].(map[string]any)["Authorization"] != "Bearer lin_api_secret" {
		t.Fatalf("linear = %v", linear)
	}
}
