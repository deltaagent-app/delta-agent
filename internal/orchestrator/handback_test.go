package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// handbackFixture is a live parent (settled in review on the fake herdr) in a
// project, ready to receive handbacks.
type handbackFixture struct {
	o       *Orchestrator
	st      *store.Store
	fake    *resumeFakeHerdr
	project *model.Project
	parent  *model.TaskView
}

func newHandbackFixture(t *testing.T) *handbackFixture {
	t.Helper()
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	parent, err := o.CreateTask(ctx, CreateTaskInput{
		Title: "Features", Prompt: "build the features", ProjectID: project.ID,
		AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask parent: %v", err)
	}
	if _, err := o.StartTask(ctx, parent.ID); err != nil {
		t.Fatalf("StartTask parent: %v", err)
	}
	waitTaskStatus(t, st, parent.ID, model.TaskReview)
	return &handbackFixture{o: o, st: st, fake: fake, project: project, parent: parent}
}

// subtask creates a delegated task of parentID that has run and settled in
// status, with reply as its agent's final text (none when empty).
func (f *handbackFixture) subtask(t *testing.T, parentID, key, reply string, status model.TaskStatus, rubricID string) *model.TaskView {
	t.Helper()
	ctx := context.Background()
	view, err := f.o.CreateTask(ctx, CreateTaskInput{
		Title: "Subtask " + key, Prompt: "do " + key, ProjectID: f.project.ID,
		AgentKind: "claude", Autostart: boolp(false), ParentID: parentID, SubtaskKey: key,
		RubricID: rubricID,
	})
	if err != nil {
		t.Fatalf("CreateTask subtask %s: %v", key, err)
	}
	now := time.Now().UTC()
	runID := "run_" + view.ID
	if err := f.st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: view.ID, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	msgs := []model.Message{{Role: model.RoleUser, Kind: model.KindText, Content: "do " + key}}
	if reply != "" {
		// An earlier text of the turn; the final reply comes after the tool call.
		msgs = append(msgs, model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: "Looking at it."})
	}
	msgs = append(msgs, model.Message{Role: model.RoleAssistant, Kind: model.KindToolUse, ToolName: "Bash", Content: "go test ./..."})
	for i, m := range msgs {
		m.RunID, m.CreatedAt = runID, now.Add(time.Duration(i)*time.Millisecond)
		if _, err := f.st.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	if reply != "" {
		if _, err := f.st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: model.RoleAssistant, Kind: model.KindText, Content: reply, CreatedAt: now.Add(time.Second),
		}); err != nil {
			t.Fatalf("AppendMessage reply: %v", err)
		}
	} else {
		// A run that only thought and called tools has no text reply.
		if _, err := f.st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: model.RoleAssistant, Kind: model.KindThinking, Content: "hmm", CreatedAt: now.Add(time.Second),
		}); err != nil {
			t.Fatalf("AppendMessage thinking: %v", err)
		}
	}
	if err := f.st.SetTaskStatus(ctx, view.ID, status, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	// As every real status change does, so the parent's wait follows the
	// settled status and not the queued one CreateTask announced.
	f.o.publish(events.TaskUpdated, view.ID, runID, 0)
	return view
}

func (f *handbackFixture) lastPrompt(t *testing.T) string {
	t.Helper()
	prompts := f.fake.promptsCopy()
	if len(prompts) == 0 {
		t.Fatal("no prompt reached the agent")
	}
	return prompts[len(prompts)-1]
}

func TestHandbackComposesTheOutcome(t *testing.T) {
	f := newHandbackFixture(t)
	ctx := context.Background()
	rubric, err := f.o.CreateRubric(ctx, f.project.ID, RubricInput{
		Name: strp("Done"), Criteria: &[]string{"Tests pass", "Docs updated"},
	})
	if err != nil {
		t.Fatalf("CreateRubric: %v", err)
	}
	// A long multi-byte reply: the cap must cut on a rune boundary.
	long := "Outcome: " + strings.Repeat("é", 6000) + " END"
	a := f.subtask(t, f.parent.ID, "export-endpoint", long, model.TaskReview, rubric.ID)
	if _, err := f.o.SetRubricCheck(ctx, a.ID, RubricCheckInput{Position: 0, State: "pass", Note: "go test green"}); err != nil {
		t.Fatalf("SetRubricCheck: %v", err)
	}
	art, err := f.st.CreateArtifact(ctx, model.Artifact{
		ProjectID: f.project.ID, TaskID: a.ID, Type: "doc", Title: "Export spec", HTML: "<html>spec</html>",
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	b := f.subtask(t, f.parent.ID, "copy", "", model.TaskDone, "")

	preview, err := f.o.HandbackPreview(ctx, f.parent.ID, []string{a.ID, b.ID, a.ID}, false)
	if err != nil {
		t.Fatalf("HandbackPreview: %v", err)
	}
	text := preview.Text
	if !preview.ParentLive || preview.ParentID != f.parent.ID || len(preview.Subtasks) != 2 {
		t.Fatalf("preview = %+v", preview)
	}
	if !strings.HasPrefix(text, HandbackHeading+"export-endpoint\n") {
		t.Fatalf("text does not start with the first heading:\n%.200s", text)
	}
	second := strings.Index(text, HandbackHeading+"copy\n")
	if second < 0 {
		t.Fatalf("text lacks the second section:\n%s", text)
	}
	first := text[:second]
	for _, want := range []string{
		`Task: "Subtask export-endpoint" (` + a.ID + `) · Agent: claude · Status: review`,
		"### Final reply\nOutcome: é",
		handbackReplyTruncated,
		"### Artifacts\n- Export spec (doc, id " + art.ID + ", version 1)",
		"### Definition of done (1 of 2 confirmed by the human)",
		"- [x] Tests pass (go test green)",
		"- [ ] Docs updated",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("first section lacks %q", want)
		}
	}
	if strings.Contains(first, " END") || strings.Contains(first, "Looking at it.") {
		t.Errorf("reply was not capped to the final message")
	}
	reply := first[strings.Index(first, "### Final reply\n")+len("### Final reply\n") : strings.Index(first, "\n\n### Artifacts")]
	if len(reply) > maxHandbackReplyBytes || !utf8.ValidString(reply) {
		t.Errorf("capped reply is %d bytes, valid UTF-8 %v", len(reply), utf8.ValidString(reply))
	}
	// The temp project is not a git checkout: no diff, no section, no error.
	if strings.Contains(text, "### Changed files") {
		t.Errorf("changed files without a diff:\n%s", text)
	}
	rest := text[second:]
	for _, want := range []string{"Status: done", "(The agent's latest run has no text reply.)"} {
		if !strings.Contains(rest, want) {
			t.Errorf("second section lacks %q:\n%s", want, rest)
		}
	}
	if len(preview.Artifacts) != 1 || preview.Artifacts[0].ID != art.ID {
		t.Fatalf("artifacts = %+v", preview.Artifacts)
	}
	if len(f.fake.promptsCopy()) != 1 {
		t.Fatal("a preview must not send anything")
	}
}

func TestHandbackSendsRecordsAndMarksDone(t *testing.T) {
	f := newHandbackFixture(t)
	ctx := context.Background()
	a := f.subtask(t, f.parent.ID, "api", "Added the endpoint. Not done: docs. Verified: go test.", model.TaskReview, "")
	b := f.subtask(t, f.parent.ID, "ui", "Built the dialog with /deploy notes.", model.TaskReview, "")
	art, err := f.st.CreateArtifact(ctx, model.Artifact{
		ProjectID: f.project.ID, TaskID: b.ID, Type: "design", Title: "Dialog board", HTML: "<html>board</html>",
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	res, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{SubtaskIDs: []string{a.ID, b.ID}, MarkDone: true})
	if err != nil {
		t.Fatalf("SendHandback: %v", err)
	}
	prompt := f.lastPrompt(t)
	for _, want := range []string{
		HandbackHeading + "api\n", "Added the endpoint.",
		HandbackHeading + "ui\n", "Built the dialog with /deploy notes.",
		artifactRefsHeading, "- Dialog board (design, id " + art.ID + ")",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("delivered prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Index(prompt, HandbackHeading+"api") > strings.Index(prompt, HandbackHeading+"ui") {
		t.Errorf("sections out of order")
	}
	if res.Seq == 0 || res.Parent == nil || len(res.MarkedDone) != 2 || len(res.DoneErrors) != 0 {
		t.Fatalf("result = %+v", res)
	}
	// The parent conversation shows one user message headed as a handback.
	msgs, _, err := f.o.Conversation(ctx, f.parent.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	handbacks := 0
	for _, m := range msgs {
		if m.Role == model.RoleUser && strings.HasPrefix(m.Content, HandbackHeading) {
			handbacks++
		}
	}
	if handbacks != 1 {
		t.Fatalf("handback messages in the parent conversation = %d", handbacks)
	}
	// Recorded on both sides; the subtasks are done.
	for _, sub := range res.Parent.Subtasks {
		if sub.HandedBackAt == nil || sub.Status != model.TaskDone {
			t.Errorf("subtask summary %s: handed_back_at=%v status=%s", sub.Key, sub.HandedBackAt, sub.Status)
		}
	}
	view, err := f.o.GetTask(ctx, a.ID)
	if err != nil || view.HandedBackAt == nil {
		t.Fatalf("subtask view handed_back_at = %v, %v", view, err)
	}
	if !strings.Contains(runMessages(t, f.o, "run_"+a.ID), `Outcome sent to the parent task "Features".`) {
		t.Errorf("subtask conversation lacks the handback status line")
	}
	for _, id := range []string{f.parent.ID, a.ID, b.ID} {
		if !hasEvent(t, f.st, id, "subtask.handed_back") {
			t.Errorf("task %s has no subtask.handed_back event", id)
		}
	}

	// Sending again needs confirmation, and refuses before anything is sent.
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskReview)
	before := len(f.fake.promptsCopy())
	if _, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{SubtaskIDs: []string{a.ID}}); !errors.Is(err, ErrAlreadyHandedBack) || !errors.Is(err, ErrConflict) {
		t.Fatalf("resend without confirmation: err = %v", err)
	}
	if len(f.fake.promptsCopy()) != before {
		t.Fatal("a refused resend reached the agent")
	}
	// A confirmed resend with the human's edit; the dropped heading comes back.
	if _, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{
		SubtaskIDs: []string{a.ID}, Text: "Only the API part matters.", Resend: true,
	}); err != nil {
		t.Fatalf("confirmed resend: %v", err)
	}
	if got := f.lastPrompt(t); !strings.HasPrefix(got, HandbackHeading+"api\n\nOnly the API part matters.") {
		t.Fatalf("edited prompt =\n%s", got)
	}
}

func TestHandbackMarkDoneHonoursTheRubricBeforeSending(t *testing.T) {
	f := newHandbackFixture(t)
	ctx := context.Background()
	rubric, err := f.o.CreateRubric(ctx, f.project.ID, RubricInput{Name: strp("Done"), Criteria: &[]string{"Reviewed"}})
	if err != nil {
		t.Fatalf("CreateRubric: %v", err)
	}
	a := f.subtask(t, f.parent.ID, "gated", "Done.", model.TaskReview, rubric.ID)
	before := len(f.fake.promptsCopy())
	if _, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{SubtaskIDs: []string{a.ID}, MarkDone: true}); !errors.Is(err, ErrRubricIncomplete) {
		t.Fatalf("err = %v, want ErrRubricIncomplete", err)
	}
	if len(f.fake.promptsCopy()) != before {
		t.Fatal("a refused handback reached the agent")
	}
	if handed, _ := f.st.HandedBackAt(ctx, []string{a.ID}); len(handed) != 0 {
		t.Fatal("a refused handback was recorded")
	}
}

func TestHandbackRefusals(t *testing.T) {
	f := newHandbackFixture(t)
	ctx := context.Background()
	done := f.subtask(t, f.parent.ID, "done-one", "All good.", model.TaskReview, "")

	// Not a subtask: a plain task, and a follow-up (parent set, no key).
	plain, err := f.o.CreateTask(ctx, CreateTaskInput{Prompt: "plain", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	followup, err := f.o.CreateTask(ctx, CreateTaskInput{
		Prompt: "more", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false), ParentID: f.parent.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{plain.ID, followup.ID} {
		if _, err := f.o.HandbackPreview(ctx, f.parent.ID, []string{id}, false); !errors.Is(err, ErrInvalid) {
			t.Errorf("preview of %s: err = %v, want ErrInvalid", id, err)
		}
		if _, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{SubtaskIDs: []string{id}}); !errors.Is(err, ErrInvalid) {
			t.Errorf("send of %s: err = %v, want ErrInvalid", id, err)
		}
	}
	if _, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no subtasks: err = %v, want ErrInvalid", err)
	}
	if _, err := f.o.HandbackPreview(ctx, f.parent.ID, []string{"tsk_missing"}, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing subtask: err = %v, want ErrNotFound", err)
	}

	// A subtask that is still running.
	running := f.subtask(t, f.parent.ID, "busy", "", model.TaskRunning, "")
	if _, err := f.o.SendHandback(ctx, f.parent.ID, HandbackInput{SubtaskIDs: []string{running.ID}}); !errors.Is(err, ErrConflict) ||
		errors.Is(err, ErrParentBusy) || !strings.Contains(err.Error(), "running") {
		t.Errorf("running subtask: err = %v", err)
	}

	// The parent's agent is mid-turn, then at a dialog.
	before := len(f.fake.promptsCopy())
	for _, status := range []string{"working", "blocked"} {
		if err := f.sendWhileAgent(ctx, f.parent.ID, done.ID, status); !errors.Is(err, ErrParentBusy) || !errors.Is(err, ErrConflict) {
			t.Errorf("parent %s: err = %v, want ErrParentBusy", status, err)
		}
	}
	if !strings.Contains(errString(f.sendWhileAgent(ctx, f.parent.ID, done.ID, "working")), "try again when it settles") {
		t.Errorf("busy refusal does not say to try again when the agent settles")
	}
	if len(f.fake.promptsCopy()) != before {
		t.Fatal("a refused handback reached the busy agent")
	}

	// A parent without a live agent.
	stopped := startedTask(t, f.o, CreateTaskInput{Prompt: "old parent", ProjectID: f.project.ID, AgentKind: "claude"})
	if err := f.st.SetTaskStatus(ctx, stopped.ID, model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	orphan := f.subtask(t, stopped.ID, "late", "Finished late.", model.TaskReview, "")
	preview, err := f.o.HandbackPreview(ctx, stopped.ID, []string{orphan.ID}, false)
	if err != nil || preview.ParentLive {
		t.Fatalf("preview for a stopped parent = %+v, %v", preview, err)
	}
	if _, err := f.o.SendHandback(ctx, stopped.ID, HandbackInput{SubtaskIDs: []string{orphan.ID}}); !errors.Is(err, ErrParentNotLive) ||
		!strings.Contains(err.Error(), "follow-up") {
		t.Errorf("stopped parent: err = %v, want ErrParentNotLive", err)
	}
	if handed, _ := f.st.HandedBackAt(ctx, []string{done.ID, orphan.ID}); len(handed) != 0 {
		t.Fatalf("refused handbacks were recorded: %v", handed)
	}
}

// sendWhileAgent sends one handback while the fake agent reports status and
// returns the error, restoring idle afterwards.
func (f *handbackFixture) sendWhileAgent(ctx context.Context, parentID, subtaskID, status string) error {
	f.fake.setStatus(status)
	defer f.fake.setStatus("idle")
	_, err := f.o.SendHandback(ctx, parentID, HandbackInput{SubtaskIDs: []string{subtaskID}})
	return err
}

func hasEvent(t *testing.T, st *store.Store, taskID, typ string) bool {
	t.Helper()
	events, err := st.ListEvents(context.Background(), taskID, 200)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	for _, e := range events {
		if e.Type == typ {
			return true
		}
	}
	return false
}

func TestHandbackPreviewAddsTheReadySubtasks(t *testing.T) {
	f := newHandbackFixture(t)
	ctx := context.Background()
	named := f.subtask(t, f.parent.ID, "named", "Named.", model.TaskReview, "")
	f.subtask(t, f.parent.ID, "done", "Done.", model.TaskDone, "")
	sent := f.subtask(t, f.parent.ID, "sent", "Sent before.", model.TaskReview, "")
	if err := f.st.MarkHandedBack(ctx, []string{sent.ID}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	f.subtask(t, f.parent.ID, "busy", "", model.TaskRunning, "")
	f.subtask(t, f.parent.ID, "failed", "", model.TaskFailed, "")

	// Without add_ready the preview carries what was named and lists the rest.
	preview, err := f.o.HandbackPreview(ctx, f.parent.ID, []string{named.ID}, false)
	if err != nil {
		t.Fatalf("HandbackPreview: %v", err)
	}
	if got := summaryKeys(preview.Subtasks); got != "named" {
		t.Errorf("subtasks = %s, want named", got)
	}
	if got := summaryKeys(preview.Ready); got != "done" {
		t.Errorf("ready = %s, want done (not the sent, running or failed ones)", got)
	}
	if preview.OpenSubtasks != 1 {
		t.Errorf("open subtasks = %d, want 1", preview.OpenSubtasks)
	}

	// With it every ready one joins the named, which stay first, up to the cap.
	var extra []string
	for i := range maxHandbackSubtasks {
		key := fmt.Sprintf("extra-%d", i)
		f.subtask(t, f.parent.ID, key, "Extra.", model.TaskReview, "")
		extra = append(extra, key)
	}
	preview, err = f.o.HandbackPreview(ctx, f.parent.ID, []string{sent.ID}, true)
	if err != nil {
		t.Fatalf("HandbackPreview add_ready: %v", err)
	}
	want := strings.Join(append([]string{"sent", "named", "done"}, extra[:maxHandbackSubtasks-3]...), ",")
	if got := summaryKeys(preview.Subtasks); got != want {
		t.Errorf("subtasks = %s, want %s", got, want)
	}
	if got, want := summaryKeys(preview.Ready), strings.Join(extra[maxHandbackSubtasks-3:], ","); got != want {
		t.Errorf("ready = %s, want %s", got, want)
	}
	if !strings.HasPrefix(preview.Text, HandbackHeading+"sent\n") {
		t.Errorf("the named subtask is not the first section:\n%.120s", preview.Text)
	}

	// add_ready never stands in for naming a subtask.
	if _, err := f.o.HandbackPreview(ctx, f.parent.ID, nil, true); !errors.Is(err, ErrInvalid) {
		t.Errorf("add_ready alone: err = %v, want ErrInvalid", err)
	}
}

func TestHandbackPreviewReportsTheParentAgent(t *testing.T) {
	f := newHandbackFixture(t)
	ctx := context.Background()
	sub := f.subtask(t, f.parent.ID, "one", "Done.", model.TaskReview, "")

	f.o.mu.Lock()
	runID := f.o.active[f.parent.ID].run.ID
	f.o.mu.Unlock()

	// Before the transcript reports a call: the run's last activity alone.
	preview, err := f.o.HandbackPreview(ctx, f.parent.ID, []string{sub.ID}, true)
	if err != nil {
		t.Fatalf("HandbackPreview: %v", err)
	}
	agent := preview.ParentAgent
	if agent == nil || agent.IdleSince == nil || time.Since(*agent.IdleSince) > time.Minute ||
		agent.ContextTokens != 0 || agent.CacheTTLSeconds != 0 {
		t.Fatalf("parent agent before a call = %+v", agent)
	}

	at := time.Now().Add(-90 * time.Minute).UTC().Truncate(time.Millisecond)
	f.o.noteLastCall(f.parent.ID, runID, transcript.LastCall{Prompt: 150_000, At: at, CacheTTL: time.Hour})
	// A report without a call keeps the one noted; another run's is ignored.
	f.o.noteLastCall(f.parent.ID, runID, transcript.LastCall{})
	f.o.noteLastCall(f.parent.ID, "run_other", transcript.LastCall{Prompt: 1, At: time.Now()})
	preview, err = f.o.HandbackPreview(ctx, f.parent.ID, []string{sub.ID}, true)
	if err != nil {
		t.Fatalf("HandbackPreview: %v", err)
	}
	agent = preview.ParentAgent
	if agent == nil || agent.IdleSince == nil || !agent.IdleSince.Equal(at) ||
		agent.ContextTokens != 150_000 || agent.CacheTTLSeconds != 3600 {
		t.Fatalf("parent agent = %+v, want the noted call", agent)
	}

	// A parent without a live agent reports none.
	stopped := startedTask(t, f.o, CreateTaskInput{Prompt: "old parent", ProjectID: f.project.ID, AgentKind: "claude"})
	if err := f.st.SetTaskStatus(ctx, stopped.ID, model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	orphan := f.subtask(t, stopped.ID, "late", "Late.", model.TaskReview, "")
	if preview, err := f.o.HandbackPreview(ctx, stopped.ID, []string{orphan.ID}, true); err != nil || preview.ParentAgent != nil {
		t.Fatalf("stopped parent preview = %+v, %v", preview, err)
	}
}

func summaryKeys(subs []model.SubtaskSummary) string {
	keys := make([]string, 0, len(subs))
	for _, s := range subs {
		keys = append(keys, s.Key)
	}
	return strings.Join(keys, ",")
}
