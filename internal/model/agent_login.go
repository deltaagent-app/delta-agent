package model

import "time"

// Sign-ins Delta Agent holds for an agent account. A run is then
// signed in the same way wherever it runs: on the host, in a container or
// as the agent user.
const (
	// LoginOAuthToken is Claude Code's long-lived token from
	// `claude setup-token`, passed as CLAUDE_CODE_OAUTH_TOKEN. Delta Agent
	// takes no new one: one stored before runs until TokenRetiresAt, when it
	// is deleted (docs/notes/claude-sign-in-policy.md).
	LoginOAuthToken = "oauth_token"
	// LoginAPIKey is an API key: Anthropic's for a Claude account, billed by
	// the token, a model provider's for OpenCode (Mistral's, which draws on
	// the API allowance of the organization's Mistral plan, or a Gemini API
	// key, which draws on a Google AI plan's monthly API credits), or
	// OpenCode Go's for Claude Code and Codex.
	LoginAPIKey = "api_key"
)

// Runtimes an account's sign-in is reported for.
const (
	// LoginRuntimeHost is the operator's own account, under herdr or the
	// built-in terminal host.
	LoginRuntimeHost = "host"
	// LoginRuntimeContainer is a Docker or Podman container with the
	// container home.
	LoginRuntimeContainer = "container"
	// LoginRuntimeAgentUser is the separate [agent_user] account.
	LoginRuntimeAgentUser = "agent_user"
)

// Where a runtime's sign-in comes from.
const (
	// LoginSourcePlatform is the sign-in Delta Agent holds for the account.
	LoginSourcePlatform = "platform"
	// LoginSourceFiles is the agent's own credentials, including Claude's
	// Keychain item on a macOS host.
	LoginSourceFiles = "files"
)

// AgentLogin is one agent account and how its runs sign in. The credential
// itself is write-only: it is never returned.
type AgentLogin struct {
	// Kind is the agent: claude, codex, opencode or agy.
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude, and "" for
	// the agents with one account, as for AgentBilling. For OpenCode it is
	// "" for OpenCode's own sign-in, or a model provider's id whose API key
	// Delta Agent can hold: mistral or google for OpenCode's runs, opencode-go
	// for Claude Code's and Codex's.
	Account string `json:"account"`
	// Label names the account for people.
	Label string `json:"label"`
	// UsedBy lists the agents whose runs use the key, when they are not
	// Kind: Claude Code and Codex, for OpenCode Go's models.
	UsedBy []string `json:"used_by,omitempty"`
	// Methods are the sign-ins Delta Agent can hold for this agent. Empty when
	// it can hold none, and each runtime keeps its own sign-in.
	Methods []string `json:"methods"`
	// Method is the held sign-in's method, "" when Delta Agent holds none.
	Method    string     `json:"method,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// TokenRetiresAt is when Delta Agent deletes the token from
	// `claude setup-token` it still holds for a Claude account.
	TokenRetiresAt *time.Time `json:"token_retires_at,omitempty"`
	// TokenRemovedAt is when it deleted that token, while nothing signs the
	// account in where new runs start.
	TokenRemovedAt *time.Time `json:"token_removed_at,omitempty"`
	// NoFolder marks an added Claude account without a config directory: it
	// runs on a held sign-in until it gets a folder.
	NoFolder bool `json:"no_folder,omitempty"`
	// Locked: the secrets key is locked, so runs of this account cannot
	// start until it opens. Unreadable: this instance's key does not open
	// the stored credential; it must be entered again.
	Locked     bool `json:"locked,omitempty"`
	Unreadable bool `json:"unreadable,omitempty"`
	// Runtimes says, per runtime this instance can run agents in, where a
	// run of the account signs in from.
	Runtimes []AgentLoginRuntime `json:"runtimes"`
}

// AgentLoginRuntime is how an account's runs sign in in one runtime.
type AgentLoginRuntime struct {
	// Runtime is LoginRuntimeHost, LoginRuntimeContainer or
	// LoginRuntimeAgentUser.
	Runtime string `json:"runtime"`
	// Active marks the runtime new runs start in now.
	Active bool `json:"active"`
	// Source is LoginSourcePlatform or LoginSourceFiles.
	Source string `json:"source"`
	// SignedIn reports a usable sign-in: the held one opens, or the
	// runtime has local credentials. A sign-in through a variable the operator
	// set themselves is not seen.
	SignedIn bool `json:"signed_in"`
	// Where is the home or config directory the credential files are read
	// in, for LoginSourceFiles. Empty for an added Claude account with no
	// config directory and no held sign-in, whose runs read no local files.
	Where string `json:"where,omitempty"`
	// Shared marks a Claude account with neither a held sign-in nor a folder
	// of its own in a runtime with one home (a container, the agent user):
	// its runs sign in with that home's sign-in, whichever account they chose.
	Shared bool `json:"shared,omitempty"`
	// OwnSignIn is set while Delta Agent holds a token from
	// `claude setup-token`: Claude Code itself is signed in for the account in
	// this runtime too, so its runs no longer need the token.
	OwnSignIn bool `json:"own_sign_in,omitempty"`
	// LoginCommand signs Claude Code in for the account in this runtime, run
	// in a terminal on the machine. Empty for other agents.
	LoginCommand string `json:"login_command,omitempty"`
	// Overridden marks an OpenCode provider whose key Delta Agent holds while
	// OpenCode in this runtime stores a credential of its own for it, in
	// Where: OpenCode uses that one first, so a task that chose the
	// provider's model does not start there until one of them is removed.
	Overridden bool `json:"overridden,omitempty"`
}
