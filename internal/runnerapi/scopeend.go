package runnerapi

// What a run left running in its scope after it ended: the server
// finds the scope and decides that its run is over, the runner ends what is
// in it.

// FeatureScopeEnd is the hello feature of a runner that serves the operation
// below. On a runner without it, what an ended run left keeps running.
const FeatureScopeEnd = "scope-end-1"

const PathScopeEnd = "/v1/scope/end"

// ScopeEndRequest ends every process in the cgroup named Unit at Path, an
// ended run's delta-agent-task-….scope (agentproc.EndScope). The runner ends
// nothing in a scope that holds itself or its terminal runtime.
type ScopeEndRequest struct {
	Unit string `json:"unit"`
	Path string `json:"path"`
}

// ScopeProcess is agentproc.ScopeProcess on the wire.
type ScopeProcess struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

// ScopeEndResponse is agentproc.ScopeEnd on the wire. Error says why the
// processes in Left are still there.
type ScopeEndResponse struct {
	Processes []ScopeProcess `json:"processes,omitempty"`
	Memory    int64          `json:"memory,omitempty"`
	Kept      bool           `json:"kept,omitempty"`
	Left      []ScopeProcess `json:"left,omitempty"`
	Error     string         `json:"error,omitempty"`
}
