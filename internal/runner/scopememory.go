package runner

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// scopeMemory reads the memory cgroup that bounds a run on this machine
// (runnerapi.PathScopeMemory).
func (r *Runner) scopeMemory(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ScopeMemoryRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	m, ok := agentproc.LookScope(procRoot, cgroupRoot, in.Unit, in.Path, in.PIDs)
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ScopeMemoryResponse{
		Found: ok, Path: m.Path, Current: m.Current, High: m.High, Max: m.Max,
		HighEvents: m.HighEvents, OOMKills: m.OOMKills, StalledMicros: m.StalledMicros,
	})
}

// scopeMemoryLift takes the throttle off a run that is stuck at its
// memory.high (runnerapi.PathScopeMemoryLift). The server decides that;
// agentproc refuses any cgroup that is not a run's scope.
func (r *Runner) scopeMemoryLift(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ScopeMemoryLiftRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if err := agentproc.LiftMemoryHigh(cgroupRoot, in.Unit, in.Path); err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	r.log.Info("lifted the memory_high of a run held there", "scope", in.Unit)
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}
