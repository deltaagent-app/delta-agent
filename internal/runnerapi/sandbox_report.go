package runnerapi

// FeatureSandboxReport says the runner tells which sandbox it can start
// (PathSandboxReport). The server asks before it stages a task of a project
// with the sandbox on. A runner without it is not asked: its own preparation
// of the container refuses what it cannot start.
const FeatureSandboxReport = "sandbox-report-1"

// PathSandboxReport answers a SandboxReportRequest with a SandboxReport.
const PathSandboxReport = "/v1/sandbox/report"

// SandboxReportRequest names the engine the server prefers ([container]
// runtime); empty finds one.
type SandboxReportRequest struct {
	Runtime string `json:"runtime,omitempty"`
}

// SandboxReport is what a runner's machine has to carry out a sandbox recipe.
type SandboxReport struct {
	// Engine is the container engine that answers there, as it names its
	// version. Empty when none does; Problem then says why and what to do.
	Engine  string `json:"engine,omitempty"`
	Problem string `json:"problem,omitempty"`
	// Bubblewrap says that bubblewrap can start a sandbox there. A runner
	// starts none with it yet.
	Bubblewrap bool `json:"bubblewrap,omitempty"`
}
