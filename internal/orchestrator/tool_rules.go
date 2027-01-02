package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// What a project decided about the tools of its connections, and what follows
// for a call of a sandboxed run. The gateway asks for each call
// (tool_gateway.go), so a change holds at once.

const (
	// Bounds on what is kept of a server's words about its tool.
	maxToolTitle       = 200
	maxToolDescription = 4000
	maxToolInputs      = 500
)

// toolVerdict is what happens with a call.
type toolVerdict int

const (
	verdictRefuse toolVerdict = iota
	verdictAsk
	verdictAllow
)

// verdictFor is the table of modes for one tool. rule is the recipe's word
// (model.SandboxRecipe.Tools.Now), known what the project has about the tool,
// nil for nothing, and form the tool as its server describes it now. Anything
// it does not know is refused.
//
// What was decided about another form of the tool counts only against it: an
// "ask" or a "refuse" stays, an "allow" and the mark for reading do not.
func verdictFor(rule string, known *model.ConnectionTool, form string) toolVerdict {
	var t model.ConnectionTool
	if known != nil {
		t = *known
	}
	if !t.Setting.Valid() || t.Setting == model.ToolRefuse {
		return verdictRefuse
	}
	same := t.Decided == form
	allowed := t.Setting == model.ToolAllow && same
	switch rule {
	case model.SandboxReading:
		if t.Reads && same && t.Setting != model.ToolAsk {
			return verdictAllow
		}
	case model.SandboxAllowedAsk:
		if allowed {
			return verdictAllow
		}
		return verdictAsk
	case model.SandboxAllowed:
		if allowed {
			return verdictAllow
		}
	case model.SandboxAllButAsk:
		if t.Setting == model.ToolAsk {
			return verdictAsk
		}
		return verdictAllow
	}
	return verdictRefuse
}

// seenTool is a tool as it is stored and shown: its server's words, masked and
// within bounds, and the form they make.
func seenTool(t mcp.Tool) model.ConnectionTool {
	return model.ConnectionTool{
		Tool: t.Name, Title: plainLine(t.Title, maxToolTitle),
		Description: plainLine(t.Description, maxToolDescription),
		Inputs:      plainLine(toolInputs(t.InputSchema), maxToolInputs),
		SaysReads:   t.ReadOnly(), Seen: t.Fingerprint(),
	}
}

// toolInputs names the parts of a tool's input, the required ones first.
func toolInputs(schema json.RawMessage) string {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return ""
	}
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := slices.Contains(s.Required, names[i]), slices.Contains(s.Required, names[j])
		if a != b {
			return a
		}
		return names[i] < names[j]
	})
	return strings.Join(names, ", ")
}

// ConnectionToolList is what a project's settings show about a connection.
type ConnectionToolList struct {
	Tools []model.ConnectionTool `json:"tools"`
	// Connection is the setting of an API connection, which has no tools.
	Connection *model.ConnectionTool `json:"connection,omitempty"`
	// Unavailable says why a sandboxed task does not get the connection.
	Unavailable string `json:"unavailable,omitempty"`
	// UnavailableCode names that reason: git_sign_in, browser_sign_in or
	// no_memory_limit.
	UnavailableCode string `json:"unavailable_code,omitempty"`
	// Dropped counts the tools left out of a fresh list because they have no
	// usable name or input, or a name that comes twice.
	Dropped int `json:"dropped,omitempty"`
}

// ConnectionTools are a connection's tools as its server last described them to
// this project, with the project's settings. It connects to nothing.
func (o *Orchestrator) ConnectionTools(ctx context.Context, projectID, connectionID string) (*ConnectionToolList, error) {
	c, err := o.projectConnection(ctx, projectID, connectionID)
	if err != nil {
		return nil, err
	}
	return o.connectionToolList(ctx, projectID, *c)
}

func (o *Orchestrator) connectionToolList(ctx context.Context, projectID string, c model.Connection) (*ConnectionToolList, error) {
	rows, err := o.st.ConnectionTools(ctx, projectID, c.ID)
	if err != nil {
		return nil, err
	}
	out := &ConnectionToolList{Tools: []model.ConnectionTool{}, Unavailable: o.sandboxUnavailable(ctx, projectID, c)}
	out.UnavailableCode = unavailableCode(out.Unavailable)
	if c.Kind == model.ConnectionAPI {
		out.Connection = &model.ConnectionTool{}
	}
	for _, t := range rows {
		if t.Tool == "" {
			if out.Connection != nil {
				*out.Connection = t
			}
			continue
		}
		t.Gone = t.Seen == ""
		t.Changed = !t.Gone && (t.Setting != model.ToolUnset || t.Reads) && t.Decided != t.Seen
		out.Tools = append(out.Tools, t)
	}
	return out, nil
}

// projectConnection is a connection that reaches the project, by its id or name.
func (o *Orchestrator) projectConnection(ctx context.Context, projectID, idOrName string) (*model.Connection, error) {
	if projectID != "" {
		if _, err := o.st.GetProject(ctx, projectID); errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
		} else if err != nil {
			return nil, err
		}
	}
	conns, err := o.projectConnections(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, by := range []func(model.Connection) string{
		func(c model.Connection) string { return c.ID },
		func(c model.Connection) string { return c.Name },
	} {
		for _, c := range conns {
			if by(c) == idOrName {
				return &c, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: no connection %s reaches this project", ErrNotFound, plainLine(idOrName, 80))
}

// RefreshConnectionTools asks the MCP server for its tools now.
func (o *Orchestrator) RefreshConnectionTools(ctx context.Context, projectID, connectionID string) (*ConnectionToolList, error) {
	c, err := o.projectConnection(ctx, projectID, connectionID)
	if err != nil {
		return nil, err
	}
	if c.Kind != model.ConnectionMCP {
		return nil, fmt.Errorf("%w: %s is an API connection, which has no tools", ErrInvalid, c.Name)
	}
	if why := o.sandboxUnavailable(ctx, projectID, *c); why != "" {
		return nil, conflict("%s", why)
	}
	ctx, cancel := context.WithTimeout(ctx, toolConnectTimeout)
	defer cancel()
	link, err := o.openLink(ctx, projectID, *c, "settings")
	if err != nil {
		return nil, conflict("the tools of %s could not be read: %s", c.Name, o.toolProblem(*c, err))
	}
	defer link.close()
	if err := o.listTools(ctx, link); err != nil {
		return nil, conflict("the tools of %s could not be read: %s", c.Name, o.toolProblem(*c, link.ended(err)))
	}
	o.bus.Publish(events.Event{Type: events.ConnectionUpdated})
	out, err := o.connectionToolList(ctx, projectID, *c)
	if err == nil {
		out.Dropped = link.dropped
	}
	return out, err
}

// ToolSettingInput is one decision of PUT
// /api/projects/{id}/connections/{connection_id}/tools. Fingerprint is the form
// of the tool the person saw.
type ToolSettingInput struct {
	Tool        string            `json:"tool"`
	Setting     model.ToolSetting `json:"setting"`
	Reads       bool              `json:"reads"`
	Fingerprint string            `json:"fingerprint"`
}

// SetConnectionTools stores an admin's decisions, all or none. One about a form
// of a tool that is no longer the server's is a conflict: nobody allows what
// they did not see.
func (o *Orchestrator) SetConnectionTools(ctx context.Context, projectID, connectionID string, in []ToolSettingInput) (*ConnectionToolList, error) {
	if len(in) == 0 || len(in) > mcp.MaxTools {
		return nil, fmt.Errorf("%w: send 1 to %d settings", ErrInvalid, mcp.MaxTools)
	}
	c, err := o.projectConnection(ctx, projectID, connectionID)
	if err != nil {
		return nil, err
	}
	o.connMu.Lock()
	defer o.connMu.Unlock()
	known, err := o.st.ConnectionTools(ctx, projectID, c.ID)
	if err != nil {
		return nil, err
	}
	rows := make([]model.ConnectionTool, 0, len(in))
	said := make([]map[string]any, 0, len(in))
	for _, s := range in {
		if !s.Setting.Valid() {
			return nil, fmt.Errorf("%w: setting must be allow, ask, refuse or empty", ErrInvalid)
		}
		row := model.ConnectionTool{Tool: s.Tool, Setting: s.Setting, Reads: s.Reads}
		if c.Kind == model.ConnectionAPI {
			if s.Tool != "" || s.Reads {
				return nil, fmt.Errorf("%w: an API connection has one setting and no tools", ErrInvalid)
			}
		} else {
			i := slices.IndexFunc(known, func(t model.ConnectionTool) bool { return t.Tool == s.Tool && t.Tool != "" })
			if i < 0 {
				return nil, fmt.Errorf("%w: %s has no tool %s", ErrInvalid, c.Name, plainLine(s.Tool, 80))
			}
			row.Decided = known[i].Seen
			if row.Decided == "" {
				// The server has it no more: what was decided can only be
				// taken back or made stricter.
				if s.Setting == model.ToolAllow || s.Reads {
					return nil, conflict("%s no longer has the tool %s", c.Name, s.Tool)
				}
			} else if s.Fingerprint != row.Decided {
				return nil, conflict("the tool %s changed since you looked at it; look again before you decide", s.Tool)
			}
		}
		rows = append(rows, row)
		said = append(said, map[string]any{"tool": s.Tool, "setting": string(s.Setting), "reads": s.Reads})
	}
	if err := o.st.DecideConnectionTools(ctx, projectID, c.ID, deciderID(ctx), rows); err != nil {
		return nil, err
	}
	o.connectionChanged(ctx, "tools_set", *c, map[string]any{"project": projectID, "tools": said})
	return o.connectionToolList(ctx, projectID, *c)
}

// deciderID is the account that decides, empty for the operator.
func deciderID(ctx context.Context) string {
	if a, ok := model.ActorFrom(ctx); ok && a.ID != model.ActorOperator {
		return a.ID
	}
	return ""
}

// connectionDestination is the host and port of a connection's address, or
// false when it has none that a gateway could open.
func connectionDestination(c model.Connection) (host string, port int, ok bool) {
	u, err := url.Parse(strings.TrimSpace(c.URL))
	if err != nil || u.Hostname() == "" {
		return "", 0, false
	}
	switch u.Scheme {
	case "https":
		port = 443
	case "http":
		port = 80
	default:
		return "", 0, false
	}
	if p := u.Port(); p != "" {
		if port, err = net.LookupPort("tcp", p); err != nil || port == 0 {
			return "", 0, false
		}
	}
	return strings.ToLower(u.Hostname()), port, true
}
