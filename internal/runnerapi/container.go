package runnerapi

import (
	"time"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
)

// Container isolation on a runner. The server keeps the policy:
// [container] and [task_scope] apply to every machine, and each request
// carries them (ContainerPolicy). The runner does what touches its own
// engine and files with the same internal/container library the server
// uses: it finds the engine, resolves and builds the project's image from
// its own checkout, writes the container home, passwd and seccomp files,
// serves the run's gateway, runs one-shot containers (probes, `opencode
// api`) and removes containers. The server writes the run wrapper itself
// from the options the runner answers.
//
// A runner's gateway serves Delta Agent's API by forwarding /api/ to the
// server, with the run's own token only, and on the allowlist network is
// the container's proxy to the agent's model API and [container] allow. It
// reaches the container by the engine's transport (container.Transport), as
// the server's own does: a Unix socket in the runner's data directory on an
// engine that runs containers on the runner's kernel, or, on one that runs
// them in a VM (Docker Desktop, a Podman machine), a TCP port on
// the runner's loopback that the run's relay container serves in a volume.
// The runner starts that relay before the gateway probe and keeps it
// running while the server's sweep keeps the gateway open, and removes it
// with the gateway. The destinations a gateway refuses are pushed to the
// server at once on the runner's event stream (events.go), and also
// answered by the next gateway call.

// FeatureContainer is announced by a runner that serves the container
// operations.
const FeatureContainer = "container-1"

// FeatureSandbox is announced by a runner that starts a container from a
// sandbox recipe. The server asks for FeatureSandboxHosts as well.
const FeatureSandbox = "sandbox-1"

// FeatureSandboxHosts is announced by a runner that also carries out a
// recipe's hosts by the address they lead to, and its direct network. One
// without it would let a name on the list, or any name in Full auto, lead to a
// private address, so the server refuses every recipe's start there.
const FeatureSandboxHosts = "sandbox-hosts-1"

// FeatureTaskHome is announced by a runner that gives a task the home its
// recipe asks for (internal/taskhome), reads it without following links out of
// it and removes it with the task. The server refuses a start that needs one
// on any other runner.
const FeatureTaskHome = "task-home-1"

// FeatureAgentHome is announced by a runner that also gives the tasks of one
// agent a home of theirs (taskhome.AgentDir), where the recipe asks for it.
// One without it would mount the home every container shares instead.
const FeatureAgentHome = "agent-home-1"

// FeatureSandboxAsk is announced by a runner whose gateway asks a person about
// a host nobody listed (EventSandboxAsk, PathContainerAnswer), and that pushes
// one commit of a task (PathGitPushExact). On one without it such a host is
// refused and a push is not offered.
const FeatureSandboxAsk = "sandbox-ask-1"

// FeatureSandboxTools is announced by a runner that carries out a recipe whose
// tools are held to the project's settings, and that covers the connections of
// other projects in the home that tasks share (sandbox.HideConnections). On one
// without it a sandboxed task gets no connections.
const FeatureSandboxTools = "sandbox-tools-1"

// FeatureSandboxCheck is announced by a runner that gives a check of a
// sandboxed run, and a command beside its agent, that run's recipe
// (SandboxShot). Without it they would reach more than the run could, so the
// server refuses them there.
const FeatureSandboxCheck = "sandbox-check-1"

// FeatureSandboxSearch is announced by a runner that switches an agent's web
// search off in the task's home where the recipe says so (internal/taskhome).
// The server refuses a start that needs it on any other runner.
const FeatureSandboxSearch = "sandbox-search-1"

// Container operations.
const (
	PathContainerPrepare = "/v1/container/prepare"
	PathContainerImage   = "/v1/container/image"
	PathContainerRun     = "/v1/container/run"
	PathContainerGateway = "/v1/container/gateway"
	PathContainerList    = "/v1/container/list"
	PathContainerRemove  = "/v1/container/remove"
	PathContainerAnswer  = "/v1/container/answer"
)

// CodeContainerVM is an older runner's refusal of an engine whose
// containers run in a VM; this build serves those.
const CodeContainerVM = "container_vm"

// ContainerPolicy is the server's [container] and [task_scope] settings, as
// a runner's containers follow them.
type ContainerPolicy struct {
	// Runtime is the preferred engine; empty finds one.
	Runtime string `json:"runtime,omitempty"`
	// DefaultImage is [container] image; empty is the built-in image.
	DefaultImage string `json:"default_image,omitempty"`
	// Home is the container home on the runner.
	Home string `json:"home"`
	// Network is full, allowlist or host.
	Network string `json:"network"`
	// Allow is [container] allow; AgentKinds the configured agents, whose
	// model APIs a one-shot container on the allowlist network reaches.
	Allow      []string `json:"allow,omitempty"`
	AgentKinds []string `json:"agent_kinds,omitempty"`
	CPUs       string   `json:"cpus,omitempty"`
	// Memory limits, as container.Spec takes them.
	Memory            string `json:"memory,omitempty"`
	MemoryReservation string `json:"memory_reservation,omitempty"`
	MemorySwap        string `json:"memory_swap,omitempty"`
	// Instance labels this server's containers on the runner.
	Instance string `json:"instance"`
	// OpenListener says the server's own listener takes no token. A
	// container on the full network of an engine in a VM reaches the
	// runner's loopback, through which a runner reaches such a server (it
	// listens on its loopback only), so the runner refuses to start one
	// there, as the server does for its own containers
	// (refuseOpenListener).
	OpenListener bool `json:"open_listener,omitempty"`
}

// ContainerImage names a project's image: its settings and its checkout on
// the runner. Empty is the default image.
type ContainerImage struct {
	ProjectID  string `json:"project_id,omitempty"`
	Source     string `json:"source,omitempty"`
	Image      string `json:"image,omitempty"`
	ProjectDir string `json:"project_dir,omitempty"`
}

// RegistryCredential is a registry login the server holds, opened for a
// build on the runner. Error is set instead of the password when the login
// could not be opened. The password is never logged.
type RegistryCredential struct {
	Registry string `json:"registry"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Error    string `json:"error,omitempty"`
}

// ContainerEngine describes the engine found on the runner.
type ContainerEngine struct {
	Name     string `json:"name"`
	Binary   string `json:"binary"`
	Rootless bool   `json:"rootless,omitempty"`
	Version  string `json:"version,omitempty"`
}

// ContainerPlan summarises the image a container starts from.
type ContainerPlan struct {
	Image      string   `json:"image"`
	Kind       string   `json:"kind"`
	Base       string   `json:"base,omitempty"`
	Definition string   `json:"definition,omitempty"`
	Service    string   `json:"service,omitempty"`
	Features   []string `json:"features,omitempty"`
	Layered    bool     `json:"layered,omitempty"`
}

// ContainerPrepareRequest prepares a run's container: its engine options,
// home, files and gateway.
type ContainerPrepareRequest struct {
	Policy    ContainerPolicy `json:"policy"`
	Image     ContainerImage  `json:"image"`
	TaskID    string          `json:"task_id"`
	RunID     string          `json:"run_id"`
	AgentKind string          `json:"agent_kind"`
	// Account is the run's Claude account, whose sign-in the home that its
	// agent's tasks share must hold.
	Account string            `json:"account,omitempty"`
	Cwd     string            `json:"cwd"`
	Name    string            `json:"name"`
	Labels  map[string]string `json:"labels,omitempty"`
	// Env are the variables every task container gets, by name or
	// name=value.
	Env []string `json:"env,omitempty"`
	// Sandboxed asks for the seccomp profile a CLI's own sandbox needs.
	Sandboxed bool `json:"sandboxed,omitempty"`
	// Recipe is the run's sandbox recipe (FeatureSandboxHosts): the mounts get the
	// access it allows and the gateway its hosts. Policy then already holds
	// its network, hosts and limits.
	Recipe *model.SandboxRecipe `json:"recipe,omitempty"`
	// TargetBranch is the branch the task's work is merged into, for a recipe
	// that gives the task a Git folder of its own (FeatureGitTask).
	TargetBranch string `json:"target_branch,omitempty"`
	// StdinOnly gives the container no terminal, only its input kept open,
	// for an agent driven over messages (FeatureCodexBridge).
	StdinOnly bool `json:"stdin_only,omitempty"`
}

// ContainerPrepareResponse is what the server writes the wrapper from.
type ContainerPrepareResponse struct {
	Engine         ContainerEngine `json:"engine"`
	Plan           ContainerPlan   `json:"plan"`
	Opts           []string        `json:"opts"`
	EngineEnv      []string        `json:"engine_env,omitempty"`
	SandboxProfile string          `json:"sandbox_profile,omitempty"`
	// Gateway is set when a gateway serves the run (full and allowlist
	// networks): the agent runs behind the relay.
	Gateway bool `json:"gateway,omitempty"`
	// Transport is how the container reaches its gateway: "socket", or
	// "relay" for an engine in a VM, where each run has a relay container
	// of its own (Relay names it) that the gateway probe starts. Empty
	// from an older runner, which serves the socket only.
	Transport string `json:"transport,omitempty"`
	Relay     string `json:"relay,omitempty"`
	// Home is the home the runner made for the task, when its recipe has one
	// of its own, and PersonalSkipped the person's files it left out.
	Home            string                 `json:"home,omitempty"`
	PersonalSkipped []model.SandboxSkipped `json:"personal_skipped,omitempty"`
}

// ContainerImageRequest makes an image available on the runner. Check only
// says whether it is: the server then names the build on the task's
// timeline, and sends the registry logins it needs.
type ContainerImageRequest struct {
	Policy ContainerPolicy      `json:"policy"`
	Image  ContainerImage       `json:"image"`
	Logins []RegistryCredential `json:"logins,omitempty"`
	Check  bool                 `json:"check,omitempty"`
}

// ContainerImageResponse says what was done: nothing (Verb empty), or a
// build or pull, how long it took and where its log is. Status is the
// image's status before (container.StatusReady, …).
type ContainerImageResponse struct {
	Plan ContainerPlan `json:"plan"`
	// Engine is the engine's name (docker, podman).
	Engine   string        `json:"engine,omitempty"`
	Status   string        `json:"status,omitempty"`
	Verb     string        `json:"verb,omitempty"`
	Outdated bool          `json:"outdated,omitempty"`
	Took     time.Duration `json:"took,omitempty"`
	Log      string        `json:"log,omitempty"`
}

// ContainerRunRequest runs Argv once in a container like a task's: Dir
// mounted with its git directory when set, else the container home.
// Sandboxed gives it the seccomp profile a CLI's own sandbox needs. With
// GatewayRun it mounts that run's gateway and nothing else (the gateway
// probe), starting the run's relay container first on the relay
// transport; otherwise a container on the allowlist network gets the
// shared, proxy-only gateway.
type ContainerRunRequest struct {
	Policy     ContainerPolicy      `json:"policy"`
	Image      ContainerImage       `json:"image"`
	Logins     []RegistryCredential `json:"logins,omitempty"`
	Dir        string               `json:"dir,omitempty"`
	Argv       []string             `json:"argv"`
	Sandboxed  bool                 `json:"sandboxed,omitempty"`
	GatewayRun string               `json:"gateway_run,omitempty"`
	TimeoutMS  int64                `json:"timeout_ms,omitempty"`
	// Sandbox gives the container a run's recipe, home (Policy.Home) and
	// gateway, and the task's Git folder read-only (FeatureSandboxCheck).
	Sandbox *SandboxShot `json:"sandbox,omitempty"`
}

// SandboxShot is the sandboxed run that a one-shot container belongs to.
// Policy then already holds the recipe's network and limits.
type SandboxShot struct {
	Recipe *model.SandboxRecipe `json:"recipe"`
	TaskID string               `json:"task_id"`
	// Opened are the hosts a person allowed since the run started.
	Opened []egress.Opened `json:"opened,omitempty"`
	// RunID and AgentKind name the run whose gateway it shares. A check has
	// one of its own and leaves them out.
	RunID     string `json:"run_id,omitempty"`
	AgentKind string `json:"agent_kind,omitempty"`
}

// CheckContainer is a check's one-shot container on the runner,
// as the server's own checks get one: the check's directory and its git
// directory mounted, the container home, the image of Image, the policy's
// network (the shared, proxy-only gateway on the allowlist network) and
// limits. Name and Labels are the container's; Env are the variables it
// gets, by name or name=value. The image is made available beforehand
// (PathContainerImage); Logins are the registry logins it, or the relay
// container of the gateway on the relay transport, may need. The runner
// removes the container once the check has ended, however it ended.
//
// With Sandbox it gets that run's recipe instead, a home for the task's checks
// that the runner makes, and a gateway of its own that asks nobody; the hosts
// it was refused are named below the check's output.
type CheckContainer struct {
	Policy ContainerPolicy      `json:"policy"`
	Image  ContainerImage       `json:"image"`
	Logins []RegistryCredential `json:"logins,omitempty"`
	Name   string               `json:"name"`
	Labels map[string]string    `json:"labels,omitempty"`
	Env    []string             `json:"env,omitempty"`
	// Sandbox is set for a check of a run with a recipe
	// (FeatureSandboxCheck).
	Sandbox *SandboxShot `json:"sandbox,omitempty"`
}

// ContainerRunResponse holds the command's output.
type ContainerRunResponse struct {
	Stdout []byte `json:"stdout,omitempty"`
}

// ContainerGatewayRequest opens a run's gateway, or keeps the open one, and
// sets the run token it admits (TokenSHA256, hex SHA-256; empty admits
// none yet). On the relay transport it also starts the run's relay
// container again when it is not running with the gateway's port (the
// runner restarted, or the relay died).
type ContainerGatewayRequest struct {
	Policy      ContainerPolicy `json:"policy"`
	TaskID      string          `json:"task_id"`
	RunID       string          `json:"run_id"`
	AgentKind   string          `json:"agent_kind"`
	TokenSHA256 string          `json:"token_sha256,omitempty"`
	// Recipe is the run's sandbox recipe, whose hosts the gateway lets
	// through.
	Recipe *model.SandboxRecipe `json:"recipe,omitempty"`
	// Opened are the hosts people allowed since the run started.
	Opened []egress.Opened `json:"opened,omitempty"`
}

// ContainerAnswerRequest hands a run's gateway what a person decided about a
// host it asked about.
type ContainerAnswerRequest struct {
	RunID  string        `json:"run_id"`
	Host   string        `json:"host"`
	Port   int           `json:"port"`
	Answer egress.Answer `json:"answer"`
}

// ContainerAnswerResponse says whether a connection was still waiting for it.
type ContainerAnswerResponse struct {
	Heard bool `json:"heard,omitempty"`
}

// ContainerGatewayResponse lists the refused destinations not reported yet
// on the event stream.
type ContainerGatewayResponse struct {
	Blocked []EgressBlock `json:"blocked,omitempty"`
}

// EgressBlock is a destination a gateway refused.
type EgressBlock struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Reason string `json:"reason"`
}

// ContainerListRequest lists this server's containers and gateways on the
// runner.
type ContainerListRequest struct {
	Policy ContainerPolicy `json:"policy"`
}

// ContainerListResponse holds container names and the runs with a gateway.
type ContainerListResponse struct {
	Names    []string `json:"names"`
	Gateways []string `json:"gateways"`
}

// ContainerRemoveRequest removes containers, then closes gateways: their
// relay containers and volumes go too, and their folders once those are
// gone, so a volume a container still held is retried by the next sweep,
// which lists the folder again.
type ContainerRemoveRequest struct {
	Policy   ContainerPolicy `json:"policy"`
	Names    []string        `json:"names,omitempty"`
	Gateways []string        `json:"gateways,omitempty"`
}
