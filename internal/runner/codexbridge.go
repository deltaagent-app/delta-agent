package runner

import (
	"context"
	"net"
	"net/http"

	"deltaagent.app/delta-agent/internal/codexbridge"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// codexBridge streams the socket of a run's Codex bridge to the server.
func (r *Runner) codexBridge(w http.ResponseWriter, req *http.Request) {
	key := req.URL.Query().Get("run")
	if !safeKeyRE.MatchString(key) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "a bridge is named by its run")
		return
	}
	var d net.Dialer
	conn, err := d.DialContext(req.Context(), "unix", codexbridge.FilesOf(r.opts.DataDir, key).Socket)
	switch {
	case codexbridge.Missing(err):
		runnerapi.WriteError(w, http.StatusGone, runnerapi.CodeNotFound, "no Codex bridge runs for "+key)
		return
	case err != nil:
		runnerapi.WriteError(w, http.StatusBadGateway, "", err.Error())
		return
	}
	tunnel.ServeStream(w, req, func(context.Context) (net.Conn, error) { return conn, nil })
}
