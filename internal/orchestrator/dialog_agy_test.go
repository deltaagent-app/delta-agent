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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// agyFakeDialog simulates Antigravity CLI 1.6.1's interactive question and
// trust dialogs over a real herdr unix socket.
type agyFakeDialog struct {
	ln     net.Listener
	socket string

	mu        sync.Mutex
	status    string
	question  string
	options   []string // options without the trailing Write-in... row
	hasOther  bool
	multi     bool
	checked   []bool
	cursor    int
	inEditor  bool
	typed     string
	keys      [][]string
	texts     []string
	submitted bool
	screen    string           // when set, renderLocked returns this raw screen
	press     func(key string) // when set, takes the keys; f.mu is held
	conns     map[net.Conn]struct{}
}

func newAgyFakeDialog(t *testing.T, question string, options []string, multi, hasOther bool, cursor int) *agyFakeDialog {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "herdr.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix %s: %v", socket, err)
	}
	f := &agyFakeDialog{
		ln:       ln,
		socket:   socket,
		status:   "blocked",
		question: question,
		options:  slices.Clone(options),
		hasOther: hasOther,
		multi:    multi,
		checked:  make([]bool, len(options)),
		cursor:   cursor,
		conns:    make(map[net.Conn]struct{}),
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns[conn] = struct{}{}
			f.mu.Unlock()
			go f.serve(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		f.mu.Lock()
		for c := range f.conns {
			_ = c.Close()
		}
		f.mu.Unlock()
	})
	return f
}

func (f *agyFakeDialog) serve(conn net.Conn) {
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
		res, apiErr := f.handle(req.Method, req.Params)
		frame := map[string]any{"id": req.ID}
		if apiErr != nil {
			frame["error"] = apiErr
		} else {
			frame["result"] = res
		}
		if err := enc.Encode(frame); err != nil {
			return
		}
	}
}

func (f *agyFakeDialog) agentLocked() map[string]any {
	return map[string]any{
		"agent_id":     "agt_1",
		"name":         "agy-test",
		"agent":        "agy",
		"pane_id":      "pane_1",
		"workspace_id": "ws_1",
		"tab_id":       "tab_1",
		"agent_status": f.status,
	}
}

func (f *agyFakeDialog) rowCountLocked() int {
	n := len(f.options)
	if f.hasOther {
		n++
	}
	return n
}

func (f *agyFakeDialog) renderLocked() string {
	if f.submitted {
		return "Done\n? for shortcuts\n"
	}
	if f.screen != "" {
		return f.screen
	}
	var b strings.Builder
	b.WriteString("Question\n")
	b.WriteString(strings.Repeat("─", 40) + "\n\n")
	b.WriteString("Question 1/1: " + f.question + "\n\n")
	for i, label := range f.options {
		mark := "  "
		if i == f.cursor {
			mark = "> "
		}
		if f.multi {
			box := "[ ]"
			if f.checked[i] {
				box = "[x]"
			}
			fmt.Fprintf(&b, "%s%d. %s %s\n", mark, i+1, box, label)
		} else {
			fmt.Fprintf(&b, "%s%d. %s\n", mark, i+1, label)
		}
	}
	if f.hasOther {
		mark := "  "
		if f.cursor == len(f.options) {
			mark = "> "
		}
		fmt.Fprintf(&b, "%s%d. Write-in...\n", mark, len(f.options)+1)
	}
	b.WriteString("\n")
	if f.inEditor {
		b.WriteString("  Your answer:\n")
		b.WriteString("  " + f.typed + "\n\n")
		b.WriteString("  enter Submit · esc Back\n")
	} else {
		if f.multi {
			b.WriteString("  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip\n")
		} else {
			b.WriteString("  ↑/↓ Navigate · enter Select · esc Skip\n")
		}
	}
	b.WriteString("esc to cancel\n")
	return b.String()
}

func (f *agyFakeDialog) pressKeyLocked(key string) {
	if f.press != nil {
		f.press(key)
		return
	}
	switch key {
	case "up":
		if f.cursor > 0 {
			f.cursor--
		}
	case "down":
		if f.cursor < f.rowCountLocked()-1 {
			f.cursor++
		}
	case "space":
		if f.multi && !f.inEditor && f.cursor < len(f.options) {
			f.checked[f.cursor] = !f.checked[f.cursor]
		}
	case "enter":
		if f.inEditor {
			f.submitted, f.status = true, "idle"
			return
		}
		if f.hasOther && f.cursor == len(f.options) {
			f.inEditor = true
			return
		}
		f.submitted, f.status = true, "idle"
	case "esc":
		if f.inEditor {
			f.inEditor, f.typed = false, ""
			return
		}
		f.submitted, f.status = true, "idle"
	default:
		if n, err := strconv.Atoi(key); err == nil && n >= 1 && n <= 9 && f.multi && !f.inEditor && n <= len(f.options) {
			f.cursor = n - 1
			f.checked[n-1] = !f.checked[n-1]
		}
	}
}

func (f *agyFakeDialog) handle(method string, params json.RawMessage) (any, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "agent.get":
		return map[string]any{"type": "agent_info", "agent": f.agentLocked()}, nil
	case "agent.list":
		return map[string]any{"type": "agent_list", "agents": []any{f.agentLocked()}}, nil
	case "agent.read":
		return map[string]any{
			"type": "pane_read",
			"read": map[string]any{"pane_id": "pane_1", "source": "visible", "text": f.renderLocked()},
		}, nil
	case "agent.send_keys":
		var p struct {
			Keys []string `json:"keys"`
		}
		_ = json.Unmarshal(params, &p)
		f.keys = append(f.keys, slices.Clone(p.Keys))
		for _, k := range p.Keys {
			f.pressKeyLocked(k)
		}
		return map[string]any{"type": "agent_keys_sent"}, nil
	case "pane.send_text":
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		f.texts = append(f.texts, p.Text)
		if f.inEditor {
			f.typed += p.Text
		}
		return map[string]any{"type": "pane_text_sent"}, nil
	default:
		return nil, map[string]any{"code": "unknown_method", "message": method}
	}
}

func newAgyDialogOrchestrator(t *testing.T, fake *agyFakeDialog, taskID string) (*Orchestrator, *model.Dialog) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = transcript.AgentAgy
	cfg.Herdr.Session = "test"
	o := New(Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	t.Cleanup(o.Close)

	ctx := context.Background()
	createTestTask(t, st, taskID, model.TaskNeedsInput)
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.Run{
		ID: "run_" + taskID, TaskID: taskID, Attempt: 1, HerdrSession: "test",
		PaneID: "pane_1", AgentName: "agy-test", AgentKind: transcript.AgentAgy,
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[taskID] = &activeRun{task: *task, run: run}
	o.mu.Unlock()

	fake.mu.Lock()
	raw := fake.renderLocked()
	fake.mu.Unlock()
	d := prompt.Parse(transcript.AgentAgy, raw)
	if d == nil {
		t.Fatalf("prompt.Parse(agy) returned nil for:\n%s", raw)
	}
	return o, d
}

func TestAgyAnswerSingleWriteIn(t *testing.T) {
	fake := newAgyFakeDialog(t, "Which color?", []string{"Blue", "Green", "Amber"}, false, true, 0)
	o, d := newAgyDialogOrchestrator(t, fake, "tsk_agy_single_writein")
	opt := 3
	if err := o.AnswerDialog(context.Background(), "tsk_agy_single_writein", DialogAnswer{
		DialogID: d.ID, Option: &opt, Text: "Teal",
	}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !fake.submitted || fake.typed != "Teal" || !slices.Equal(fake.texts, []string{"Teal"}) {
		t.Fatalf("submitted=%v typed=%q texts=%v keys=%v", fake.submitted, fake.typed, fake.texts, fake.keys)
	}
}

func TestAgyAnswerMultiMovesOffWriteInBeforeSubmit(t *testing.T) {
	fake := newAgyFakeDialog(t, "Which toppings?", []string{"Cheese", "Olives", "Peppers"}, true, true, 3)
	o, d := newAgyDialogOrchestrator(t, fake, "tsk_agy_multi_off_other")
	if err := o.AnswerDialog(context.Background(), "tsk_agy_multi_off_other", DialogAnswer{
		DialogID: d.ID, Selected: []int{},
	}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !fake.submitted || fake.inEditor {
		t.Fatalf("submitted=%v inEditor=%v keys=%v", fake.submitted, fake.inEditor, fake.keys)
	}
	if !slices.Equal(fake.checked, []bool{false, false, false}) {
		t.Fatalf("checked=%v, want [false false false]", fake.checked)
	}
}

func TestAgyAnswerMultiWithWriteIn(t *testing.T) {
	fake := newAgyFakeDialog(t, "Which toppings?", []string{"Cheese", "Olives", "Peppers"}, true, true, 0)
	o, d := newAgyDialogOrchestrator(t, fake, "tsk_agy_multi_writein")
	if err := o.AnswerDialog(context.Background(), "tsk_agy_multi_writein", DialogAnswer{
		DialogID: d.ID, Selected: []int{0, 3}, Text: "Basil",
	}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !fake.submitted || fake.typed != "Basil" || !slices.Equal(fake.checked, []bool{true, false, false}) {
		t.Fatalf("submitted=%v typed=%q checked=%v keys=%v", fake.submitted, fake.typed, fake.checked, fake.keys)
	}
}

func TestAgyAnswerMultiValidation(t *testing.T) {
	fake := newAgyFakeDialog(t, "Which toppings?", []string{"Cheese", "Olives"}, true, true, 0)
	o, d := newAgyDialogOrchestrator(t, fake, "tsk_agy_multi_invalid")
	// Write-in row requires non-empty text.
	if err := o.AnswerDialog(context.Background(), "tsk_agy_multi_invalid", DialogAnswer{
		DialogID: d.ID, Selected: []int{2},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing write-in text err = %v, want ErrInvalid", err)
	}
	// Out-of-range index is rejected.
	if err := o.AnswerDialog(context.Background(), "tsk_agy_multi_invalid", DialogAnswer{
		DialogID: d.ID, Selected: []int{99},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("out-of-range err = %v, want ErrInvalid", err)
	}
}

func TestAgyToggleOption10UsesSpace(t *testing.T) {
	opts := make([]string, 10)
	for i := range opts {
		opts[i] = fmt.Sprintf("Item %d", i+1)
	}
	fake := newAgyFakeDialog(t, "Pick items?", opts, true, false, 0)
	o, d := newAgyDialogOrchestrator(t, fake, "tsk_agy_multi_10")
	if err := o.AnswerDialog(context.Background(), "tsk_agy_multi_10", DialogAnswer{
		DialogID: d.ID, Selected: []int{9},
	}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !fake.submitted || !fake.checked[9] {
		t.Fatalf("submitted=%v checked[9]=%v keys=%v", fake.submitted, fake.checked[9], fake.keys)
	}
	sawSpace := false
	for _, ks := range fake.keys {
		if slices.Contains(ks, "space") {
			sawSpace = true
		}
	}
	if !sawSpace {
		t.Fatalf("expected space key to toggle option 10, keys=%v", fake.keys)
	}
}

func TestAgyMidTurnFileAccessReportedIdleParksNeedsInput(t *testing.T) {
	fileAccessScreen := strings.Join([]string{
		"File access",
		strings.Repeat("─", 80),
		"",
		"Read: /tmp/demo-platform/worktrees/tsk_demo/.git",
		"",
		"Allow access to this file?",
		"> 1. Yes, allow access",
		"  2. No, deny access",
		"",
		"  ↑/↓ Navigate",
		"esc to cancel   auto · Gemini Helium · xhigh · ⚑ 1 needs you",
	}, "\n")
	fake := newAgyFakeDialog(t, "", nil, false, false, 0)
	fake.status = "idle"
	fake.screen = fileAccessScreen

	t.Setenv("HOME", t.TempDir())
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = transcript.AgentAgy
	cfg.Herdr.Session = "test"
	o := New(Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	t.Cleanup(o.Close)

	const taskID = "tsk_agy_file_access"
	ctx := context.Background()
	createTestTask(t, st, taskID, model.TaskRunning)
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.Run{
		ID: "run_" + taskID, TaskID: taskID, Attempt: 1, HerdrSession: "test",
		PaneID: "pane_1", AgentName: "agy-test", AgentKind: transcript.AgentAgy,
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[taskID] = &activeRun{task: *task, run: run}
	o.byPane["pane_1"] = taskID
	o.mu.Unlock()

	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

	got, err := o.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.Status != model.TaskNeedsInput {
		t.Fatalf("status = %s, want needs_input", got.Task.Status)
	}
	if got.Dialog == nil || got.Dialog.Title != "File access" || got.Dialog.Question != "Allow access to this file?" {
		t.Fatalf("dialog = %+v, want File access / Allow access to this file?", got.Dialog)
	}
	if got.Dialog.Context != "Read: /tmp/demo-platform/worktrees/tsk_demo/.git" {
		t.Fatalf("dialog context = %q", got.Dialog.Context)
	}
	if !timelineHas(t, o, taskID, "dialog.unreported") {
		t.Fatal("timeline has no dialog.unreported event")
	}

	opt := 0
	if err := o.AnswerDialog(ctx, taskID, DialogAnswer{DialogID: got.Dialog.ID, Option: &opt}); err != nil {
		t.Fatalf("AnswerDialog: %v", err)
	}
	fake.mu.Lock()
	submitted := fake.submitted
	fake.mu.Unlock()
	if !submitted {
		t.Fatal("expected AnswerDialog to submit the file access prompt")
	}
}

func TestAgyMidTurnIdleWithoutDialogMovesToReview(t *testing.T) {
	fake := newAgyFakeDialog(t, "", nil, false, false, 0)
	fake.status = "idle"
	fake.screen = "Done.\n? for shortcuts\n"

	t.Setenv("HOME", t.TempDir())
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = transcript.AgentAgy
	cfg.Herdr.Session = "test"
	o := New(Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	t.Cleanup(o.Close)

	const taskID = "tsk_agy_idle_review"
	ctx := context.Background()
	createTestTask(t, st, taskID, model.TaskRunning)
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.Run{
		ID: "run_" + taskID, TaskID: taskID, Attempt: 1, HerdrSession: "test",
		PaneID: "pane_1", AgentName: "agy-test", AgentKind: transcript.AgentAgy,
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[taskID] = &activeRun{task: *task, run: run}
	o.byPane["pane_1"] = taskID
	o.mu.Unlock()

	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

	got, err := o.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.Status != model.TaskReview {
		t.Fatalf("status = %s, want review", got.Task.Status)
	}
	if got.Dialog != nil {
		t.Fatalf("dialog = %+v, want nil", got.Dialog)
	}
}
