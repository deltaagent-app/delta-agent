package runnerapi

// The sweep's watch on a run held at its memory_high: the runner
// reads the memory cgroup that bounds the run, and takes the throttle off it
// when the server decides the run is stuck there.

// FeatureScopeMemory is the hello feature of a runner that serves the
// operations below. Runs on a runner without it are not watched.
const FeatureScopeMemory = "scope-memory-1"

const (
	PathScopeMemory     = "/v1/scope/memory"
	PathScopeMemoryLift = "/v1/scope/memory-lift"
)

// ScopeMemoryRequest asks for one reading of the memory cgroup named Unit,
// a run's delta-agent-task-….scope (agentproc.LookScope): at Path, where an
// earlier reading found it, or else as the cgroup of one of PIDs, the
// processes of the run's pane.
type ScopeMemoryRequest struct {
	Unit string `json:"unit"`
	Path string `json:"path,omitempty"`
	PIDs []int  `json:"pids,omitempty"`
}

// ScopeMemoryResponse is agentproc.ScopeMemory on the wire. Found is false
// when there is no such cgroup; a limit that is not set is
// agentproc.Unlimited, and StalledMicros is -1 without pressure information.
type ScopeMemoryResponse struct {
	Found         bool   `json:"found"`
	Path          string `json:"path,omitempty"`
	Current       int64  `json:"current"`
	High          int64  `json:"high"`
	Max           int64  `json:"max"`
	HighEvents    int64  `json:"high_events"`
	OOMKills      int64  `json:"oom_kills"`
	StalledMicros int64  `json:"stalled_us"`
}

// ScopeMemoryLiftRequest removes the memory.high of the cgroup named Unit
// at Path (agentproc.LiftMemoryHigh). The answer is an empty object.
type ScopeMemoryLiftRequest struct {
	Unit string `json:"unit"`
	Path string `json:"path"`
}
