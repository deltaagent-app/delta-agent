package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/connectors"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// The connection catalogue: standard services with a guided setup
// (internal/connectors). The UI walks the human through one of a service's
// methods and sends the values it asked for; the server renders the method
// into an ordinary connection and creates it through the same validation as
// a connection typed by hand.

// maxDefaultNameTries bounds the search for a free default name (github,
// github-2, …) when the setup does not name the connection.
const maxDefaultNameTries = 50

// ConnectionCatalog is the catalogue as GET /api/connections/catalog serves
// it: the categories in display order and every template, each method with
// the agent kinds that load a connection made that way. Each text a person
// reads comes with its _msg (summary_msg, …), which the panel words in its
// language; a category's is on the templates (category_msg).
type ConnectionCatalog struct {
	Categories []string              `json:"categories"`
	Templates  []connectors.Template `json:"templates"`
}

// customCatalog is the parsed [connections] catalog_file: extra templates
// and categories shown after the built-in catalogue.
type customCatalog struct {
	templates  []connectors.Template
	categories []string
}

// loadCustomConnectionCatalog reads and validates the configured custom
// catalogue file. An empty path leaves only the built-in catalogue.
func (o *Orchestrator) loadCustomConnectionCatalog(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("connections.catalog_file: read %s: %w", path, err)
	}
	parsed, err := connectors.ParseCustomCatalog(data)
	if err != nil {
		return fmt.Errorf("connections.catalog_file %s: %w", path, err)
	}
	o.customCatalog = customCatalog{templates: parsed.Templates, categories: parsed.Categories}
	return nil
}

// ConnectionCatalogError reports why the configured custom catalogue file
// could not be loaded (nil when it loaded or none is configured). serve
// refuses to start on it rather than silently hiding the entries.
func (o *Orchestrator) ConnectionCatalogError() error { return o.catalogErr }

// ConnectionCatalog returns the catalogue.
func (o *Orchestrator) ConnectionCatalog() ConnectionCatalog {
	builtin := connectors.Catalog()
	templates := make([]connectors.Template, 0, len(builtin)+len(o.customCatalog.templates))
	categories := append([]string(nil), connectors.Categories()...)
	seenCategory := make(map[string]bool, len(categories))
	for _, name := range categories {
		seenCategory[name] = true
	}
	categoryMsgs := map[string]*i18n.Msg{}
	for _, tpl := range builtin {
		categoryMsgs[tpl.Category] = tpl.CategoryMsg
		templates = append(templates, tpl)
	}
	for _, name := range o.customCatalog.categories {
		if !seenCategory[name] {
			categories = append(categories, name)
			seenCategory[name] = true
		}
	}
	for _, custom := range o.customCatalog.templates {
		tpl := cloneTemplate(custom)
		if tpl.CategoryMsg == nil {
			tpl.CategoryMsg = categoryMsgs[tpl.Category]
		}
		if !seenCategory[tpl.Category] {
			categories = append(categories, tpl.Category)
			seenCategory[tpl.Category] = true
		}
		templates = append(templates, tpl)
	}
	for i := range templates {
		for j := range templates[i].Methods {
			m := &templates[i].Methods[j]
			m.Agents = connectionAgents(model.Connection{
				Kind: model.ConnectionKind(m.Kind), Transport: m.Transport,
			})
		}
	}
	return ConnectionCatalog{Categories: categories, Templates: templates}
}

// cloneTemplate copies the slices ConnectionCatalog or a caller may write.
func cloneTemplate(t connectors.Template) connectors.Template {
	t.Methods = append([]connectors.Method(nil), t.Methods...)
	return t
}

// findConnectionTemplate looks in the built-in catalogue, then the custom one.
func (o *Orchestrator) findConnectionTemplate(id string) (connectors.Template, bool) {
	if tpl, ok := connectors.Find(id); ok {
		return tpl, true
	}
	for _, tpl := range o.customCatalog.templates {
		if tpl.ID == id {
			return tpl, true
		}
	}
	return connectors.Template{}, false
}

// ConnectorSetupInput sets up a connection from a catalogue template: the
// method, the values its fields ask for, and the connection's own settings.
// Name and Description default to the template's; Enabled to true.
type ConnectorSetupInput struct {
	Method           string            `json:"method"`
	Values           map[string]string `json:"values"`
	Name             *string           `json:"name"`
	Description      *string           `json:"description"`
	Enabled          *bool             `json:"enabled"`
	AutoApproveTools *bool             `json:"auto_approve_tools"`
	Scope            *string           `json:"scope"`
	Projects         *[]string         `json:"projects"`
}

// CreateConnectionFromTemplate renders a catalogue method and creates the
// connection. Without a name it takes the template's default, or the first
// free one after it (github-2, github-3, …).
func (o *Orchestrator) CreateConnectionFromTemplate(ctx context.Context, templateID string, in ConnectorSetupInput) (*model.Connection, error) {
	tpl, ok := o.findConnectionTemplate(strings.TrimSpace(templateID))
	if !ok {
		return nil, fmt.Errorf("%w: connection template %s", ErrNotFound, templateID)
	}
	method, ok := tpl.Method(strings.TrimSpace(in.Method))
	if !ok {
		return nil, fmt.Errorf("%w: %s has no setup method %q", ErrInvalid, tpl.Name, in.Method)
	}
	r, err := method.Render(in.Values)
	if err != nil {
		if errors.Is(err, connectors.ErrInput) {
			return nil, fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), connectors.ErrInput.Error()+": "))
		}
		return nil, err
	}

	description := r.Description
	if in.Description != nil {
		description = *in.Description
	}
	conn := ConnectionInput{
		Description:      &description,
		Kind:             &r.Kind,
		Enabled:          in.Enabled,
		AutoApproveTools: in.AutoApproveTools,
		Scope:            in.Scope,
		Projects:         in.Projects,
		Env:              pointerValues(r.Env),
		Headers:          pointerValues(r.Headers),
	}
	if r.Kind == connectors.KindMCP {
		conn.Transport = &r.Transport
	}
	if r.Command != "" {
		args := append([]string{}, r.Args...)
		conn.Command, conn.Args = &r.Command, &args
	}
	if r.URL != "" {
		conn.URL = &r.URL
	}

	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		conn.Name = in.Name
		return o.createConnection(ctx, conn, tpl.ID)
	}
	name, err := o.freeConnectionName(ctx, tpl.ConnectionName)
	if err != nil {
		return nil, err
	}
	conn.Name = &name
	return o.createConnection(ctx, conn, tpl.ID)
}

// freeConnectionName returns base, or base-2, base-3, … when it is taken.
// A race with another create still ends in the store's duplicate error.
func (o *Orchestrator) freeConnectionName(ctx context.Context, base string) (string, error) {
	rows, err := o.st.ListConnections(ctx)
	if err != nil {
		return "", err
	}
	taken := make(map[string]bool, len(rows))
	for _, r := range rows {
		taken[r.Name] = true
	}
	if !taken[base] {
		return base, nil
	}
	for i := 2; i <= maxDefaultNameTries; i++ {
		suffix := "-" + strconv.Itoa(i)
		name := base
		if len(name)+len(suffix) > 40 {
			name = name[:40-len(suffix)]
		}
		if name += suffix; !taken[name] {
			return name, nil
		}
	}
	return "", fmt.Errorf("%w: every default name for %s is taken; name the connection", ErrInvalid, base)
}

func pointerValues(m map[string]string) map[string]*string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]*string, len(m))
	for k, v := range m {
		out[k] = &v
	}
	return out
}
