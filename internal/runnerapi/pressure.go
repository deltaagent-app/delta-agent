package runnerapi

// A runner's memory pressure: the share of the last ten seconds in which at
// least one process on that machine waited for memory (/proc/pressure/memory,
// some avg10). The server reads it for [queue] hold_above_memory_pressure,
// which holds a runner's queued tasks under their own pressure and lets a
// pooled task pass over a runner that is under it.

// FeaturePressure is announced by a runner that serves PathPressure. A runner
// without it (an older build) never holds a task for memory pressure.
const FeaturePressure = "pressure-1"

// PathPressure is the runner's memory pressure reading (GET).
const PathPressure = "/v1/pressure"

// PressureResponse is the runner's memory pressure. Available is false on a
// kernel without pressure information (no /proc/pressure/memory, or PSI
// switched off), which never holds.
type PressureResponse struct {
	Avg10     float64 `json:"avg10"`
	Available bool    `json:"available"`
}
