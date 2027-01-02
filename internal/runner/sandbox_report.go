package runner

import (
	"net/http"
	"runtime"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// usableBubblewrap is sandbox.Bubblewrap; a test stubs it.
var usableBubblewrap = sandbox.Bubblewrap

// sandboxReport tells which sandbox this machine can start. It asks the
// engine again each time: one that stopped since the last start must not
// count, and one that was started must.
func (r *Runner) sandboxReport(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.SandboxReportRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if in.Runtime != "" && in.Runtime != container.Docker && in.Runtime != container.Podman {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "unknown container runtime")
		return
	}
	var out runnerapi.SandboxReport
	rt, err := findEngine(req.Context(), in.Runtime)
	r.ctr.mu.Lock()
	if err != nil {
		r.ctr.found = time.Time{}
	} else {
		r.ctr.rt, r.ctr.rtKey, r.ctr.found = rt, in.Runtime, time.Now()
	}
	r.ctr.mu.Unlock()
	if err == nil {
		out.Engine = rt.Version
	} else {
		out.Problem = err.Error()
		if runtime.GOOS == "linux" {
			_, err := usableBubblewrap(req.Context(), "bwrap")
			out.Bubblewrap = err == nil
		}
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}
