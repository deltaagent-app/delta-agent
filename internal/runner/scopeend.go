package runner

import (
	"net/http"
	"os"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// scopeEnd ends what a run left running in its scope on this machine
// (runnerapi.PathScopeEnd). The server decides that the run has ended;
// agentproc refuses any cgroup that is not a run's scope. A scope that holds
// this runner or its terminal runtime, under which every agent here runs, is
// left alone, so nothing is ended before that runtime's process is known.
func (r *Runner) scopeEnd(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ScopeEndRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	host := int(r.hostPID.Load())
	if host == 0 {
		runnerapi.WriteError(w, http.StatusServiceUnavailable, "", "the process of this runner's terminal runtime is not known")
		return
	}
	end, err := agentproc.EndScope(req.Context(), procRoot, cgroupRoot, in.Unit, in.Path, []int{os.Getpid(), host})
	if req.Context().Err() != nil {
		return
	}
	out := runnerapi.ScopeEndResponse{
		Processes: scopeProcesses(end.Processes), Memory: end.Memory, Kept: end.Kept, Left: scopeProcesses(end.Left),
	}
	if err != nil {
		out.Error = err.Error()
	}
	if len(end.Processes) > 0 {
		r.log.Info("an ended run left processes in its scope", "scope", in.Unit,
			"processes", len(end.Processes), "left", len(end.Left), "kept", end.Kept, "err", err)
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func scopeProcesses(in []agentproc.ScopeProcess) []runnerapi.ScopeProcess {
	out := make([]runnerapi.ScopeProcess, 0, len(in))
	for _, p := range in {
		out = append(out, runnerapi.ScopeProcess(p))
	}
	return out
}
