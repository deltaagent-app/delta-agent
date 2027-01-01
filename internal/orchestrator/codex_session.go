package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/codexbridge"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A Codex run with model.TransportAppServer is driven over the messages of
// `codex app-server`. A bridge (internal/codexbridge) runs app-server in the
// run's pane and serves a private socket; the session here is the server's
// end of it. The pane, and so the agent, outlives this server: a new one
// connects again and reads from the bridge where the agent is.
//
// Everything else of a run stays as it is. The router answers AgentGet for
// these runs from the session and refuses what would read or type into the
// terminal, and the session feeds the same status events the runtime sends
// for other runs.

const (
	codexBridgeDirName = "bridge"
	// codexCallTimeout bounds one call of app-server. Starting a thread
	// starts the MCP servers of the run too.
	codexCallTimeout = 60 * time.Second
	// codexDialPoll is the wait between attempts to connect.
	codexDialPoll = 100 * time.Millisecond
	// codexAttachTimeout is how long a server that restarted tries to reach
	// the bridge of a run.
	codexAttachTimeout = 5 * time.Second
	// codexReviewer has a person, not Codex itself, answer what it asks,
	// whatever the user's own configuration says.
	codexReviewer = "user"
)

var (
	errNoScreen = conflict("this run has no terminal app: Codex runs over structured messages, so there is no screen to read or type into")
	errNoCodex  = conflict("the connection to this task's Codex is gone")
)

// msgAppServerRunner says why a run does not use the structured route
// although the setting is on.
var msgAppServerRunner = i18n.Define("server.status.appServerRunner",
	"Codex runs in its terminal app: driving it over structured messages works only on this server's own machine for now.",
	"Status line in a task's conversation when a run starts on a remote runner while the setting agents.codex_app_server is on.")

// runTransport is the transport of a new run of task (model.Run.Transport).
func (o *Orchestrator) runTransport(task model.Task, kind string) string {
	if !o.conf().Agents.CodexAppServer || kind != transcript.AgentCodex || task.RunnerID != "" {
		return ""
	}
	if _, custom := o.conf().CustomAgent(kind); custom {
		return ""
	}
	return model.TransportAppServer
}

// codexLaunch is a run's terminal arguments in the terms of app-server.
type codexLaunch struct {
	Args     []string // for app-server itself: -c settings
	Resume   string
	Model    string
	Sandbox  string // as -s takes it; "" is the user's own setting
	Approval string // as -a takes it; "" likewise
}

// codexLaunchOf translates the arguments of the terminal app. One it does not
// know fails the start: it might be what confines the run.
func codexLaunchOf(args []string) (codexLaunch, error) {
	var l codexLaunch
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == codexNoDaemonFlag {
			continue
		}
		i++
		if i >= len(args) {
			return l, fmt.Errorf("codex app-server: argument %q is not known here", arg)
		}
		switch arg {
		case "resume":
			l.Resume = args[i]
		case "-c":
			l.Args = append(l.Args, "-c", args[i])
		case "-m":
			l.Model = args[i]
		case "-s":
			l.Sandbox = args[i]
		case "-a":
			l.Approval = args[i]
		default:
			return l, fmt.Errorf("codex app-server: argument %q is not known here", arg)
		}
	}
	return l, nil
}

// codexPolicy is what every turn of a run may do. It goes along with each
// turn: a thread started with write access makes Codex record the folder as
// trusted in the user's configuration, which nobody asked for.
type codexPolicy struct {
	Sandbox  map[string]any  `json:"sandbox"`
	Approval json.RawMessage `json:"approval,omitempty"`
}

// codexConfig is the part of Codex's effective configuration a run without a
// permission mode of its own goes by.
type codexConfig struct {
	SandboxMode        string          `json:"sandbox_mode"`
	ApprovalPolicy     json.RawMessage `json:"approval_policy"`
	DefaultPermissions json.RawMessage `json:"default_permissions"`
	Workspace          struct {
		WritableRoots   []string `json:"writable_roots"`
		Network         bool     `json:"network_access"`
		ExcludeTmpdir   bool     `json:"exclude_tmpdir_env_var"`
		ExcludeSlashTmp bool     `json:"exclude_slash_tmp"`
	} `json:"sandbox_workspace_write"`
	Projects map[string]struct {
		Trust string `json:"trust_level"`
	} `json:"projects"`
}

// codexPolicyOf is the policy of a launch under cfg. Where neither names a
// sandbox it is Codex's own default: writing in a folder the user trusts
// (one of folders), reading anywhere else.
func codexPolicyOf(l codexLaunch, cfg codexConfig, folders ...string) (codexPolicy, error) {
	var p codexPolicy
	mode := l.Sandbox
	if mode == "" {
		if raw := string(cfg.DefaultPermissions); raw != "" && raw != "null" {
			return p, errors.New("Codex's own setting default_permissions cannot be carried over to codex app-server: choose a permission mode for the task")
		}
		mode = cfg.SandboxMode
	}
	if mode == "" {
		mode = "read-only"
		for _, folder := range folders {
			if cfg.Projects[folder].Trust == "trusted" {
				mode = "workspace-write"
			}
		}
	}
	switch mode {
	case "read-only":
		p.Sandbox = map[string]any{"type": "readOnly", "networkAccess": false}
	case "workspace-write":
		w := cfg.Workspace
		roots := w.WritableRoots
		if roots == nil {
			roots = []string{}
		}
		p.Sandbox = map[string]any{
			"type": "workspaceWrite", "writableRoots": roots, "networkAccess": w.Network,
			"excludeTmpdirEnvVar": w.ExcludeTmpdir, "excludeSlashTmp": w.ExcludeSlashTmp,
		}
	case "danger-full-access":
		p.Sandbox = map[string]any{"type": "dangerFullAccess"}
	default:
		return p, fmt.Errorf("codex app-server: sandbox mode %q is not known here", mode)
	}
	p.Approval = cfg.ApprovalPolicy
	if l.Approval != "" {
		p.Approval, _ = json.Marshal(l.Approval)
	}
	if string(p.Approval) == "null" {
		p.Approval = nil
	}
	return p, nil
}

// codexKept is what the bridge keeps for a server that connects later.
type codexKept struct {
	Policy codexPolicy `json:"policy"`
	Pages  *codexPages `json:"pages,omitempty"`
}

// codexFiles are a run's files of the bridge.
type codexFiles struct{ spec, socket, exit string }

func (o *Orchestrator) codexFilesOf(runID string) codexFiles {
	base := filepath.Join(o.localHost().dataDir(), codexBridgeDirName, fsSafe(runID))
	return codexFiles{spec: base + ".json", socket: base + ".sock", exit: base + ".exit"}
}

func (f codexFiles) remove() {
	for _, path := range []string{f.spec, f.socket, f.exit} {
		_ = os.Remove(path)
	}
}

// cleanCodexBridges removes the files of runs that ended while no server ran.
func (o *Orchestrator) cleanCodexBridges(active []model.Run) {
	dir := filepath.Dir(o.codexFilesOf("x").spec)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		if !slices.ContainsFunc(active, func(r model.Run) bool { return fsSafe(r.ID) == id }) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// codexSession is the live connection to one run's agent.
type codexSession struct {
	o           *Orchestrator
	taskID      string
	runID       string
	name        string
	paneID      string
	workspaceID string
	files       codexFiles

	ctx    context.Context // ends with the session
	cancel context.CancelFunc
	// poke has the watch look again.
	poke  chan struct{}
	watch sync.Once

	// answerMu keeps two answers to one request of several questions apart.
	answerMu sync.Mutex

	mu     sync.Mutex
	client *codexbridge.Client
	kept   codexKept
	// gone is set once the agent has ended, and says how.
	gone error
	// sending holds back an idle status while a turn is being started: it
	// is the one from before.
	sending int
	// noted is the last ended turn whose error was recorded.
	noted string
	// status and asked are what was last reported to the orchestrator.
	status, asked string
}

func (o *Orchestrator) newCodexSession(run model.Run) *codexSession {
	s := &codexSession{
		o: o, taskID: run.TaskID, runID: run.ID, name: run.AgentName, paneID: run.PaneID,
		workspaceID: run.WorkspaceID, files: o.codexFilesOf(run.ID), poke: make(chan struct{}, 1),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	o.codexMu.Lock()
	defer o.codexMu.Unlock()
	if o.codexSessions == nil {
		o.codexSessions = map[string]*codexSession{}
	}
	o.codexSessions[s.paneID] = s
	o.codexSessions[s.name] = s
	return s
}

// codexSession is the session whose pane or agent name target is, or nil.
func (o *Orchestrator) codexSession(target string) *codexSession {
	if target == "" {
		return nil
	}
	o.codexMu.Lock()
	defer o.codexMu.Unlock()
	return o.codexSessions[target]
}

// dropCodexSessions ends the sessions match picks and removes their files.
// The agents are not touched: closing their pane ends them.
func (o *Orchestrator) dropCodexSessions(match func(*codexSession) bool) {
	o.codexMu.Lock()
	var dropped []*codexSession
	for key, s := range o.codexSessions {
		if match(s) {
			delete(o.codexSessions, key)
			if !slices.Contains(dropped, s) {
				dropped = append(dropped, s)
			}
		}
	}
	o.codexMu.Unlock()
	for _, s := range dropped {
		s.close()
		s.files.remove()
	}
}

// closeCodexSessions lets go of every agent at shutdown. They go on, and the
// next server finds them by their files.
func (o *Orchestrator) closeCodexSessions() {
	o.codexMu.Lock()
	sessions := o.codexSessions
	o.codexSessions = nil
	o.codexMu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

func (s *codexSession) close() {
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		s.client.Close()
	}
}

// connect dials the bridge until it answers ready, ctx ends or the agent
// turns out to have ended. starting allows for a bridge that is not there yet.
func (s *codexSession) connect(ctx context.Context, starting bool) error {
	for {
		c, err := codexbridge.Dial(ctx, s.files.socket)
		if err == nil {
			if err = awaitCodexReady(ctx, c); err == nil {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.ctx.Err() != nil {
					c.Close()
					return s.ctx.Err()
				}
				s.client = c
				return nil
			}
			c.Close()
		}
		if how, rerr := os.ReadFile(s.files.exit); rerr == nil {
			return s.ended(string(how))
		}
		missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
		if missing && !starting {
			return s.ended("its bridge is gone")
		}
		if serr := sleepCtx(ctx, codexDialPoll); serr != nil {
			return fmt.Errorf("connect to codex app-server: %w", err)
		}
	}
}

func awaitCodexReady(ctx context.Context, c *codexbridge.Client) error {
	for {
		switch st := c.State(); {
		case st.Exited:
			return errors.New(st.Exit)
		case st.Ready:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.Done():
			if st := c.State(); st.Exited {
				return errors.New(st.Exit)
			}
			return codexbridge.ErrClosed
		case <-c.Changed():
		}
	}
}

// ended records that the agent is gone, and how. Its last words can hold
// anything, so secrets are masked in them here, once.
func (s *codexSession) ended(how string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	how = s.o.maskerForTask(ctx, s.taskID).Mask(how)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone == nil {
		s.gone = errors.New(strings.TrimSpace(how))
	}
	return s.gone
}

// state is where the agent is, or an error once it has ended.
func (s *codexSession) state() (codexbridge.State, error) {
	s.mu.Lock()
	c, gone := s.client, s.gone
	s.mu.Unlock()
	if gone != nil {
		return codexbridge.State{}, gone
	}
	if c == nil {
		return codexbridge.State{}, nil
	}
	st := c.State()
	if st.Exited {
		return st, s.ended(st.Exit)
	}
	return st, nil
}

func (s *codexSession) conn() (*codexbridge.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone != nil {
		return nil, s.gone
	}
	if s.client == nil {
		return nil, errNoCodex
	}
	return s.client, nil
}

// asks is the oldest request a person has to answer, nil for none.
func (s *codexSession) asks(st codexbridge.State) *codexAsk {
	s.mu.Lock()
	pages := s.kept.Pages
	s.mu.Unlock()
	for _, req := range st.Requests {
		if ask := codexAskOf(req, pages); ask != nil {
			return ask
		}
	}
	return nil
}

func codexStatus(st codexbridge.State, ask *codexAsk) string {
	switch {
	case st.Thread == "":
		return "unknown"
	case ask != nil:
		return "blocked"
	case st.Turn != "" || st.Active:
		return "working"
	}
	return "idle"
}

// agent is the run's agent as the runtime would report it.
func (s *codexSession) agent() (*herdr.Agent, error) {
	st, err := s.state()
	if err != nil {
		return nil, &herdr.APIError{Code: "agent_not_found", Message: err.Error()}
	}
	a := &herdr.Agent{
		Agent: transcript.AgentCodex, AgentStatus: codexStatus(st, s.asks(st)),
		PaneID: s.paneID, WorkspaceID: s.workspaceID,
	}
	if st.Thread != "" {
		a.Session = &herdr.AgentSession{Source: "app-server", Agent: transcript.AgentCodex, Kind: "id", Value: st.Thread}
	}
	return a, nil
}

// found is the agent as a start or a reconcile finds it. They take its status
// from here, so the watch reports only what changes after.
func (s *codexSession) found() (*herdr.Agent, error) {
	st, err := s.state()
	if err != nil {
		return nil, err
	}
	ask := s.asks(st)
	s.mu.Lock()
	if s.status, s.asked = codexStatus(st, ask), ""; ask != nil {
		s.asked = ask.dialog.ID
	}
	s.mu.Unlock()
	return s.agent()
}

// startWatch follows the agent from now on. The run is registered by then.
func (s *codexSession) startWatch() {
	s.watch.Do(func() { go s.follow() })
}

// follow reports what the agent does until the session or the agent ends. An
// agent that ended by itself is the sweep's to fail, at once.
func (s *codexSession) follow() {
	for {
		c, err := s.conn()
		if err != nil {
			break
		}
		select {
		case <-s.ctx.Done():
			return
		case <-c.Changed():
			s.observe(c)
		case <-s.poke:
			s.observe(c)
		case <-c.Done():
			if _, err := s.state(); err != nil {
				break
			}
			// The connection broke, not the agent, unless its bridge is gone.
			if err := s.connect(s.ctx, false); err != nil && s.ctx.Err() == nil {
				_ = s.ended("the connection was lost")
			}
		}
	}
	if s.ctx.Err() == nil {
		_, err := s.state()
		s.o.log.Warn("codex app-server ended", "task", s.taskID, "run", s.runID, "err", err)
		s.o.kickSweep()
	}
}

// observe reports what changed: the agent's status, a new question, and a
// turn that failed.
func (s *codexSession) observe(c *codexbridge.Client) {
	ctx, cancel := context.WithTimeout(s.ctx, codexCallTimeout)
	defer cancel()
	st, err := s.state()
	if err != nil {
		return
	}
	for _, req := range st.Requests {
		if codexAskOf(req, nil) == nil {
			// Left open it would hold the turn for ever.
			s.o.log.Warn("codex app-server: refused a request this version cannot show", "task", s.taskID, "method", req.Method)
			if err := c.Refuse(ctx, req.ID, "Delta Agent cannot answer "+req.Method); err != nil {
				s.o.log.Debug("codex app-server: refuse", "task", s.taskID, "err", err)
			}
		}
	}
	s.noteFailedTurn(ctx, st.Last)

	ask := s.asks(st)
	status, asked := codexStatus(st, ask), ""
	if ask != nil {
		asked = ask.dialog.ID
	}
	s.mu.Lock()
	if (s.sending > 0 && status == "idle") || (status == s.status && asked == s.asked) {
		s.mu.Unlock()
		return
	}
	s.status, s.asked = status, asked
	s.mu.Unlock()
	s.o.onAgentStatus(ctx, herdr.AgentStatusEvent{
		PaneID: s.paneID, WorkspaceID: s.workspaceID, Agent: transcript.AgentCodex, AgentStatus: status,
	})
}

func (s *codexSession) noteFailedTurn(ctx context.Context, last *codexbridge.Turn) {
	if last == nil {
		return
	}
	s.mu.Lock()
	known := s.noted == last.ID
	s.noted = last.ID
	s.mu.Unlock()
	if known || last.Status != "failed" {
		return
	}
	text := s.o.maskerForTask(ctx, s.taskID).Mask(last.Error)
	if last.ErrorKind == "usageLimitExceeded" {
		s.o.markUsageLimitedRun(ctx, s.taskID, s.runID, "app_server", clipText(text, turnErrorBytes))
	}
	s.o.timeline(ctx, s.taskID, s.runID, "turn.error", map[string]any{
		"error": clipText(text, turnErrorBytes), "kind": last.ErrorKind,
	})
}

// codexTurnError is the error the last turn of a structured run ended with,
// "" for none.
func (o *Orchestrator) codexTurnError(ctx context.Context, run model.Run, projectID string) string {
	s := o.codexSession(run.PaneID)
	if s == nil {
		return ""
	}
	st, err := s.state()
	if err != nil || st.Last == nil || st.Last.Status != "failed" {
		return ""
	}
	return o.maskedTurnError(ctx, projectID, st.Last.Error)
}

// codexRoute drives Codex over app-server. Its session is made by start, or
// by attachCodexSession after a restart.
type codexRoute struct{ o *Orchestrator }

func (r codexRoute) session(target string) (*codexSession, error) {
	if s := r.o.codexSession(target); s != nil {
		return s, nil
	}
	return nil, errNoCodex
}

func (r codexRoute) start(ctx context.Context, l agentLaunch) (*herdr.Agent, error) {
	launch, err := codexLaunchOf(l.params.Args)
	if err != nil {
		return nil, err
	}
	s := r.o.newCodexSession(l.run)
	ctx, cancel := context.WithTimeout(ctx, agentReadyTimeout)
	defer cancel()
	if err := s.launch(ctx, l, launch.Args); err != nil {
		return nil, err
	}
	if err := s.openThread(ctx, launch, workspaceCwd(l.task, l.run), l.task.RepoPath); err != nil {
		return nil, err
	}
	return s.found()
}

// launch types the bridge into the pane and connects to it.
func (s *codexSession) launch(ctx context.Context, l agentLaunch, args []string) error {
	if err := codexbridge.CheckSocketPath(s.files.socket); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the delta-agent binary for the Codex bridge: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	command := s.o.agentStartBinary(l.run.AgentKind, l.scope)
	if l.scope != nil {
		// By its full path: what the pane's shell makes of the name decides
		// nothing, and without the wrapper the start fails.
		command = filepath.Join(l.scope.Dir, filepath.Base(command))
	}
	version := s.o.build.Version
	if version == "" {
		version = "dev"
	}
	spec, err := json.Marshal(codexbridge.Spec{
		Version: codexbridge.Version, Socket: s.files.socket, Exit: s.files.exit, Command: command,
		// Codex offers its question tool outside plan mode only with this
		// feature on.
		Args:       append([]string{"app-server", "-c", "features.default_mode_request_user_input=true"}, args...),
		ClientName: "delta_agent", ClientTitle: "Delta Agent", ClientVersion: version,
	})
	if err != nil {
		return err
	}
	if err := l.host.writeFile(ctx, s.files.spec, spec, 0o600); err != nil {
		return fmt.Errorf("write the Codex bridge's description: %w", err)
	}
	// A line typed before the shell reads its terminal can be lost.
	s.o.paneShell(ctx, s.paneID)
	line := shellQuote(self) + " " + codexbridge.Subcommand + " --spec " + shellQuote(s.files.spec)
	if err := s.o.client().PaneRun(ctx, s.paneID, line); err != nil {
		return fmt.Errorf("start the Codex bridge: %w", err)
	}
	return s.connect(ctx, true)
}

// openThread starts the conversation, or opens the one to resume. It starts
// read-only and never leaves it to Codex who approves: what a turn may do
// goes along with the turn. An answer that says otherwise fails the start.
func (s *codexSession) openThread(ctx context.Context, l codexLaunch, cwd, repo string) error {
	c, err := s.conn()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, codexCallTimeout)
	defer cancel()
	var cfg struct {
		Config codexConfig `json:"config"`
	}
	if err := c.Call(ctx, "config/read", map[string]any{"cwd": cwd, "includeLayers": false}, &cfg); err != nil {
		return fmt.Errorf("read Codex's configuration: %w", err)
	}
	policy, err := codexPolicyOf(l, cfg.Config, cwd, repo)
	if err != nil {
		return err
	}
	if err := s.keep(ctx, c, codexKept{Policy: policy}); err != nil {
		return err
	}
	method := "thread/start"
	params := map[string]any{"cwd": cwd, "sandbox": "read-only", "approvalsReviewer": codexReviewer}
	if l.Model != "" {
		params["model"] = l.Model
	}
	if policy.Approval != nil {
		params["approvalPolicy"] = policy.Approval
	}
	if l.Resume != "" {
		method = "thread/resume"
		params["threadId"], params["excludeTurns"] = l.Resume, true
	}
	var got struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Reviewer string `json:"approvalsReviewer"`
		Approval any    `json:"approvalPolicy"`
		Sandbox  struct {
			Type string `json:"type"`
		} `json:"sandbox"`
	}
	if err := c.Call(ctx, method, params, &got); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	var wanted any
	if policy.Approval != nil {
		_ = json.Unmarshal(policy.Approval, &wanted)
	}
	wantName, named := wanted.(string)
	switch {
	case got.Thread.ID == "":
		return fmt.Errorf("%s: Codex named no conversation", method)
	case l.Resume != "" && got.Thread.ID != l.Resume:
		return fmt.Errorf("%s: Codex opened another conversation than %s", method, l.Resume)
	case got.Sandbox.Type != "readOnly":
		return fmt.Errorf("%s: Codex did not take the sandbox (it uses %q)", method, got.Sandbox.Type)
	case got.Reviewer != codexReviewer:
		return fmt.Errorf("%s: Codex would let %q answer its requests instead of a person", method, got.Reviewer)
	case named && got.Approval != wantName:
		return fmt.Errorf("%s: Codex did not take the approval policy %q (it uses %v)", method, wantName, got.Approval)
	}
	return nil
}

func (s *codexSession) keep(ctx context.Context, c *codexbridge.Client, k codexKept) error {
	if err := c.Keep(ctx, k); err != nil {
		return err
	}
	s.mu.Lock()
	s.kept = k
	s.mu.Unlock()
	return nil
}

// attachCodexSession connects to the agent of a run another server started.
// It reports false when that agent is gone or never got as far as a
// conversation.
func (o *Orchestrator) attachCodexSession(ctx context.Context, run model.Run) (herdr.Agent, bool) {
	s := o.codexSession(run.PaneID)
	if s == nil || s.runID != run.ID {
		s = o.newCodexSession(run)
		dialCtx, cancel := context.WithTimeout(ctx, codexAttachTimeout)
		err := s.connect(dialCtx, false)
		cancel()
		if err == nil {
			st, _ := s.state()
			s.mu.Lock()
			if uerr := json.Unmarshal(st.Kept, &s.kept); uerr != nil || st.Thread == "" || s.kept.Policy.Sandbox == nil {
				err = errors.New("Codex had not started its conversation yet")
			}
			if st.Last != nil {
				s.noted = st.Last.ID
			}
			s.mu.Unlock()
		}
		if err != nil {
			o.log.Warn("reconcile: codex app-server", "task", run.TaskID, "run", run.ID, "err", err)
			o.dropCodexSessions(func(other *codexSession) bool { return other == s })
			return herdr.Agent{}, false
		}
	}
	a, err := s.found()
	if err != nil {
		o.dropCodexSessions(func(other *codexSession) bool { return other == s })
		return herdr.Agent{}, false
	}
	return *a, true
}

// listCodexAgents puts the agents of structured runs in live by pane, in
// place of whatever the runtime makes of their panes.
func (o *Orchestrator) listCodexAgents(live map[string]herdr.Agent) {
	o.mu.Lock()
	var panes []string
	for _, ar := range o.active {
		if ar.run.Transport == model.TransportAppServer && ar.run.PaneID != "" {
			panes = append(panes, ar.run.PaneID)
		}
	}
	o.mu.Unlock()
	for _, pane := range panes {
		delete(live, pane)
		if s := o.codexSession(pane); s != nil {
			if a, err := s.agent(); err == nil {
				live[pane] = *a
			}
		}
	}
}

func (r codexRoute) status(_ context.Context, target string) (*herdr.Agent, error) {
	s, err := r.session(target)
	if err != nil {
		return nil, err
	}
	return s.agent()
}

func (r codexRoute) send(ctx context.Context, target, text string) error {
	s, err := r.session(target)
	if err != nil {
		return err
	}
	c, err := s.conn()
	if err != nil {
		return err
	}
	s.mu.Lock()
	policy := s.kept.Policy
	s.sending++
	s.mu.Unlock()
	params := map[string]any{
		"threadId":      c.State().Thread,
		"input":         []map[string]any{{"type": "text", "text": text}},
		"sandboxPolicy": policy.Sandbox, "approvalsReviewer": codexReviewer,
	}
	if policy.Approval != nil {
		params["approvalPolicy"] = policy.Approval
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	callCtx, cancel := context.WithTimeout(ctx, codexCallTimeout)
	err = c.Call(callCtx, "turn/start", params, &started)
	cancel()
	s.mu.Lock()
	s.sending--
	s.mu.Unlock()
	s.look()
	if err != nil {
		return fmt.Errorf("turn/start: %w", err)
	}

	// Until the turn ends or asks something. The watch reports it as well;
	// this only tells the delivery that its turn is over.
	ctx, cancel = context.WithTimeout(ctx, turnTimeout)
	defer cancel()
	tick := time.NewTicker(s.o.timing.dialogPoll)
	defer tick.Stop()
	for {
		st, err := s.state()
		if err != nil {
			return &herdr.APIError{Code: "agent_not_found", Message: err.Error()}
		}
		if codexStatus(st, s.asks(st)) != "working" {
			return nil
		}
		select {
		case <-ctx.Done():
			return &herdr.APIError{Code: "timeout", Message: "the turn still runs"}
		case <-s.ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// look has the watch report the current status.
func (s *codexSession) look() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

func (r codexRoute) dialog(_ context.Context, la liveAgent) (*model.Dialog, string, error) {
	s, err := r.session(la.target)
	if err != nil {
		return nil, "", err
	}
	st, err := s.state()
	if err != nil {
		return nil, "", err
	}
	ask := s.asks(st)
	if ask == nil {
		return nil, "", nil
	}
	return &ask.dialog, ask.text(), nil
}

func (r codexRoute) answer(ctx context.Context, la liveAgent, d *model.Dialog, ans DialogAnswer) (string, *model.Dialog, error) {
	s, err := r.session(la.target)
	if err != nil {
		return "", nil, err
	}
	s.answerMu.Lock()
	defer s.answerMu.Unlock()
	c, err := s.conn()
	if err != nil {
		return "", nil, err
	}
	ask := s.asks(c.State())
	if ask == nil || ask.dialog.ID != d.ID {
		return "", nil, fmt.Errorf("%w: Codex asks something else now; pick again", ErrDialogChanged)
	}
	ctx, cancel := context.WithTimeout(ctx, codexCallTimeout)
	defer cancel()
	act := func(choice codexReply) error {
		if choice.interrupt {
			return s.interrupt(ctx, c)
		}
		return codexAnswerError(c.Answer(ctx, ask.id, choice.result))
	}
	if ans.Cancel {
		return "Dismissed", nil, act(ask.cancel)
	}
	if ans.Selected != nil {
		return "", nil, fmt.Errorf("%w: selected is only valid for a multi-select dialog", ErrInvalid)
	}
	idx := *ans.Option
	if idx < 0 || idx >= len(ask.dialog.Options) {
		return "", nil, fmt.Errorf("%w: option %d does not exist", ErrInvalid, idx)
	}
	opt := ask.dialog.Options[idx]
	switch {
	case opt.Input && ans.Text == "":
		return "", nil, fmt.Errorf("%w: %q needs text", ErrInvalid, opt.Label)
	case ans.Text != "" && !opt.Input && !opt.Note:
		return "", nil, fmt.Errorf("%w: %q takes no text", ErrInvalid, opt.Label)
	}
	if ask.question == nil {
		return opt.Label, nil, act(ask.choices[idx])
	}

	summary := opt.Label
	if ans.Text != "" {
		summary = opt.Label + ": " + ans.Text
	}
	if ask.question.IsSecret {
		summary = "(not shown)"
	}
	s.mu.Lock()
	kept := s.kept
	s.mu.Unlock()
	pages := ask.answerPage(kept.Pages, idx, ans.Text)
	if !ask.last {
		// The next question is another dialog, which the watch reports.
		kept.Pages = pages
		err := s.keep(ctx, c, kept)
		s.look()
		return summary, nil, err
	}
	if err := codexAnswerError(c.Answer(ctx, ask.id, map[string]any{"answers": pages.Answers})); err != nil {
		return "", nil, err
	}
	kept.Pages = nil
	if err := s.keep(ctx, c, kept); err != nil {
		s.o.log.Debug("codex app-server: forget answers", "task", s.taskID, "err", err)
	}
	return summary, nil, nil
}

func codexAnswerError(err error) error {
	var rpc *codexbridge.RPCError
	if errors.As(err, &rpc) && rpc.Code == codexbridge.CodeNotPending {
		return fmt.Errorf("%w: Codex no longer waits for this answer", ErrDialogChanged)
	}
	return err
}

func (r codexRoute) interrupt(ctx context.Context, target, _ string) error {
	s, err := r.session(target)
	if err != nil {
		return err
	}
	c, err := s.conn()
	if err != nil {
		return err
	}
	return s.interrupt(ctx, c)
}

func (s *codexSession) interrupt(ctx context.Context, c *codexbridge.Client) error {
	st := c.State()
	if st.Turn == "" {
		return nil
	}
	err := c.Call(ctx, "turn/interrupt", map[string]any{"threadId": st.Thread, "turnId": st.Turn}, nil)
	if now := c.State(); err != nil && now.Turn != st.Turn {
		return nil // it ended by itself just before
	}
	return err
}
