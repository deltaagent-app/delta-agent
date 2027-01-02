package runner

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// pendingTimeout bounds one read of a log for its open calls; the server
// gives up sooner.
const pendingTimeout = 10 * time.Second

// transcriptPending reads the calls of a run's log that may still wait for
// an approval (runnerapi.PathTranscriptPending).
func (r *Runner) transcriptPending(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.PendingRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if in.Path != "" && !absolute(w, "path", in.Path) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), pendingTimeout)
	defer cancel()
	var (
		out runnerapi.PendingResponse
		err error
	)
	switch in.What {
	case runnerapi.PendingCommands:
		out.Commands, err = transcript.PendingCommands(ctx, in.Kind, in.Path, in.Session)
	case runnerapi.PendingTools:
		out.Tools, err = transcript.PendingTools(ctx, in.Kind, in.Path, in.Session)
	case runnerapi.PendingOpenCalls:
		out.Open, err = transcript.OpenCalls(ctx, in.Kind, in.Path, in.Session)
	case runnerapi.PendingLastTurn:
		out.Turn, err = transcript.LastTurn(ctx, in.Kind, in.Path, in.Session)
	case runnerapi.PendingClaudeTools:
		if in.Records == "" || !filepath.IsAbs(in.Records) {
			runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNoToolRecords, "no record folder")
			return
		}
		out.Claude, err = transcript.ClaudePendingTools(ctx, in.Path, in.Session, in.Records)
		// The records of calls that ended go, as on the server.
		for _, name := range out.Claude.Done {
			if filepath.Base(name) == name {
				_ = homefs.Remove(filepath.Join(in.Records, name))
			}
		}
	default:
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "what must be commands, tools, claude_tools, open_calls or last_turn")
		return
	}
	switch {
	case err == nil:
	case errors.Is(err, transcript.ErrNoToolRecords):
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNoToolRecords, err.Error())
		return
	case errors.Is(err, transcript.ErrNoTranscript):
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNoTranscript, err.Error())
		return
	default:
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

// opencodeMCP lists the MCP servers of an OpenCode run on this machine
// (runnerapi.PathOpenCodeMCP).
func (r *Runner) opencodeMCP(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.OpenCodeMCPRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if in.Binary == "" || in.Cmd == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "binary and cmd are required")
		return
	}
	if !absolute(w, "dir", in.Dir) {
		return
	}
	info := herdr.ProcessInfo{ForegroundPGID: in.PGID}
	for _, p := range in.Processes {
		info.ForegroundProcesses = append(info.ForegroundProcesses, herdr.Process{PID: p.PID, Argv: p.Argv})
	}
	ctx, cancel := context.WithTimeout(req.Context(), agentproc.MCPTimeout)
	defer cancel()
	servers, err := agentproc.MCPServers(ctx, agentproc.Root, info, filepath.Base(in.Binary), in.Cmd, in.Dir)
	if err != nil {
		runnerapi.WriteError(w, http.StatusConflict, "", err.Error())
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.OpenCodeMCPResponse{Servers: servers})
}

// opencodeCredential reports whether OpenCode on this machine stores a
// credential row for an integration, without reading its value
// (runnerapi.PathOpenCodeCredential).
func (r *Runner) opencodeCredential(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.OpenCodeCredentialRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if in.Home != "" && !absolute(w, "home", in.Home) {
		return
	}
	integration := strings.TrimSpace(in.Integration)
	if integration == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "integration is required")
		return
	}
	stored, ok := transcript.OpenCodeCredentialStored(req.Context(), in.Home, integration)
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.OpenCodeCredentialResponse{Stored: stored, OK: ok})
}
