package orchestrator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// resumeFakeHerdr is a minimal Herdr stand-in for start/resume tests. It speaks
// newline-delimited JSON on a unix socket, records agent.start arguments and
// prompts, and can reject any agent.start that carries args so the resume
// fallback is observable.
type resumeFakeHerdr struct {
	ln     net.Listener
	socket string

	// rawScreen, when set, is what agent.read shows in place of the pane.
	rawScreen string
	// screenOnPrompt is a dialog the next agent.prompt meets: it becomes
	// rawScreen, with the agent blocked.
	screenOnPrompt string

	mu         sync.Mutex
	status     string
	failResume bool
	starts     [][]string
	// startKinds and startBinaries record agent.start's kind and binary
	// fields per call.
	startedKinds    []string
	startedBinaries []string
	// hookSettings is the settings file of each start that carried the
	// MCP call hook (--settings=, which starts drops).
	hookSettings  []string
	prompts       []string
	cwds          []string
	envs          []map[string]string
	notifications []notificationCall
	conns         map[net.Conn]struct{}
	blockFresh    chan struct{}
	releaseFresh  chan struct{}
	snapshot      herdr.Snapshot
	closed        []string
	// stallPrompts makes agent.prompt answer agent_prompt_stalled, as herdr
	// does when the text landed but its Enter was swallowed. An Enter sent
	// afterwards starts the turn; agent.wait then ends it.
	stallPrompts bool
	// notReady makes the next agent.prompt calls answer agent_not_ready, as
	// herdr does while the named agent is still launch_pending; refused counts them.
	notReady int
	refused  int
	keys     [][]string
	// screenChanges makes the next agent.read calls each return a different
	// screen, as an agent that is still redrawing does.
	screenChanges int
	reads         int
	// uiUpAt, when set, is when the agent's UI starts. Until then the screen
	// still shows the shell line that launched it and an Enter is lost, as
	// with a Claude whose SessionStart hooks are still running; afterwards
	// the screen shows the typed prompt in the input box and Enter sends it.
	uiUpAt time.Time
	// submitted counts the Enters that started a turn.
	submitted int
	// workAfterStall makes a stalled agent.prompt leave the agent working, as
	// a turn that started just after herdr's stall verdict does.
	workAfterStall bool
	// uiAfterEnter, when set, keeps the UI down until the first Enter, which
	// is lost, and starts it this long afterwards.
	uiAfterEnter time.Duration
	// question puts Claude's "Allow external CLAUDE.md file imports?" on
	// screen with the agent idle, as herdr reports it. Arrow keys move its
	// cursor, Enter answers with the option under it and Esc picks "No". A
	// prompt typed into it is thrown away and its Enter answers it.
	question bool
	qCursor  int
	// qAnswer is the option the question was answered with, -1 before.
	qAnswer int
	// questionOnPrompt makes the next agent.prompt meet a UI that is not up
	// yet: the text waits while the question comes up, and shows in the
	// input box once the question has been answered.
	questionOnPrompt bool
	buffered         bool
	// trust puts Claude's folder-trust dialog on screen, which herdr
	// reports blocked. Any key but an arrow answers it, and the
	// external-imports question follows.
	trust bool
	// shell is what pane.process_info reports as the pane's shell; empty
	// answers with an error, as an older herdr would. paneCalls records
	// pane.process_info, pane.send_input and agent.start in order.
	shell     string
	paneCalls []string
	// onLine, when set, gets every line typed into the pane with
	// pane.send_input, and onClose runs when a workspace is closed.
	onLine  func(line string)
	onClose func()
	// trustOnPrompt makes the next agent.prompt meet a UI that is not up
	// yet: the text waits behind the trust dialog and then the question.
	trustOnPrompt bool
	// goneAfterEnter makes agent.get fail from the next Enter on, as it does
	// once the agent's pane has gone (Claude exiting right after an answer).
	goneAfterEnter bool
	gone           bool
	// promptReply, when set, holds the reply to agent.prompt until the
	// dialog named by promptReplyOn ("trust" or "question") is answered, as
	// a reply that reaches Delta Agent late does. The turn's settle then reads
	// the agent after that answer.
	promptReply   chan struct{}
	promptReplyOn string
	// codex makes the agent a Codex TUI: agent.read shows its input box.
	// With codexSwallow a startup redraw swallowed the prompt's Enter while
	// agent.prompt still answers delivered, as herdr and a terminal host
	// without that check do: the text stays in the box until an Enter sends
	// it. codexSent records that the prompt went through.
	codex        bool
	codexSwallow bool
	codexSent    bool
	// codexTrustOnPrompt makes the next agent.prompt meet Codex's
	// folder-trust question, as on the built-in terminal host, which reads a
	// fresh Codex idle from its window title before the question is drawn.
	// codexTrust puts the question on screen, reported blocked; any key but
	// an arrow answers it. Codex then sets up, reading working, for
	// codexSetup, and comes up idle. codexBrief is what became of the brief
	// typed into the question: "kept", Codex sends it once it is up (most
	// runs); "lost", its input box comes up empty.
	codexTrustOnPrompt bool
	codexTrust         bool
	codexBrief         string
	codexSetup         time.Duration
	codexSetupUntil    time.Time
	codexTrustText     string
	// oc, when set, makes the agent an OpenCode TUI opening its session
	// (opencode_startup_test.go): agent.read shows its screens, and Enter
	// and Esc drive its location recovery. An opencode agent.start sets one
	// showing the composer.
	oc *fakeOpenCode
	// perm puts a permission dialog on screen (permissionScreen), which herdr
	// reports blocked. Enter answers it with the option under its cursor,
	// which permAnswers records; the agent then reads idle at its prompt.
	perm        string
	permAnswers []int
	// asks are the questions Claude has on screen, one after the other
	// (thread_follow_ups_test.go); answered is what each was answered with.
	asks     []*fakeAsk
	answered []string
	// exitOn makes agent.start answer agent_started while the agent exits
	// at once, as Claude does when --resume names a session it does not
	// have: agent.get then answers agent_not_found and agent.read shows
	// exitText. "resume" applies to starts with arguments, "all" to every
	// start; any other start brings the agent back.
	exitOn   string
	exitText string
	// onRead, when set, runs once in the next agent.read, before its reply
	// and without f.mu held: what happens while Delta Agent reads the screen.
	onRead func()
}

// notificationCall is one notification.show request observed by the fake.
type notificationCall struct {
	Title string
	Body  string
	Sound string
}

func newResumeFakeHerdr(t *testing.T, failResume bool) *resumeFakeHerdr {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "herdr.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix %s: %v", socket, err)
	}
	f := &resumeFakeHerdr{
		ln: ln, socket: socket, status: "idle", failResume: failResume,
		conns: make(map[net.Conn]struct{}), qAnswer: -1,
	}
	go f.accept()
	t.Cleanup(func() {
		_ = ln.Close()
		f.mu.Lock()
		for conn := range f.conns {
			_ = conn.Close()
		}
		f.mu.Unlock()
	})
	return f
}

func (f *resumeFakeHerdr) accept() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns[conn] = struct{}{}
		f.mu.Unlock()
		go f.serve(conn)
	}
}

func (f *resumeFakeHerdr) serve(conn net.Conn) {
	defer func() {
		f.mu.Lock()
		delete(f.conns, conn)
		f.mu.Unlock()
		_ = conn.Close()
	}()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		result, apiErr := f.handle(req.Method, req.Params)
		frame := map[string]any{"id": req.ID}
		if apiErr != nil {
			frame["error"] = apiErr
		} else {
			frame["result"] = result
		}
		if err := enc.Encode(frame); err != nil {
			return
		}
	}
}

func (f *resumeFakeHerdr) handle(method string, params json.RawMessage) (any, map[string]any) {
	switch method {
	case "ping":
		return map[string]any{"type": "pong", "version": "0.9.5", "protocol": 22}, nil
	case "session.snapshot":
		f.mu.Lock()
		snap := f.snapshot
		f.mu.Unlock()
		return map[string]any{"type": "session_snapshot", "snapshot": snap}, nil
	case "workspace.create":
		var p struct {
			Cwd string            `json:"cwd"`
			Env map[string]string `json:"env"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.cwds = append(f.cwds, p.Cwd)
		f.envs = append(f.envs, p.Env)
		f.mu.Unlock()
		return map[string]any{
			"type":      "workspace_created",
			"workspace": map[string]any{"workspace_id": "ws_1", "label": "task-test", "pane_count": 1},
			"tab":       map[string]any{"tab_id": "tab_1", "workspace_id": "ws_1"},
			"root_pane": map[string]any{"pane_id": "pane_1", "workspace_id": "ws_1", "tab_id": "tab_1"},
		}, nil
	case "workspace.close":
		var p struct {
			WorkspaceID string `json:"workspace_id"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.closed = append(f.closed, p.WorkspaceID)
		onClose := f.onClose
		f.mu.Unlock()
		if onClose != nil {
			onClose()
		}
		return map[string]any{"type": "workspace_closed"}, nil
	case "pane.process_info":
		f.mu.Lock()
		shell := f.shell
		f.paneCalls = append(f.paneCalls, "pane.process_info")
		f.mu.Unlock()
		if shell == "" {
			return nil, map[string]any{"code": "unknown_method", "message": "unknown method"}
		}
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
			"pane_id": "pane_1", "shell_pid": 42, "foreground_process_group_id": 42,
			"foreground_processes": []map[string]any{{"pid": 42, "name": shell, "argv": []string{"/bin/" + shell}}},
		}}, nil
	case "pane.send_input":
		var p struct {
			Text string   `json:"text"`
			Keys []string `json:"keys"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.paneCalls = append(f.paneCalls, "pane.send_input "+p.Text+" "+strings.Join(p.Keys, ","))
		onLine := f.onLine
		f.mu.Unlock()
		if onLine != nil {
			onLine(p.Text)
		}
		return map[string]any{"type": "ok"}, nil
	case "pane.send_text":
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		if len(f.asks) > 0 {
			f.asks[0].typed += p.Text
		}
		f.mu.Unlock()
		return map[string]any{"type": "ok"}, nil
	case "agent.start":
		var p struct {
			Kind   string   `json:"kind"`
			Binary string   `json:"binary"`
			Args   []string `json:"args"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.paneCalls = append(f.paneCalls, "agent.start")
		if p.Kind == "opencode" && f.oc == nil {
			// An OpenCode agent shows OpenCode's composer, which the start
			// waits for before it types the brief.
			f.oc = &fakeOpenCode{state: prompt.OpenCodeReady}
		}
		f.mu.Unlock()
		// A fresh Claude start carries the session id Delta Agent chose and
		// its MCP call hook; the tests care about resume versus fresh, so
		// drop them.
		raw := p.Args
		p.Args = withoutPerRunArgs(p.Args)
		f.mu.Lock()
		for _, a := range raw {
			if s, ok := strings.CutPrefix(a, "--settings="); ok && !slices.Contains(p.Args, a) {
				f.hookSettings = append(f.hookSettings, s)
			}
		}
		f.starts = append(f.starts, append([]string(nil), p.Args...))
		f.startedKinds = append(f.startedKinds, p.Kind)
		f.startedBinaries = append(f.startedBinaries, p.Binary)
		// A start with a model or a permission mode has arguments too; those
		// alone are fresh.
		resumes := len(p.Args) > 0 && p.Args[0] != "--model" && p.Args[0] != "--permission-mode"
		fail := f.failResume && resumes
		switch f.exitOn {
		case "all":
			f.gone = true
		case "resume":
			f.gone = resumes
		}
		var blocked, release chan struct{}
		if len(p.Args) == 0 && f.blockFresh != nil {
			blocked, release = f.blockFresh, f.releaseFresh
			f.blockFresh, f.releaseFresh = nil, nil
		}
		f.mu.Unlock()
		if blocked != nil {
			close(blocked)
			<-release
		}
		if fail {
			return nil, map[string]any{"code": "agent_not_ready", "message": "cannot resume session"}
		}
		return map[string]any{"type": "agent_started", "agent": f.agent()}, nil
	case "agent.list":
		// The sweep's view: the one agent, until it is gone.
		f.mu.Lock()
		gone := f.gone
		f.mu.Unlock()
		agents := []any{}
		if !gone {
			agents = append(agents, f.agent())
		}
		return map[string]any{"type": "agent_list", "agents": agents}, nil
	case "agent.get":
		f.mu.Lock()
		f.codexSetupLocked()
		gone := f.gone
		f.mu.Unlock()
		if gone {
			return nil, map[string]any{"code": "agent_not_found", "message": "agent task-a1b2 not found"}
		}
		return map[string]any{"type": "agent_info", "agent": f.agent()}, nil
	case "agent.prompt":
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		if f.notReady != 0 {
			if f.notReady > 0 {
				f.notReady--
			}
			f.refused++
			f.mu.Unlock()
			return nil, map[string]any{"code": "agent_not_ready", "message": "agent task-a1b2 is not an active named agent"}
		}
		f.prompts = append(f.prompts, p.Text)
		if f.oc != nil {
			f.oc.promptedOn = append(f.oc.promptedOn, f.oc.state)
		}
		switch {
		case f.question:
			f.question, f.qAnswer = false, f.qCursor
		case f.questionOnPrompt:
			f.questionOnPrompt, f.question, f.buffered = false, true, true
		case f.trustOnPrompt:
			f.trustOnPrompt, f.trust, f.buffered, f.status = false, true, true, "blocked"
		case f.codexTrustOnPrompt:
			f.codexTrustOnPrompt, f.codexTrust, f.status = false, true, "blocked"
		case f.screenOnPrompt != "":
			f.rawScreen, f.screenOnPrompt, f.status = f.screenOnPrompt, "", "blocked"
		}
		if f.codex && !f.codexSwallow && !f.codexTrust {
			f.codexSent = true
		}
		stall := f.stallPrompts
		if stall && f.workAfterStall {
			f.status = "working"
		}
		reply := f.promptReply
		f.mu.Unlock()
		if reply != nil {
			select {
			case <-reply:
			case <-time.After(time.Minute):
			}
		}
		if stall {
			return nil, map[string]any{"code": "agent_prompt_stalled", "message": "agent prompt produced no observed working or blocked state within 5000 ms; current status is idle"}
		}
		return map[string]any{"type": "agent_prompted"}, nil
	case "agent.send_keys":
		var p struct {
			Keys []string `json:"keys"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.keys = append(f.keys, p.Keys)
		if f.oc != nil {
			f.oc.press(p.Keys)
			f.mu.Unlock()
			return map[string]any{"type": "agent_keys_sent"}, nil
		}
		if f.goneAfterEnter && slices.Contains(p.Keys, "enter") {
			f.gone = true
		}
		if len(f.asks) > 0 {
			f.askKeys(p.Keys)
			f.mu.Unlock()
			return map[string]any{"type": "agent_keys_sent"}, nil
		}
		if f.perm != "" {
			f.permKeys(p.Keys)
			f.mu.Unlock()
			return map[string]any{"type": "agent_keys_sent"}, nil
		}
		if f.codexTrust {
			f.codexTrustKeysLocked(p.Keys)
			f.mu.Unlock()
			return map[string]any{"type": "agent_keys_sent"}, nil
		}
		if f.trust {
			f.trustKeys(p.Keys)
			f.mu.Unlock()
			return map[string]any{"type": "agent_keys_sent"}, nil
		}
		if f.question {
			f.questionKeys(p.Keys)
			f.mu.Unlock()
			return map[string]any{"type": "agent_keys_sent"}, nil
		}
		f.status = "idle"
		uiDown := !f.uiUpAt.IsZero() && time.Now().Before(f.uiUpAt)
		if f.uiAfterEnter > 0 {
			f.uiUpAt, f.uiAfterEnter = time.Now().Add(f.uiAfterEnter), 0
		}
		enter := len(p.Keys) == 1 && p.Keys[0] == "enter"
		switch {
		case f.codex && !f.codexSent && enter:
			f.status = "working"
			f.submitted++
			f.codexSent = true
		case f.stallPrompts && !uiDown && enter:
			f.status = "working"
			f.submitted++
		case f.buffered && f.qAnswer >= 0 && enter:
			// The text that waited behind the dialogs is in the input box.
			f.status = "working"
			f.submitted++
		}
		f.mu.Unlock()
		return map[string]any{"type": "agent_keys_sent"}, nil
	case "agent.wait":
		f.setStatus("idle")
		return map[string]any{"type": "wait_matched", "event": map[string]any{"event": "pane.agent_status_changed"}}, nil
	case "agent.read":
		text := "Do you want to trust this folder?\n❯ 1. Yes, proceed\n  2. No, exit"
		f.mu.Lock()
		onRead := f.onRead
		f.onRead = nil
		f.mu.Unlock()
		if onRead != nil {
			onRead()
		}
		f.mu.Lock()
		if f.gone && f.exitText != "" {
			text := f.exitText
			f.mu.Unlock()
			return map[string]any{
				"type": "pane_read",
				"read": map[string]any{"pane_id": "pane_1", "source": "recent_unwrapped", "text": text},
			}, nil
		}
		f.codexSetupLocked()
		f.reads++
		if f.reads <= f.screenChanges {
			text = fmt.Sprintf("redrawing %d", f.reads)
		}
		if !f.uiUpAt.IsZero() {
			text = "~/repo on main\n❯ claude --session-id 0f6c"
			if !time.Now().Before(f.uiUpAt) && len(f.prompts) > 0 {
				text = "─────\n❯ " + f.prompts[len(f.prompts)-1] + "\n─────\n  ? for shortcuts"
			}
		}
		switch {
		case f.codex && f.codexTrust:
			text = f.codexTrustText
		case f.codex && f.codexBrief != "" && !f.codexSent:
			// Before the question, and after it while the brief is unsent.
			text = codexScreenEmpty
		case f.codex && len(f.prompts) > 0:
			text = codexScreen(f.prompts[len(f.prompts)-1], f.codexSent)
		case f.oc != nil:
			text = f.oc.read()
		case len(f.asks) > 0:
			text = f.asks[0].screen()
		case len(f.answered) > 0:
			text = "─────\n❯ \n─────\n  ? for shortcuts"
		case f.perm != "":
			text = f.perm
		case len(f.permAnswers) > 0:
			text = "─────\n❯ \n─────\n  ? for shortcuts"
		case f.trust:
			text = trustScreen()
		case f.question:
			text = externalImportsScreen(f.qCursor)
		case f.buffered && f.qAnswer >= 0:
			text = "─────\n❯ " + f.prompts[len(f.prompts)-1] + "\n─────\n  ? for shortcuts"
		}
		if f.rawScreen != "" {
			text = f.rawScreen
		}
		f.mu.Unlock()
		return map[string]any{
			"type": "pane_read",
			"read": map[string]any{"pane_id": "pane_1", "source": "recent_unwrapped", "text": text},
		}, nil
	case "events.subscribe":
		return map[string]any{"type": "subscription_started"}, nil
	case "notification.show":
		var p struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			Sound string `json:"sound"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.notifications = append(f.notifications, notificationCall{Title: p.Title, Body: p.Body, Sound: p.Sound})
		f.mu.Unlock()
		return map[string]any{"type": "notification_shown"}, nil
	}
	return nil, map[string]any{"code": "not_found", "message": "unknown method " + method}
}

func (f *resumeFakeHerdr) agent() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := "claude"
	if f.oc != nil {
		kind = "opencode"
	}
	if f.codex {
		kind = "codex"
	}
	return map[string]any{
		"agent":         kind,
		"agent_status":  f.status,
		"pane_id":       "pane_1",
		"workspace_id":  "ws_1",
		"tab_id":        "tab_1",
		"agent_session": map[string]any{"source": "claude", "agent": "claude", "kind": "session", "value": "sess_1"},
	}
}

// hookSettingsFiles returns the hook settings files the starts carried.
func (f *resumeFakeHerdr) hookSettingsFiles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.hookSettings...)
}

func (f *resumeFakeHerdr) startArgs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.starts))
	for i, args := range f.starts {
		out[i] = append([]string(nil), args...)
	}
	return out
}

// startKinds returns the kind of each agent.start call.
func (f *resumeFakeHerdr) startKinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.startedKinds...)
}

// startBinaries returns the binary field of each agent.start call.
func (f *resumeFakeHerdr) startBinaries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.startedBinaries...)
}

func (f *resumeFakeHerdr) promptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

func (f *resumeFakeHerdr) lastPrompt() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.prompts) == 0 {
		return ""
	}
	return f.prompts[len(f.prompts)-1]
}

// workspaceCwds returns the cwd of every workspace.create call.
func (f *resumeFakeHerdr) workspaceCwds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cwds...)
}

// paneCallLog returns the recorded pane and agent.start calls in order.
func (f *resumeFakeHerdr) paneCallLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paneCalls...)
}

// workspaceEnvs returns the env of every workspace.create call.
func (f *resumeFakeHerdr) workspaceEnvs() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.envs...)
}

// notificationCalls returns every notification.show request.
func (f *resumeFakeHerdr) notificationCalls() []notificationCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]notificationCall(nil), f.notifications...)
}

// setStatus changes the status returned by agent.get/agent.start.
func (f *resumeFakeHerdr) setStatus(status string) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

// setScreen makes agent.read show screen, with the agent reported as status.
func (f *resumeFakeHerdr) setScreen(screen, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rawScreen, f.status = screen, status
}

// setNotReadyPrompts makes the next n agent.prompt calls answer agent_not_ready;
// a negative n refuses every call.
func (f *resumeFakeHerdr) setNotReadyPrompts(n int) {
	f.mu.Lock()
	f.notReady, f.refused = n, 0
	f.mu.Unlock()
}

// refusedPrompts counts the agent.prompt calls answered with agent_not_ready.
func (f *resumeFakeHerdr) refusedPrompts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refused
}

// setStallPrompts makes every agent.prompt answer agent_prompt_stalled.
func (f *resumeFakeHerdr) setStallPrompts(stall bool) {
	f.mu.Lock()
	f.stallPrompts = stall
	f.mu.Unlock()
}

// setLateUI makes the agent's UI start after d: Enters sent before then are
// lost, and the screen shows the prompt only from then on.
func (f *resumeFakeHerdr) setLateUI(d time.Duration) {
	f.mu.Lock()
	f.uiUpAt = time.Now().Add(d)
	f.mu.Unlock()
}

// setUIAfterFirstEnter keeps the agent's UI down until the first Enter, which
// is lost, and starts it d later.
func (f *resumeFakeHerdr) setUIAfterFirstEnter(d time.Duration) {
	f.mu.Lock()
	f.uiUpAt = time.Now().Add(time.Hour)
	f.uiAfterEnter = d
	f.mu.Unlock()
}

// setCodex makes the agent a Codex TUI. With swallow its startup redraw eats
// the prompt's Enter while agent.prompt answers delivered.
func (f *resumeFakeHerdr) setCodex(swallow bool) {
	f.mu.Lock()
	f.codex, f.codexSwallow, f.codexSent = true, swallow, false
	f.mu.Unlock()
}

// codexScreen draws Codex with typed in its input box, or once sent, echoed
// above an empty box.
func codexScreen(typed string, sent bool) string {
	const header = "  >_ OpenAI Codex (v0.174.0)\n\n"
	if sent {
		first, _, _ := strings.Cut(typed, "\n")
		return header + "› " + first + "\n\n• Done.\n\n› Ask Codex to do anything\n\n  ? for shortcuts"
	}
	return header + "› " + strings.ReplaceAll(typed, "\n", "\n  ") + "\n"
}

// codexScreenEmpty is Codex up with nothing in its input box and no turn run.
const codexScreenEmpty = "  >_ OpenAI Codex (v0.177.3)\n\n› Ask Codex to do anything\n\n  ? for shortcuts"

// setCodexTrustOnPrompt makes the next prompt meet Codex's folder-trust
// question (screen, as captured), with brief "kept" or "lost" behind it, and
// Codex setting up for setup once the question is answered.
func (f *resumeFakeHerdr) setCodexTrustOnPrompt(screen, brief string, setup time.Duration) {
	f.mu.Lock()
	f.codex, f.codexSwallow, f.codexSent = true, false, false
	f.codexTrustOnPrompt, f.codexTrustText, f.codexBrief, f.codexSetup = true, screen, brief, setup
	f.mu.Unlock()
}

// answerCodexTrust answers Codex's folder-trust question in the terminal.
func (f *resumeFakeHerdr) answerCodexTrust() {
	f.mu.Lock()
	f.codexTrustKeysLocked([]string{"enter"})
	f.mu.Unlock()
}

// codexTrustKeysLocked answers Codex's folder-trust question with any key but
// an arrow. Codex then sets up. Called with f.mu held.
func (f *resumeFakeHerdr) codexTrustKeysLocked(keys []string) {
	for _, k := range keys {
		if k != "up" && k != "down" {
			f.codexTrust, f.status = false, "working"
			f.codexSetupUntil = time.Now().Add(f.codexSetup)
			return
		}
	}
}

// codexSetupLocked ends Codex's setup after its trust question once
// codexSetup has passed: a kept brief is sent and its turn runs, a lost one
// leaves Codex idle at an empty input box. Called with f.mu held.
func (f *resumeFakeHerdr) codexSetupLocked() {
	if f.codexSetupUntil.IsZero() || time.Now().Before(f.codexSetupUntil) {
		return
	}
	f.codexSetupUntil, f.status = time.Time{}, "idle"
	if f.codexBrief == "kept" {
		f.codexSent, f.status = true, "working"
		f.submitted++
	}
}

// setWorkAfterStall makes stalled prompts leave the agent working.
func (f *resumeFakeHerdr) setWorkAfterStall(on bool) {
	f.mu.Lock()
	f.workAfterStall = on
	f.mu.Unlock()
}

// submittedTurns counts the Enters that started a turn.
func (f *resumeFakeHerdr) submittedTurns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.submitted
}

// setScreenChanges makes the next n agent.read calls return changing screens.
func (f *resumeFakeHerdr) setScreenChanges(n int) {
	f.mu.Lock()
	f.screenChanges, f.reads = n, 0
	f.mu.Unlock()
}

// sentKeys returns every agent.send_keys request.
func (f *resumeFakeHerdr) sentKeys() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.keys...)
}

// setSnapshot sets the session graph returned by session.snapshot.
func (f *resumeFakeHerdr) setSnapshot(snapshot herdr.Snapshot) {
	f.mu.Lock()
	f.snapshot = snapshot
	f.mu.Unlock()
}

// closedWorkspaces returns the workspace IDs workspace.close was called with.
func (f *resumeFakeHerdr) closedWorkspaces() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closed...)
}

// withoutPerRunArgs removes what each fresh Claude run gets from agent.start
// args: a "--session-id <uuid>" pair and the MCP call hook's
// "--settings=<file>" (claudeToolHookArgs).
func withoutPerRunArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--session-id" && i+1 < len(args) {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "--settings=") && strings.Contains(args[i], "/"+toolCallsDirName+"/") {
			continue
		}
		// Every run's compaction window (compactionWindow).
		if args[i] == "--autocompact" && i+1 < len(args) {
			i++
			continue
		}
		if args[i] == "-c" && i+1 < len(args) && strings.HasPrefix(args[i+1], "model_auto_compact_token_limit=") {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// blockNextFreshStart holds the next argument-less agent.start until release
// is closed. It lets a test land a Stop while the fallback is staging.
func (f *resumeFakeHerdr) blockNextFreshStart() (blocked <-chan struct{}, release chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blockFresh = make(chan struct{})
	f.releaseFresh = make(chan struct{})
	return f.blockFresh, f.releaseFresh
}

func newResumeTest(t *testing.T, failResume bool) (*Orchestrator, *store.Store, *resumeFakeHerdr) {
	t.Helper()
	// Keep native transcript detection away from the developer's real logs.
	t.Setenv("HOME", t.TempDir())
	fake := newResumeFakeHerdr(t, failResume)
	st := newTestStore(t)

	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Herdr.Session = "test"
	o := New(Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	// Registered last so it runs first: tailers stop before the client closes.
	t.Cleanup(o.Close)
	return o, st, fake
}

func startTestTask(t *testing.T, o *Orchestrator, st *store.Store, id string) *model.TaskView {
	t.Helper()
	createTestTask(t, st, id, model.TaskQueued)
	view, err := o.StartTask(context.Background(), id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	return view
}

// testWaitBound bounds how long a test waits for work running in another
// goroutine before it reports the work stuck. That work takes milliseconds on
// an idle machine, seconds under -race, and several times that on a loaded
// machine, so no fixed duration is safe. The bound is the time left before the
// test binary's own -timeout, less a tenth for the failure report: it fires
// only for work that would have hung the run anyway. Every wait still returns
// as soon as its signal arrives.
func testWaitBound(t *testing.T) time.Duration {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		return time.Hour // -timeout 0 sets no deadline to stay under
	}
	left := time.Until(deadline)
	return left - left/10
}

// waitTaskStatus polls until the asynchronous turn settle reaches want. A
// launch through the fake herdr can still be starting after several seconds on
// a busy machine, so the wait is bounded by testWaitBound.
func waitTaskStatus(t *testing.T, st *store.Store, id string, want model.TaskStatus) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		task, err := st.GetTask(context.Background(), id)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task status = %s, want %s", task.Status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRetryResumesLatestAgentSession(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_resume_flow"

	startTestTask(t, o, st, id)
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].AgentSessionID != "sess_1" {
		t.Fatalf("fresh runs = %+v, want one with sess_1", runs)
	}
	if fake.promptCount() != 1 {
		t.Fatalf("fresh start prompts = %d, want 1", fake.promptCount())
	}
	usage := model.Usage{Input: 40, Output: 10, CostUSD: 0.01}
	if err := st.SetRunUsage(ctx, runs[0].ID, usage); err != nil {
		t.Fatalf("SetRunUsage: %v", err)
	}

	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}

	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	view, err := o.GetTask(ctx, id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if view.Run == nil || !view.Run.Resumed || view.Run.Attempt != 2 {
		t.Fatalf("resumed run = %+v", view.Run)
	}
	if view.Run.Usage == nil || *view.Run.Usage != usage {
		t.Fatalf("resumed usage = %+v, want %+v", view.Run.Usage, usage)
	}

	args := fake.startArgs()
	if len(args) != 2 {
		t.Fatalf("agent.start calls = %d, want 2", len(args))
	}
	if len(args[0]) != 0 {
		t.Fatalf("fresh start args = %v, want none", args[0])
	}
	if got := strings.Join(args[1], " "); got != "--resume sess_1" {
		t.Fatalf("resume args = %q, want --resume sess_1", got)
	}
	if fake.promptCount() != 1 {
		t.Fatalf("resumed run resent the prompt (%d prompt calls)", fake.promptCount())
	}

	msgs, _, err := st.ListMessages(ctx, view.Run.ID, 0, 100)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Kind != model.KindStatus ||
		!strings.Contains(msgs[0].Content, "Resumed the previous agent session") {
		t.Fatalf("resumed conversation = %+v, want one visible status message", msgs)
	}
}

func TestRetryFallsBackOnceWhenResumeFails(t *testing.T) {
	o, st, fake := newResumeTest(t, true)
	ctx := context.Background()
	const id = "tsk_resume_fallback"

	startTestTask(t, o, st, id)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}

	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	view, err := o.GetTask(ctx, id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if view.Run == nil || view.Run.Resumed || view.Run.Attempt != 3 {
		t.Fatalf("fallback run = %+v, want attempt 3 without resume", view.Run)
	}

	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("runs = %d, want 3 (fresh, failed resume, fresh fallback)", len(runs))
	}
	failed := runs[1]
	if !failed.Resumed || failed.Status != model.RunEnded || failed.ExitReason != "resume_failed" {
		t.Fatalf("failed resume run = %+v", failed)
	}
	if failed.EndedAt == nil {
		t.Fatalf("failed resume run has no ended_at: %+v", failed)
	}

	args := fake.startArgs()
	if len(args) != 3 {
		t.Fatalf("agent.start calls = %d, want 3", len(args))
	}
	for i, want := range [][]string{nil, []string{"--resume", "sess_1"}, nil} {
		if strings.Join(args[i], " ") != strings.Join(want, " ") {
			t.Fatalf("start %d args = %v, want %v", i, args[i], want)
		}
	}
	if fake.promptCount() != 2 {
		t.Fatalf("prompt calls = %d, want the initial plus the fallback prompt", fake.promptCount())
	}

	timeline, err := st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var sawResumeFailed, sawFallback bool
	for _, e := range timeline {
		if e.Type == "run.failed" && e.RunID == failed.ID && e.Payload["reason"] == "resume_failed" {
			sawResumeFailed = true
		}
		if e.Type == "run.starting" && e.RunID == view.Run.ID && e.Payload["fallback"] == true {
			sawFallback = true
		}
	}
	if !sawResumeFailed || !sawFallback {
		t.Fatalf("timeline missing resume fallback records (failed=%v fallback=%v): %+v", sawResumeFailed, sawFallback, timeline)
	}
}

func TestStartTaskAlwaysStartsFresh(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_manual_fresh"

	startTestTask(t, o, st, id)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}

	view, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run == nil || view.Run.Resumed || view.Run.Attempt != 2 {
		t.Fatalf("manual start run = %+v, want a fresh attempt", view.Run)
	}
	args := fake.startArgs()
	if len(args) != 2 || len(args[1]) != 0 {
		t.Fatalf("agent.start args = %v, want no resume args", args)
	}
	if fake.promptCount() != 2 {
		t.Fatalf("prompt calls = %d, want the prompt on both fresh starts", fake.promptCount())
	}
}

func TestStopDuringResumeFallbackWins(t *testing.T) {
	o, st, fake := newResumeTest(t, true)
	ctx := context.Background()
	const id = "tsk_stop_fallback"

	startTestTask(t, o, st, id)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask before retry: %v", err)
	}

	blocked, release := fake.blockNextFreshStart()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		_, err := o.RetryTask(ctx, id)
		errCh <- err
	}()

	select {
	case <-blocked:
	case <-time.After(testWaitBound(t)):
		t.Fatal("fallback start never reached agent.start")
	}

	view, err := o.StopTask(ctx, id)
	if err != nil {
		t.Fatalf("StopTask during fallback: %v", err)
	}
	if view.Status != model.TaskStopped {
		t.Fatalf("status = %s, want stopped", view.Status)
	}

	close(release)
	released = true
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RetryTask after a concurrent stop = %v, want the stopped task", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("RetryTask did not return after the stop")
	}

	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("final status = %s, want stopped", task.Status)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	last := runs[len(runs)-1]
	if last.Status != model.RunEnded || last.ExitReason != "stopped" {
		t.Fatalf("fallback run = %+v, want ended/stopped", last)
	}
}

func TestFailRunAttemptRefusesAfterStopIntent(t *testing.T) {
	o, st, _ := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_fail_attempt_intent"
	startTestTask(t, o, st, id)
	run, err := st.LatestRun(ctx, id)
	if err != nil || run == nil {
		t.Fatalf("LatestRun: %v %v", run, err)
	}

	att := &startAttempt{cancel: func() {}, intent: startIntentStop}
	o.mu.Lock()
	o.starting[id] = att
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.starting, id)
		o.mu.Unlock()
	})

	err = o.failRunAttempt(ctx, id, att, *run, "resume_failed")
	if !errors.Is(err, errStartCancelled) {
		t.Fatalf("failRunAttempt error = %v, want errStartCancelled", err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.ExitReason == "resume_failed" {
		t.Fatal("failRunAttempt wrote after a user stop intent")
	}
}
