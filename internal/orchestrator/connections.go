package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Connections link projects to a third-party service, either as an MCP
// server each agent CLI loads at launch or as an HTTP API whose credentials
// reach the agent's shell. They are instance-wide and shared with every
// project or only the listed ones (see share.go); a project they reach can
// opt out of each one. Credential values are sealed at rest (see vault) and
// never leave the server except into an agent's launch configuration.

const (
	maxConnectionDescription = 2000
	maxConnectionCommand     = 4096
	maxConnectionArgs        = 64
	maxConnectionArg         = 4096
	maxConnectionURL         = 2048
	maxConnectionValues      = 64
	maxConnectionValue       = 16 << 10
	// maxContextConnections and maxContextDescription keep the context
	// sections well inside the 16 KiB cap.
	maxContextConnections = 30
	maxContextDescription = 300
	// connectionsDirName holds the per-project MCP configuration files under
	// the state directory.
	connectionsDirName = "connections"
	claudeMCPFile      = "claude-mcp.json"
	opencodeMCPFile    = "opencode.json"
)

var (
	connectionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	envNameRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	headerNameRE     = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")
	safePathPartRE   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
)

// reservedEnv are variables a connection may not set: Delta Agent's own run
// environment, herdr's, and the ones a shell or agent CLI depends on.
var reservedEnv = map[string]bool{
	"CLAUDE_CONFIG_DIR": true, "OPENCODE_CONFIG": true, "PATH": true, "HOME": true,
	"SHELL": true, "USER": true, "TERM": true,
}

func reservedEnvName(name string) bool {
	upper := strings.ToUpper(name)
	return reservedEnv[upper] || strings.HasPrefix(upper, "DELTA_AGENT_") || strings.HasPrefix(upper, "HERDR_")
}

// --- sealing -----------------------------------------------------------------

// sealMap seals a credential map as JSON; an empty map is "".
func (o *Orchestrator) sealMap(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	box, err := o.sealer()
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return box.Seal(string(b))
}

// openMap opens a map sealed by sealMap.
func (o *Orchestrator) openMap(sealed string) (map[string]string, error) {
	if sealed == "" {
		return map[string]string{}, nil
	}
	box, err := o.sealer()
	if err != nil {
		return nil, err
	}
	plain, err := box.Open(sealed)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return nil, secretbox.ErrSealed
	}
	return out, nil
}

// --- input -------------------------------------------------------------------

// ConnectionInput is a create/update payload. Env and Headers merge into the
// stored values on update: a string sets the key, null removes it, and an
// absent key is kept.
type ConnectionInput struct {
	Name        *string            `json:"name"`
	Description *string            `json:"description"`
	Kind        *string            `json:"kind"`
	Transport   *string            `json:"transport"`
	Command     *string            `json:"command"`
	Args        *[]string          `json:"args"`
	URL         *string            `json:"url"`
	Env         map[string]*string `json:"env"`
	Headers     map[string]*string `json:"headers"`
	Enabled     *bool              `json:"enabled"`
	// AutoApproveTools pre-approves an MCP connection's tools; see
	// model.Connection.AutoApproveTools.
	AutoApproveTools *bool `json:"auto_approve_tools"`
	// Scope is all or projects; Projects replaces the list a scope of
	// projects reaches. See model.Connection.Scope.
	Scope    *string   `json:"scope"`
	Projects *[]string `json:"projects"`
}

// mergeValues applies a partial credential map onto base.
func mergeValues(base map[string]string, in map[string]*string) map[string]string {
	out := make(map[string]string, len(base)+len(in))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range in {
		k = strings.TrimSpace(k)
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = *v
	}
	return out
}

// setsAny reports whether a partial map sets at least one value.
func setsAny(in map[string]*string) bool {
	for _, v := range in {
		if v != nil {
			return true
		}
	}
	return false
}

// connectionDraft is a connection being validated, with plaintext values.
type connectionDraft struct {
	conn    model.Connection
	env     map[string]string
	headers map[string]string
}

// applyConnectionInput merges in onto d and normalises the fields the kind
// and transport do not use. It reports invalid input only for values that
// were explicitly set and do not apply.
func applyConnectionInput(d *connectionDraft, in ConnectionInput) error {
	c := &d.conn
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		c.Description = strings.TrimSpace(*in.Description)
	}
	if in.Kind != nil {
		c.Kind = model.ConnectionKind(strings.ToLower(strings.TrimSpace(*in.Kind)))
	}
	if in.Transport != nil {
		c.Transport = strings.ToLower(strings.TrimSpace(*in.Transport))
	}
	if in.Command != nil {
		c.Command = strings.TrimSpace(*in.Command)
	}
	if in.Args != nil {
		c.Args = append([]string(nil), (*in.Args)...)
	}
	if in.URL != nil {
		c.URL = strings.TrimSpace(*in.URL)
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	if in.AutoApproveTools != nil {
		c.AutoApproveTools = *in.AutoApproveTools
	}
	if in.Env != nil {
		d.env = mergeValues(d.env, in.Env)
	}
	if in.Headers != nil {
		d.headers = mergeValues(d.headers, in.Headers)
	}

	switch c.Kind {
	case model.ConnectionMCP:
		if c.Transport == "" {
			if c.Command != "" {
				c.Transport = model.TransportStdio
			} else {
				c.Transport = model.TransportHTTP
			}
		}
		switch c.Transport {
		case model.TransportStdio:
			c.URL = ""
			if setsAny(in.Headers) {
				return fmt.Errorf("%w: headers apply to http and sse connections; a stdio server takes env", ErrInvalid)
			}
			d.headers = nil
		case model.TransportHTTP, model.TransportSSE:
			c.Command, c.Args = "", nil
			if setsAny(in.Env) {
				return fmt.Errorf("%w: env applies to stdio and api connections; an %s server takes headers", ErrInvalid, c.Transport)
			}
			d.env = nil
		default:
			return fmt.Errorf("%w: transport must be stdio, http or sse", ErrInvalid)
		}
	case model.ConnectionAPI:
		c.Transport, c.Command, c.Args = "", "", nil
		if setsAny(in.Headers) {
			return fmt.Errorf("%w: an api connection takes env, not headers", ErrInvalid)
		}
		if in.AutoApproveTools != nil && *in.AutoApproveTools {
			return fmt.Errorf("%w: auto_approve_tools applies to mcp connections; an api connection has no tools", ErrInvalid)
		}
		c.AutoApproveTools = false
		d.headers = nil
	case "":
		return fmt.Errorf("%w: kind is required (mcp or api)", ErrInvalid)
	default:
		return fmt.Errorf("%w: kind must be mcp or api", ErrInvalid)
	}
	return nil
}

func hasControl(s string, allowNewline bool) bool {
	for _, r := range s {
		if r == 0 || r == 0x7f {
			return true
		}
		if r < 0x20 && !(allowNewline && (r == '\n' || r == '\t')) {
			return true
		}
	}
	return false
}

func validateConnectionURL(raw string) error {
	if len(raw) > maxConnectionURL {
		return fmt.Errorf("%w: url is longer than %d characters", ErrInvalid, maxConnectionURL)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: url must be an http or https address", ErrInvalid)
	}
	return nil
}

// validateConnection checks a normalised draft.
func validateConnection(d connectionDraft) error {
	c := d.conn
	if !connectionNameRE.MatchString(c.Name) {
		return fmt.Errorf("%w: name must start with a lowercase letter and use only lowercase letters, digits, - and _ (at most 40)", ErrInvalid)
	}
	if utf8.RuneCountInString(c.Description) > maxConnectionDescription {
		return fmt.Errorf("%w: description is longer than %d characters", ErrInvalid, maxConnectionDescription)
	}
	switch {
	case c.Kind == model.ConnectionMCP && c.Transport == model.TransportStdio:
		if c.Command == "" {
			return fmt.Errorf("%w: a stdio connection needs a command", ErrInvalid)
		}
		if len(c.Command) > maxConnectionCommand || hasControl(c.Command, false) {
			return fmt.Errorf("%w: command must be one line of at most %d characters", ErrInvalid, maxConnectionCommand)
		}
		if len(c.Args) > maxConnectionArgs {
			return fmt.Errorf("%w: at most %d args", ErrInvalid, maxConnectionArgs)
		}
		for _, a := range c.Args {
			if len(a) > maxConnectionArg || strings.ContainsRune(a, 0) {
				return fmt.Errorf("%w: an arg is longer than %d characters or contains NUL", ErrInvalid, maxConnectionArg)
			}
		}
	case c.Kind == model.ConnectionMCP:
		if c.URL == "" {
			return fmt.Errorf("%w: an %s connection needs a url", ErrInvalid, c.Transport)
		}
		if err := validateConnectionURL(c.URL); err != nil {
			return err
		}
	case c.Kind == model.ConnectionAPI:
		if c.URL != "" {
			if err := validateConnectionURL(c.URL); err != nil {
				return err
			}
		}
	}
	if len(d.env) > maxConnectionValues || len(d.headers) > maxConnectionValues {
		return fmt.Errorf("%w: at most %d env or header values", ErrInvalid, maxConnectionValues)
	}
	for k, v := range d.env {
		if !envNameRE.MatchString(k) {
			return fmt.Errorf("%w: env name %q must be letters, digits and _ and not start with a digit", ErrInvalid, k)
		}
		if reservedEnvName(k) {
			return fmt.Errorf("%w: env name %s is reserved", ErrInvalid, k)
		}
		if len(v) > maxConnectionValue || strings.ContainsRune(v, 0) {
			return fmt.Errorf("%w: the value of %s is longer than %d bytes or contains NUL", ErrInvalid, k, maxConnectionValue)
		}
	}
	for k, v := range d.headers {
		if !headerNameRE.MatchString(k) {
			return fmt.Errorf("%w: header name %q is not a valid HTTP header name", ErrInvalid, k)
		}
		if len(v) > maxConnectionValue || hasControl(v, false) {
			return fmt.Errorf("%w: the value of header %s must be one line of at most %d bytes", ErrInvalid, k, maxConnectionValue)
		}
	}
	return nil
}

// --- views -------------------------------------------------------------------

// connectionAgents lists the agent kinds that load a connection.
func connectionAgents(c model.Connection) []string {
	if c.Kind == model.ConnectionMCP && c.Transport == model.TransportSSE {
		return []string{transcript.AgentClaude, transcript.AgentOpenCode}
	}
	return []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// openConnection turns a stored row into a connection with plaintext
// credentials. Unreadable values leave Env/Headers empty and set Unreadable,
// or Locked while the secrets key is locked.
func (o *Orchestrator) openConnection(r store.ConnectionRecord, optOuts map[string][]string) model.Connection {
	c := r.Connection
	env, envErr := o.openMap(r.SealedEnv)
	headers, hdrErr := o.openMap(r.SealedHeaders)
	if envErr != nil || hdrErr != nil {
		if errors.Is(envErr, ErrSecretsLocked) || errors.Is(hdrErr, ErrSecretsLocked) {
			c.Locked = true
		} else {
			c.Unreadable = true
		}
		if envErr != nil {
			env = map[string]string{}
		}
		if hdrErr != nil {
			headers = map[string]string{}
		}
	}
	c.Env, c.Headers = env, headers
	c.EnvKeys, c.HeaderKeys = sortedKeys(env), sortedKeys(headers)
	c.DisabledProjects = append([]string{}, optOuts[c.ID]...)
	if c.Scope != model.ShareProjects {
		c.Scope = model.ShareAll
	}
	c.Projects = append([]string{}, c.Projects...)
	c.Agents = connectionAgents(c)
	if c.Args == nil && c.Kind == model.ConnectionMCP && c.Transport == model.TransportStdio {
		c.Args = []string{}
	}
	return c
}

func (o *Orchestrator) loadConnections(ctx context.Context) ([]model.Connection, error) {
	rows, err := o.st.ListConnections(ctx)
	if err != nil {
		return nil, err
	}
	optOuts, err := o.st.ConnectionOptOuts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Connection, 0, len(rows))
	for _, r := range rows {
		out = append(out, o.openConnection(r, optOuts))
	}
	return out, nil
}

// ListConnections returns every connection by name, without credential
// values (model.Connection never serialises them).
func (o *Orchestrator) ListConnections(ctx context.Context) ([]model.Connection, error) {
	return o.loadConnections(ctx)
}

// GetConnection returns one connection.
func (o *Orchestrator) GetConnection(ctx context.Context, id string) (*model.Connection, error) {
	r, err := o.st.GetConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: connection %s", ErrNotFound, id)
		}
		return nil, err
	}
	optOuts, err := o.st.ConnectionOptOuts(ctx)
	if err != nil {
		return nil, err
	}
	c := o.openConnection(*r, optOuts)
	return &c, nil
}

// --- writes ------------------------------------------------------------------

// DuplicateNameError reports a connection or secret name already in use.
type DuplicateNameError struct{ Message string }

func (e *DuplicateNameError) Error() string { return e.Message }

// checkAPIEnvClash refuses an API connection setting a variable another API
// connection already sets: only one value could reach the shell.
func (o *Orchestrator) checkAPIEnvClash(ctx context.Context, d connectionDraft) error {
	if d.conn.Kind != model.ConnectionAPI || len(d.env) == 0 {
		return nil
	}
	others, err := o.loadConnections(ctx)
	if err != nil {
		return err
	}
	for _, other := range others {
		if other.ID == d.conn.ID || other.Kind != model.ConnectionAPI {
			continue
		}
		for _, k := range other.EnvKeys {
			if _, clash := d.env[k]; clash {
				return fmt.Errorf("%w: %s is already set by connection %s", ErrInvalid, k, other.Name)
			}
		}
	}
	return nil
}

func (o *Orchestrator) sealDraft(d connectionDraft) (store.ConnectionRecord, error) {
	env, err := o.sealMap(d.env)
	if err != nil {
		return store.ConnectionRecord{}, fmt.Errorf("seal connection values: %w", err)
	}
	headers, err := o.sealMap(d.headers)
	if err != nil {
		return store.ConnectionRecord{}, fmt.Errorf("seal connection values: %w", err)
	}
	c := d.conn
	c.Env, c.Headers = nil, nil
	return store.ConnectionRecord{Connection: c, SealedEnv: env, SealedHeaders: headers}, nil
}

func duplicateConnection(err error, name string) error {
	if errors.Is(err, store.ErrDuplicate) {
		return &DuplicateNameError{Message: fmt.Sprintf("a connection named %s already exists", name)}
	}
	return err
}

// connectionChanged writes the task-less audit row and notifies clients.
// The payload names the connection and its credential keys, never a value.
func (o *Orchestrator) connectionChanged(ctx context.Context, action string, c model.Connection, extra map[string]any) {
	payload := map[string]any{"action": action, "connection": c.ID, "name": c.Name}
	for k, v := range extra {
		payload[k] = v
	}
	o.timeline(ctx, "", "", "connection.changed", payload)
	o.bus.Publish(events.Event{Type: events.ConnectionUpdated})
}

// CreateConnection adds an instance-wide connection.
func (o *Orchestrator) CreateConnection(ctx context.Context, in ConnectionInput) (*model.Connection, error) {
	return o.createConnection(ctx, in, "")
}

// createConnection adds a connection, recording the catalogue template it
// was set up from ("" for a custom one). by is the accepted card it carries
// out, if one.
func (o *Orchestrator) createConnection(ctx context.Context, in ConnectionInput, template string, by ...store.AcceptedAction) (*model.Connection, error) {
	d := connectionDraft{
		conn: model.Connection{Enabled: true, Template: template},
		env:  map[string]string{}, headers: map[string]string{},
	}
	if err := applyConnectionInput(&d, in); err != nil {
		return nil, err
	}
	if err := validateConnection(d); err != nil {
		return nil, err
	}
	scope, projects, err := o.applyShare(ctx, model.ShareAll, nil, in.Scope, in.Projects)
	if err != nil {
		return nil, err
	}
	d.conn.Scope, d.conn.Projects = scope, projects
	o.connMu.Lock()
	defer o.connMu.Unlock()
	if err := o.checkAPIEnvClash(ctx, d); err != nil {
		return nil, err
	}
	rec, err := o.sealDraft(d)
	if err != nil {
		return nil, err
	}
	created, err := o.st.CreateConnection(ctx, rec, by...)
	if err != nil {
		return nil, duplicateConnection(err, d.conn.Name)
	}
	c := o.openConnection(*created, nil)
	extra := map[string]any{"kind": string(c.Kind), "env_keys": c.EnvKeys, "header_keys": c.HeaderKeys}
	if c.AutoApproveTools {
		extra["auto_approve_tools"] = true
	}
	if c.Template != "" {
		extra["template"] = c.Template
	}
	shareAudit(extra, c.Scope, c.Projects)
	o.connectionChanged(ctx, "created", c, extra)
	// Text stored before the values were saved can hold them.
	o.queueScrub(ctx, "connection "+c.Name+" added", func(targets []string) scrubReach {
		return connectionReach(c.Enabled, hasConnectionValues(c), c.Scope, c.Projects, c.DisabledProjects, targets)
	})
	return &c, nil
}

// hasConnectionValues reports whether a connection stores any credential.
func hasConnectionValues(c model.Connection) bool {
	return len(c.EnvKeys)+len(c.HeaderKeys) > 0
}

// UpdateConnection changes a connection. Stored values the instance key
// cannot open are dropped when the input touches that map, and kept sealed
// otherwise.
func (o *Orchestrator) UpdateConnection(ctx context.Context, id string, in ConnectionInput) (*model.Connection, error) {
	return o.updateConnection(ctx, id, in, 0)
}

// updateConnection is UpdateConnection, which with by carries out an accepted
// card: version is then the update the card was made for, and a connection
// that changed since is left alone.
func (o *Orchestrator) updateConnection(ctx context.Context, id string, in ConnectionInput, version int64, by ...store.AcceptedAction) (*model.Connection, error) {
	o.connMu.Lock()
	defer o.connMu.Unlock()
	r, err := o.st.GetConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: connection %s", ErrNotFound, id)
		}
		return nil, err
	}
	if len(by) > 0 && r.UpdatedAt.UnixMilli() != version {
		return nil, cardMoved("the connection " + r.Name)
	}
	env, envErr := o.openMap(r.SealedEnv)
	headers, hdrErr := o.openMap(r.SealedHeaders)
	// A locked key is not an unreadable value: refuse rather than drop it.
	for _, err := range []error{envErr, hdrErr} {
		if errors.Is(err, ErrSecretsLocked) {
			return nil, err
		}
	}
	if envErr != nil {
		env = map[string]string{}
	}
	if hdrErr != nil {
		headers = map[string]string{}
	}
	// Read before the input edits the maps in place.
	hadValues := len(env)+len(headers) > 0
	d := connectionDraft{conn: r.Connection, env: env, headers: headers}
	if err := applyConnectionInput(&d, in); err != nil {
		return nil, err
	}
	if err := validateConnection(d); err != nil {
		return nil, err
	}
	scope, projects, err := o.applyShare(ctx, r.Scope, r.Projects, in.Scope, in.Projects)
	if err != nil {
		return nil, err
	}
	d.conn.Scope, d.conn.Projects = scope, projects
	if err := o.checkAPIEnvClash(ctx, d); err != nil {
		return nil, err
	}
	rec, err := o.sealDraft(d)
	if err != nil {
		return nil, err
	}
	// Keep a value that cannot be opened rather than erase it, unless this
	// edit replaced that map or the kind no longer uses it.
	if envErr != nil && in.Env == nil && d.env != nil {
		rec.SealedEnv = r.SealedEnv
	}
	if hdrErr != nil && in.Headers == nil && d.headers != nil {
		rec.SealedHeaders = r.SealedHeaders
	}
	rec.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateConnection(ctx, rec, by...)
	if err != nil {
		return nil, duplicateConnection(err, d.conn.Name)
	}
	optOuts, err := o.st.ConnectionOptOuts(ctx)
	if err != nil {
		return nil, err
	}
	c := o.openConnection(*updated, optOuts)
	extra := map[string]any{"env_keys": c.EnvKeys, "header_keys": c.HeaderKeys}
	if in.Env != nil || in.Headers != nil {
		extra["values_changed"] = true
	}
	if r.AutoApproveTools != c.AutoApproveTools {
		extra["auto_approve_tools"] = c.AutoApproveTools
	}
	if r.Scope != c.Scope || !sameProjects(r.Projects, c.Projects) {
		shareAudit(extra, c.Scope, c.Projects)
	}
	o.connectionChanged(ctx, "updated", c, extra)
	// New values are scrubbed wherever they reach; a connection that now
	// reaches more projects (switched on, shared wider), in the new ones.
	valuesChanged := in.Env != nil || in.Headers != nil
	why := "connection " + c.Name + " changed"
	if !valuesChanged {
		why = "connection " + c.Name + " reaches more projects"
	}
	o.queueScrub(ctx, why, func(targets []string) scrubReach {
		after := connectionReach(c.Enabled, hasConnectionValues(c), c.Scope, c.Projects, c.DisabledProjects, targets)
		if valuesChanged {
			return after
		}
		return after.minus(connectionReach(r.Enabled, hadValues, r.Scope, r.Projects, optOuts[r.ID], targets))
	})
	return &c, nil
}

// DeleteConnection removes a connection and every opt-out of it.
func (o *Orchestrator) DeleteConnection(ctx context.Context, id string) error {
	o.connMu.Lock()
	defer o.connMu.Unlock()
	r, err := o.st.GetConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: connection %s", ErrNotFound, id)
		}
		return err
	}
	if err := o.st.DeleteConnection(ctx, id); err != nil {
		return err
	}
	o.connectionChanged(ctx, "deleted", r.Connection, nil)
	return nil
}

// SetProjectConnection opts a project in (enabled) or out of a connection.
// Opting in needs the connection to be shared with the project: only the
// global settings widen that.
func (o *Orchestrator) SetProjectConnection(ctx context.Context, projectID, connectionID string, enabled bool) (*model.Connection, error) {
	projectID = strings.TrimSpace(projectID)
	if _, err := o.st.GetProject(ctx, projectID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
		}
		return nil, err
	}
	o.connMu.Lock()
	defer o.connMu.Unlock()
	r, err := o.st.GetConnection(ctx, connectionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: connection %s", ErrNotFound, connectionID)
		}
		return nil, err
	}
	if enabled && !r.Scope.Reaches(r.Projects, projectID) {
		return nil, conflict("connection %s is not shared with this project; share it with the project in the global settings first", r.Name)
	}
	if err := o.st.SetConnectionOptOut(ctx, projectID, connectionID, !enabled); err != nil {
		return nil, err
	}
	c, err := o.GetConnection(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	action := "project_enabled"
	if !enabled {
		action = "project_disabled"
	}
	o.connectionChanged(ctx, action, *c, map[string]any{"project": projectID})
	if enabled {
		// The project's text from before it opted out, or from before the
		// values were saved, can hold them.
		o.queueScrub(ctx, "connection "+c.Name+" switched on for a project", func([]string) scrubReach {
			if !hasConnectionValues(*c) || !connectionReaches(c.Enabled, c.Scope, c.Projects, c.DisabledProjects, projectID) {
				return nil
			}
			return scrubReach{projectID: true}
		})
	}
	return c, nil
}

// connectionReaches reports whether a project's tasks load a connection: it
// is enabled, shared with the project, and the project did not opt out. A
// task filed under no project ("") gets the ones shared with every project.
func connectionReaches(enabled bool, scope model.ShareScope, projects, optOuts []string, projectID string) bool {
	if !enabled || !scope.Reaches(projects, projectID) {
		return false
	}
	return projectID == "" || !contains(optOuts, projectID)
}

// projectConnections are the connections a project's tasks load, by name.
// Unreadable ones are included and marked; callers skip them.
func (o *Orchestrator) projectConnections(ctx context.Context, projectID string) ([]model.Connection, error) {
	all, err := o.loadConnections(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Connection, 0, len(all))
	for _, c := range all {
		if !connectionReaches(c.Enabled, c.Scope, c.Projects, c.DisabledProjects, projectID) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// --- context -----------------------------------------------------------------

func shortDescription(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxContextDescription {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxContextDescription])) + "…"
}

// connectionsSection is the "## Connections" block: what the task's agent
// can reach and how. Of the custom agent kinds only one over ACP loads MCP
// servers; which transports it knows, it says once it runs.
func (o *Orchestrator) connectionsSection(ctx context.Context, projectID, kind string) (string, error) {
	conns, err := o.projectConnections(ctx, strings.TrimSpace(projectID))
	if err != nil {
		return "", err
	}
	_, custom := o.conf().CustomAgent(kind)
	overACP := o.isACP(kind)
	var lines []string
	hasMCP, hasAPI := false, false
	for _, c := range conns {
		if c.Unreadable || c.Locked {
			continue
		}
		if c.Kind == model.ConnectionMCP && !overACP && (custom || (kind != "" && !contains(c.Agents, kind))) {
			continue
		}
		if len(lines) == maxContextConnections {
			lines = append(lines, fmt.Sprintf("- … and %d more", len(conns)-maxContextConnections))
			break
		}
		var b strings.Builder
		b.WriteString("- ")
		b.WriteString(c.Name)
		if c.Kind == model.ConnectionMCP {
			hasMCP = true
			b.WriteString(" (MCP server)")
		} else {
			hasAPI = true
			var detail []string
			if c.URL != "" {
				detail = append(detail, c.URL)
			}
			if len(c.EnvKeys) > 0 {
				detail = append(detail, "credentials in $"+strings.Join(c.EnvKeys, ", $"))
			}
			b.WriteString(" (API")
			if len(detail) > 0 {
				b.WriteString(": ")
				b.WriteString(strings.Join(detail, "; "))
			}
			b.WriteString(")")
		}
		if d := shortDescription(c.Description); d != "" {
			b.WriteString(": ")
			b.WriteString(d)
		}
		lines = append(lines, b.String())
	}
	if len(lines) == 0 {
		return "", nil
	}
	var b strings.Builder
	b.WriteString("## Connections\n")
	b.WriteString("Delta Agent connects this task to these services. Use one when the work calls for it.")
	switch {
	case hasMCP && overACP:
		b.WriteString("\nAn MCP server is loaded in your session, unless you do not support its transport: use its tools.")
	case hasMCP:
		b.WriteString("\nAn MCP server is loaded in your session: use its tools.")
	}
	if hasAPI {
		b.WriteString("\nAn API's credentials are set in your shell environment: reference the variable in")
		b.WriteString("\nthe command that calls the API, and never print, log or commit its value.")
	}
	b.WriteString("\n\n")
	b.WriteString(strings.Join(lines, "\n"))
	return b.String(), nil
}

// --- launch ------------------------------------------------------------------

// runConnections is what one run loads: extra agent.start arguments, extra
// workspace environment, and what to record on the timeline.
type runConnections struct {
	args    []string
	env     map[string]string
	loaded  []string
	skipped []map[string]string
	// autoApproved names the loaded MCP connections whose tools the agent
	// may call without asking.
	autoApproved []string
	// acp are the MCP connections of a run over ACP. They go to the agent when
	// its session opens, as only then it has said what it can load
	// (acpBridged.connect).
	acp []model.Connection
}

// approve records that a loaded connection's tools are pre-approved.
func (rc *runConnections) approve(c model.Connection) bool {
	if !c.AutoApproveTools {
		return false
	}
	rc.autoApproved = append(rc.autoApproved, c.Name)
	return true
}

func (rc *runConnections) skip(name, reason string) {
	rc.skipped = append(rc.skipped, map[string]string{"name": name, "reason": reason})
}

// setEnv adds a variable unless another connection already set it.
func (rc *runConnections) setEnv(k, v string) bool {
	if _, taken := rc.env[k]; taken {
		return false
	}
	rc.env[k] = v
	return true
}

// connectionsDir is the folder holding a project's MCP configuration files.
// With a separate agent user the files go into that user's home, written
// through the server's view of it: the agent cannot read the server's state.
func (o *Orchestrator) connectionsDir(projectID string) (string, error) {
	return o.connectionsDirOn(o.localHost(), projectID)
}

// connectionsDirOn is connectionsDir on the machine h the agent runs on: on
// a runner, under the runner's data directory or its agent's home.
func (o *Orchestrator) connectionsDirOn(h *host, projectID string) (string, error) {
	base := h.stateDir()
	if view := h.rebase(o.agentReadHome()); view != "" {
		base = filepath.Join(view, ".local", "state", "platform")
	}
	if base == "" {
		return "", errors.New("no state directory")
	}
	part := "unfiled"
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if !safePathPartRE.MatchString(projectID) {
			return "", fmt.Errorf("project id %q is not usable as a folder name", projectID)
		}
		part = projectID
	}
	return filepath.Join(base, connectionsDirName, part), nil
}

// writePrivateFile replaces path atomically with an owner-only file.
func writePrivateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// writeMCPFile writes one configuration file and returns its path, or "" when
// there is nothing to load. An existing file is then emptied rather than
// removed: it drops credentials of removed connections, and an agent of
// another task that was handed the path a moment ago still finds a file.
func (o *Orchestrator) writeMCPFile(ctx context.Context, h *host, projectID, file string, doc any, empty bool) (string, error) {
	dir, err := o.connectionsDirOn(h, projectID)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, file)
	if empty {
		st, err := h.stat(ctx, path)
		if err != nil {
			return "", err
		}
		if !st.exists {
			return "", nil
		}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	if h.remote() {
		err = h.writeFile(ctx, path, data, 0o600)
	} else {
		err = writePrivateFile(path, data)
	}
	if err != nil {
		return "", err
	}
	if empty {
		return "", nil
	}
	return o.agentSidePathOn(ctx, h, path), nil
}

// agentSidePath maps a path under the view of the agent user's home to the
// same file as the agent sees it. Other paths are returned unchanged.
func (o *Orchestrator) agentSidePath(path string) string {
	return o.agentSidePathOn(context.Background(), o.localHost(), path)
}

// agentSidePathOn is agentSidePath on the machine h.
func (o *Orchestrator) agentSidePathOn(ctx context.Context, h *host, path string) string {
	view := h.rebase(o.agentReadHome())
	if view == "" || !within(path, view) {
		return path
	}
	id, err := o.agentUserOn(ctx, h)
	if err != nil || id == nil {
		return path
	}
	rel, _ := filepath.Rel(view, path)
	return filepath.Join(id.Home, rel)
}

// prepareConnections resolves the connections a run loads. It never fails a
// start: a connection that cannot be loaded is skipped and the reason
// recorded on the timeline.
func (o *Orchestrator) prepareConnections(ctx context.Context, task model.Task, run model.Run) runConnections {
	return o.prepareConnectionsOn(ctx, o.localHost(), task, run)
}

// prepareConnectionsOn is prepareConnections for a run on the machine h:
// its MCP configuration files are written there.
func (o *Orchestrator) prepareConnectionsOn(ctx context.Context, h *host, task model.Task, run model.Run) runConnections {
	rc := runConnections{env: map[string]string{}}
	conns, err := o.projectConnections(ctx, task.ProjectID)
	if err != nil {
		o.log.Warn("load connections", "task", task.ID, "err", err)
		rc.skip("*", "connections could not be read: "+err.Error())
		o.recordConnections(ctx, task, run, rc)
		return rc
	}
	// With the Connections module off the run loads what a project without
	// connections loads: nothing.
	if len(conns) > 0 && !o.moduleOn(ctx, task.ProjectID, modules.Connections) {
		conns = nil
	}
	_, custom := o.conf().CustomAgent(run.AgentKind)
	overACP := o.isACP(run.AgentKind)
	var mcp []model.Connection
	for _, c := range conns {
		switch {
		case c.Locked:
			rc.skip(c.Name, "the secrets key is locked until the operator token opens it, or an admin signs in with their password or a passkey that opens it")
		case c.Unreadable:
			rc.skip(c.Name, "its stored values cannot be opened with this instance's key; re-enter them")
		case c.Kind == model.ConnectionAPI:
			var clashed []string
			for _, k := range c.EnvKeys {
				if !rc.setEnv(k, c.Env[k]) {
					clashed = append(clashed, k)
				}
			}
			if len(clashed) > 0 {
				rc.skip(c.Name, "loaded without variables another connection already set: "+strings.Join(clashed, ", "))
			}
			rc.loaded = append(rc.loaded, c.Name)
		case overACP:
			rc.acp = append(rc.acp, c)
		case custom:
			rc.skip(c.Name, "custom agents do not load MCP servers")
		case !contains(c.Agents, run.AgentKind):
			rc.skip(c.Name, run.AgentKind+" has no "+c.Transport+" transport")
		default:
			mcp = append(mcp, c)
		}
	}
	if !custom {
		switch run.AgentKind {
		case transcript.AgentClaude:
			o.claudeMCP(ctx, h, task, mcp, &rc)
		case transcript.AgentOpenCode:
			o.opencodeMCP(ctx, h, task, mcp, &rc)
		case transcript.AgentCodex:
			codexMCP(mcp, &rc)
		default:
			for _, c := range mcp {
				rc.skip(c.Name, run.AgentKind+" does not load MCP servers")
			}
		}
	}
	if len(rc.acp) == 0 {
		o.recordConnections(ctx, task, run, rc)
	}
	return rc
}

func (o *Orchestrator) recordConnections(ctx context.Context, task model.Task, run model.Run, rc runConnections) {
	if len(rc.loaded) == 0 && len(rc.skipped) == 0 {
		return
	}
	payload := map[string]any{"loaded": append([]string{}, rc.loaded...)}
	if len(rc.skipped) > 0 {
		payload["skipped"] = rc.skipped
	}
	if len(rc.autoApproved) > 0 {
		payload["auto_approved"] = append([]string{}, rc.autoApproved...)
	}
	o.timeline(ctx, task.ID, run.ID, "connections.loaded", payload)
	if len(rc.autoApproved) > 0 {
		// Visible in the conversation too: the human should see that this
		// run will not stop to ask before these servers' tool calls.
		o.appendStatusLine(ctx, task.ID, run.ID, autoApprovedStatus(rc.autoApproved))
	}
}

// autoApprovedStatus is the conversation line for a run that started with
// pre-approved MCP tools.
func autoApprovedStatus(names []string) statusLine {
	return sayStatus(msgAutoApproved, i18n.Args{"count": len(names), "names": strings.Join(names, ", ")})
}

var msgAutoApproved = i18n.Define("server.status.autoApproved",
	"Started with auto-approved tools from {count, plural, one {MCP connection} other {MCP connections}} {names}: "+
		"the agent calls them without asking.",
	"Status line in a task's conversation when a run starts. {names} lists the connections' names, separated by commas.")

// claudeMCP writes the --mcp-config file. Claude reads it at launch; the
// servers add to the account's own MCP configuration.
func (o *Orchestrator) claudeMCP(ctx context.Context, h *host, task model.Task, conns []model.Connection, rc *runConnections) {
	servers := map[string]any{}
	for _, c := range conns {
		entry := map[string]any{"type": c.Transport}
		if c.Transport == model.TransportStdio {
			entry["command"] = c.Command
			entry["args"] = nonNilArgs(c.Args)
			if len(c.Env) > 0 {
				entry["env"] = c.Env
			}
		} else {
			entry["url"] = c.URL
			if len(c.Headers) > 0 {
				entry["headers"] = c.Headers
			}
		}
		servers[c.Name] = entry
	}
	path, err := o.writeMCPFile(ctx, h, task.ProjectID, claudeMCPFile, map[string]any{"mcpServers": servers}, len(servers) == 0)
	if err != nil {
		o.log.Warn("write claude mcp config", "task", task.ID, "err", err)
		for _, c := range conns {
			rc.skip(c.Name, "the MCP configuration file could not be written")
		}
		return
	}
	if path == "" {
		return
	}
	rc.args = append(rc.args, "--mcp-config="+path)
	var allowed []string
	for _, c := range conns {
		rc.loaded = append(rc.loaded, c.Name)
		if rc.approve(c) {
			// A bare mcp__<server> rule allows every tool of that server.
			allowed = append(allowed, "mcp__"+c.Name)
		}
	}
	if len(allowed) > 0 {
		// The = form keeps the variadic flag from swallowing a later
		// argument; Claude splits the value on commas.
		rc.args = append(rc.args, "--allowedTools="+strings.Join(allowed, ","))
	}
}

// opencodeMCP writes the file OPENCODE_CONFIG names; OpenCode merges it over
// the user's global and project configuration.
func (o *Orchestrator) opencodeMCP(ctx context.Context, h *host, task model.Task, conns []model.Connection, rc *runConnections) {
	servers := map[string]any{}
	for _, c := range conns {
		var entry map[string]any
		if c.Transport == model.TransportStdio {
			entry = map[string]any{
				"type":    "local",
				"command": append([]string{c.Command}, c.Args...),
				"enabled": true,
			}
			if len(c.Env) > 0 {
				entry["environment"] = c.Env
			}
		} else {
			entry = map[string]any{"type": "remote", "url": c.URL, "enabled": true}
			if len(c.Headers) > 0 {
				entry["headers"] = c.Headers
			}
		}
		servers[c.Name] = entry
	}
	doc := map[string]any{"$schema": "https://opencode.ai/config.json", "mcp": servers}
	// OpenCode names an MCP tool <server>_<tool> and the last matching rule
	// wins; this file is merged last, so an allow here overrides a global
	// "ask". OpenCode allows tools by default, so without a rule nothing
	// changes.
	permission := map[string]any{}
	for _, c := range conns {
		if c.AutoApproveTools {
			permission[c.Name+"_*"] = "allow"
		}
	}
	if len(permission) > 0 {
		doc["permission"] = permission
	}
	path, err := o.writeMCPFile(ctx, h, task.ProjectID, opencodeMCPFile, doc, len(servers) == 0)
	if err != nil {
		o.log.Warn("write opencode mcp config", "task", task.ID, "err", err)
		for _, c := range conns {
			rc.skip(c.Name, "the MCP configuration file could not be written")
		}
		return
	}
	if path == "" {
		return
	}
	rc.env["OPENCODE_CONFIG"] = path
	for _, c := range conns {
		rc.loaded = append(rc.loaded, c.Name)
		rc.approve(c)
	}
}

// codexMCP passes each server as -c overrides. Codex has no file include, so
// credential values travel in the workspace environment and the overrides
// only name the variables: env_vars forwards a stdio server's variables, and
// env_http_headers reads each header from its own variable. argv, which any
// local user can read, never carries a value.
func codexMCP(conns []model.Connection, rc *runConnections) {
	for _, c := range conns {
		prefix := "mcp_servers." + c.Name + "."
		var args []string
		if c.Transport == model.TransportStdio {
			args = append(args, "-c", prefix+"command="+tomlString(c.Command))
			args = append(args, "-c", prefix+"args="+tomlArray(nonNilArgs(c.Args)))
			var clashed []string
			for _, k := range c.EnvKeys {
				if existing, taken := rc.env[k]; taken && existing != c.Env[k] {
					clashed = append(clashed, k)
				}
			}
			if len(clashed) > 0 {
				rc.skip(c.Name, "variables already set to other values by another connection: "+strings.Join(clashed, ", "))
				continue
			}
			for _, k := range c.EnvKeys {
				rc.env[k] = c.Env[k]
			}
			if len(c.EnvKeys) > 0 {
				args = append(args, "-c", prefix+"env_vars="+tomlArray(c.EnvKeys))
			}
		} else {
			args = append(args, "-c", prefix+"url="+tomlString(c.URL))
			if len(c.HeaderKeys) > 0 {
				pairs := make([]string, 0, len(c.HeaderKeys))
				for i, h := range c.HeaderKeys {
					name := fmt.Sprintf("DELTA_AGENT_MCP_%s_H%d", envSafe(c.Name), i)
					rc.env[name] = c.Headers[h]
					pairs = append(pairs, tomlString(h)+"="+tomlString(name))
				}
				args = append(args, "-c", prefix+"env_http_headers={"+strings.Join(pairs, ",")+"}")
			}
		}
		if c.AutoApproveTools {
			// Codex otherwise asks before every call to this server's tools.
			args = append(args, "-c", prefix+"default_tools_approval_mode="+tomlString("approve"))
		}
		rc.args = append(rc.args, args...)
		rc.loaded = append(rc.loaded, c.Name)
		rc.approve(c)
	}
}

func nonNilArgs(args []string) []string {
	if args == nil {
		return []string{}
	}
	return args
}

// envSafe upper-cases a connection name into a variable-name fragment.
func envSafe(name string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_").Replace(name))
}

// tomlString renders a TOML basic string. Go's %q is close but emits escapes
// TOML lacks (\a, \v, \x..), so control characters use \u.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlArray(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = tomlString(s)
	}
	return "[" + strings.Join(parts, ",") + "]"
}
