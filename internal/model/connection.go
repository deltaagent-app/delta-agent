package model

import "time"

// ConnectionKind says how a connection reaches the agent.
type ConnectionKind string

const (
	// ConnectionMCP is an MCP server each agent CLI loads at launch, so its
	// tools appear in the agent's session.
	ConnectionMCP ConnectionKind = "mcp"
	// ConnectionAPI is an HTTP API: its description and base URL go into the
	// task's context and its credentials into the agent's shell environment.
	ConnectionAPI ConnectionKind = "api"
)

// MCP transports.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
	TransportSSE   = "sse"
)

// ShareScope says which projects an instance-wide connection or a shared
// secret reaches.
type ShareScope string

const (
	// ShareAll reaches every project, and tasks filed under none. It is the
	// default.
	ShareAll ShareScope = "all"
	// ShareProjects reaches only the listed projects.
	ShareProjects ShareScope = "projects"
)

// Reaches reports whether an item shared with scope and projects reaches
// projectID. A task filed under no project ("") is reached only by ShareAll.
func (s ShareScope) Reaches(projects []string, projectID string) bool {
	if s != ShareProjects {
		return true
	}
	if projectID == "" {
		return false
	}
	for _, p := range projects {
		if p == projectID {
			return true
		}
	}
	return false
}

// Connection is an instance-wide link to a third-party service. It reaches
// every project, or only the ones it is shared with, and a project it reaches
// uses it while enabled unless the project opted out. Credential values (Env,
// Headers) are write-only: they are stored sealed and never serialised; the
// API shows their names only.
type Connection struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Kind        ConnectionKind `json:"kind"`
	// Transport is stdio, http or sse for an MCP connection; empty for api.
	Transport string `json:"transport,omitempty"`
	// Command and Args start a stdio MCP server.
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// URL is an http/sse MCP endpoint, or an API connection's base URL.
	URL string `json:"url,omitempty"`
	// Env holds a stdio MCP server's environment, or the variables an API
	// connection puts in the agent's shell. Never serialised.
	Env map[string]string `json:"-"`
	// Headers are sent to an http/sse MCP server. Never serialised.
	Headers map[string]string `json:"-"`
	// EnvKeys and HeaderKeys name the stored credentials, sorted.
	EnvKeys    []string `json:"env_keys"`
	HeaderKeys []string `json:"header_keys"`
	// Enabled is the instance-wide switch; a disabled connection reaches no
	// project.
	Enabled bool `json:"enabled"`
	// AutoApproveTools pre-approves every tool of an MCP connection, so the
	// agent does not stop to ask before each call. Default off; only the
	// human sets it. Always false for an api connection.
	AutoApproveTools bool `json:"auto_approve_tools"`
	// Scope says which projects the connection reaches: every one (all) or
	// only Projects. Set in the global settings.
	Scope ShareScope `json:"scope"`
	// Projects lists the projects a scope of projects reaches, by id. Empty
	// when the scope is all.
	Projects []string `json:"projects"`
	// DisabledProjects lists the projects that opted out.
	DisabledProjects []string `json:"disabled_projects"`
	// Agents lists the agent kinds that can load this connection.
	Agents []string `json:"agents"`
	// Unreadable is set when the stored credentials cannot be opened with
	// this instance's key (a database moved without its key file). Re-enter
	// the values to repair it; until then the connection is skipped.
	Unreadable bool `json:"unreadable,omitempty"`
	// Locked is set while the secrets key is locked: it opens with the
	// operator's token, on the human's next request. Until then the values
	// cannot be read and the connection is not loaded.
	Locked bool `json:"locked,omitempty"`
	// Template is the id of the catalogue entry the connection was set up
	// from (internal/connectors), or empty for a custom connection. It is
	// provenance only and never changes after creation.
	Template  string    `json:"template,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Secret is a credential an agent fetches by name when its work needs it.
// The name and description go into the task's context; the value is
// write-only and handed out only through the task-scoped API.
//
// A project secret belongs to ProjectID. A shared secret is defined in the
// global settings, has no ProjectID, and reaches every project or only the
// ones listed; a project secret of the same name wins inside its project.
type Secret struct {
	ID string `json:"id"`
	// ProjectID is empty for a shared secret.
	ProjectID string `json:"project_id"`
	// Shared marks a secret of the global settings.
	Shared bool `json:"shared"`
	// Personal marks a secret one account keeps to itself: only
	// tasks of OwnerUserID read it, and no other person lists, changes or
	// reads it through the API. Its ProjectID is empty; Scope and Projects
	// say which projects it reaches, as for a shared secret.
	Personal    bool   `json:"personal,omitempty"`
	OwnerUserID string `json:"owner_user_id,omitempty"`
	// Scope and Projects say which projects a shared or personal secret
	// reaches, like Connection.Scope. Empty on a project secret.
	Scope       ShareScope `json:"scope,omitempty"`
	Projects    []string   `json:"projects,omitempty"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	// Value is the plaintext, filled only on the path that hands it to an
	// agent. Never serialised.
	Value string `json:"-"`
	// AlwaysAsk makes every task ask the human before it may read the value.
	AlwaysAsk bool `json:"always_ask"`
	// Unreadable: see Connection.Unreadable.
	Unreadable bool `json:"unreadable,omitempty"`
	// Locked: see Connection.Locked.
	Locked    bool      `json:"locked,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SecretRequestStatus is the state of one consent request.
type SecretRequestStatus string

const (
	SecretRequestPending  SecretRequestStatus = "pending"
	SecretRequestApproved SecretRequestStatus = "approved"
	SecretRequestDenied   SecretRequestStatus = "denied"
	SecretRequestRevoked  SecretRequestStatus = "revoked"
)

// SecretRequest is an agent asking the human to use an always-ask secret. An
// approved request lets its task read the secret until it is revoked.
type SecretRequest struct {
	ID         string              `json:"id"`
	ProjectID  string              `json:"project_id"`
	TaskID     string              `json:"task_id"`
	RunID      string              `json:"run_id,omitempty"`
	SecretID   string              `json:"secret_id"`
	SecretName string              `json:"secret_name"`
	Reason     string              `json:"reason"`
	Status     SecretRequestStatus `json:"status"`
	CreatedAt  time.Time           `json:"created_at"`
	DecidedAt  *time.Time          `json:"decided_at,omitempty"`
}

// SecretAccessState says whether a task can read a secret now.
type SecretAccessState string

const (
	// SecretAvailable: the secret does not ask; the task may read it.
	SecretAvailable SecretAccessState = "available"
	// SecretAsk: always-ask and no request yet (or the last was revoked).
	SecretAsk SecretAccessState = "ask"
	// SecretPending: a request waits for the human.
	SecretPending SecretAccessState = "pending"
	// SecretApproved: the human allowed this task to read it.
	SecretApproved SecretAccessState = "approved"
	// SecretDenied: the human refused the latest request.
	SecretDenied SecretAccessState = "denied"
)

// SecretAccess is one project secret as a task sees it: no value, its access
// state, and the latest consent request when there is one.
type SecretAccess struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	AlwaysAsk   bool              `json:"always_ask"`
	Personal    bool              `json:"personal,omitempty"` // the task owner's personal secret
	Access      SecretAccessState `json:"access"`
	Request     *SecretRequest    `json:"request,omitempty"`
}

// RegistryLogin is a username and password (or token) for one container
// registry, defined in the global settings and shared with every project or
// only the listed ones, like a connection. The server downloads a
// project's private devcontainer features with it: the login answers that
// registry's own challenge and goes nowhere else. The password is
// write-only: stored sealed, never serialised, never given to an agent, the
// engine or an image.
type RegistryLogin struct {
	ID string `json:"id"`
	// Registry is the registry's host, and port when it has one, in lower
	// case, as a feature reference names it: ghcr.io,
	// registry.example.com:5000.
	Registry string `json:"registry"`
	Username string `json:"username"`
	// Scope and Projects say which projects it reaches; see
	// Connection.Scope.
	Scope    ShareScope `json:"scope"`
	Projects []string   `json:"projects"`
	// Unreadable: see Connection.Unreadable.
	Unreadable bool `json:"unreadable,omitempty"`
	// Locked: see Connection.Locked.
	Locked    bool      `json:"locked,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
