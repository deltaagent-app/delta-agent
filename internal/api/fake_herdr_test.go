package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// fakeHerdr is the smallest Herdr stand-in that can carry an orchestrator run
// through start and mutation. It speaks newline-delimited JSON on a unix socket
// and draws a small Claude-style dialog that keys move through, so the dialog
// answer path is exercised against a screen that really changes.
type fakeHerdr struct {
	ln            net.Listener
	socket        string
	mu            sync.Mutex
	status        string
	stickyBlocked bool
	dialog        *fakeDialog
	keys          []string
	conns         map[net.Conn]struct{}
	// then replaces dialog once it closes, with the status lagging as
	// "idle" for lagReads agent.get calls before it reads "blocked".
	then     *fakeDialog
	lagReads int
	// keyLag makes the agent slow to take key presses, like a Claude whose
	// event loop is busy: agent.send_keys queues them, the screen stays as it
	// was until keyLag after the first one, then each agent.read takes one
	// queued key before it draws, so a read can land between two of them.
	// takeAt does the same by count: no key is taken until that many are
	// queued, however long that lasts.
	keyLag   time.Duration
	keysFrom time.Time
	takeAt   int
	taking   bool
	queued   []string
	// slowPoll holds up the first agent.get and the first agent.read after an
	// Enter, each by this long, like a herdr on a busy machine.
	slowPoll time.Duration
	delays   map[string]time.Duration
	// paneSize is the size pane.set_size last set; noSetSize makes the fake
	// answer pane.set_size with unknown_method, as herdr itself does.
	paneSize  herdr.PaneSize
	noSetSize bool
	// rawScreen, when set, is what agent.read shows in place of the
	// dialog: a screen the parser may not recognise.
	rawScreen string
}

// fakeHerdrError is a result that the fake sends as an error frame.
type fakeHerdrError struct{ code, message string }

// fakeDialog is a Claude-style numbered dialog: single choice, or multi-select
// with checkboxes and a Submit row. An input row takes typed text in place.
type fakeDialog struct {
	question string
	options  []string
	multi    bool
	checked  []bool
	input    int // index of the input row, -1 for none
	typed    string
	cursor   int
	// wrap moves the cursor from the last row to the first and back, as
	// Claude's lists do.
	wrap bool
	// bare draws unnumbered rows, as Claude's folder-trust dialog does.
	bare bool
	// tabs draws a multi-select question as Claude Code 2.1.358 does one of
	// several: its tab gets a mark once a box is ticked, and its last row
	// goes on to the next page.
	tabs bool
	// answer records how the dialog was closed: the chosen label, the
	// checked labels joined by ",", or "esc".
	answer string
}

func newFakeDialog(question string, options ...string) *fakeDialog {
	return &fakeDialog{question: question, options: options, checked: make([]bool, len(options)), input: -1}
}

// rows is the number of cursor stops: the options plus a Submit row.
func (d *fakeDialog) rows() int {
	if d.multi {
		return len(d.options) + 1
	}
	return len(d.options)
}

func (d *fakeDialog) render() string {
	var b strings.Builder
	submit, hint := "Submit", "Enter to select · ↑/↓ to navigate · Esc to cancel"
	b.WriteString("● Working on it\n\n")
	if d.tabs {
		submit, hint = "Next", "↑/↓ to navigate · ←/→ to switch · space to toggle · esc to cancel"
		if d.cursor >= d.input {
			hint = "↑/↓ to navigate · enter to confirm · esc to cancel"
		}
		mark := ""
		if slices.Contains(d.checked, true) {
			mark = " ✔"
		}
		b.WriteString(strings.Repeat("─", 60) + "\n  Ask  Colour ✔   Sizes" + mark + "   Submit\n\n")
	}
	b.WriteString(d.question + "\n\n")
	for i, label := range d.options {
		marker := "  "
		if d.cursor == i {
			marker = "❯ "
		}
		if i == d.input && d.typed != "" {
			label = d.typed
		}
		if d.bare {
			fmt.Fprintf(&b, "%s%s\n", marker, label)
			continue
		}
		box := ""
		if d.multi {
			box = "[ ] "
			if d.checked[i] {
				box = "[✔] "
			}
		}
		fmt.Fprintf(&b, "%s%d. %s%s\n", marker, i+1, box, label)
	}
	if d.multi {
		if d.cursor == len(d.options) {
			b.WriteString("❯    " + submit + "\n")
		} else {
			b.WriteString("     " + submit + "\n")
		}
	}
	b.WriteString("\n" + hint)
	return b.String()
}

// press applies one key and reports whether it closed the dialog.
func (d *fakeDialog) press(key string) bool {
	onInput := d.cursor == d.input
	switch {
	case key == "up" && d.cursor > 0:
		d.cursor--
	case key == "up" && d.wrap:
		d.cursor = d.rows() - 1
	case key == "down" && d.cursor < d.rows()-1:
		d.cursor++
	case key == "down" && d.wrap:
		d.cursor = 0
	case key == "esc":
		d.answer = "esc"
		return true
	case key == "enter":
		if d.multi && d.cursor < len(d.options) {
			d.checked[d.cursor] = !d.checked[d.cursor]
			return false
		}
		if d.multi {
			var picked []string
			for i, on := range d.checked {
				if on {
					label := d.options[i]
					if i == d.input {
						label = d.typed
					}
					picked = append(picked, label)
				}
			}
			d.answer = strings.Join(picked, ",")
			return true
		}
		d.answer = d.options[d.cursor]
		if d.cursor == d.input {
			d.answer = d.typed
		}
		return true
	case len(key) == 1 && key[0] >= '1' && key[0] <= '9':
		if onInput {
			d.typed += key
			return false
		}
		i := int(key[0] - '1')
		if d.multi && i < len(d.options) {
			d.checked[i] = !d.checked[i]
			d.cursor = i
		}
	}
	return false
}

// typeText models pane.send_text: text lands in the focused input row.
func (d *fakeDialog) typeText(text string) {
	if d.cursor == d.input {
		d.typed += text
		if d.multi {
			d.checked[d.input] = true
		}
	}
}

type fakeHerdrRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "herdr.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix %s: %v", socket, err)
	}
	f := &fakeHerdr{ln: ln, socket: socket, status: "idle", conns: make(map[net.Conn]struct{})}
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

func (f *fakeHerdr) accept() {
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

func (f *fakeHerdr) serve(conn net.Conn) {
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
		var req fakeHerdrRequest
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		frame := map[string]any{"id": req.ID}
		if result := f.result(req.Method, req.Params); result != nil {
			if e, ok := result.(fakeHerdrError); ok {
				frame["error"] = map[string]any{"code": e.code, "message": e.message}
			} else {
				frame["result"] = result
			}
		} else {
			frame["error"] = map[string]any{"code": "not_found", "message": "unknown method " + req.Method}
		}
		if err := enc.Encode(frame); err != nil {
			return
		}
	}
}

func (f *fakeHerdr) result(method string, params json.RawMessage) any {
	f.mu.Lock()
	delay := f.delays[method]
	delete(f.delays, method)
	f.mu.Unlock()
	time.Sleep(delay)
	switch method {
	case "workspace.create":
		return map[string]any{
			"type":      "workspace_created",
			"workspace": map[string]any{"workspace_id": "ws_1", "label": "task-test", "pane_count": 1},
			"tab":       map[string]any{"tab_id": "tab_1", "workspace_id": "ws_1"},
			"root_pane": map[string]any{"pane_id": "pane_1", "workspace_id": "ws_1", "tab_id": "tab_1"},
		}
	case "workspace.close":
		return map[string]any{"type": "workspace_closed"}
	case "agent.start":
		return map[string]any{"type": "agent_started", "agent": f.agent(), "argv": []string{"claude"}}
	case "agent.get":
		return map[string]any{"type": "agent_info", "agent": f.agent()}
	case "agent.prompt":
		return map[string]any{"type": "agent_prompted"}
	case "agent.send_keys":
		var p struct {
			Keys []string `json:"keys"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		f.keys = append(f.keys, p.Keys...)
		if f.slowPoll > 0 && slices.Contains(p.Keys, "enter") {
			f.delays = map[string]time.Duration{"agent.get": f.slowPoll, "agent.read": f.slowPoll}
		}
		if f.keyLag > 0 || f.takeAt > 0 {
			if f.keysFrom.IsZero() {
				f.keysFrom = time.Now().Add(f.keyLag)
			}
			f.queued = append(f.queued, p.Keys...)
			f.taking = f.taking || len(f.queued) >= f.takeAt
		} else {
			f.pressLocked(p.Keys)
		}
		f.mu.Unlock()
		return map[string]any{"type": "agent_keys_sent"}
	case "pane.send_text":
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		if f.dialog != nil {
			f.dialog.typeText(p.Text)
		}
		f.mu.Unlock()
		return map[string]any{"type": "ok"}
	case "agent.read":
		f.mu.Lock()
		if len(f.queued) > 0 && f.taking && !time.Now().Before(f.keysFrom) {
			f.pressLocked(f.queued[:1])
			f.queued = f.queued[1:]
		}
		text := "Do you want to trust this folder?\n❯ 1. Yes, proceed\n  2. No, exit"
		if f.dialog != nil {
			text = f.dialog.render()
		}
		if f.rawScreen != "" {
			text = f.rawScreen
		}
		f.mu.Unlock()
		return map[string]any{
			"type": "pane_read",
			"read": map[string]any{"pane_id": "pane_1", "source": "recent_unwrapped", "text": text},
		}
	case "pane.set_size":
		var p struct {
			PaneID string `json:"pane_id"`
			herdr.PaneSize
		}
		_ = json.Unmarshal(params, &p)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.noSetSize {
			return fakeHerdrError{"unknown_method", "unknown method pane.set_size"}
		}
		if p.PaneID != "pane_1" {
			return fakeHerdrError{"pane_not_found", "pane not found"}
		}
		f.paneSize = p.PaneSize
		return f.paneSize
	case "events.subscribe":
		return map[string]any{"type": "subscription_started"}
	default:
		return nil
	}
}

// pressLocked applies keys to the dialog and updates the status the way the
// agent would. Called with f.mu held.
func (f *fakeHerdr) pressLocked(keys []string) {
	closed := f.dialog == nil
	for _, k := range keys {
		if f.dialog != nil && f.dialog.press(k) {
			closed = true
		}
	}
	if closed && !f.stickyBlocked {
		f.status = "idle"
	}
	if closed && f.then != nil && f.dialog != nil && f.dialog.answer != "" {
		f.dialog, f.then = f.then, nil
		if f.lagReads == 0 {
			f.status = "blocked"
		}
	}
}

func (f *fakeHerdr) agent() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := f.status
	if f.then == nil && f.lagReads > 0 {
		if f.lagReads--; f.lagReads == 0 {
			f.status = "blocked"
		}
	}
	return map[string]any{
		"agent":         "claude",
		"agent_status":  status,
		"pane_id":       "pane_1",
		"workspace_id":  "ws_1",
		"tab_id":        "tab_1",
		"agent_session": map[string]any{"source": "claude", "agent": "claude", "kind": "session", "value": "sess_1"},
	}
}

func (f *fakeHerdr) setStatus(status string) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

// showDialog blocks the agent on d.
func (f *fakeHerdr) showDialog(d *fakeDialog) {
	f.mu.Lock()
	f.dialog = d
	f.status = "blocked"
	f.keys = nil
	f.mu.Unlock()
}

// sentKeys returns the keys sent since the last showDialog.
func (f *fakeHerdr) sentKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.keys...)
}

// answer returns how the current dialog was closed, "" while it is open.
func (f *fakeHerdr) answer() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dialog == nil {
		return ""
	}
	return f.dialog.answer
}

// setStickyBlocked keeps the agent blocked after agent.send_keys, modelling a
// dialog the TUI ignores.
func (f *fakeHerdr) setStickyBlocked(blocked bool) {
	f.mu.Lock()
	f.stickyBlocked = blocked
	f.mu.Unlock()
}

func testServerWithHerdr(t *testing.T) (*httptest.Server, *fakeHerdr, *store.Store) {
	t.Helper()
	return testServerWithHerdrConfig(t, nil)
}

// testServerWithHerdrConfig is testServerWithHerdr with a hook for phase-3
// options such as worktrees and queue limits.
func testServerWithHerdrConfig(t *testing.T, mutate func(*config.Config)) (*httptest.Server, *fakeHerdr, *store.Store) {
	t.Helper()
	installAPIFakeAgent(t, "claude")
	fake := newFakeHerdr(t)
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Herdr.Session = "test"
	cfg.UI.Notifications = false
	if mutate != nil {
		mutate(&cfg)
	}
	orch := orchestrator.New(orchestrator.Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{UI: testUI}).Handler())
	t.Cleanup(srv.Close)
	return srv, fake, st
}

func TestMutatingEndpointsReturnTaskView(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)

	var created model.TaskView
	code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "say OK", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}

	var started model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &started); code != http.StatusOK {
		t.Fatalf("start status = %d (%+v)", code, started)
	}
	if started.Run == nil || started.Run.ID == "" {
		t.Fatalf("start response is not a TaskView with a run: %+v", started)
	}

	cases := []struct {
		name   string
		path   string
		body   func() map[string]any
		before func()
	}{
		{name: "message", path: "/messages", body: func() map[string]any { return map[string]any{"text": "one more"} }},
		{name: "keys", path: "/keys", body: func() map[string]any { return map[string]any{"keys": []string{"enter"}} }},
		{
			name: "answer", path: "/answer",
			before: func() { fake.showDialog(newFakeDialog("Do you want to proceed?", "Yes", "No")) },
			body: func() map[string]any {
				return map[string]any{"dialog_id": fakeDialogID(t, fake), "option": 0}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.before != nil {
				tc.before()
			}
			var got model.TaskView
			code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+tc.path, tc.body(), &got)
			if code != http.StatusOK {
				t.Fatalf("status = %d (%+v)", code, got)
			}
			if got.ID != created.ID {
				t.Fatalf("response is not the updated TaskView: %+v", got)
			}
			if got.Title == "" || got.Status == "" {
				t.Fatalf("TaskView is missing base fields: %+v", got)
			}
			if got.Run == nil || got.Run.ID != started.Run.ID {
				t.Fatalf("TaskView is missing the live run: %+v", got.Run)
			}
		})
	}
}

// fakeDialogID is the fingerprint the UI would have been shown for the fake's
// current dialog.
func fakeDialogID(t *testing.T, f *fakeHerdr) string {
	t.Helper()
	f.mu.Lock()
	screen := f.dialog.render()
	f.mu.Unlock()
	d := prompt.Parse("claude", screen)
	if d == nil {
		t.Fatalf("fake dialog does not parse:\n%s", screen)
	}
	return d.ID
}

// startBlockedOn creates and starts a task whose agent comes up blocked on d.
func startBlockedOn(t *testing.T, srv *httptest.Server, fake *fakeHerdr, d *fakeDialog) model.TaskView {
	t.Helper()
	fake.showDialog(d)
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "say OK", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}
	var started model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &started); code != http.StatusOK {
		t.Fatalf("start status = %d (%+v)", code, started)
	}
	if started.Status != model.TaskNeedsInput {
		t.Fatalf("started status = %s, want needs_input while blocked", started.Status)
	}
	return started
}

func postAnswer(t *testing.T, srv *httptest.Server, taskID string, body map[string]any) (int, model.TaskView, errBody) {
	t.Helper()
	var raw json.RawMessage
	code := doJSON(t, "POST", srv.URL+"/api/tasks/"+taskID+"/answer", body, &raw)
	var view model.TaskView
	var eb errBody
	if code == http.StatusOK {
		_ = json.Unmarshal(raw, &view)
	} else {
		_ = json.Unmarshal(raw, &eb)
	}
	return code, view, eb
}

func TestTaskViewCarriesTheAgentsDialog(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "Yes, and don't ask again", "No"))

	var got model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.ID, nil, &got); code != http.StatusOK {
		t.Fatalf("get status = %d", code)
	}
	d := got.Dialog
	if d == nil {
		t.Fatal("needs_input task has no dialog")
	}
	if d.Question != "Do you want to proceed?" || len(d.Options) != 3 || d.Options[2].Label != "No" {
		t.Fatalf("dialog = %+v", d)
	}
	if d.ID != fakeDialogID(t, fake) || !d.Cancelable || d.Cursor != 0 {
		t.Fatalf("dialog id/cancelable/cursor = %q/%v/%d", d.ID, d.Cancelable, d.Cursor)
	}
}

func TestAnswerDialogNavigatesToTheChosenOption(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "Yes, and don't ask again", "No"))

	code, view, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": fakeDialogID(t, fake), "option": 2})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "No" {
		t.Fatalf("dialog answered %q, want No", got)
	}
	if got := strings.Join(fake.sentKeys(), ","); got != "down,down,enter" {
		t.Fatalf("keys = %s, want down,down,enter", got)
	}
	if view.Status == model.TaskNeedsInput || view.Dialog != nil {
		t.Fatalf("task still waiting after the dialog closed: %s %+v", view.Status, view.Dialog)
	}

	var conv struct {
		Messages []model.Message `json:"messages"`
	}
	doJSON(t, "GET", srv.URL+"/api/tasks/"+started.ID+"/conversation", nil, &conv)
	found := false
	for _, m := range conv.Messages {
		if m.Kind == model.KindStatus && m.Content == "Answered “Do you want to proceed?”: No" {
			found = true
		}
	}
	if !found {
		t.Fatalf("conversation does not record the answer: %+v", conv.Messages)
	}
}

func TestAnswerDialogRefusesAChangedDialog(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "No"))

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": "0000000000000000", "option": 0})
	if code != http.StatusConflict || eb.Error.Code != "dialog_changed" {
		t.Fatalf("answer = %d %+v, want 409 dialog_changed", code, eb)
	}
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("keys were sent to a dialog the user did not see: %v", keys)
	}
}

func TestAnswerDialogMultiSelect(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	d := newFakeDialog("Which extras do you want?", "Shadow", "Rounded corners", "Icon")
	d.multi = true
	d.checked[1] = true // pre-checked: must be unchecked
	started := startBlockedOn(t, srv, fake, d)

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": fakeDialogID(t, fake), "selected": []int{0, 2}})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "Shadow,Icon" {
		t.Fatalf("submitted %q, want Shadow,Icon", got)
	}
}

func TestAnswerDialogTypesIntoAnInputOption(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	d := newFakeDialog("Which color should the button be?", "Red", "Blue", "Type something.")
	d.input = 2
	started := startBlockedOn(t, srv, fake, d)
	id := fakeDialogID(t, fake)

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": id, "option": 2})
	if code != http.StatusBadRequest || eb.Error.Code != "invalid_input" {
		t.Fatalf("answer without text = %d %+v, want 400", code, eb)
	}
	code, _, eb = postAnswer(t, srv, started.ID, map[string]any{"dialog_id": id, "option": 2, "text": "teal,\nplease"})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "teal, please" {
		t.Fatalf("typed answer %q, want %q", got, "teal, please")
	}
}

func TestAnswerDialogCancel(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "No"))

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": fakeDialogID(t, fake), "cancel": true})
	if code != http.StatusOK {
		t.Fatalf("cancel status = %d (%+v)", code, eb)
	}
	if got := strings.Join(fake.sentKeys(), ","); got != "esc" {
		t.Fatalf("keys = %s, want esc", got)
	}
}

// TestAnswerDialogReturns409WhenDialogStaysOpen covers the confirmation gate:
// the answer was sent but the agent still shows the same dialog, so the API
// must not report success or move the task out of needs_input.
func TestAnswerDialogReturns409WhenDialogStaysOpen(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	fake.setStickyBlocked(true)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "No"))

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": fakeDialogID(t, fake), "option": 0})
	if code != http.StatusConflict || eb.Error.Code != "illegal_transition" {
		t.Fatalf("answer = %d %+v, want 409 illegal_transition", code, eb)
	}
	var got model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.ID, nil, &got); code != http.StatusOK {
		t.Fatalf("get status = %d", code)
	}
	if got.Status != model.TaskNeedsInput || got.Dialog == nil {
		t.Fatalf("task after an unconfirmed answer = %s %+v, want needs_input with its dialog", got.Status, got.Dialog)
	}
}

// TestAnswerDialogMultiSelectWithTypedAnswer covers Claude's "Type something"
// checkbox: typing redraws the row with the text, which changes the dialog's
// fingerprint mid-answer. The answer must still be submitted.
func TestAnswerDialogMultiSelectWithTypedAnswer(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	d := newFakeDialog("Which extras do you want?", "Shadow", "Icon", "Type something")
	d.multi = true
	d.input = 2
	started := startBlockedOn(t, srv, fake, d)

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{
		"dialog_id": fakeDialogID(t, fake), "selected": []int{0, 2}, "text": "Glow",
	})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "Shadow,Glow" {
		t.Fatalf("submitted %q, want Shadow,Glow", got)
	}
}

// TestAnswerDialogOfSeveralQuestions covers one of several questions as Claude
// Code 2.1.358 draws it: ticking a box marks the question's tab, which must not
// read as another dialog, and "Next" goes to the page that hands the answers in.
func TestAnswerDialogOfSeveralQuestions(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	d := newFakeDialog("Which sizes?", "Small", "Medium", "Large", "Type something else")
	d.multi, d.tabs, d.input = true, true, 3
	started := startBlockedOn(t, srv, fake, d)
	fake.mu.Lock()
	fake.then = newFakeDialog("Ready to submit your answers?", "Submit answers", "Cancel")
	fake.mu.Unlock()

	code, view, eb := postAnswer(t, srv, started.ID, map[string]any{
		"dialog_id": fakeDialogID(t, fake), "selected": []int{0, 2, 3}, "text": "Huge",
	})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if d.answer != "Small,Large,Huge" {
		t.Fatalf("submitted %q, want Small,Large,Huge", d.answer)
	}
	if view.Status != model.TaskNeedsInput || view.Dialog == nil || view.Dialog.Options[0].Label != "Submit answers" {
		t.Fatalf("after the answer: %s %+v, want the page to submit", view.Status, view.Dialog)
	}
}

// TestAnswerDialogFollowsTheNextPageWhileStatusLags covers OpenCode stepping
// from a question to its review screen: herdr reports the agent idle for a
// moment although the next page is already up. The task must stay waiting on
// that page, not drop to review.
func TestAnswerDialogFollowsTheNextPageWhileStatusLags(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	first := newFakeDialog("Which colour do you want?", "Red", "Blue")
	started := startBlockedOn(t, srv, fake, first)
	fake.mu.Lock()
	fake.then = newFakeDialog("Ready to submit your answers?", "Submit answers", "Cancel")
	fake.lagReads = 2
	fake.mu.Unlock()

	code, view, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": fakeDialogID(t, fake), "option": 1})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if first.answer != "Blue" {
		t.Fatalf("first dialog answered %q, want Blue", first.answer)
	}
	if view.Status != model.TaskNeedsInput || view.Dialog == nil || !strings.Contains(view.Dialog.Question, "submit") {
		t.Fatalf("after the answer: %s %+v, want needs_input on the review page", view.Status, view.Dialog)
	}
}

// trustDialog is Claude 2.1.332's folder-trust dialog: unnumbered, "No, exit"
// first and highlighted, and a list whose cursor wraps.
func trustDialog() *fakeDialog {
	d := newFakeDialog("Do you trust the files in this folder?", "No, exit", "Yes, I trust this folder")
	d.wrap, d.bare = true, true
	return d
}

// TestAnswerDialogSendsArrowsOnceToASlowAgent covers an agent that takes
// longer than a redraw poll to act on an arrow. Pressing it again would wrap
// Claude's trust dialog from "Yes, I trust this folder" back to "No, exit",
// and Enter would then exit Claude.
//
// The lag is longer than dialogSettleTimeout, after which the arrow was once
// repeated, and shorter than focusSettleTimeout. The answer gives up only on a
// read begun after the latter, so a busy machine cannot make it miss the key.
func TestAnswerDialogSendsArrowsOnceToASlowAgent(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, trustDialog())
	id := fakeDialogID(t, fake)
	fake.mu.Lock()
	fake.keyLag = 2 * time.Second
	fake.mu.Unlock()

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": id, "option": 1})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "Yes, I trust this folder" {
		t.Fatalf("dialog answered %q, want Yes, I trust this folder", got)
	}
	if got := strings.Join(fake.sentKeys(), ","); got != "down,enter" {
		t.Fatalf("keys = %s, want down,enter", got)
	}
}

// TestAnswerDialogLooksAgainAfterASlowPoll covers a poll that outlasts
// answerConfirmTimeout: its status was read before the agent took Enter, so it
// must not decide that the dialog stayed open.
func TestAnswerDialogLooksAgainAfterASlowPoll(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "No"))
	id := fakeDialogID(t, fake)
	fake.mu.Lock()
	fake.takeAt = 1 // Enter is taken by the read, after the status
	fake.slowPoll = 1600 * time.Millisecond
	fake.mu.Unlock()

	code, _, eb := postAnswer(t, srv, started.ID, map[string]any{"dialog_id": id, "option": 0})
	if code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "Yes" {
		t.Fatalf("dialog answered %q, want Yes", got)
	}
}

// TestAnswerDialogNeverConfirmsAHighlightOnItsWayPast covers an arrow from an
// answer that gave up, which the agent takes only during the next answer. A
// screen read between that arrow and the new one shows the chosen option, but
// the highlight moves on, so nothing may be confirmed.
func TestAnswerDialogNeverConfirmsAHighlightOnItsWayPast(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	started := startBlockedOn(t, srv, fake, trustDialog())
	id := fakeDialogID(t, fake)
	fake.mu.Lock()
	fake.takeAt = 2 // the first answer's down waits for the second's
	fake.mu.Unlock()
	yes := map[string]any{"dialog_id": id, "option": 1}

	// The agent takes nothing, however long the answer waits.
	code, _, eb := postAnswer(t, srv, started.ID, yes)
	if code != http.StatusConflict {
		t.Fatalf("first answer = %d %+v, want 409", code, eb)
	}
	// The screen still shows "No, exit", so this answer presses down too; the
	// agent takes the first answer's down, then this one.
	code, _, eb = postAnswer(t, srv, started.ID, yes)
	if code != http.StatusConflict {
		t.Fatalf("second answer = %d %+v, want 409", code, eb)
	}
	for _, k := range fake.sentKeys() {
		if k == "enter" {
			t.Fatalf("keys = %v: Enter was pressed on a highlight still moving", fake.sentKeys())
		}
	}
	if got := fake.answer(); got != "" {
		t.Fatalf("dialog answered %q, want it open", got)
	}

	// Caught up, the agent answers as asked.
	code, _, eb = postAnswer(t, srv, started.ID, yes)
	if code != http.StatusOK {
		t.Fatalf("third answer = %d (%+v)", code, eb)
	}
	if got := fake.answer(); got != "Yes, I trust this folder" {
		t.Fatalf("dialog answered %q, want Yes, I trust this folder", got)
	}
}
