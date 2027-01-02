package model

import "slices"

// What a project and a task put into the sandbox recipes of their runs. The
// orchestrator combines them with the server's own (sandbox_values.go).

// SandboxSettings are a project's own hosts and limits. Empty values follow
// the server's.
type SandboxSettings struct {
	// Hosts are added to the server's, written as [container] allow takes
	// them. Never nil when read from the store.
	Hosts []string `json:"hosts"`
	// CPUs and Memory ("2", "8G") take the place of the server's limits.
	CPUs   string `json:"cpus,omitempty"`
	Memory string `json:"memory,omitempty"`
	// Network is SandboxDirect for a network of the engine's own, without
	// control per host; empty goes through the gateway.
	Network string `json:"network,omitempty"`
}

// SandboxDirect is a container network that bypasses the gateway.
const SandboxDirect = "direct"

// IsZero reports that the project follows the server in everything.
func (s SandboxSettings) IsZero() bool {
	return len(s.Hosts) == 0 && s.CPUs == "" && s.Memory == "" && s.Network == ""
}

// TaskSandbox is what one task changes for its own runs. The first three are
// a person's; the others only ever take away, and are all an agent can set
// for the work it starts.
type TaskSandbox struct {
	// Hosts are added to the server's and the project's; CPUs and Memory
	// take the place of their limits.
	Hosts  []string `json:"hosts,omitempty"`
	CPUs   string   `json:"cpus,omitempty"`
	Memory string   `json:"memory,omitempty"`
	// OnlyHosts leaves the task no more of the combined hosts than these;
	// empty but present is none of them, absent all.
	OnlyHosts *[]string `json:"only_hosts,omitempty"`
	// MaxCPUs and MaxMemory hold the limits down to what the agent that
	// started the task has or asked for.
	MaxCPUs   string `json:"max_cpus,omitempty"`
	MaxMemory string `json:"max_memory,omitempty"`
}

// IsZero reports that the task changes nothing. It holds for nil.
func (s *TaskSandbox) IsZero() bool {
	return s == nil || len(s.Hosts) == 0 && s.CPUs == "" && s.Memory == "" &&
		s.OnlyHosts == nil && s.MaxCPUs == "" && s.MaxMemory == ""
}

// Clone is a copy that shares nothing with s; a nil s gives an empty one.
func (s *TaskSandbox) Clone() *TaskSandbox {
	if s == nil {
		return &TaskSandbox{}
	}
	out := *s
	out.Hosts = slices.Clone(s.Hosts)
	if s.OnlyHosts != nil {
		only := append([]string{}, *s.OnlyHosts...)
		out.OnlyHosts = &only
	}
	return &out
}

// SandboxView is a project's sandbox as its settings and the form for a new
// task show it.
type SandboxView struct {
	Enabled bool `json:"enabled"`
	// State says where the project's new runs work (SandboxStateOff and the
	// others), with the exception when that is outside.
	State     string            `json:"state"`
	Exception *SandboxException `json:"exception,omitempty"`
	Settings  SandboxSettings   `json:"settings"`
	// Server is what the server gives every project, Maximum the highest
	// limits a project or a task can set; empty is none.
	Server  SandboxSettings `json:"server"`
	Maximum SandboxMaximum  `json:"maximum"`
	// Effective is what a new task gets when nobody changes anything.
	Effective SandboxSettings `json:"effective"`
}

// SandboxMaximum are the highest limits the server lets anyone set.
type SandboxMaximum struct {
	CPUs   string `json:"cpus,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// SandboxFrom says where the recipe's hosts and limits come from, for the
// person reading them; no engine acts on it.
type SandboxFrom struct {
	// Hosts maps each entry of Hosts.List to its level.
	Hosts map[string]string `json:"hosts,omitempty"`
	// CPUs and Memory are a level, SandboxFromMaximum where the server's
	// maximum cut the value down, or SandboxFromAgent where the agent that
	// started the task did.
	CPUs   string `json:"cpus,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// The levels of a SandboxFrom.
const (
	SandboxFromServer  = "server"
	SandboxFromProject = "project"
	SandboxFromTask    = "task"
	SandboxFromMaximum = "maximum"
	SandboxFromAgent   = "agent"
)
