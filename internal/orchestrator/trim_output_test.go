package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// noTrimPause takes the pauses out of the trim for a test.
func noTrimPause(t *testing.T) {
	t.Helper()
	old := trimPause
	trimPause = 0
	t.Cleanup(func() { trimPause = old })
}

// seedTrimTask makes a task with status and finish, one ended run and the
// given messages, and returns the run id.
func seedTrimTask(t *testing.T, st *store.Store, id string, status model.TaskStatus, finished *time.Time, msgs ...model.Message) string {
	t.Helper()
	ctx := context.Background()
	created := time.Now().UTC().AddDate(0, 0, -90)
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Task " + id, Prompt: "do " + id, RepoPath: "/repo/trim", AgentKind: "claude",
		Status: status, CreatedAt: created, UpdatedAt: created, FinishedAt: finished,
	}); err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
	runID := "run_" + id
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: id, Attempt: 1, AgentKind: "claude", Status: model.RunEnded,
		StartedAt: created, LastActivityAt: created,
	}); err != nil {
		t.Fatalf("CreateRun(%s): %v", runID, err)
	}
	for _, m := range msgs {
		m.RunID = runID
		if m.CreatedAt.IsZero() {
			m.CreatedAt = created
		}
		if _, err := st.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	return runID
}

// toolOutput is a tool result of n bytes and more whose start, middle and
// end can be told apart, with multi-byte characters around the cuts.
func toolOutput(n int) string {
	line := "ok — ünïcödé test line ✓ wombat\n"
	var b strings.Builder
	b.WriteString("START of the output\n")
	for b.Len() < n {
		b.WriteString(line)
	}
	b.WriteString("END of the output")
	return b.String()
}

func listRunMessages(t *testing.T, st *store.Store, runID string) []model.Message {
	t.Helper()
	msgs, _, err := st.ListMessages(context.Background(), runID, 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	return msgs
}

func trimEvents(t *testing.T, st *store.Store, taskID string) []model.TimelineEvent {
	t.Helper()
	events, err := st.ListEvents(context.Background(), taskID, 100)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var out []model.TimelineEvent
	for _, e := range events {
		if e.Type == "task.output_trimmed" {
			out = append(out, e)
		}
	}
	return out
}

// The pass cuts the long tool output of tasks that finished before the
// cutoff, leaves recent tasks, short output and every other kind of message
// whole, records the cut on the task's timeline, and does nothing more on a
// second pass.
func TestOutputTrimCutsOldToolOutputOnly(t *testing.T) {
	noTrimPause(t)
	ctx := context.Background()
	o, st := newTestOrchestrator(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	recent := now.AddDate(0, 0, -2)
	long := toolOutput(40 << 10)
	reply := toolOutput(40 << 10)
	oldRun := seedTrimTask(t, st, "tsk_trim_old", model.TaskDone, &old,
		model.Message{Role: model.RoleUser, Kind: model.KindText, Content: "brief"},
		model.Message{Role: model.RoleAssistant, Kind: model.KindToolUse, ToolName: "Bash", Content: `{"command":"go test ./..."}`},
		model.Message{Role: model.RoleTool, Kind: model.KindToolResult, Content: long},
		model.Message{Role: model.RoleTool, Kind: model.KindToolResult, Content: "PASS"},
		model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: reply},
	)
	recentRun := seedTrimTask(t, st, "tsk_trim_recent", model.TaskDone, &recent,
		model.Message{Role: model.RoleTool, Kind: model.KindToolResult, Content: long},
	)
	reviewRun := seedTrimTask(t, st, "tsk_trim_review", model.TaskReview, nil,
		model.Message{Role: model.RoleTool, Kind: model.KindToolResult, Content: long},
	)

	// Off by default.
	o.runOutputTrim(ctx)
	if got := listRunMessages(t, st, oldRun)[2].Content; got != long {
		t.Fatal("trimmed with trim_tool_output_days at 0")
	}

	setConfig(o, func(c *config.Config) { c.Storage.TrimToolOutputDays = 7 })
	o.runOutputTrim(ctx)

	msgs := listRunMessages(t, st, oldRun)
	cut := msgs[2]
	if len(cut.Content) > 2*trimKeepBytes+64 || !utf8.ValidString(cut.Content) {
		t.Fatalf("trimmed output is %d bytes (valid UTF-8: %v), want its two ends", len(cut.Content), utf8.ValidString(cut.Content))
	}
	if !strings.HasPrefix(cut.Content, "START of the output\n") || !strings.HasSuffix(cut.Content, "END of the output") {
		t.Errorf("trimmed output lost its ends: %q", cut.Content)
	}
	if !strings.Contains(cut.Content, " KB trimmed …]") {
		t.Errorf("trimmed output does not say what went: %q", cut.Content)
	}
	if cut.ContentMsg == nil || cut.ContentMsg.Code != "server.message.outputTrimmed" {
		t.Fatalf("trimmed output note = %+v", cut.ContentMsg)
	}
	if days, _ := cut.ContentMsg.Params["days"].(float64); days != 7 {
		t.Errorf("note days = %v, want 7", cut.ContentMsg.Params["days"])
	}
	if size, _ := cut.ContentMsg.Params["size"].(string); !strings.HasSuffix(size, " KB") {
		t.Errorf("note size = %v, want a size in KB", cut.ContentMsg.Params["size"])
	}
	for i, want := range []string{"brief", `{"command":"go test ./..."}`, "", "PASS", reply} {
		if i == 2 {
			continue
		}
		if msgs[i].Content != want || msgs[i].ContentMsg != nil {
			t.Errorf("message %d (%s) changed", i, msgs[i].Kind)
		}
	}
	for _, run := range []string{recentRun, reviewRun} {
		if got := listRunMessages(t, st, run)[0]; got.Content != long || got.ContentMsg != nil {
			t.Errorf("run %s: output trimmed although its task is not old enough or not finished", run)
		}
	}

	events := trimEvents(t, st, "tsk_trim_old")
	if len(events) != 1 {
		t.Fatalf("%d task.output_trimmed events, want 1", len(events))
	}
	payload, _ := json.Marshal(events[0].Payload)
	var p struct{ Results, Days int }
	if err := json.Unmarshal(payload, &p); err != nil || p.Results != 1 || p.Days != 7 {
		t.Errorf("event payload = %s", payload)
	}
	if bytes, _ := events[0].Payload["bytes"].(float64); int(bytes) != len(long)-len(cut.Content) {
		t.Errorf("event bytes = %v, want %d", events[0].Payload["bytes"], len(long)-len(cut.Content))
	}

	// The task is marked: a second pass reads nothing and records nothing.
	tasks, err := st.TrimTasks(ctx, now.AddDate(0, 0, -7), nil, 10)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("TrimTasks after the pass = %+v, %v; want none", tasks, err)
	}
	o.runOutputTrim(ctx)
	if n := len(trimEvents(t, st, "tsk_trim_old")); n != 1 {
		t.Errorf("%d events after a second pass, want still 1", n)
	}
	if n := len(trimEvents(t, st, "tsk_trim_recent")); n != 0 {
		t.Errorf("the recent task has %d trim events", n)
	}
}

// A task with many long results is cut in several rewrites, and a task with
// nothing to cut is still marked, without a timeline row.
func TestOutputTrimRewritesInPiecesAndMarksEveryTask(t *testing.T) {
	noTrimPause(t)
	oldRows := trimChunkRows
	trimChunkRows = 3
	t.Cleanup(func() { trimChunkRows = oldRows })
	ctx := context.Background()
	o, st := newTestOrchestrator(t)
	old := time.Now().UTC().AddDate(0, 0, -30)
	var msgs []model.Message
	for i := 0; i < 10; i++ {
		msgs = append(msgs, model.Message{Role: model.RoleTool, Kind: model.KindToolResult, Content: toolOutput(8 << 10)})
	}
	run := seedTrimTask(t, st, "tsk_trim_many", model.TaskFailed, &old, msgs...)
	seedTrimTask(t, st, "tsk_trim_small", model.TaskStopped, &old,
		model.Message{Role: model.RoleTool, Kind: model.KindToolResult, Content: "small"})

	setConfig(o, func(c *config.Config) { c.Storage.TrimToolOutputDays = 7 })
	o.runOutputTrim(ctx)

	for i, m := range listRunMessages(t, st, run) {
		if m.ContentMsg == nil {
			t.Errorf("result %d not trimmed", i)
		}
	}
	events := trimEvents(t, st, "tsk_trim_many")
	if len(events) != 1 || events[0].Payload["results"] != float64(10) {
		t.Fatalf("events = %+v, want one for 10 results", events)
	}
	if n := len(trimEvents(t, st, "tsk_trim_small")); n != 0 {
		t.Errorf("a task with nothing to trim has %d trim events", n)
	}
	if tasks, err := st.TrimTasks(ctx, time.Now().UTC().AddDate(0, 0, -7), nil, 10); err != nil || len(tasks) != 0 {
		t.Errorf("TrimTasks after the pass = %+v, %v; want both tasks marked", tasks, err)
	}
}

// Changing the setting to a positive number asks the loop for a pass.
func TestTrimSettingKicksAPass(t *testing.T) {
	ctx := context.Background()
	o := newSettingsOrchestrator(t, settingsFile(t), nil)
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyTrimToolOutputDays: 60})); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	select {
	case <-o.live.trimKick:
	default:
		t.Fatal("no trim pass asked for after the setting turned on")
	}
	if got := o.conf().Storage.TrimToolOutputDays; got != 60 {
		t.Fatalf("trim_tool_output_days = %d, want 60", got)
	}
	view := o.Settings(ctx)
	if v := view.Editable.TrimToolOutputDays; v.Value != 60 || v.Source != "override" {
		t.Fatalf("editable trim = %+v", v)
	}
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyTrimToolOutputDays: 0})); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	select {
	case <-o.live.trimKick:
		t.Fatal("turning the trim off asked for a pass")
	default:
	}
}

func TestTrimCutPutsImagePlaceholdersInFirst(t *testing.T) {
	cut := trimCut(60)
	data := strings.Repeat("iVBORw0KGgo", 30<<10/11)
	image := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}`

	// Mostly image: the placeholder leaves it under the threshold, so the
	// row stays whole for the image cleanup.
	if _, _, ok := cut(`[{"type":"text","text":"done"},` + image + `]`); ok {
		t.Error("a result that is mostly one image was cut")
	}

	// Long text before an image: the cut keeps the image's placeholder in
	// the last kilobyte instead of half its base64.
	got, note, ok := cut(`[{"type":"text","text":"` + strings.Repeat("line\\n", 2000) + `"},` + image + `]`)
	if !ok || note == nil {
		t.Fatal("a long result with an image was not cut")
	}
	if strings.Contains(got, "iVBORw0KGgo") || !strings.Contains(got, `"text":"[image: PNG, `) {
		t.Errorf("cut result holds image data or lost the placeholder:\n%s", got[len(got)-200:])
	}
}

func TestTrimCutKeepsWholeCharactersAtBothEnds(t *testing.T) {
	cut := trimCut(60)
	if _, _, ok := cut(strings.Repeat("a", trimOverBytes)); ok {
		t.Error("an output of trimOverBytes was cut")
	}
	// A three-byte character on each side of both cut points.
	content := strings.Repeat("é", 4000) + strings.Repeat("€", 4000)
	got, note, ok := cut(content)
	if !ok || note == nil {
		t.Fatal("a long output was not cut")
	}
	if !utf8.ValidString(got) {
		t.Fatalf("cut output is not valid UTF-8")
	}
	head, tail, found := strings.Cut(got, "\n\n[… ")
	if !found {
		t.Fatalf("no trim line in %q", got)
	}
	_, tail, _ = strings.Cut(tail, " trimmed …]\n\n")
	if len(head) > trimKeepBytes || len(head) < trimKeepBytes-3 || len(tail) > trimKeepBytes || len(tail) < trimKeepBytes-3 {
		t.Errorf("kept %d and %d bytes, want about %d of each end", len(head), len(tail), trimKeepBytes)
	}
	if !strings.HasPrefix(content, head) || !strings.HasSuffix(content, tail) {
		t.Error("the kept ends are not the output's own")
	}
	if note.Params["days"] != 60 {
		t.Errorf("note days = %v", note.Params["days"])
	}
}

func TestTrimSize(t *testing.T) {
	for n, want := range map[int64]string{
		100:             "1 KB",
		1536:            "2 KB",
		340 << 10:       "340 KB",
		(1 << 20) - 1:   "1024 KB",
		5 * (1 << 19):   "2.5 MB",
		842 * (1 << 10): "842 KB",
	} {
		if got := trimSize(n); got != want {
			t.Errorf("trimSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestTrimChunkBoundsRowsAndBytes(t *testing.T) {
	outs := func(sizes ...int64) []store.TrimOutput {
		out := make([]store.TrimOutput, len(sizes))
		for i, s := range sizes {
			out[i] = store.TrimOutput{RowID: int64(i + 1), Bytes: s}
		}
		return out
	}
	many := make([]int64, 40)
	for i := range many {
		many[i] = 5000
	}
	for name, tc := range map[string]struct {
		in   []store.TrimOutput
		want int
	}{
		"rows":           {outs(many...), trimChunkRows},
		"bytes":          {outs(600<<10, 600<<10, 10), 1},
		"one long alone": {outs(3<<20, 10), 1},
		"all fit":        {outs(5000, 5000), 2},
	} {
		if got := trimChunk(tc.in); got != tc.want {
			t.Errorf("%s: trimChunk = %d, want %d", name, got, tc.want)
		}
	}
}
