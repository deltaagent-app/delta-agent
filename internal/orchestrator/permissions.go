package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Permission modes.
//
// A task runs its agent in one named mode. Delta Agent maps the mode onto the
// CLI's own permission and sandbox controls at launch; the CLI enforces it.
// The mapping below is the single source of truth: launches use it, GET
// /api/permission-modes shows it, and the tests pin it. A run in its project's
// sandbox takes the row full in every mode (sandbox_cli.go). Verified against
// Claude Code 2.1.339, codex-cli 0.174.0 and OpenCode 2.3.0.
//
//	mode       claude                               codex                                   opencode                                agy (Antigravity CLI)
//	cli        (nothing)                            (nothing)                               (nothing)                              (nothing)
//	read_only  --permission-mode dontAsk,           -s read-only -a never                   edit, shell, network deny              --mode plan, deny writes/shell/web/MCP
//	           deny Edit
//	ask        --permission-mode default            -s read-only -a on-request,             edit, shell, network ask               agentMode "", request-review, writes ask
//	                                                approvals_reviewer="user"
//	edit       --permission-mode acceptEdits        -s workspace-write -a on-request,       edit allow; shell, network ask         accept-edits, request-review
//	                                                approvals_reviewer="user"
//	sandbox    --permission-mode dontAsk, sandbox   -s workspace-write -a never, no network edit allow; shell, network deny        --sandbox --mode auto, proceed-in-sandbox
//	           on (no network), edits in ./ allowed
//	full       --permission-mode bypassPermissions  -s danger-full-access -a never          --auto, everything allow               --dangerously-skip-permissions --mode auto
//
// The CLI's own allow and deny rules still apply on top of a mode: Delta Agent
// adds flags, it never rewrites the user's configuration. Claude and Codex are
// always passed the mode again on resume, because Claude otherwise restores
// the mode a session ended in.
//
// Claude's sandbox (sandbox) and Codex's (every mode but full; cli too, since
// Codex sandboxes by default) are bubblewrap on Linux. With [container] on,
// such a run's container is started so bubblewrap can run inside it
// (cliSandboxed, container.NestedSandboxOptions), and the start checks that
// it can before the agent is typed (ensureContainerSandbox). The modes mean
// the same in a container as on the host.

// permissionRank orders the modes by what an agent may do without a person
// approving it. ask ranks with read_only: everything beyond reading waits for
// a person. cli is absent: what the CLI's own settings allow is unknown.
var permissionRank = map[string]int{
	model.PermissionReadOnly: 0,
	model.PermissionAsk:      0,
	model.PermissionEdit:     1,
	model.PermissionSandbox:  2,
	model.PermissionFull:     3,
}

// permissionWithin reports whether mode m grants no more unattended autonomy
// than own. It decides what an agent may set up: a task, schedule, trigger,
// profile or template it writes runs at most in its own task's mode. The
// CLI's own settings are unknown, so only full covers cli, and cli covers
// every mode except full.
func permissionWithin(m, own string) bool {
	if m == own {
		return true
	}
	switch {
	case m == model.PermissionCLI:
		return own == model.PermissionFull
	case own == model.PermissionCLI:
		return m != model.PermissionFull
	}
	rm, okm := permissionRank[m]
	ro, oko := permissionRank[own]
	return okm && oko && rm <= ro
}

// normalizePermissionMode trims and validates a requested mode. allowEmpty
// accepts "" (inherit) for the layers that have a fallback.
func normalizePermissionMode(m string, allowEmpty bool) (string, error) {
	m = strings.ToLower(strings.TrimSpace(m))
	if m == "" {
		if allowEmpty {
			return "", nil
		}
		return "", fmt.Errorf("%w: permission_mode is required", ErrInvalid)
	}
	if !model.ValidPermissionMode(m) {
		return "", fmt.Errorf("%w: permission_mode must be one of %s, got %q",
			ErrInvalid, strings.Join(model.PermissionModes, ", "), m)
	}
	return m, nil
}

// permissionLaunch is what one mode adds to one agent's launch.
type permissionLaunch struct {
	// Args are appended to the agent's command line.
	Args []string `json:"args,omitempty"`
	// Env is set in the agent's workspace.
	Env map[string]string `json:"env,omitempty"`
	// Container are the options added to the agent's container so the
	// CLI's own sandbox runs inside it. Only the catalogue sets them, and
	// only while agents run in containers; the launch adds them to the
	// container wrapper, not to Args.
	Container []string `json:"container,omitempty"`
	// Note says where this CLI's enforcement differs from the mode's summary.
	Note string `json:"note,omitempty"`
	// NoteMsg is the note as the panel's catalogue words it, without the
	// container sentence, which ContainerNoteMsg words: Note joins both.
	NoteMsg          *i18n.Msg `json:"note_msg,omitempty"`
	ContainerNoteMsg *i18n.Msg `json:"container_note_msg,omitempty"`
}

// noted returns pl with its note set to m.
func (pl permissionLaunch) noted(m i18n.Message) permissionLaunch {
	pl.Note, pl.NoteMsg = m.Say(nil)
	return pl
}

// cliSandboxed reports whether kind runs its commands in its own sandbox
// (bubblewrap on Linux) in mode: Claude Code in sandbox, Codex in every mode
// but full. Codex's cli mode counts, because Codex sandboxes commands unless
// its own configuration says danger-full-access. A custom agent never does.
func cliSandboxed(kind, mode string) bool {
	switch kind {
	case transcript.AgentClaude:
		return mode == model.PermissionSandbox
	case transcript.AgentCodex:
		return mode != model.PermissionFull
	}
	return false
}

// agySettings is an Antigravity CLI --settings JSON value.
func agySettings(s string) []string { return []string{"--settings", s} }

// The Antigravity CLI permission settings. Plan mode and accept-edits are
// agent modes; toolPermission decides whether a tool needs approval. Deny
// rules always apply, so read_only refuses writes, commands, web and MCP
// regardless of what the agent tries. ask needs its write_file rule: with
// request-review alone, CLI 1.6.6 asks before a command but edits and creates
// workspace files without asking.
const (
	agyReadOnlySettings = `{"toolPermission":"always-proceed","permissions":{"deny":["write_file(*)","command(*)","read_url(*)","execute_url(*)","mcp(*)"]}}`
	agyAskSettings      = `{"agentMode":"","toolPermission":"request-review","permissions":{"ask":["write_file(*)"]}}`
	agyEditSettings     = `{"toolPermission":"request-review"}`
	agySandboxSettings  = `{"enableTerminalSandbox":true,"toolPermission":"proceed-in-sandbox","permissions":{"deny":["read_url(*)","execute_url(*)","mcp(*)"]}}`
	agyFullSettings     = `{"agentMode":"auto","enableTerminalSandbox":false,"toolPermission":"always-proceed"}`
)

// msgContainerSandboxNote is added to a sandboxed CLI's note while agents
// run in containers.
var msgContainerSandboxNote = i18n.Define("server.permissions.containerNote",
	"Agents run in containers here: Delta Agent starts this one with the container "+
		"options shown, so the CLI's sandbox can create its namespaces inside it, and fails the start "+
		"when the sandbox cannot run.",
	"Settings and the new-task dialog, under a permission mode: added to an agent CLI's note while agents run in containers.")

var containerSandboxNote = msgContainerSandboxNote.Text(nil)

// What each CLI's enforcement of a permission mode adds to the mode's
// summary. The panel shows the note under the mode for that agent.
var (
	msgNoteClaudeReadOnly = i18n.Define("server.permissions.claude.readOnly",
		"Anything that would ask is refused instead; read-only commands still run, and so do "+
			"commands your own allow rules permit.",
		"How Claude Code enforces the Read only permission mode.")
	msgNoteClaudeEdit = i18n.Define("server.permissions.claude.edit",
		"Also runs simple file commands (mkdir, touch, mv, cp, rm, sed) in the working directory without asking.",
		"How Claude Code enforces the Auto-edit permission mode. The words in parentheses are commands: keep them.")
	msgNoteClaudeSandbox = i18n.Define("server.permissions.claude.sandbox",
		"Commands run in Claude's sandbox (bubblewrap and socat on Linux; Claude exits at start "+
			"without them). Writes outside the workspace and the temporary directory and the network "+
			"are refused, and so are git commits in a task worktree, whose git folder is outside the "+
			"workspace (Claude protects only .git/hooks and .git/config in the workspace itself).",
		"How Claude Code enforces the Sandboxed permission mode. bubblewrap and socat are programs.")
	msgNoteClaudeFull = i18n.Define("server.permissions.claude.full",
		"Claude asks once per account to confirm bypass mode; Delta Agent relays that dialog.",
		"How Claude Code enforces the Full auto permission mode.")
	msgNoteCodexAsk = i18n.Define("server.permissions.codex.ask",
		"Commands that only read run in Codex's read-only sandbox without asking.",
		"How Codex enforces the Ask first permission mode.")
	msgNoteCodexEdit = i18n.Define("server.permissions.codex.edit",
		"Codex has no ask-before-every-command level: commands that stay inside its "+
			"workspace sandbox (no network) run without asking; it asks before anything else.",
		"How Codex enforces the Auto-edit permission mode.")
	msgNoteCodexSandbox = i18n.Define("server.permissions.codex.sandbox",
		"Writes outside the workspace and the temporary directory, the network, and git "+
			"commits (.git is read-only in the sandbox) fail and are reported to the agent.",
		"How Codex enforces the Sandboxed permission mode.")
	msgNoteOpenCodeReadOnly = i18n.Define("server.permissions.opencode.readOnly",
		"OpenCode has no command sandbox, so its shell tool is denied.",
		"How OpenCode enforces the Read only permission mode.")
	msgNoteOpenCodeSandbox = i18n.Define("server.permissions.opencode.sandbox",
		"OpenCode has no command sandbox, so its shell tool is denied: it edits the "+
			"workspace but runs no commands. Pick Full auto to let it run commands unattended.",
		"How OpenCode enforces the Sandboxed permission mode. Full auto is another mode’s label.")
	msgNoteAgyReadOnly = i18n.Define("server.permissions.agy.readOnly",
		"Plan mode is an instruction to the agent, so Delta Agent also denies file writes, shell commands, web access and MCP tools.",
		"How Antigravity CLI enforces the Read only permission mode.")
	msgNoteAgyAsk = i18n.Define("server.permissions.agy.ask",
		"Antigravity asks before commands but not before edits in the workspace, so Delta Agent adds a rule that every file write asks. "+
			"It goes before your own allow rules for file writes.",
		"How Antigravity CLI enforces the Ask first permission mode.")
	msgNoteAgySandbox = i18n.Define("server.permissions.agy.sandbox",
		"Workspace edits are approved automatically and commands run in Antigravity's terminal sandbox without network. "+
			"Actions that need the unsandboxed host ask instead of being refused, and if the terminal sandbox is unavailable, commands ask too.",
		"How Antigravity CLI enforces the Sandboxed permission mode.")
)

// claudeSandboxSettings turns on Claude Code's Bash sandbox for the sandbox
// mode: commands run confined to the working directory (and the temporary
// directory) with no network, without a prompt; a command that needs more is
// refused rather than retried outside the sandbox. failIfUnavailable makes
// Claude exit at startup when the sandbox cannot run (Linux needs bubblewrap
// and socat) instead of quietly running commands unconfined. The allow rule
// lets the file tools edit inside the working directory, which dontAsk would
// otherwise refuse.
const claudeSandboxSettings = `{"permissions":{"allow":["Edit(./**)"]},"sandbox":{"enabled":true,"failIfUnavailable":true,"autoAllowBashIfSandboxed":true,"allowUnsandboxedCommands":false}}`

// claudeReadOnlySettings denies the file-editing tools outright, so an allow
// rule in the user's own settings cannot let an edit through.
const claudeReadOnlySettings = `{"permissions":{"deny":["Edit"]}}`

// opencodeRule is one entry of OpenCode's permission config, kept in order:
// OpenCode applies the last matching rule, so a pattern map's order matters.
type opencodeRule struct {
	action string
	value  string      // "allow", "ask" or "deny"; empty when pats is set
	pats   [][2]string // ordered pattern → value pairs
}

// opencodeNeverAskRead keeps OpenCode's own care around .env files without
// its prompt: never-asking modes deny them instead of asking.
var opencodeNeverAskRead = opencodeRule{action: "read", pats: [][2]string{
	{"*", "allow"}, {"*.env", "deny"}, {"*.env.*", "deny"}, {"*.env.example", "allow"},
}}

// opencodePermissions is each mode's OpenCode permission config. OpenCode
// names the shell tool bash in its config (shell internally) and has no
// command sandbox, so the modes that never ask deny it.
var opencodePermissions = map[string][]opencodeRule{
	model.PermissionReadOnly: {
		opencodeNeverAskRead,
		{action: "edit", value: "deny"},
		{action: "bash", value: "deny"},
		{action: "webfetch", value: "deny"},
		{action: "websearch", value: "deny"},
		{action: "external_directory", value: "deny"},
		{action: "question", value: "deny"},
		{action: "doom_loop", value: "deny"},
	},
	model.PermissionAsk: {
		{action: "edit", value: "ask"},
		{action: "bash", value: "ask"},
		{action: "webfetch", value: "ask"},
		{action: "websearch", value: "ask"},
		{action: "external_directory", value: "ask"},
	},
	model.PermissionEdit: {
		{action: "edit", value: "allow"},
		{action: "bash", value: "ask"},
		{action: "webfetch", value: "ask"},
		{action: "websearch", value: "ask"},
		{action: "external_directory", value: "ask"},
	},
	model.PermissionSandbox: {
		opencodeNeverAskRead,
		{action: "edit", value: "allow"},
		{action: "bash", value: "deny"},
		{action: "webfetch", value: "deny"},
		{action: "websearch", value: "deny"},
		{action: "external_directory", value: "deny"},
		{action: "question", value: "deny"},
		{action: "doom_loop", value: "deny"},
	},
	model.PermissionFull: {
		{action: "edit", value: "allow"},
		{action: "bash", value: "allow"},
		{action: "webfetch", value: "allow"},
		{action: "websearch", value: "allow"},
		{action: "external_directory", value: "allow"},
		{action: "doom_loop", value: "allow"},
	},
}

// opencodePermissionConfig renders the OPENCODE_CONFIG_CONTENT document for
// a mode, keys in rule order. OpenCode merges it over the user's global and
// project config (and the per-project MCP file in OPENCODE_CONFIG).
func opencodePermissionConfig(mode string) string {
	rules, ok := opencodePermissions[mode]
	if !ok {
		return ""
	}
	var b strings.Builder
	b.WriteString(`{"$schema":"https://opencode.ai/config.json","permission":{`)
	for i, r := range rules {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(jsonString(r.action))
		b.WriteByte(':')
		if len(r.pats) == 0 {
			b.WriteString(jsonString(r.value))
			continue
		}
		b.WriteByte('{')
		for j, p := range r.pats {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(jsonString(p[0]))
			b.WriteByte(':')
			b.WriteString(jsonString(p[1]))
		}
		b.WriteByte('}')
	}
	b.WriteString(`}}`)
	return b.String()
}

func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// envOpenCodeConfigContent is OpenCode's inline config variable. It is merged
// after the file OPENCODE_CONFIG names, so the mode wins over a connection's
// tool rules only for the tools it names.
const envOpenCodeConfigContent = "OPENCODE_CONFIG_CONTENT"

// opencodeAutoFlag makes the OpenCode TUI approve every permission request
// that is not explicitly denied.
const opencodeAutoFlag = "--auto"

// opencodeStandaloneFlag runs a private OpenCode server under the TUI. Only a
// server started by the TUI sees the workspace environment, so a mode's
// OPENCODE_CONFIG_CONTENT needs it.
const opencodeStandaloneFlag = "--standalone"

// agyModeFlag and agyAutoMode start an Antigravity CLI run in auto mode:
// every run but one in Ask first, whose promise auto mode breaks (it approves
// edits and commands it considers safe).
const (
	agyModeFlag = "--mode"
	agyAutoMode = "auto"
)

// permissionLaunchFor returns what mode adds to a launch of kind. cli and
// custom agents add nothing.
func permissionLaunchFor(kind, mode string) permissionLaunch {
	if mode == "" || mode == model.PermissionCLI {
		return permissionLaunch{}
	}
	switch kind {
	case transcript.AgentClaude:
		return claudePermissionLaunch(mode)
	case transcript.AgentCodex:
		return codexPermissionLaunch(mode)
	case transcript.AgentOpenCode:
		return opencodePermissionLaunch(mode)
	case transcript.AgentAgy:
		return agyPermissionLaunch(mode)
	}
	return permissionLaunch{}
}

func claudePermissionLaunch(mode string) permissionLaunch {
	switch mode {
	case model.PermissionReadOnly:
		return permissionLaunch{
			Args: []string{"--permission-mode", "dontAsk", "--settings", claudeReadOnlySettings},
		}.noted(msgNoteClaudeReadOnly)
	case model.PermissionAsk:
		// "default" is the value every release accepts; 2.1.200 and later
		// also call it manual.
		return permissionLaunch{Args: []string{"--permission-mode", "default"}}
	case model.PermissionEdit:
		return permissionLaunch{
			Args: []string{"--permission-mode", "acceptEdits"},
		}.noted(msgNoteClaudeEdit)
	case model.PermissionSandbox:
		return permissionLaunch{
			Args: []string{"--permission-mode", "dontAsk", "--settings", claudeSandboxSettings},
		}.noted(msgNoteClaudeSandbox)
	case model.PermissionFull:
		return permissionLaunch{
			Args: []string{"--permission-mode", "bypassPermissions"},
		}.noted(msgNoteClaudeFull)
	}
	return permissionLaunch{}
}

// codexAskPerson has the person answer what Codex asks. With approvals_reviewer
// set to auto_review, in the user's configuration or the repository's own
// .codex/config.toml, an automatic reviewer decides and nobody is asked. The
// modes that promise to ask override it; those with -a never have no requests.
const codexAskPerson = `approvals_reviewer="` + codexReviewer + `"`

func codexPermissionLaunch(mode string) permissionLaunch {
	switch mode {
	case model.PermissionReadOnly:
		return permissionLaunch{Args: []string{"-s", "read-only", "-a", "never"}}
	case model.PermissionAsk:
		return permissionLaunch{
			Args: []string{"-s", "read-only", "-a", "on-request", "-c", codexAskPerson},
		}.noted(msgNoteCodexAsk)
	case model.PermissionEdit:
		return permissionLaunch{
			Args: []string{"-s", "workspace-write", "-a", "on-request", "-c", codexAskPerson},
		}.noted(msgNoteCodexEdit)
	case model.PermissionSandbox:
		return permissionLaunch{
			Args: []string{"-s", "workspace-write", "-a", "never", "-c", "sandbox_workspace_write.network_access=false"},
		}.noted(msgNoteCodexSandbox)
	case model.PermissionFull:
		return permissionLaunch{Args: []string{"-s", "danger-full-access", "-a", "never"}}
	}
	return permissionLaunch{}
}

func agyPermissionLaunch(mode string) permissionLaunch {
	switch mode {
	case model.PermissionReadOnly:
		return permissionLaunch{
			Args: append([]string{"--mode", "plan"}, agySettings(agyReadOnlySettings)...),
		}.noted(msgNoteAgyReadOnly)
	case model.PermissionAsk:
		return permissionLaunch{Args: agySettings(agyAskSettings)}.noted(msgNoteAgyAsk)
	case model.PermissionEdit:
		return permissionLaunch{Args: append([]string{"--mode", "accept-edits"}, agySettings(agyEditSettings)...)}
	case model.PermissionSandbox:
		return permissionLaunch{
			Args: append([]string{"--sandbox", agyModeFlag, agyAutoMode}, agySettings(agySandboxSettings)...),
		}.noted(msgNoteAgySandbox)
	case model.PermissionFull:
		return permissionLaunch{
			Args: append([]string{"--dangerously-skip-permissions", agyModeFlag, agyAutoMode}, agySettings(agyFullSettings)...),
		}
	}
	return permissionLaunch{}
}

func opencodePermissionLaunch(mode string) permissionLaunch {
	cfg := opencodePermissionConfig(mode)
	if cfg == "" {
		return permissionLaunch{}
	}
	out := permissionLaunch{
		Args: []string{opencodeStandaloneFlag},
		Env:  map[string]string{envOpenCodeConfigContent: cfg},
	}
	switch mode {
	case model.PermissionReadOnly:
		out = out.noted(msgNoteOpenCodeReadOnly)
	case model.PermissionSandbox:
		out = out.noted(msgNoteOpenCodeSandbox)
	case model.PermissionFull:
		out.Args = append(out.Args, opencodeAutoFlag)
	}
	return out
}

// PermissionModeInfo is one mode in the catalogue GET /api/permission-modes
// returns: what it means, and exactly what Delta Agent adds per agent.
type PermissionModeInfo struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Summary string `json:"summary"`
	// NeverAsks is true when the mode never stops for an approval dialog,
	// which is what a task nobody watches needs.
	NeverAsks bool                        `json:"never_asks"`
	Agents    map[string]permissionLaunch `json:"agents"`
}

// PermissionModes is the catalogue response.
type PermissionModes struct {
	Modes []PermissionModeInfo `json:"modes"`
	// CLIDefaults says, per agent kind, what the cli mode currently means
	// according to that CLI's own configuration, when it can be read.
	CLIDefaults map[string]string `json:"cli_defaults,omitempty"`
	// Sandbox holds the modes of a project that runs its tasks in the sandbox.
	// There every mode starts an agent CLI the same way, so they name no flags.
	Sandbox []PermissionModeInfo `json:"sandbox"`
	// Container names the engine (docker or podman) agents run in when
	// [container] is on; empty when they run on the host.
	Container string `json:"container,omitempty"`
}

// permissionLabels holds each mode's label and summary. The web panel shows
// its own copy of both (permissionModeField.fallback.* and
// permissionModeField.summary.* in web/src/i18n/messages/en.json) so they
// translate: keep the two in step.
var permissionLabels = map[string][2]string{
	model.PermissionCLI: {"Agent's own settings",
		"Delta Agent adds no permission flags: the agent CLI's own configuration decides."},
	model.PermissionReadOnly: {"Read only",
		"Reads and runs read-only commands; never edits and never stops to ask."},
	model.PermissionAsk: {"Ask first",
		"Asks before editing files or running commands."},
	model.PermissionEdit: {"Auto-edit",
		"Edits files in the workspace without asking; asks before running commands."},
	model.PermissionSandbox: {"Sandboxed",
		"Edits the workspace and runs commands in a sandbox with no network, without asking; anything else is refused, never asked."},
	model.PermissionFull: {"Full auto",
		"Never asks and runs everything, without a sandbox."},
}

// permissionLabel is a mode's display name, for timeline and status text.
func permissionLabel(mode string) string {
	if l, ok := permissionLabels[mode]; ok {
		return l[0]
	}
	return mode
}

// sandboxLabels are the label and summary of each mode of a project that runs
// its tasks in the sandbox (sandboxModes), as permissionLabels holds them for
// any other; the panel's copy is permissionModeField.sandbox.*.
var sandboxLabels = map[string][2]string{
	model.PermissionReadOnly: {"Read only",
		"Looks around and runs commands, but changes nothing in the workspace and reaches only its model."},
	model.PermissionAsk: {"Ask first",
		"Works freely inside the sandbox; asks you about a new host, a push or a secret that asks."},
	model.PermissionSandbox: {"Unattended",
		"Works freely inside the sandbox and never asks; anything outside it is refused."},
	model.PermissionFull: {"Full auto",
		"Works freely inside the sandbox with the public internet, but without your home folder, this machine's services or the local network."},
}

// modeLabel is permissionLabel for a task of a project that runs its tasks in
// the sandbox or of one that does not. In the sandbox Auto-edit and the agent's
// own settings are Ask first (sandboxMode).
func modeLabel(sandboxed bool, mode string) string {
	if !sandboxed {
		return permissionLabel(mode)
	}
	column, err := sandboxMode(mode)
	if err != nil {
		return mode
	}
	return sandboxLabels[column][0]
}

// label is the display name of mode where the agent works.
func (p ownPermission) label(mode string) string { return modeLabel(p.sandboxed, mode) }

// permissionNeverAsks reports whether mode never stops for an approval.
func permissionNeverAsks(mode string) bool {
	switch mode {
	case model.PermissionReadOnly, model.PermissionSandbox, model.PermissionFull:
		return true
	}
	return false
}

// PermissionModes returns the catalogue with each built-in agent's mapping
// and what the cli mode currently means for each.
func (o *Orchestrator) PermissionModes(ctx context.Context) *PermissionModes {
	out := &PermissionModes{Modes: make([]PermissionModeInfo, 0, len(model.PermissionModes))}
	kinds := []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy}
	var sandboxOpts []string
	if o.containerEnabled() {
		rt := o.containerRuntimeGuess()
		out.Container = rt.Name
		sandboxOpts = container.NestedSandboxOptions(rt, o.containerSandboxProfilePath())
	}
	for _, mode := range model.PermissionModes {
		info := PermissionModeInfo{
			ID: mode, Label: permissionLabels[mode][0], Summary: permissionLabels[mode][1],
			NeverAsks: permissionNeverAsks(mode),
			Agents:    make(map[string]permissionLaunch, len(kinds)),
		}
		for _, kind := range kinds {
			pl := permissionLaunchFor(kind, mode)
			if sandboxOpts != nil && cliSandboxed(kind, mode) {
				pl.Container = append([]string(nil), sandboxOpts...)
				pl.Note = strings.TrimSpace(pl.Note + " " + containerSandboxNote)
				pl.ContainerNoteMsg = msgContainerSandboxNote.Msg(nil)
			}
			info.Agents[kind] = pl
		}
		out.Modes = append(out.Modes, info)
	}
	for _, mode := range sandboxModes {
		out.Sandbox = append(out.Sandbox, PermissionModeInfo{
			ID: mode, Label: sandboxLabels[mode][0], Summary: sandboxLabels[mode][1],
			NeverAsks: mode != model.PermissionAsk, Agents: map[string]permissionLaunch{},
		})
	}
	defaults := map[string]string{}
	if acct, err := o.claudeAccount(ctx, ""); err == nil {
		if d := claudeDefaultPermission(acct.ConfigDir); d != "" {
			defaults[transcript.AgentClaude] = d
		}
	}
	if d := codexDefaultPermission(codexHome()); d != "" {
		defaults[transcript.AgentCodex] = d
	}
	if home, err := o.opencodeHome(); err == nil {
		if d := agyDefaultPermission(home); d != "" {
			defaults[transcript.AgentAgy] = d
		}
	}
	if len(defaults) > 0 {
		out.CLIDefaults = defaults
	}
	return out
}

// claudeDefaultPermission reads permissions.defaultMode from the account's
// settings.json: the mode a Claude task in cli mode starts in. Project
// settings may still change it per folder.
func claudeDefaultPermission(dir string) string {
	if dir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		Permissions struct {
			DefaultMode string `json:"defaultMode"`
		} `json:"permissions"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	mode := strings.TrimSpace(s.Permissions.DefaultMode)
	if mode == "" {
		return "default"
	}
	return mode
}

// codexDefaultPermission reads sandbox_mode and approval_policy from codex's
// config.toml.
func codexDefaultPermission(home string) string {
	if home == "" {
		return ""
	}
	var cfg struct {
		SandboxMode    string `toml:"sandbox_mode"`
		ApprovalPolicy string `toml:"approval_policy"`
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &cfg); err != nil {
		return ""
	}
	var parts []string
	if v := strings.TrimSpace(cfg.SandboxMode); v != "" {
		parts = append(parts, "sandbox "+v)
	}
	if v := strings.TrimSpace(cfg.ApprovalPolicy); v != "" {
		parts = append(parts, "approval "+v)
	}
	if len(parts) == 0 {
		return "Codex defaults"
	}
	return strings.Join(parts, ", ")
}

// agyDefaultPermission reads agentMode and toolPermission from Antigravity
// CLI's settings.json: what a task in cli mode starts with.
func agyDefaultPermission(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		AgentMode      string `json:"agentMode"`
		ToolPermission string `json:"toolPermission"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	var parts []string
	if v := strings.TrimSpace(s.AgentMode); v != "" {
		parts = append(parts, "mode "+v)
	}
	if v := strings.TrimSpace(s.ToolPermission); v != "" {
		parts = append(parts, "tools "+v)
	}
	if len(parts) == 0 {
		return "Antigravity CLI defaults"
	}
	return strings.Join(parts, ", ")
}

// firstPermission returns the first non-empty mode, or "".
func firstPermission(modes ...string) string {
	for _, m := range modes {
		if m = strings.TrimSpace(m); m != "" {
			return m
		}
	}
	return ""
}

// projectPermissionDefault is the project's default for a task: the
// unattended one for a schedule or trigger task, else the interactive one.
// Without a project, interactive tasks run with the CLI's own settings and
// unattended ones sandboxed.
func projectPermissionDefault(project *model.Project, unattended bool) string {
	if project != nil {
		if unattended && project.UnattendedPermissionMode != "" {
			return project.UnattendedPermissionMode
		}
		if !unattended && project.PermissionMode != "" {
			return project.PermissionMode
		}
	}
	if unattended {
		return model.PermissionSandbox
	}
	return model.PermissionCLI
}

// agentOwnPermission is the mode of the task an agent caller runs in, or for
// an agent of Agent mode the project's default. ok is false for the human. An
// agent whose task is unknown counts as ask, which lets it set up only modes
// that need a person for anything beyond reading.
func (o *Orchestrator) agentOwnPermission(ctx context.Context, c Caller) (own ownPermission, ok bool, err error) {
	if !c.Agent {
		return ownPermission{}, false, nil
	}
	if c.thread {
		return ownPermission{firstPermission(c.permission, model.PermissionAsk), c.sandboxed}, true, nil
	}
	own.mode = model.PermissionAsk
	if c.TaskID == "" {
		return own, true, nil
	}
	task, err := o.st.GetTask(ctx, c.TaskID)
	if err != nil {
		return ownPermission{}, true, err
	}
	if task == nil {
		return own, true, nil
	}
	if own.sandboxed, err = o.projectSandboxed(ctx, task.ProjectID); err != nil {
		return ownPermission{}, true, err
	}
	own.mode = firstPermission(task.PermissionMode, model.PermissionAsk)
	return own, true, nil
}

// ownPermission is an agent's own mode, and whether the project it works in
// runs its tasks in the sandbox, which orders the modes differently.
type ownPermission struct {
	mode      string
	sandboxed bool
}

// covers reports whether the agent may set up work in mode m.
func (p ownPermission) covers(m string) bool { return modeWithin(p.sandboxed, m, p.mode) }

// limitAgentPermission applies an agent caller's ceiling to a resolved mode.
// The human passes unchanged. An explicit request beyond the agent's own
// mode is refused as a human gate; an inherited one is lowered to the
// agent's own mode.
func (o *Orchestrator) limitAgentPermission(ctx context.Context, c Caller, mode string, explicit bool) (string, error) {
	own, ok, err := o.agentOwnPermission(ctx, c)
	if err != nil || !ok || mode == "" || own.covers(mode) {
		return mode, err
	}
	if explicit {
		return "", humanGate("an agent can give a task at most its own task's permission mode (%s); %s is the human's decision",
			own.label(own.mode), own.label(mode))
	}
	return own.mode, nil
}

// authorizePermissionEdit refuses an agent's change to a schedule, trigger,
// profile or template that runs with more autonomy than the agent's own
// task: rewriting what a more permissive run does is the human's decision.
func (o *Orchestrator) authorizePermissionEdit(ctx context.Context, c Caller, what, stored string) error {
	own, ok, err := o.agentOwnPermission(ctx, c)
	if err != nil || !ok || stored == "" || own.covers(stored) {
		return err
	}
	return humanGate("this %s runs in %s, more than this task's own permission mode (%s); only the human can change it",
		what, own.label(stored), own.label(own.mode))
}

// authorizeAgentMessage refuses an agent's message to a live task whose run
// has more autonomy than the agent's own task. The message becomes that
// agent's next instruction, carried out with permissions the sender does not
// have: a Sandboxed agent could have a Full auto one do what its sandbox
// forbids. The run's mode decides, since that is what its agent
// launched with; a run recorded without one has the CLI's own settings. A
// task with no live agent passes here and is refused by sendMessage.
func (o *Orchestrator) authorizeAgentMessage(ctx context.Context, c Caller, taskID string) error {
	own, ok, err := o.agentOwnPermission(ctx, c)
	if err != nil || !ok {
		return err
	}
	o.mu.Lock()
	ar, live := o.active[taskID]
	var mode string
	var task model.Task
	var recipe bool
	var run model.Run
	if live {
		run = ar.run
		mode, task, recipe = ar.run.PermissionMode, ar.task, ar.run.Sandbox != nil
	}
	o.mu.Unlock()
	if !live {
		return nil
	}
	if mode == "" {
		mode = model.PermissionCLI
	}
	if err := o.authorizeSandboxReach(ctx, c, task, &run); err != nil {
		return err
	}
	// A run from before its project got the sandbox has none to hold it.
	own.sandboxed = own.sandboxed && recipe
	if own.covers(mode) {
		return nil
	}
	if c.thread {
		return beyondProjectDefault(task, mode, own)
	}
	return humanGate("task %s runs in %s, more than this task's own permission mode (%s); an agent cannot instruct it, so ask the human to send the message",
		taskID, own.label(mode), own.label(own.mode))
}

// beyondProjectDefault refuses an agent of Agent mode a task that runs with
// more autonomy than its project gives a task by default.
func beyondProjectDefault(task model.Task, mode string, own ownPermission) error {
	return humanGate("the task %q runs in %s, more than this project's default (%s); an agent cannot instruct or retry it, so the person has to do that on the task's page",
		truncate(task.Title, 120), own.label(mode), own.label(own.mode))
}

// resolveTaskPermission decides a new task's mode. An explicit request wins;
// otherwise the template's, the profile's, the parent task's and the creating
// agent's own mode, then the project default for the kind of task. A custom
// agent has no mapping and runs with its own settings, except in a project with
// the sandbox, which holds it to any mode. An agent
// caller is held to its own task's mode, and one of Agent mode does not get a
// template's.
func (o *Orchestrator) resolveTaskPermission(ctx context.Context, in CreateTaskInput, kind string,
	tpl *model.Template, profile *model.AgentProfile, parent *model.Task, project *model.Project) (string, error) {
	var requested string
	if in.PermissionMode != nil {
		m, err := normalizePermissionMode(*in.PermissionMode, true)
		if err != nil {
			return "", err
		}
		requested = m
	}
	if _, custom := o.conf().CustomAgent(kind); custom && (project == nil || !project.Sandbox) {
		if o.modeNeedsSandbox(kind, requested) {
			return "", customModeError(kind, requested)
		}
		return model.PermissionCLI, nil
	}
	var layers []string
	// An agent of Agent mode picks a template for its text: the mode stays the
	// project's, whatever the template has.
	if tpl != nil && !in.caller.thread {
		layers = append(layers, tpl.PermissionMode)
	}
	if profile != nil {
		layers = append(layers, profile.PermissionMode)
	}
	if parent != nil {
		layers = append(layers, parent.PermissionMode)
	}
	if own, ok, err := o.agentOwnPermission(ctx, in.caller); err != nil {
		return "", err
	} else if ok {
		layers = append(layers, own.mode)
	}
	unattended := strings.TrimSpace(in.ScheduleID) != "" || strings.TrimSpace(in.TriggerID) != ""
	mode := firstPermission(append([]string{requested}, layers...)...)
	if mode == "" {
		mode = projectPermissionDefault(project, unattended)
	}
	return o.limitAgentPermission(ctx, in.caller, mode, requested != "")
}

// permissionModeOf is the mode a task launches with. Rows written without one
// ran with the CLI's own settings.
func permissionModeOf(task model.Task) string {
	if task.PermissionMode == "" {
		return model.PermissionCLI
	}
	return task.PermissionMode
}

// runPermissionLaunch is what the run's mode adds to its launch, or the one
// start every mode has in the sandbox (uncheckedLaunch). OpenCode's
// --standalone and Antigravity CLI's --mode auto are added by launchArgs, so
// they are not repeated. A custom agent takes no permission flags.
func (o *Orchestrator) runPermissionLaunch(run model.Run) permissionLaunch {
	if _, custom := o.conf().CustomAgent(run.AgentKind); custom {
		return permissionLaunch{}
	}
	pl, ok := uncheckedLaunch(run)
	if !ok {
		pl = permissionLaunchFor(run.AgentKind, run.PermissionMode)
	}
	switch run.AgentKind {
	case transcript.AgentOpenCode:
		args := make([]string, 0, len(pl.Args))
		for _, a := range pl.Args {
			if a != opencodeStandaloneFlag {
				args = append(args, a)
			}
		}
		pl.Args = args
	case transcript.AgentAgy:
		args := make([]string, 0, len(pl.Args))
		for i := 0; i < len(pl.Args); i++ {
			if pl.Args[i] == agyModeFlag && i+1 < len(pl.Args) && pl.Args[i+1] == agyAutoMode {
				i++
				continue
			}
			args = append(args, pl.Args[i])
		}
		pl.Args = args
	}
	return pl
}

// libraryPermission is the permission mode a template or profile stores after
// a write by c. stored is the row's current mode ("" inherits; "" on create).
// An agent cannot change a row that already runs with more than its own mode,
// nor set one above it. Without the project's sandbox a custom agent kind keeps
// only the CLI's own settings: an explicit other mode is refused, an inherited
// one dropped.
func (o *Orchestrator) libraryPermission(ctx context.Context, c Caller, what, projectID, kind, stored string, in *string, creating bool) (string, error) {
	if !creating {
		if err := o.authorizePermissionEdit(ctx, c, what, stored); err != nil {
			return "", err
		}
	}
	mode := stored
	if in != nil {
		m, err := normalizePermissionMode(*in, true)
		if err != nil {
			return "", err
		}
		if m != "" {
			if _, err := o.limitAgentPermission(ctx, c, m, true); err != nil {
				return "", err
			}
		}
		mode = m
	}
	if err := o.checkPermissionForKind(ctx, projectID, kind, mode); errors.Is(err, ErrInvalid) && in == nil {
		mode = ""
	} else if err != nil {
		return "", err
	}
	return mode, nil
}

// automationPermission is the permission mode a schedule or trigger stores
// after a write by c; stored is its current mode ("" on create). The mode is
// stored resolved, so the automation shows what its unattended tasks may do.
// On create, and on an update that sends "", it comes from the template, then
// the profile, then the project's unattended default. An absent field on
// update keeps the stored mode. A custom agent kind only has the CLI's own
// settings in a project without the sandbox. An agent cannot change an automation that runs with more than
// its own task's mode, nor give one more.
func (o *Orchestrator) automationPermission(ctx context.Context, c Caller, what, kind, stored string, in *string,
	creating bool, tpl *model.Template, profile *model.AgentProfile, project *model.Project) (string, error) {
	if err := o.authorizeSandboxAutomation(ctx, c, what, project); err != nil {
		return "", err
	}
	if !creating {
		if err := o.authorizePermissionEdit(ctx, c, what, stored); err != nil {
			return "", err
		}
	}
	requested, resolve := "", creating
	if in != nil {
		m, err := normalizePermissionMode(*in, true)
		if err != nil {
			return "", err
		}
		requested, resolve = m, m == ""
	}
	mode := stored
	switch {
	case requested != "":
		mode = requested
	case resolve:
		var layers []string
		if tpl != nil {
			layers = append(layers, tpl.PermissionMode)
		}
		if profile != nil {
			layers = append(layers, profile.PermissionMode)
		}
		if mode = firstPermission(layers...); mode == "" {
			mode = projectPermissionDefault(project, true)
		}
	}
	if _, custom := o.conf().CustomAgent(strings.TrimSpace(kind)); custom && (project == nil || !project.Sandbox) {
		if o.modeNeedsSandbox(kind, requested) {
			return "", customModeError(kind, requested)
		}
		mode = model.PermissionCLI
	}
	if mode == "" {
		mode = model.PermissionCLI
	}
	return o.limitAgentPermission(ctx, c, mode, requested != "")
}
