package termhost

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/vt"
)

const (
	// launchTimeout is how long an agent typed into a shell may take to
	// become the terminal's foreground job before it is given up on.
	launchTimeout = 60 * time.Second
	// agentLaunchSettle is how long a foreground job that does not name the
	// agent must own the terminal before it counts as the agent. A shell's
	// prompt hooks (git status, direnv) run as foreground jobs between the
	// typed command line and the agent itself; treating one as the agent
	// ended the run as soon as the hook returned. Built-in agents are
	// recognised by their process name and need no wait.
	agentLaunchSettle = 2 * time.Second
	// idleSettle is how long an agent must read idle before a working or
	// blocked status falls back to idle, so a redraw between two frames of
	// a turn does not end it.
	idleSettle = 300 * time.Millisecond
	// setupGrace is how long an agent that answered a startup dialog
	// before its input UI was ever seen reads as working while the screen
	// behind the dialog is not recognised. Claude Code restarts behind its
	// trust dialog and runs its session hooks, which can take tens of
	// seconds; idle would let a prompt in before it can read one. After
	// the grace the status is unknown, so a screen the rules miss shows.
	setupGrace = time.Minute
	// opencodeQuiet is how long OpenCode's full-screen UI must be quiet
	// before a screen its rules do not recognise counts as its idle prompt.
	opencodeQuiet = 8 * time.Second
	// codexQuiet is how long Codex's input box must be quiet before it
	// counts as ready when its footer does not show a configured session
	// (codexComposerReady). The box Codex draws at launch is replaced by its
	// folder-trust question within about a second; a Codex whose footer the
	// rules miss still gets its prompt, a little later.
	codexQuiet = 10 * time.Second
	// agyQuiet is how long an Antigravity CLI terminal must be quiet before a
	// screen the rules do not recognise counts as ready. It draws nothing for
	// a few seconds after launch, and what it is sent by then is lost.
	agyQuiet = 10 * time.Second
	// syncTimeout bounds how long a synchronized update (DECSET 2026) may
	// hold back classification and reads. Terminals give up after a similar
	// time in case the agent never ends it.
	syncTimeout = time.Second
	// classifyEvery re-reads an unchanged screen this often, for rules that
	// depend on how long it has been quiet.
	classifyEvery = time.Second
	// keyGap separates key presses so an agent reads Esc on its own rather
	// than as the start of an Alt-modified key.
	keyGap = 30 * time.Millisecond
	// pasteEnterGap separates a pasted prompt from the Enter that submits it.
	pasteEnterGap = 100 * time.Millisecond
	// A closed pane's processes get the hangup a terminal sends, then
	// SIGTERM after termGrace and SIGKILL after killGrace. Agents save their
	// session and run their exit hooks on the hangup; Claude Code also
	// records a fullscreen start that ended without its exit handlers as a
	// failed start, and turns fullscreen off for the user after two.
	termGrace = 10 * time.Second
	killGrace = 30 * time.Second
)

// processEntry is one process of a pane's foreground job.
type processEntry struct {
	PID  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd,omitempty"`
}

// pane is one terminal: a shell running on a pseudo-terminal, the emulator
// that keeps its screen, and the agent started in it.
type pane struct {
	host        *Host
	id          string
	workspaceID string
	tabID       string
	terminalID  string
	cwd         string
	shell       string // shell executable path
	cmd         *exec.Cmd
	shellPID    int
	master      *os.File

	// writeMu serialises input so a prompt and a key press never interleave.
	writeMu sync.Mutex
	replies chan []byte

	mu          sync.Mutex
	term        *vt.Terminal
	revision    int64
	lastOutput  time.Time
	dirty       bool
	classified  time.Time
	syncSince   time.Time
	exited      bool
	exitCode    int
	closing     bool
	agent       *agent
	statusCh    chan struct{} // closed and replaced whenever the agent changes
	readerDone  chan struct{}
	shellExited chan struct{}
}

// agent is a coding agent started in a pane with agent.start.
type agent struct {
	name string
	kind string
	// binary is the command agent.start typed (the configured binary or its
	// wrapper); kind stays the agent's kind for identity, status and events.
	binary  string
	started time.Time
	// running is set once the agent's job has owned the terminal; when the
	// shell gets the terminal back afterwards, the agent has exited.
	running bool
	pgrp    int
	// named is set when the foreground job itself named the agent binary, as
	// opposed to a custom command recognised only by agentLaunchSettle.
	named bool
	// fgCandidate is a foreground process group that does not look like the
	// agent yet, and fgSince when it took the terminal. A shell prompt hook
	// shows up this way and leaves again before agentLaunchSettle.
	fgCandidate int
	fgSince     time.Time
	revAtRun    int64
	status      string
	candidate   string
	candSince   time.Time
	// uiSeen is set once the agent's own input UI was recognised (an idle
	// or working screen, or fallbackReady). A dialog alone does not set it:
	// one can show before the UI is ready. Nor does an early idle: Codex
	// draws its input box before it decides to ask about folder trust.
	uiSeen bool
	// setupSince is when a startup dialog closed before uiSeen.
	setupSince time.Time
	seq        int64
	// activity counts transitions into working or blocked; agent.prompt
	// compares it to tell whether a turn started after its Enter.
	activity uint64
	session  *herdr.AgentSession
}

// agentInfo is herdr's agent record plus the fields herdr adds for named
// agents.
type agentInfo struct {
	herdr.Agent
	Name             string `json:"name,omitempty"`
	LaunchPending    bool   `json:"launch_pending"`
	InteractiveReady bool   `json:"interactive_ready"`
}

// startPane spawns the user's shell on a new pseudo-terminal.
func (h *Host) startPane(id, workspaceID, cwd string, env map[string]string) (*pane, error) {
	master, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	if err := setWinsize(master, h.opts.Rows, h.opts.Cols); err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("set window size: %w", err)
	}
	shell := h.shell()
	cmd := exec.Command(shell)
	cmd.Dir = cwd
	cmd.Env = h.paneEnv(cwd, env)
	if err := startOnPTY(cmd, slave); err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("start %s: %w", shell, err)
	}
	p := &pane{
		host:        h,
		id:          id,
		workspaceID: workspaceID,
		tabID:       workspaceID + ":t1",
		terminalID:  "term_" + randomID(),
		cwd:         cwd,
		shell:       shell,
		cmd:         cmd,
		shellPID:    cmd.Process.Pid,
		master:      master,
		replies:     make(chan []byte, 64),
		statusCh:    make(chan struct{}),
		readerDone:  make(chan struct{}),
		shellExited: make(chan struct{}),
	}
	p.term = vt.New(h.opts.Rows, h.opts.Cols, vt.Options{Scrollback: h.opts.Scrollback, Reply: p.queueReply})
	go p.readLoop()
	go p.replyLoop()
	go p.waitShell()
	return p, nil
}

// queueReply hands an answer to a terminal query to the reply writer. It is
// called by the emulator while p.mu is held, so it never blocks.
func (p *pane) queueReply(b []byte) {
	select {
	case p.replies <- append([]byte(nil), b...):
	default:
	}
}

func (p *pane) replyLoop() {
	for {
		select {
		case b := <-p.replies:
			_ = p.write(b)
		case <-p.readerDone:
			return
		}
	}
}

func (p *pane) readLoop() {
	defer close(p.readerDone)
	buf := make([]byte, 32*1024)
	for {
		n, err := p.master.Read(buf)
		if n > 0 {
			p.mu.Lock()
			_, _ = p.term.Write(buf[:n])
			p.revision++
			p.lastOutput = time.Now()
			p.dirty = true
			p.mu.Unlock()
		}
		if err != nil {
			// EIO once every process holding the terminal has gone, or the
			// master was closed by close.
			return
		}
	}
}

func (p *pane) waitShell() {
	err := p.cmd.Wait()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	p.mu.Lock()
	p.exited = true
	p.exitCode = code
	p.dropAgentLocked()
	p.mu.Unlock()
	close(p.shellExited)
	p.host.log.Debug("pane shell exited", "pane", p.id, "code", code)
}

// write sends raw input to the terminal.
func (p *pane) write(b []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return p.writeLocked(b)
}

func (p *pane) writeLocked(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	_, err := p.master.Write(b)
	if errors.Is(err, os.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
		return fmt.Errorf("pane %s is closed", p.id)
	}
	return err
}

// sendKeys presses each key in turn.
func (p *pane) sendKeys(keys []string) error {
	encoded := make([][]byte, len(keys))
	p.mu.Lock()
	appCursor := p.term.AppCursorKeys()
	p.mu.Unlock()
	for i, k := range keys {
		b, err := encodeKey(k, appCursor)
		if err != nil {
			return &apiError{Code: "invalid_key", Message: err.Error()}
		}
		encoded[i] = b
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	for i, b := range encoded {
		if i > 0 {
			time.Sleep(keyGap)
		}
		if err := p.writeLocked(b); err != nil {
			return err
		}
	}
	return nil
}

// typeText types text as the user would. Text with a line break is sent as
// a bracketed paste when the agent asked for those, so its newlines do not
// submit it early.
func (p *pane) typeText(text string) error {
	p.mu.Lock()
	paste := p.term.BracketedPaste()
	p.mu.Unlock()
	if paste && strings.ContainsAny(text, "\r\n") {
		text = "\x1b[200~" + text + "\x1b[201~"
	}
	return p.write([]byte(text))
}

// submit types a prompt and presses Enter. A prompt is always pasted when
// the agent accepts pastes: a long one typed key by key could be read as
// several submissions.
func (p *pane) submit(text string) error {
	p.mu.Lock()
	paste := p.term.BracketedPaste()
	p.mu.Unlock()
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if text != "" {
		payload := text
		if paste {
			payload = "\x1b[200~" + text + "\x1b[201~"
		}
		if err := p.writeLocked([]byte(payload)); err != nil {
			return err
		}
		time.Sleep(pasteEnterGap)
	}
	return p.writeLocked([]byte("\r"))
}

// read returns the screen or recent history. A read taken during a
// synchronized update waits briefly for the frame to be complete.
func (p *pane) read(source string, lines int, ansi bool) (herdr.ReadResult, error) {
	deadline := time.Now().Add(250 * time.Millisecond)
	for {
		p.mu.Lock()
		if !p.term.Synchronized() || time.Now().After(deadline) {
			break
		}
		p.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	defer p.mu.Unlock()
	var text string
	switch source {
	case "", "recent_unwrapped":
		source = "recent_unwrapped"
		text = p.term.Recent(lines, true, ansi)
	case "recent":
		text = p.term.Recent(lines, false, ansi)
	case "visible", "detection":
		text = p.term.Visible(ansi)
	default:
		return herdr.ReadResult{}, &apiError{Code: "invalid_params", Message: "unknown read source " + source}
	}
	format := "text"
	if ansi {
		format = "ansi"
	}
	return herdr.ReadResult{
		PaneID: p.id, WorkspaceID: p.workspaceID, TabID: p.tabID,
		Source: source, Format: format, Text: text, Revision: p.revision,
	}, nil
}

// resize changes the terminal's size: the pseudo-terminal's, which sends the
// foreground job SIGWINCH, then the screen's. p.mu is held across both so the
// reader cannot apply the job's redraw to a screen of the old size. Output
// the job wrote before the signal and the reader has not taken yet lands on
// the new screen, as it does in any terminal.
func (p *pane) resize(rows, cols int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return errorf("pane_not_found", "pane %s is closing", p.id)
	}
	if r, c := p.term.Size(); r == rows && c == cols {
		return nil
	}
	if err := setWinsize(p.master, rows, cols); err != nil {
		return errorf("resize_failed", "pane %s: %v", p.id, err)
	}
	p.term.Resize(rows, cols)
	p.revision++
	p.dirty = true
	return nil
}

// tick follows the agent's job and re-reads its status. The host calls it
// for every pane several times a second.
func (p *pane) tick(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.agent
	if a == nil || p.exited || p.closing {
		return
	}
	fg, err := p.foregroundPgrp()
	if err != nil {
		return
	}
	switch {
	case !a.running && fg > 0 && fg != p.shellPID:
		start := pgroupNamesAgent(fg, a.kind, a.binary)
		if !start && a.fgCandidate != fg {
			a.fgCandidate, a.fgSince = fg, now
		}
		if start || (!a.fgSince.IsZero() && now.Sub(a.fgSince) >= agentLaunchSettle) {
			a.running = true
			a.named = start
			a.pgrp = fg
			a.fgCandidate, a.fgSince = 0, time.Time{}
			a.revAtRun = p.revision
			p.dirty = true
		}
	case a.running && fg == p.shellPID:
		if !a.named && !a.uiSeen {
			// The group that took the terminal was a prompt hook, not a
			// custom agent: the command line is still waiting to run.
			a.running = false
			a.pgrp = 0
			if a.status != statusUnknown {
				p.setStatusLocked(a, statusUnknown)
			}
			return
		}
		p.host.log.Info("agent exited", "pane", p.id, "agent", a.name, "kind", a.kind)
		p.dropAgentLocked()
		return
	case !a.running && now.Sub(a.started) > launchTimeout:
		p.host.log.Warn("agent never started", "pane", p.id, "agent", a.name, "kind", a.kind)
		p.dropAgentLocked()
		return
	}
	if !a.running {
		if fg == p.shellPID || fg <= 0 {
			a.fgCandidate, a.fgSince = 0, time.Time{}
		}
		return
	}
	if p.term.Synchronized() {
		if p.syncSince.IsZero() {
			p.syncSince = now
		}
		if now.Sub(p.syncSince) < syncTimeout {
			return
		}
	} else {
		p.syncSince = time.Time{}
	}
	if !p.dirty && now.Sub(p.classified) < classifyEvery && a.candidate == "" {
		return
	}
	p.dirty = false
	p.classified = now
	s := newScreen(p.term.Visible(false), p.term.Title(), p.term.Progress(), p.term.AltScreen())
	v := classify(a.kind, s)
	p.applyVerdictLocked(a, v, now)
}

// pgroupNamesAgent reports whether a process in pgrp is the agent binary.
// agent.start types the configured binary or the wrapper Delta Agent installs
// (…/task-scope/<task>/bin/codex): both carry its basename as process name
// or argv[0], which may be a custom agent's binary rather than its kind. A
// shell prompt hook names neither. Names may be a path; its base is compared.
func pgroupNamesAgent(pgrp int, names ...string) bool {
	procs, err := processesInGroup(pgrp)
	if err != nil {
		return false
	}
	var want []string
	for _, name := range names {
		if name == "" {
			continue
		}
		want = append(want, name)
		if base := filepath.Base(name); base != "" && base != "." && base != string(filepath.Separator) && base != name {
			want = append(want, base)
		}
	}
	for _, proc := range procs {
		for _, name := range want {
			if strings.EqualFold(proc.Name, name) {
				return true
			}
			if len(proc.Argv) > 0 && strings.EqualFold(filepath.Base(proc.Argv[0]), name) {
				return true
			}
		}
	}
	return false
}

// applyVerdictLocked turns one classification into the agent's status.
func (p *pane) applyVerdictLocked(a *agent, v verdict, now time.Time) {
	if v.skip {
		a.candidate = ""
		return
	}
	state := v.state
	if v.early && !a.uiSeen {
		// An input box the agent also draws before it can read from it.
		state = ""
	}
	switch {
	case state == statusIdle || state == statusWorking:
		a.uiSeen = true
	case state != "":
	case a.uiSeen || p.fallbackReady(a, v, now):
		a.uiSeen = true
		state = statusIdle
	case a.status == statusBlocked:
		// A startup dialog was answered and the agent is setting up.
		a.setupSince = now
		state = statusWorking
	case a.status == statusWorking && now.Sub(a.setupSince) < setupGrace:
		state = statusWorking
	default:
		state = statusUnknown
	}
	if state == a.status {
		a.candidate = ""
		return
	}
	// Leaving a turn or a dialog needs the idle screen to hold: an agent
	// redrawing between frames can show its input box for a moment.
	if state == statusIdle && (a.status == statusWorking || a.status == statusBlocked) {
		if a.candidate != statusIdle {
			a.candidate, a.candSince = statusIdle, now
			return
		}
		if now.Sub(a.candSince) < idleSettle {
			return
		}
	}
	a.candidate = ""
	p.setStatusLocked(a, state)
}

// fallbackReady reports whether an agent whose idle screen the rules did not
// recognise has drawn its UI anyway: kinds without rules once they drew
// anything and went quiet (or at once for a quiet foreground job named after
// the agent binary, such as a silent custom sleeper), OpenCode once its
// full-screen UI has been quiet for long enough that a layout the rules miss
// cannot keep it unknown, Codex once the input box of an early verdict has
// been quiet for codexQuiet, and Antigravity CLI after agyQuiet. Claude must show a screen its rules recognise,
// because an empty screen right after launch is not proof that the agent can
// take input; OpenCode's prompt box is drawn seconds before it reads from it.
func (p *pane) fallbackReady(a *agent, v verdict, now time.Time) bool {
	quiet := now.Sub(p.lastOutput)
	switch a.kind {
	case "claude":
		return false
	case "codex":
		return v.early && quiet >= codexQuiet
	case "opencode":
		return p.term.AltScreen() && quiet >= opencodeQuiet
	case "agy":
		return p.revision > a.revAtRun && quiet >= agyQuiet
	}
	if a.named {
		return quiet >= time.Second
	}
	return p.revision > a.revAtRun && quiet >= time.Second
}

func (p *pane) setStatusLocked(a *agent, state string) {
	a.status = state
	a.seq++
	if state == statusWorking || state == statusBlocked {
		a.activity++
	}
	p.notifyLocked()
	p.host.publishStatus(p.statusEventLocked(a))
}

// notifyLocked wakes everything waiting on the agent's status.
func (p *pane) notifyLocked() {
	close(p.statusCh)
	p.statusCh = make(chan struct{})
}

// dropAgentLocked forgets the pane's agent: it exited, never started, or the
// pane is closing.
func (p *pane) dropAgentLocked() {
	if p.agent == nil {
		return
	}
	p.host.forgetAgentName(p.agent.name, p)
	p.agent = nil
	p.notifyLocked()
}

func (p *pane) statusEventLocked(a *agent) herdr.AgentStatusEvent {
	return herdr.AgentStatusEvent{
		PaneID: p.id, WorkspaceID: p.workspaceID, Agent: a.kind, AgentStatus: a.status,
		Title: p.term.Title(), DisplayAgent: a.kind,
	}
}

// promptStalled reports whether text is still drawn in the agent's input box
// after the status settled. A prompt whose Enter the TUI swallowed stays there
// indefinitely, while a submitted one is cleared as the turn's reply is drawn;
// the short wait keeps the redraw between the two from reading as a stall. Only
// Codex has an input marker the rules can read.
func (p *pane) promptStalled(a *agent, text string) bool {
	if a == nil || a.kind != "codex" {
		return false
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		p.mu.Lock()
		if p.agent != a {
			p.mu.Unlock()
			return false
		}
		if a.status == statusWorking || a.status == statusBlocked {
			// A turn is running, or a dialog took the prompt.
			p.mu.Unlock()
			return false
		}
		s := newScreen(p.term.Visible(false), p.term.Title(), p.term.Progress(), p.term.AltScreen())
		stalled := promptInInput(s, text)
		p.mu.Unlock()
		if !stalled {
			return false
		}
		if time.Now().After(deadline) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// agentInfoLocked describes the pane's agent.
func (p *pane) agentInfoLocked() agentInfo {
	a := p.agent
	info := agentInfo{Agent: herdr.Agent{
		TerminalID: p.terminalID, WorkspaceID: p.workspaceID, TabID: p.tabID, PaneID: p.id,
		Cwd: p.cwd, ForegroundCwd: p.cwd, TerminalTitle: p.term.Title(), Revision: int(p.revision),
	}}
	if a == nil {
		info.AgentStatus = statusUnknown
		return info
	}
	info.Agent.Agent = a.kind
	info.AgentStatus = a.status
	info.StateChangeSeq = a.seq
	info.Session = a.session
	info.Name = a.name
	info.LaunchPending = !a.running
	info.InteractiveReady = a.uiSeen
	return info
}

func (p *pane) paneInfoLocked() herdr.Pane {
	status := statusUnknown
	if p.agent != nil {
		status = p.agent.status
	}
	return herdr.Pane{
		PaneID: p.id, TerminalID: p.terminalID, WorkspaceID: p.workspaceID, TabID: p.tabID,
		Cwd: p.cwd, ForegroundCwd: p.cwd, AgentStatus: status, Revision: int(p.revision),
	}
}

// processInfo reports the pane's shell and its foreground job.
func (p *pane) processInfo() (map[string]any, error) {
	shellPID := p.shellPID
	info := map[string]any{"pane_id": p.id, "shell_pid": shellPID, "tty": ""}
	fg, err := p.foregroundPgrp()
	if err != nil || fg <= 0 {
		info["foreground_process_group_id"] = nil
		info["foreground_processes"] = []processEntry{}
		return info, nil
	}
	info["foreground_process_group_id"] = fg
	procs, err := processesInGroup(fg)
	if err != nil {
		return nil, err
	}
	if procs == nil {
		procs = []processEntry{}
	}
	info["foreground_processes"] = procs
	return info, nil
}

// close hangs the terminal up and kills whatever is still running in it
// after a grace period. It does not wait.
func (p *pane) close() {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return
	}
	p.closing = true
	p.dropAgentLocked()
	exited := p.exited
	p.mu.Unlock()

	fg, _ := p.foregroundPgrp()
	groups := []int{p.shellPID}
	if fg > 0 && fg != p.shellPID {
		groups = append(groups, fg)
	}
	if !exited {
		for _, g := range groups {
			_ = signalGroup(g, syscall.SIGHUP)
		}
	}
	_ = p.master.Close()
	go func() {
		// A job that ignores the hangup, or outlives its shell, is asked
		// to terminate and finally killed.
		start := time.Now()
		termed := false
		for {
			alive := false
			for _, g := range groups {
				alive = alive || groupAlive(g)
			}
			if !alive {
				return
			}
			elapsed := time.Since(start)
			switch {
			case elapsed >= killGrace:
				for _, g := range groups {
					_ = signalGroup(g, syscall.SIGKILL)
				}
				return
			case elapsed >= termGrace && !termed:
				termed = true
				for _, g := range groups {
					_ = signalGroup(g, syscall.SIGTERM)
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
}
