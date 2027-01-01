package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Claude Code's MCP approval names the server and only a title made from the
// tool's name, and Claude logs the call only once it is answered, so neither
// the screen nor the log can tell a rule for some of a server's tools
// ("github/get_*") which tool asks. Each Claude run that may ask
// gets a PreToolUse hook for MCP calls, from a settings file of its own
// (--settings): Claude waits for the hook before it checks a call's
// permission, and the hook copies its input, which names the call's
// tool_use_id, tool and server, to a record in the run's folder.
// transcript.ClaudePendingTools reads the records, and confirmClaudeTool names
// the dialog's tool only when every call still open for that server is the
// same tool.
//
// The hook holds nothing secret in its argv: the input arrives on stdin, and
// the record is an owner-only file. A record the hook cannot write fails the
// call (exit 2: Claude makes no call and tells the model why), so no call
// reaches its approval unrecorded. A run without the hook (another agent,
// a mode that never asks, Windows, a folder Delta Agent could not prepare) is
// answered by rules for whole servers only, as before.

const (
	// toolCallsDirName holds the record folders of runs, one folder per
	// instance, under the state directory as the agent sees it.
	toolCallsDirName = "tool-calls"
	// toolCallRecordsDir is the folder of a run's records, in its folder.
	toolCallRecordsDir = "calls"
	// toolHookScript and toolHookSettings are the hook and the settings
	// file Claude loads it from, in the run's folder.
	toolHookScript   = "hook.sh"
	toolHookSettings = "settings.json"
	// toolHookMatcher is the tools the hook runs for: every MCP tool.
	toolHookMatcher = "mcp__.*"
	// toolHookTimeout bounds the hook, in seconds; it takes milliseconds.
	toolHookTimeout = 30
	// toolRecordsPruneAge is how old a live run's records are before the
	// sweep prunes those whose call ended. Confirming a dialog prunes them
	// too; the sweep keeps a call that ends long before the next dialog
	// from outliving the end of the log that is read.
	toolRecordsPruneAge = time.Minute
)

// toolHookFailure is what the model is told when its MCP call could not be
// recorded.
const toolHookFailure = "Delta Agent could not record this MCP call, which its approval rules need, so the call was not made."

// toolCallsRoot is the folder that holds this instance's run folders, as
// the server reads it: under the agent user's or the container's home when
// the agent has one, else under the state directory. The agent's home may
// serve several instances (a second server, a smoke run), and the sweep
// removes the folders of runs its own database does not hold, so each
// instance keeps its runs in a folder of its own, named like its
// containers' label.
func (o *Orchestrator) toolCallsRoot() (string, error) {
	return o.toolCallsRootOn(o.localHost())
}

// toolCallsRootOn is toolCallsRoot on the machine h: on a runner, under the
// runner's data directory or its agent's home, in the folder named for this
// server's instance.
func (o *Orchestrator) toolCallsRootOn(h *host) (string, error) {
	state := o.stateDir()
	if state == "" {
		return "", errors.New("no state directory")
	}
	base := h.stateDir()
	if base == "" {
		return "", errors.New("no state directory")
	}
	if view := h.readHome(); view != "" {
		base = filepath.Join(view, ".local", "state", "platform")
	}
	return filepath.Join(base, toolCallsDirName, containerInstance(state)), nil
}

// toolCallsDir is run runID's folder as the server reads it.
func (o *Orchestrator) toolCallsDir(runID string) (string, error) {
	return o.toolCallsDirOn(o.localHost(), runID)
}

// toolCallsDirOn is run runID's folder on the machine h.
func (o *Orchestrator) toolCallsDirOn(h *host, runID string) (string, error) {
	if !safePathPartRE.MatchString(runID) {
		return "", fmt.Errorf("run id %q is not usable as a folder name", runID)
	}
	root, err := o.toolCallsRootOn(h)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, runID), nil
}

// toolCallRecords is the folder of run runID's MCP call records as the
// server reads it, "" when there is none to read.
func (o *Orchestrator) toolCallRecords(runID string) string {
	return o.toolCallRecordsOn(o.localHost(), runID)
}

// toolCallRecordsOn is toolCallRecords on the machine h.
func (o *Orchestrator) toolCallRecordsOn(h *host, runID string) string {
	dir, err := o.toolCallsDirOn(h, runID)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, toolCallRecordsDir)
}

// claudeModeMayAsk reports whether a Claude run in mode may show an
// approval: Read only and Sandboxed refuse what they do not allow (and pass
// a --settings file of their own), Full auto allows everything.
func claudeModeMayAsk(mode string) bool {
	switch mode {
	case "", model.PermissionCLI, model.PermissionAsk, model.PermissionEdit:
		return true
	}
	return false
}

// claudeToolHookArgs prepares run's record folder and returns the flag that
// loads its hook, or nothing for a run that gets none. A folder that cannot
// be prepared leaves the run without the hook; it never fails the start.
func (o *Orchestrator) claudeToolHookArgs(run model.Run) []string {
	return o.claudeToolHookArgsOn(context.Background(), o.localHost(), run, nil)
}

// claudeToolHookArgsOn is claudeToolHookArgs for a run on the machine h:
// the hook, its settings and its records are there. extra is the run's other
// settings, which join the hook's file: Claude Code reads one --settings only.
func (o *Orchestrator) claudeToolHookArgsOn(ctx context.Context, h *host, run model.Run, extra map[string]any) []string {
	if run.AgentKind != transcript.AgentClaude || h.goos() == "windows" || !claudeModeMayAsk(run.PermissionMode) {
		return nil
	}
	if _, custom := o.conf().CustomAgent(run.AgentKind); custom {
		return nil
	}
	settings, err := o.writeToolHook(ctx, h, run.ID, extra)
	if err != nil {
		o.log.Warn("claude tool hook: prepare", "run", run.ID, "err", err)
		return nil
	}
	return []string{"--settings=" + settings}
}

// writeToolHook writes run runID's hook and settings file and makes its
// record folder, and returns the settings file as the agent sees it. The file
// also holds extra.
func (o *Orchestrator) writeToolHook(ctx context.Context, h *host, runID string, extra map[string]any) (string, error) {
	dir, err := o.toolCallsDirOn(h, runID)
	if err != nil {
		return "", err
	}
	records := filepath.Join(dir, toolCallRecordsDir)
	if err := h.mkdirAll(ctx, records, 0o700); err != nil {
		return "", err
	}
	write := writePrivateFile
	if h.remote() {
		write = func(path string, data []byte) error { return h.writeFile(ctx, path, data, 0o600) }
	}
	agentDir := o.agentSidePathOn(ctx, h, dir)
	script := filepath.Join(agentDir, toolHookScript)
	if err := write(filepath.Join(dir, toolHookScript),
		[]byte(toolHookShell(runID, filepath.Join(agentDir, toolCallRecordsDir)))); err != nil {
		return "", err
	}
	raw, err := toolHookSettingsJSON("/bin/sh "+shellQuote(script), extra)
	if err != nil {
		return "", err
	}
	if err := write(filepath.Join(dir, toolHookSettings), raw); err != nil {
		return "", err
	}
	return filepath.Join(agentDir, toolHookSettings), nil
}

// toolHookShell is the hook: it copies its input to a new file of the
// record folder records, under a name that ends in ".json" only once the
// copy is complete, and fails the call when it cannot.
func toolHookShell(runID, records string) string {
	return "#!/bin/sh\n" +
		"# Generated by Delta Agent for run " + runID + ". Do not edit; the run's end removes it.\n" +
		"# Claude Code runs it before each MCP call (PreToolUse) and waits for it, so\n" +
		"# Delta Agent's approval rules can tell which tool an approval is for.\n" +
		"umask 077\n" +
		"f=$(mktemp " + shellQuote(records+"/call.XXXXXXXX") + ") && cat > \"$f\" && mv \"$f\" \"$f" + transcript.ClaudeRecordExt + "\" && exit 0\n" +
		"[ -n \"$f\" ] && rm -f \"$f\"\n" +
		"echo " + shellQuote(toolHookFailure) + " >&2\n" +
		"exit 2\n"
}

// toolHookSettingsJSON is the settings document that runs command before
// every MCP call, beside the settings in extra.
func toolHookSettingsJSON(command string, extra map[string]any) ([]byte, error) {
	type hook struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type matcher struct {
		Matcher string `json:"matcher"`
		Hooks   []hook `json:"hooks"`
	}
	doc := maps.Clone(extra)
	if doc == nil {
		doc = map[string]any{}
	}
	doc["hooks"] = map[string][]matcher{
		"PreToolUse": {{Matcher: toolHookMatcher, Hooks: []hook{{Type: "command", Command: command, Timeout: toolHookTimeout}}}},
	}
	return json.MarshalIndent(doc, "", "  ")
}

// claudeToolCalls reads the MCP calls recorded for a run (src) and removes
// the records of calls that ended.
func (o *Orchestrator) claudeToolCalls(ctx context.Context, src runLog) (transcript.ClaudeToolCalls, error) {
	if src.runner != "" {
		// The runner reads its run's records and removes those that ended.
		out, err := o.pendingOnRunner(ctx, src, runnerapi.PendingClaudeTools)
		return out.Claude, err
	}
	calls, err := transcript.ClaudePendingTools(ctx, src.path, src.session, src.calls)
	for _, name := range calls.Done {
		if filepath.Base(name) == name {
			_ = homefs.Remove(filepath.Join(src.calls, name))
		}
	}
	return calls, err
}

// sweepToolCalls removes the record folders of runs that ended, and prunes
// the records of live Claude runs whose calls ended: on this machine and on
// every connected runner that holds its runs' records. It first collects the
// plan usage a run reported in its folder (claude_run_usage.go).
func (o *Orchestrator) sweepToolCalls(ctx context.Context) {
	live := map[string]model.Run{}
	o.mu.Lock()
	for _, ar := range o.active {
		if ar.run.ID != "" {
			live[ar.run.ID] = ar.run
		}
	}
	o.mu.Unlock()
	defer o.forgetClaudeRunUsage(live)
	o.sweepToolCallsOn(ctx, o.localHost(), live)
	for _, rc := range o.connectedRunners() {
		if ctx.Err() != nil {
			return
		}
		if rc.facts != nil {
			o.sweepToolCallsOn(ctx, &host{o: o, rc: rc}, live)
		}
	}
}

// sweepToolCallsOn is sweepToolCalls for the record folders on machine h: in
// the home all tasks share, and in the homes of their own that live runs have.
func (o *Orchestrator) sweepToolCallsOn(ctx context.Context, h *host, live map[string]model.Run) {
	shared := []*host{h}
	if !h.remote() {
		shared = o.localHomes()
	}
	for _, h := range shared {
		o.sweepToolCallsIn(ctx, h, "", live)
	}
	for task, own := range o.toolCallHomes(h, live) {
		o.sweepToolCallsIn(ctx, own, task, live)
	}
}

// toolCallHomes are the tasks with a home of their own to sweep on machine h:
// those with a live run there, and those that had one at the last sweep, for
// the last thing that run wrote.
func (o *Orchestrator) toolCallHomes(h *host, live map[string]model.Run) map[string]*host {
	now := map[string]*host{}
	for _, run := range live {
		if run.RunnerID == h.runnerID() && run.Sandbox.OwnHome() {
			now[run.TaskID] = h.forRun(run)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	out := maps.Clone(now)
	for task, home := range o.toolHomes[h.runnerID()] {
		if out[task] == nil {
			// The connection is this sweep's.
			own := *h
			own.home = home
			out[task] = &own
		}
	}
	last := make(map[string]string, len(now))
	for task, own := range now {
		last[task] = own.home
	}
	if o.toolHomes == nil {
		o.toolHomes = map[string]map[string]string{}
	}
	o.toolHomes[h.runnerID()] = last
	return out
}

// sweepToolCallsIn sweeps the record folders in the home of h, which is that
// of task alone unless task is "". An agent writes in its own home, so a
// folder there counts only for a run of that task.
func (o *Orchestrator) sweepToolCallsIn(ctx context.Context, h *host, task string, live map[string]model.Run) {
	root, err := o.toolCallsRootOn(h)
	if err != nil {
		return
	}
	entries, err := h.readDir(ctx, root)
	if err != nil {
		return
	}
	for _, e := range entries {
		id := e.name
		if !e.dir || !safePathPartRE.MatchString(id) || ctx.Err() != nil {
			continue
		}
		if run, ok := live[id]; ok {
			if task != "" && run.TaskID != task {
				continue
			}
			src := o.runLogOf(run)
			if src.runner == h.runnerID() {
				o.collectClaudeRunUsage(ctx, h, filepath.Join(root, id), run)
			}
			if src.runner == h.runnerID() && src.kind == transcript.AgentClaude && src.calls != "" && hasOldRecordOn(ctx, h, src.calls) {
				rctx, cancel := context.WithTimeout(ctx, pendingReadTimeout)
				_, _ = o.claudeToolCalls(rctx, src)
				cancel()
			}
			continue
		}
		if o.st == nil {
			continue
		}
		run, err := o.st.GetRun(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if run != nil && task != "" && run.TaskID != task {
			continue
		}
		if run == nil || run.EndedAt != nil {
			if run != nil && run.RunnerID == h.runnerID() {
				// Its last answer may have come after the last sweep.
				o.collectClaudeRunUsage(ctx, h, filepath.Join(root, id), *run)
			}
			_ = h.remove(ctx, filepath.Join(root, id), true)
		}
	}
}

// hasOldRecordOn reports whether dir on machine h holds a record older than
// toolRecordsPruneAge.
func hasOldRecordOn(ctx context.Context, h *host, dir string) bool {
	entries, err := h.readDir(ctx, dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasSuffix(e.name, transcript.ClaudeRecordExt) && time.Since(e.modTime) > toolRecordsPruneAge {
			return true
		}
	}
	return false
}
