package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Requests the agent's log names. Three
// approvals cannot say on screen all a rule has to know:
//
//   - A command drawn on several lines (Claude's │ gutter, Codex's
//     continuation lines, OpenCode's wrapping) cannot say whether a line
//     break is a wrap or a newline of the command, so the parser reads only
//     the drawn lines (DialogRequest.Lines) and names no command.
//   - OpenCode's MCP approval names the tool "<server>_<tool>", which cannot
//     be split when either holds a "_", so the parser reads the name
//     (DialogRequest.Name) and names no server.
//   - Claude's MCP approval names the server and only a title made from the
//     tool's name, so the parser reads the title (DialogRequest.Title) and
//     names no tool. A rule for the whole server answers it as shown; only
//     one for some of the server's tools needs the tool named.
//
// The agent's own log does, or for Claude's MCP calls the record Delta Agent's
// hook makes of each before Claude asks (claude_tool_hook.go): each logs
// the call before it asks (transcript.PendingCommands,
// transcript.PendingTools, transcript.ClaudePendingTools). A rule may answer
// such a dialog only when the log of the run's current turn names it for
// certain, and the rule then matches what the log names, never the screen's
// text. The log is read again right before the keys go out.
//
// A command is named when exactly one command among the open shell calls
// not answered by a rule yet is one the lines show (prompt.ShowsCommand),
// and every open shell call is plain text: a shell call asks once. A tool is
// named when every open call the dialog's name could be names the same
// server and tool, and no open script picks its tools in a way the log does
// not show: an OpenCode script asks once for each call it makes, so a
// script a rule answered may ask again. A direct call (an MCP server with
// "codemode": false) is logged under the joined name too, and is split by
// the MCP servers the run's own OpenCode server has configured for its
// session (splitDirectTools, opencode_mcp.go); it asks once, so
// one a rule answered is not counted again. Claude's tool is named when
// every call recorded for the dialog's server that has not ended, and that
// a rule has not answered yet, is the same tool: a Claude MCP call asks
// once.
//
// A screen the log does not explain is never answered by a rule: a forged
// approval drawn by command output, a call the log cannot name (a script
// that builds its command or picks its tool at run time, too many subagents
// at work), or two pending calls the screen fits alike.

// pendingReadTimeout bounds one read of a run's log for its open calls.
const pendingReadTimeout = 2 * time.Second

// ruleConfirmRetries are the waits before each new read of the agent's log
// while it does not hold the dialog's call yet: an agent may draw its
// approval a moment before the call reaches its log. The dialog's notices
// are held meanwhile, and released to a person after the last.
var ruleConfirmRetries = []time.Duration{
	250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second,
}

var (
	// errNotLogged reports that no open call of the agent's log is one the
	// dialog shows (yet).
	errNotLogged = errors.New("no open call in the agent's log is the one the dialog shows")
	// errNotNamed reports a log that cannot name the dialog's request for
	// certain.
	errNotNamed = errors.New("the agent's log does not name one call for the dialog")
)

// needsLog reports a request the agent's log has to name before a rule may
// allow it, as the screen shows it: a command drawn on several lines, or an
// MCP tool named "<server>_<tool>".
func needsLog(r *model.DialogRequest) bool {
	switch {
	case r == nil:
		return false
	case r.Kind == model.DialogRequestCommand:
		return r.Command == "" && len(r.Lines) > 0
	case r.Kind == model.DialogRequestTool:
		return r.Name != "" && r.Server == ""
	}
	return false
}

// toolByLog reports Claude's MCP request as the screen shows it: a server
// and a title, the tool named only by the run's record of the call.
func toolByLog(r *model.DialogRequest) bool {
	return r != nil && r.Kind == model.DialogRequestTool && r.Title != "" && r.Tool == ""
}

// byLog reports a request the agent's log names more of than the screen
// shows: one it has to name (needsLog), or Claude's MCP tool (toolByLog).
func byLog(r *model.DialogRequest) bool {
	return needsLog(r) || toolByLog(r)
}

// asShown is r as the screen shows it, without what the agent's log named
// for it; r itself when the log names none of it.
func asShown(r *model.DialogRequest) *model.DialogRequest {
	switch {
	case r == nil:
		return nil
	case r.Kind == model.DialogRequestTool && r.Title != "" && r.Tool != "":
		out := *r
		out.Tool = ""
		return &out
	case r.Kind == model.DialogRequestCommand && len(r.Lines) > 0 && r.Command != "":
		out := *r
		out.Command = ""
		return &out
	case r.Kind == model.DialogRequestTool && r.Name != "" && (r.Server != "" || r.Tool != ""):
		out := *r
		out.Server, out.Tool = "", ""
		return &out
	}
	return r
}

// sameNamed reports whether two requests the agent's log named name the
// same command, or the same server and tool.
func sameNamed(a, b *model.DialogRequest) bool {
	return a.Kind == b.Kind && a.Command == b.Command && a.Server == b.Server && a.Tool == b.Tool
}

// runLog is where a run's native log is read, and the pane its agent runs
// in.
type runLog struct {
	kind, path, session string
	pane                string
	// calls is the folder of a Claude run's MCP call records.
	calls string
	// runner is the runner the run is on, whose machine holds the log and
	// the records; "" for this one.
	runner string
	// boxed is a run in a bubblewrap sandbox, whose processes are in
	// namespaces of their own.
	boxed bool
}

func (o *Orchestrator) runLogOf(run model.Run) runLog {
	src := runLog{kind: run.AgentKind, path: run.TranscriptPath, session: run.AgentSessionID, pane: run.PaneID, runner: run.RunnerID, boxed: o.runsInBox(run)}
	if run.AgentKind == transcript.AgentClaude {
		if run.RunnerID == "" {
			src.calls = o.toolCallRecordsOn(o.localHost().forRun(run), run.ID)
		} else if rc := o.runnerConn(run.RunnerID); rc != nil && rc.facts != nil {
			src.calls = o.toolCallRecordsOn((&host{o: o, rc: rc}).forRun(run), run.ID)
		}
	}
	return src
}

// runnerReadsLogs reports whether runner runnerID reads its runs' logs for
// the open calls an auto-answer rule needs: a connected runner with the
// machine operations.
func (o *Orchestrator) runnerReadsLogs(runnerID string) bool {
	rc := o.runnerConn(runnerID)
	return rc != nil && rc.facts != nil
}

// pendingOnRunner reads the open calls of a runner run's log on its runner
// (runnerapi.PathTranscriptPending). A log or records not there yet come
// back as transcript.ErrNoTranscript and transcript.ErrNoToolRecords.
func (o *Orchestrator) pendingOnRunner(ctx context.Context, src runLog, what string) (runnerapi.PendingResponse, error) {
	var out runnerapi.PendingResponse
	rc, err := o.runnerFor(src.runner)
	if err != nil {
		return out, err
	}
	err = rc.callWithin(ctx, pendingReadTimeout, runnerapi.PathTranscriptPending, runnerapi.PendingRequest{
		What: what, Kind: src.kind, Path: src.path, Session: src.session, Records: src.calls,
	}, &out)
	switch {
	case err == nil:
	case runnerapi.IsCode(err, runnerapi.CodeNoTranscript):
		err = fmt.Errorf("%w: %v", transcript.ErrNoTranscript, err)
	case runnerapi.IsCode(err, runnerapi.CodeNoToolRecords):
		err = fmt.Errorf("%w: %v", transcript.ErrNoToolRecords, err)
	}
	return out, err
}

// pendingCommands is transcript.PendingCommands for the run's log, read on
// the machine that holds it.
func (o *Orchestrator) pendingCommands(ctx context.Context, src runLog) ([]transcript.PendingCall, error) {
	if src.runner == "" {
		return transcript.PendingCommands(ctx, src.kind, src.path, src.session)
	}
	out, err := o.pendingOnRunner(ctx, src, runnerapi.PendingCommands)
	return out.Commands, err
}

// pendingTools is transcript.PendingTools for the run's log, read on the
// machine that holds it.
func (o *Orchestrator) pendingTools(ctx context.Context, src runLog) ([]transcript.PendingTool, error) {
	if src.runner == "" {
		return transcript.PendingTools(ctx, src.kind, src.path, src.session)
	}
	out, err := o.pendingOnRunner(ctx, src, runnerapi.PendingTools)
	return out.Tools, err
}

// openCalls is transcript.OpenCalls for the run's log, read on the machine
// that holds it. A runner from before it knew them refuses.
func (o *Orchestrator) openCalls(ctx context.Context, src runLog) ([]transcript.OpenCall, error) {
	if src.runner == "" {
		return transcript.OpenCalls(ctx, src.kind, src.path, src.session)
	}
	out, err := o.pendingOnRunner(ctx, src, runnerapi.PendingOpenCalls)
	return out.Open, err
}

// confirmWrapped names the command of a wrapped request from the open shell
// calls of the agent's current turn: the one command among the calls not
// answered by a rule yet that the request's lines show. It returns the
// request with that command, and the call that holds it (the first, when
// identical commands are open). A call whose command the log does not hold
// as text, or two different commands that fit the lines, make the request
// ambiguous.
func confirmWrapped(req *model.DialogRequest, calls []transcript.PendingCall, answered map[string]bool) (*model.DialogRequest, string, error) {
	if req.Kind != model.DialogRequestCommand || !needsLog(req) {
		return nil, "", fmt.Errorf("%w: the request is not a wrapped command", errNotNamed)
	}
	var match *transcript.PendingCall
	for i := range calls {
		c := &calls[i]
		if c.Unknown {
			return nil, "", fmt.Errorf("%w: call %s runs a command the log does not hold as text", errNotNamed, c.ID)
		}
		if answered[c.ID] || !prompt.ShowsCommand(req.Lines, c.Command) {
			continue
		}
		if match == nil {
			match = c
		} else if c.Command != match.Command {
			return nil, "", fmt.Errorf("%w: calls %s and %s both fit", errNotNamed, match.ID, c.ID)
		}
	}
	if match == nil {
		return nil, "", errNotLogged
	}
	out := *req
	out.Lines = slices.Clone(req.Lines)
	out.Command = match.Command
	return &out, match.ID, nil
}

// confirmTool names the server and the tool of an MCP request the dialog
// names "<server>_<tool>" from the open tool calls of the agent's current
// turn: every open call of that name not answered by a rule yet must name
// the same server and tool apart, and no open script may call tools the log
// does not name. Only a direct call counts as answered: a script asks once
// for each call it makes. It returns the request with them, the first call
// that names them, and whether that call is direct.
func confirmTool(req *model.DialogRequest, calls []transcript.PendingTool, answered map[string]bool) (*model.DialogRequest, string, bool, error) {
	if req.Kind != model.DialogRequestTool || !needsLog(req) {
		return nil, "", false, fmt.Errorf("%w: the request is not a tool the dialog names whole", errNotNamed)
	}
	var match *transcript.PendingTool
	for i := range calls {
		c := &calls[i]
		switch {
		case c.Unknown:
			return nil, "", false, fmt.Errorf("%w: call %s runs a script whose tool calls the log does not name", errNotNamed, c.ID)
		case c.Name != req.Name || c.Direct && answered[c.ID]:
			continue
		case c.Server == "":
			return nil, "", false, fmt.Errorf("%w: call %s is named %s, which the log does not split either", errNotNamed, c.ID, c.Name)
		case match == nil:
			match = c
		case c.Server != match.Server || c.Tool != match.Tool:
			return nil, "", false, fmt.Errorf("%w: calls %s and %s split %s differently", errNotNamed, match.ID, c.ID, req.Name)
		}
	}
	if match == nil {
		return nil, "", false, errNotLogged
	}
	if !mcpNameRE.MatchString(match.Server) || !mcpNameRE.MatchString(match.Tool) {
		return nil, "", false, fmt.Errorf("%w: call %s names a tool no rule can name", errNotNamed, match.ID)
	}
	out := *req
	out.Server, out.Tool = match.Server, match.Tool
	return &out, match.ID, match.Direct, nil
}

// splitDirectTools names the server and the tool of each direct call in
// calls that OpenCode logged as name, its "<server>_<tool>", by the MCP
// servers the run's OpenCode server has configured for the call's session
// (transcript.SplitOpenCodeTool): exactly one of them must start the name.
// It fails when a direct call of that name not answered by a rule yet
// cannot be split so, and reads nothing when an open script already leaves
// the request unnamed.
func (o *Orchestrator) splitDirectTools(src runLog, name string, calls []transcript.PendingTool, answered map[string]bool) ([]transcript.PendingTool, error) {
	if slices.ContainsFunc(calls, func(c transcript.PendingTool) bool { return c.Unknown }) {
		return calls, nil
	}
	var direct []int
	for i, c := range calls {
		if !c.Direct || c.Name != name || c.Server != "" || answered[c.ID] {
			continue
		}
		if c.Dir == "" {
			return nil, fmt.Errorf("%w: call %s is named %s and its session has no directory", errNotNamed, c.ID, name)
		}
		direct = append(direct, i)
	}
	if len(direct) == 0 {
		return calls, nil
	}
	ctx, cancel := context.WithTimeout(o.schedCtx, opencodeMCPTimeout)
	defer cancel()
	out := slices.Clone(calls)
	servers := map[string][]string{}
	for _, i := range direct {
		c := &out[i]
		list, read := servers[c.Dir]
		if !read {
			var err error
			if list, err = o.opencodeMCPServers(ctx, src, c.Dir); err != nil {
				return nil, fmt.Errorf("%w: call %s is named %s, and the run's MCP servers could not be read: %v", errNotNamed, c.ID, name, err)
			}
			servers[c.Dir] = list
		}
		server, tool, ok := transcript.SplitOpenCodeTool(name, list)
		if !ok {
			return nil, fmt.Errorf("%w: call %s is named %s, which not exactly one of the run's %d MCP servers starts", errNotNamed, c.ID, name, len(list))
		}
		c.Server, c.Tool = server, tool
	}
	return out, nil
}

// confirmClaudeTool names the tool of Claude's MCP request from the MCP
// calls recorded for the run that have not ended: every call of the
// dialog's server not answered by a rule yet must be the same tool, and
// every record must be read. It returns the request with that tool, and
// the first call that names it.
func confirmClaudeTool(req *model.DialogRequest, calls []transcript.PendingTool, answered map[string]bool) (*model.DialogRequest, string, error) {
	if !toolByLog(req) {
		return nil, "", fmt.Errorf("%w: the request is not Claude's MCP tool", errNotNamed)
	}
	// Claude's name for the server's tools, which another server's may
	// start with ("a" and "a__b").
	prefix := transcript.ClaudeToolName(req.Server, "")
	var match *transcript.PendingTool
	for i := range calls {
		c := &calls[i]
		switch {
		case c.Unknown:
			return nil, "", fmt.Errorf("%w: the record of call %s cannot be read", errNotNamed, c.ID)
		case !strings.HasPrefix(c.Name, prefix):
			continue
		case c.Server == "":
			return nil, "", fmt.Errorf("%w: the record of call %s does not name the server of %s", errNotNamed, c.ID, c.Name)
		case c.Server != req.Server:
			if transcript.ClaudeToolName(c.Server, "") == prefix {
				return nil, "", fmt.Errorf("%w: the servers %s and %s name their tools alike", errNotNamed, c.Server, req.Server)
			}
			continue
		case answered[c.ID]:
			continue
		case match == nil:
			match = c
		case c.Tool != match.Tool:
			return nil, "", fmt.Errorf("%w: calls %s and %s are different tools of %s", errNotNamed, match.ID, c.ID, req.Server)
		}
	}
	if match == nil {
		return nil, "", errNotLogged
	}
	if !mcpNameRE.MatchString(match.Tool) {
		return nil, "", fmt.Errorf("%w: call %s names a tool no rule can name", errNotNamed, match.ID)
	}
	out := *req
	out.Tool = match.Tool
	return &out, match.ID, nil
}

// confirmRequest reads the open calls of a run's log and names the request
// req, as the screen shows it, from them (confirmWrapped, confirmTool,
// confirmClaudeTool). It returns the request so named, the call that names
// it, and whether that call asks once (a shell call, a direct tool call,
// Claude's MCP call), so that once a rule answered it no rule answers it
// again. A log not found yet counts as one without the call; a Claude run
// without records of its MCP calls cannot name one.
func (o *Orchestrator) confirmRequest(src runLog, req *model.DialogRequest, answered map[string]bool) (*model.DialogRequest, string, bool, error) {
	ctx, cancel := context.WithTimeout(o.schedCtx, pendingReadTimeout)
	defer cancel()
	switch req.Kind {
	case model.DialogRequestCommand:
		calls, err := o.pendingCommands(ctx, src)
		if err != nil {
			return nil, "", false, logReadError(err)
		}
		named, call, err := confirmWrapped(req, calls, answered)
		return named, call, true, err
	case model.DialogRequestTool:
		if src.kind == transcript.AgentClaude {
			calls, err := o.claudeToolCalls(ctx, src)
			if err != nil {
				return nil, "", false, fmt.Errorf("%w: read the run's MCP call records: %v", errNotNamed, err)
			}
			named, call, err := confirmClaudeTool(req, calls.Open, answered)
			return named, call, true, err
		}
		calls, err := o.pendingTools(ctx, src)
		if err != nil {
			return nil, "", false, logReadError(err)
		}
		if calls, err = o.splitDirectTools(src, req.Name, calls, answered); err != nil {
			return nil, "", false, err
		}
		return confirmTool(req, calls, answered)
	}
	return nil, "", false, fmt.Errorf("%w: the log names no %s request", errNotNamed, req.Kind)
}

// logReadError is what a failed read of the agent's log means for the
// request it was to name.
func logReadError(err error) error {
	if errors.Is(err, transcript.ErrNoTranscript) {
		return fmt.Errorf("%w: %v", errNotLogged, err)
	}
	return fmt.Errorf("%w: read the agent's log: %v", errNotNamed, err)
}

// recheckRequest reads the agent's log again for a request a rule claimed
// from it, right before the rule answers, and returns the call that names
// it. It fails unless the log still names the same request. A command's
// call, a tool's direct call, or Claude's MCP call, then counts as
// answered, as each asks once; a script's does not, as an OpenCode script
// asks once for each tool call it makes.
func (o *Orchestrator) recheckRequest(taskID, runID string, req *model.DialogRequest) (string, error) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return "", errRuleDialogGone
	}
	src, answered := o.runLogOf(ar.run), maps.Clone(ar.ruleCalls)
	o.mu.Unlock()

	named, call, once, err := o.confirmRequest(src, asShown(req), answered)
	if err != nil {
		return "", fmt.Errorf("the agent's log no longer names the request: %w", err)
	}
	if !sameNamed(named, req) {
		return "", fmt.Errorf("%w: the agent's log names another %s now", errNotNamed, req.Kind)
	}
	if !once {
		return call, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok = o.active[taskID]; !ok || ar.run.ID != runID {
		return "", errRuleDialogGone
	}
	if ar.ruleCalls == nil {
		ar.ruleCalls = map[string]bool{}
	}
	ar.ruleCalls[call] = true
	return call, nil
}

// withRequest is d with req as its request, d itself when req is its own.
func withRequest(d *model.Dialog, req *model.DialogRequest) *model.Dialog {
	if d == nil || req == d.Request {
		return d
	}
	out := *d
	out.Request = req
	return &out
}

// shownDialog is the dialog to cache for a run: next, with the request its
// rule's claim named, or with the one the agent's log named earlier for the
// same dialog. A rule still reads the log again for each claim.
func shownDialog(prev, next *model.Dialog, claim *ruleClaim) *model.Dialog {
	switch {
	case next == nil:
		return nil
	case claim != nil && claim.folderTrust == nil && claim.dialog.ID == next.ID:
		return withRequest(next, claim.dialog.Request)
	case prev != nil && prev.ID == next.ID && byLog(next.Request) &&
		prev.Request != nil && prev.Request.Kind == next.Request.Kind && !byLog(prev.Request) &&
		asShown(prev.Request) != prev.Request:
		return withRequest(next, prev.Request)
	}
	return next
}

// holdForLog marks d of a run as waiting for the agent's log to name its
// request, and holds its notices meanwhile. It reports false when the run
// is gone.
func (o *Orchestrator) holdForLog(taskID, runID string, d *model.Dialog) bool {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	ok = ok && ar.run.ID == runID && !o.closed
	if ok {
		ar.ruleConfirming = d.ID
	}
	o.mu.Unlock()
	if ok {
		o.holdDialogNotices(taskID, runID, d)
	}
	return ok
}

// holdDialogNotices marks the notices of dialog d of a run as sent now, so
// a needs_input notice waiting for d sends nothing (awaitNoticeDialog).
// Unlike claimNotice it moves a mark already set, which a transition made
// after it would not take as its own.
func (o *Orchestrator) holdDialogNotices(taskID, runID string, d *model.Dialog) {
	now := time.Now()
	o.webhookMu.Lock()
	defer o.webhookMu.Unlock()
	if o.webhookSeen == nil {
		o.webhookSeen = make(map[string]noticeMark)
	}
	for _, scope := range []noticeScope{noticeChannels, noticeDesktop} {
		o.webhookSeen[dialogNoticeKey(scope, taskID, runID, d)] = noticeMark{at: now, ttl: dialogNoticeTTL}
	}
}

// confirmLater reads the agent's log again for dialog d, whose call it did
// not hold yet, while the task still waits on d. Its notices stay held: a
// rule answers d once the log names a request it allows, else a person is
// notified of d after the last read, and no rule tries d again until it
// leaves the screen (ruleFailed).
func (o *Orchestrator) confirmLater(taskID, runID, projectID string, d *model.Dialog) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	o.ruleAnswerWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.ruleAnswerWG.Done()
		claim, outcome := o.retryConfirm(taskID, runID, projectID, d)

		var title string
		var current bool
		o.mu.Lock()
		ar, ok := o.active[taskID]
		if ok && ar.run.ID == runID {
			if ar.ruleConfirming == d.ID {
				ar.ruleConfirming = ""
			}
			title = ar.task.Title
			current = !o.closed && !ar.answering && ar.dialog != nil && ar.dialog.ID == d.ID &&
				ar.task.Status == model.TaskNeedsInput
			if current && outcome == ruleNone {
				// Left to a person: a later read of the same dialog (the
				// sweep's) does not hold or notify it again.
				ar.ruleFailed = d.ID
			}
		}
		o.mu.Unlock()
		switch outcome {
		case ruleClaimed:
			o.startRuleAnswer(taskID, runID, claim)
			return
		case ruleBusy:
			return
		}
		o.forgetDialogNotice(taskID, runID, d)
		if current {
			o.log.Info("dialog: request the agent's log did not name left to a person", "task", taskID, "dialog", d.ID)
			o.notifyNewDialog(taskID, runID, title, d)
		}
	}()
}

// retryConfirm runs confirmLater's reads. It returns ruleNone when the task
// stopped waiting on d or the log never named its request.
func (o *Orchestrator) retryConfirm(taskID, runID, projectID string, d *model.Dialog) (*ruleClaim, ruleOutcome) {
	for _, wait := range ruleConfirmRetries {
		if sleepCtx(o.schedCtx, wait) != nil {
			return nil, ruleBusy
		}
		o.mu.Lock()
		ar, ok := o.active[taskID]
		waiting := ok && ar.run.ID == runID && !o.closed && !ar.answering &&
			ar.dialog != nil && ar.dialog.ID == d.ID && ruleCandidateLocked(ar, ar.dialog, false)
		o.mu.Unlock()
		if !waiting {
			return nil, ruleNone
		}
		// A transition made since the hold began waits for its own mark.
		o.holdDialogNotices(taskID, runID, d)
		claim, outcome := o.claimRule(taskID, runID, projectID, d, claimRetry)
		if outcome != ruleConfirming {
			return claim, outcome
		}
	}
	return nil, ruleNone
}
