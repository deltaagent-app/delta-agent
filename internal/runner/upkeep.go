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
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The server's background jobs on this runner's runs: the look at
// an OpenCode run's own server, the Claude scratchpad cleanup of a finished
// task and the recount of an ended Claude run's log. Each reads or cleans
// with the code the server uses for its own runs; the server decides when.

const (
	// scratchpadTimeout bounds one scratchpad cleanup; the server's own
	// call may give up sooner.
	scratchpadTimeout = 30 * time.Second
	// recountTimeout bounds one recount of a Claude log.
	recountTimeout = 2 * time.Minute
)

// Seams for tests: the /proc and cgroup2 trees the look reads, this
// machine's scratchpad cleaner, and the run of the cleaner as an agent
// user.
var (
	procRoot        = agentproc.Root
	cgroupRoot      = agentproc.CgroupRoot
	cleanScratchpad = func(ctx context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		return scratchpad.DefaultCleaner().Clean(ctx, req)
	}
	runScratchpadAgent scratchpad.AgentRun = scratchpad.RunAsAgent
)

// agentServer looks at an agent in a pane of this machine and the server it
// started as its own child (runnerapi.PathAgentServer).
func (r *Runner) agentServer(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.AgentServerRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if in.Binary == "" || in.Cmd == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "binary and cmd are required")
		return
	}
	var info *herdr.ProcessInfo
	if in.Pane != nil {
		info = &herdr.ProcessInfo{ForegroundPGID: in.Pane.PGID}
		for _, p := range in.Pane.Processes {
			info.ForegroundProcesses = append(info.ForegroundProcesses, herdr.Process{PID: p.PID, Argv: p.Argv})
		}
	}
	l := agentproc.LookServer(procRoot, cgroupRoot, in.AgentPID, in.AgentStart, info, filepath.Base(in.Binary), in.Cmd)
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.AgentServerResponse{
		AgentPID: l.Agent, AgentStart: l.AgentStart, NeedPane: l.NeedPane,
		ChildrenRead: l.ChildrenRead, ServerPID: l.Server, OOMKills: l.OOMKills,
	})
}

// scratchpadClean removes one Claude session's scratchpad on this machine
// when that is safe (runnerapi.PathScratchpadClean): in this runner's own
// tree, or in an agent user's through sudo. Every outcome is an answer.
func (r *Runner) scratchpadClean(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ScratchpadCleanRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "workdir", in.Workdir) {
		return
	}
	if in.RepoPath != "" && !absolute(w, "repo_path", in.RepoPath) {
		return
	}
	if a := in.Agent; a != nil && (strings.TrimSpace(a.Name) == "" || a.UID <= 0 || !filepath.IsAbs(a.Sudo)) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "an agent needs a name, a uid above 0 and sudo's full path")
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), scratchpadTimeout)
	defer cancel()
	sreq := scratchpad.Request{
		Workdir: in.Workdir, RepoPath: in.RepoPath, SessionID: in.SessionID, FirstRunAt: in.FirstRunAt,
	}
	var res scratchpad.Result
	if in.Agent == nil {
		var err error
		if res, err = cleanScratchpad(ctx, sreq); err != nil {
			res.Status, res.Err = scratchpad.StatusError, err
		}
	} else if exe, err := ownExecutable(); err != nil {
		res = scratchpad.Result{Status: scratchpad.StatusError, Err: errors.New("locate the runner's binary: " + err.Error())}
	} else {
		agent := scratchpad.Agent{Name: in.Agent.Name, UID: in.Agent.UID, Sudo: in.Agent.Sudo, Executable: exe}
		res = scratchpad.CleanAsAgent(ctx, agent, sreq, runScratchpadAgent)
	}
	out := runnerapi.ScratchpadCleanResponse{
		Status: string(res.Status), Path: res.Path, BytesFreed: res.BytesFreed, Processes: res.Processes,
	}
	if res.Err != nil {
		out.Error = res.Err.Error()
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

// claudeLogRecount recounts a Claude log's usage up to a time, with this
// runner's prices (runnerapi.PathClaudeLogRecount).
func (r *Runner) claudeLogRecount(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ClaudeLogRecountRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), recountTimeout)
	defer cancel()
	u, recorded, err := transcript.ClaudeLogUsageWithProvider(ctx, filepath.Clean(in.Path), in.PricingProvider, in.Since, in.Until, r.tr.Prices())
	switch {
	case errors.Is(err, transcript.ErrNoTranscript):
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNoTranscript, err.Error())
		return
	case err != nil:
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ClaudeLogRecountResponse{Usage: runnerapi.UsageFrom(u), Recorded: recorded})
}
