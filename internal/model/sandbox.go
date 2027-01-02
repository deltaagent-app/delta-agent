package model

import "time"

// SandboxRecipeVersion is the recipe's format. An engine refuses a recipe of
// a version it does not know: it could not carry out what it does not read.
const SandboxRecipeVersion = 1

// SandboxRecipe is what one run may reach: what it sees of the disk, which
// hosts it connects to, which credentials it holds, what Delta Agent's API
// takes from it, and how much of the machine it gets. It is made once, before
// the start, from the permission mode, the project and the task, and stored
// with the run. It names no engine: whatever runs the agent apart (a
// container now) carries it out or refuses the start.
//
// It is shown in the panel and sent to runners, so it holds names only, never
// the value of a secret, a token or a path.
type SandboxRecipe struct {
	Version int `json:"version"`
	// Mode is the column of the table of modes the recipe follows: read_only,
	// ask, sandbox or full. TaskMode is the task's own mode where that is
	// another one (cli and edit follow ask).
	Mode     PermissionMode `json:"mode"`
	TaskMode PermissionMode `json:"task_mode,omitempty"`

	Mounts []SandboxMount `json:"mounts"`
	Hosts  SandboxHosts   `json:"hosts"`

	Commits SandboxRule `json:"commits"`
	Push    SandboxRule `json:"push"`
	// API is what the run's token may do on Delta Agent's API.
	API SandboxRule `json:"api"`
	// AskSecrets are the secrets set to "always ask"; Tools the tools of the
	// project's connections.
	AskSecrets SandboxRule `json:"ask_secrets"`
	Tools      SandboxRule `json:"tools"`
	// WebSearch is the web search the agent runs at its provider, past the
	// list of hosts. Only a setting of the agent's own program can switch it
	// off. Absent for an agent without one, and on older runs.
	WebSearch *SandboxRule `json:"web_search,omitempty"`

	// Credentials names what the run holds.
	Credentials []SandboxCredential `json:"credentials"`
	Limits      SandboxLimits       `json:"limits"`

	// Network is SandboxDirect when the run has a network of its own, past
	// the gateway: Hosts then holds nothing back. Empty is through the
	// gateway. From says where the hosts and limits come from.
	Network string       `json:"network,omitempty"`
	From    *SandboxFrom `json:"from,omitempty"`
}

// SandboxRule is one rule of the recipe: what the mode asks for (Want) and
// what holds for this run (Now). They differ while the part that enforces the
// rule is not built, and the panel then says so.
type SandboxRule struct {
	Want string `json:"want"`
	Now  string `json:"now"`
}

// Enforced reports whether the rule holds as the mode asks for it.
func (r SandboxRule) Enforced() bool { return r.Want == r.Now }

// The words of a SandboxRule.
const (
	// SandboxNone: nothing of it. SandboxRefuse: refused without asking.
	SandboxNone   = "none"
	SandboxRefuse = "refuse"
	// SandboxAsk: a person answers each time. SandboxAllowedAsk: what the
	// project allows, and a person answers for the rest; SandboxAllowed: what
	// the project allows, and the rest is refused; SandboxAllButAsk: all but
	// what is set to ask.
	SandboxAsk        = "ask"
	SandboxAllowedAsk = "allowed_ask"
	SandboxAllowed    = "allowed"
	SandboxAllButAsk  = "all_but_ask"
	// SandboxReading: what only reads.
	SandboxReading = "read"
	// SandboxTask: what the agent of a task may do, its human gates included.
	SandboxTask = "task"
	// SandboxOwnBranch: the task's own branch only; SandboxAnyBranch: any.
	SandboxOwnBranch = "own_branch"
	SandboxAnyBranch = "any_branch"
	// SandboxPublic: every host on the internet; SandboxAnyHost: those and
	// the private network's.
	SandboxPublic  = "public"
	SandboxAnyHost = "any"
	// SandboxProvider: it runs at the agent's provider, out of the sandbox's
	// sight.
	SandboxProvider = "provider"
	// SandboxAgent: nothing outside the agent's own program holds it.
	SandboxAgent = "agent"
)

// SandboxMount is one part of the disk the run sees.
type SandboxMount struct {
	// Part says which; the engine knows where it is.
	Part   string `json:"part"`
	Access string `json:"access"`
	// Shared says whose it is besides this task's: SandboxSharedRepository
	// (the repository's other tasks), SandboxSharedAgent (the tasks of the
	// same agent) or SandboxSharedTasks (all tasks, only in the recipe of a run
	// from before agents had homes of their own), empty for the task's own.
	Shared string `json:"shared,omitempty"`
}

// The parts of the disk, their access and who shares them.
const (
	// SandboxWorkspace is the task's working directory, SandboxGit the git
	// folder it belongs to (without what git runs on the host, which is
	// always read-only), SandboxArtifacts the folder for artifacts in the
	// workspace, SandboxHome the agent's home and SandboxTemp the folder for
	// temporary files. SandboxSignInFolder holds the agent's sign-in and
	// nothing else; SandboxPersonal is a copy of the instructions and skills
	// of the person Delta Agent runs as. Both go only with a home of the
	// task's own.
	SandboxWorkspace = "workspace"
	SandboxGit       = "git"
	SandboxArtifacts = "artifacts"
	SandboxHome      = "home"
	SandboxTemp      = "temp"

	SandboxSignInFolder = "sign_in"
	SandboxPersonal     = "personal"

	SandboxRead  = "read"
	SandboxWrite = "write"

	SandboxSharedRepository = "repository"
	SandboxSharedAgent      = "agent"
	SandboxSharedTasks      = "tasks"
)

// SandboxHosts is where the run connects to.
type SandboxHosts struct {
	// Model are the hosts of the agent's model and sign-in, List the further
	// ones it may reach, written as [container] allow takes them.
	Model []string `json:"model"`
	List  []string `json:"list"`
	// OwnModel are those of Model that the server's configuration names
	// ([container] model_addresses). Like List, and unlike the rest of
	// Model, they may be on a private network.
	OwnModel []string `json:"own_model,omitempty"`
	// Other is what happens with any other host.
	Other SandboxRule `json:"other"`
}

// SandboxCredential is one credential the run holds, by name.
type SandboxCredential struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// The kinds of a SandboxCredential.
const (
	// SandboxSignIn is the agent's own sign-in (Name is the kind of agent),
	// SandboxRunToken the run's token for Delta Agent's API and
	// SandboxConnection an API connection of the project. SandboxService is an
	// MCP connection: the run reaches it through Delta Agent and holds nothing.
	SandboxSignIn     = "sign_in"
	SandboxRunToken   = "run_token"
	SandboxConnection = "connection"
	SandboxService    = "service"
)

// SandboxLimits is how much of the machine the run gets, written as the
// configuration writes it ("8G", "1.5"). Empty is no limit.
type SandboxLimits struct {
	CPUs string `json:"cpus,omitempty"`
	// MemoryMax is the limit, MemoryHigh where the run is held back and
	// SwapMax the swap it gets on top.
	MemoryMax  string `json:"memory_max,omitempty"`
	MemoryHigh string `json:"memory_high,omitempty"`
	SwapMax    string `json:"swap_max,omitempty"`
}

// Access is the access to part, "" when the run does not see it.
func (r *SandboxRecipe) Access(part string) string {
	for _, m := range r.Mounts {
		if m.Part == part {
			return m.Access
		}
	}
	return ""
}

// SearchOff reports whether the run's agent starts with its provider's web
// search switched off.
func (r *SandboxRecipe) SearchOff() bool {
	return r != nil && r.WebSearch != nil && r.WebSearch.Want == SandboxNone
}

// OwnGit reports whether the run has a Git folder of its own, with its own
// branches and index, instead of the repository's.
func (r *SandboxRecipe) OwnGit() bool { return r.own(SandboxGit) }

// OwnHome reports whether the run's home belongs to its task alone.
func (r *SandboxRecipe) OwnHome() bool { return r.own(SandboxHome) }

// HomeShared says who has the run's home besides its task: "" for nobody,
// SandboxSharedAgent for the tasks of the same agent, and SandboxSharedTasks
// for the home every container shares, which a run without a recipe has too.
func (r *SandboxRecipe) HomeShared() string {
	if shared, ok := r.shared(SandboxHome); ok {
		return shared
	}
	return SandboxSharedTasks
}

// ApartHome reports whether the run has another home than the one every
// container shares: its task's own, or its agent's.
func (r *SandboxRecipe) ApartHome() bool { return r.HomeShared() != SandboxSharedTasks }

// own reports whether part is there and the task shares it with nothing.
func (r *SandboxRecipe) own(part string) bool {
	shared, ok := r.shared(part)
	return ok && shared == ""
}

// shared says who shares part; ok is false for a part the run does not see.
func (r *SandboxRecipe) shared(part string) (who string, ok bool) {
	if r == nil {
		return "", false
	}
	for _, m := range r.Mounts {
		if m.Part == part {
			return m.Shared, true
		}
	}
	return "", false
}

// SandboxSkipped is a file of the person's own instructions and skills that
// was not brought into a task's home.
type SandboxSkipped struct {
	// Path is where it is in the person's home.
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Why a file was left out.
const (
	// SandboxSkipLink is a link that leads out of the folders taken,
	// SandboxSkipSignIn a file that can hold a sign-in, SandboxSkipKind one
	// that cannot be read as a file or folder, and SandboxSkipSize more than
	// one copy takes.
	SandboxSkipLink   = "link"
	SandboxSkipSignIn = "sign_in"
	SandboxSkipKind   = "kind"
	SandboxSkipSize   = "size"
)

// ReadsAPI reports whether the run's token only reads Delta Agent's API. A
// recipe that cannot be read gives no more than that.
func (r *SandboxRecipe) ReadsAPI() bool {
	return r != nil && r.API.Now != SandboxTask
}

// NoticeClaudeSkipPermissions is Claude Code's warning about skipping its
// permission checks, which it shows once per home.
const NoticeClaudeSkipPermissions = "claude_skip_permissions"

// AgentNotice is a one-time warning of an agent's own that an admin can accept
// for the whole server, so that a task with a home of its own starts without
// it.
type AgentNotice struct {
	ID string `json:"id"`
	// Agent is the agent that shows it.
	Agent string `json:"agent"`
	// AcceptedBy is the name of who accepted it and AcceptedByID the account
	// behind it, or ActorOperator. All three are empty until someone did.
	AcceptedBy   string     `json:"accepted_by,omitempty"`
	AcceptedByID string     `json:"accepted_by_id,omitempty"`
	AcceptedAt   *time.Time `json:"accepted_at,omitempty"`
}
