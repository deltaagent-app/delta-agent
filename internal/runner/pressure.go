package runner

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// memoryPressurePath is this machine's memory pressure file. A test gives it
// a file of its own.
var memoryPressurePath = "/proc/pressure/memory"

// pressure reports this machine's memory pressure to the server
// (runnerapi.PathPressure).
func (r *Runner) pressure(w http.ResponseWriter, _ *http.Request) {
	avg10, ok := agentproc.MemoryPressure(memoryPressurePath)
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.PressureResponse{Avg10: avg10, Available: ok})
}
