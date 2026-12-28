package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// blockedOnSecret puts a live needs_input task of projectID in o.active,
// blocked on a permission dialog that shows value: in the screen text, the
// command, a question tab, an option's label and its detail.
func blockedOnSecret(t *testing.T, o *Orchestrator, id, projectID, value string) (model.Task, model.Run) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	task := model.Task{
		ID: id, ProjectID: projectID, Title: id, Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskNeedsInput, CreatedAt: now, UpdatedAt: now,
	}
	if err := o.st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_" + id, TaskID: id, Attempt: 1, AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	cmd := `curl -H "Authorization: Bearer ` + value + `" https://api.example.test`
	d := &model.Dialog{
		ID: "f00d", Title: "Bash command", Question: "Do you want to proceed?", Context: cmd,
		Steps: []model.DialogStep{{Label: "Run " + value}},
		Options: []model.DialogOption{
			{Index: 0, Number: 1, Label: "Yes"},
			{Index: 1, Number: 2, Label: "Yes, and don't ask again for " + cmd, Detail: "allows " + value},
			{Index: 2, Number: 3, Label: "No"},
		},
		Cursor: 0, Layout: "list",
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: task, run: run, pending: "Bash command\n" + cmd + "\nDo you want to proceed?", dialog: d}
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.active, id)
		o.mu.Unlock()
	})
	return task, run
}

// dialogLeaks reports the first text of d that still holds value.
func dialogLeaks(d *model.Dialog, value string) string {
	texts := []string{d.Title, d.Question, d.Context}
	for _, s := range d.Steps {
		texts = append(texts, s.Label)
	}
	for _, opt := range d.Options {
		texts = append(texts, opt.Label, opt.Detail)
	}
	for _, s := range texts {
		if strings.Contains(s, value) {
			return s
		}
	}
	return ""
}

// The task view and the dashboard serve the agent's dialog masked, as the
// terminal view is; the cached dialog stays raw and keeps its fingerprint,
// so an answer still matches what the agent shows.
func TestPendingDialogIsMaskedWhenServed(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Vault", t.TempDir())
	const value = "hunter2-dialog-token"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("API_TOKEN"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	task, run := blockedOnSecret(t, o, "tsk_blocked", p.ID, value)

	view, err := o.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Dialog == nil {
		t.Fatal("task view has no dialog")
	}
	if leak := dialogLeaks(view.Dialog, value); leak != "" {
		t.Fatalf("task view dialog shows the secret: %q", leak)
	}
	if !strings.Contains(view.Dialog.Context, "[secret API_TOKEN]") || view.Dialog.ID != "f00d" ||
		len(view.Dialog.Options) != 3 || view.Dialog.Options[1].Index != 1 || view.Dialog.Layout != "list" {
		t.Fatalf("task view dialog = %+v", view.Dialog)
	}

	dr := o.dashboardRun(ctx, task, run, 0, nil)
	if dr.Dialog == nil || dr.PendingPrompt == "" {
		t.Fatalf("dashboard run = %+v, want its dialog and prompt", dr)
	}
	if leak := dialogLeaks(dr.Dialog, value); leak != "" || strings.Contains(dr.PendingPrompt, value) {
		t.Fatalf("dashboard shows the secret: dialog %q, prompt %q", leak, dr.PendingPrompt)
	}
	if !strings.Contains(dr.PendingPrompt, "[secret API_TOKEN]") {
		t.Fatalf("dashboard pending prompt = %q", dr.PendingPrompt)
	}

	// The cache keeps what the agent shows: answering navigates by it.
	o.mu.Lock()
	cached, pending := o.active[task.ID].dialog, o.active[task.ID].pending
	o.mu.Unlock()
	if dialogLeaks(cached, value) == "" || !strings.Contains(pending, value) {
		t.Fatalf("the cached dialog was masked in place: %+v / %q", cached, pending)
	}
}

// While the secrets key is locked the dialog cannot be masked, so it is not
// served at all; once the key opens it is served masked.
func TestPendingDialogIsWithheldWhileTheKeyIsLocked(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	p := createTestProject(t, o, "Vault", t.TempDir())
	o.UnlockSecrets(keyTestToken)
	const value = "hunter2-locked-dialog"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("API_TOKEN"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	task, run := blockedOnSecret(t, o, "tsk_locked", p.ID, value)

	o.forgetSecretsKey()
	if !o.maskBlocked(ctx, p.ID) {
		t.Fatal("masking does not wait for the key")
	}
	view, err := o.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Dialog != nil {
		t.Fatalf("task view serves the dialog while locked: %+v", view.Dialog)
	}
	if dr := o.dashboardRun(ctx, task, run, 0, nil); dr.Dialog != nil || dr.PendingPrompt != "" {
		t.Fatalf("dashboard serves the dialog while locked: %+v / %q", dr.Dialog, dr.PendingPrompt)
	}

	o.UnlockSecrets(keyTestToken)
	view, err = o.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Dialog == nil || dialogLeaks(view.Dialog, value) != "" {
		t.Fatalf("task view dialog once open = %+v", view.Dialog)
	}
}

// A project without sealed values still gets credential shapes masked, and a
// locked key does not hold its dialog back.
func TestPendingDialogMasksShapesWithoutSecrets(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	p := createTestProject(t, o, "Plain", t.TempDir())
	const value = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	task, run := blockedOnSecret(t, o, "tsk_plain", p.ID, value)
	o.forgetSecretsKey()

	dr := o.dashboardRun(ctx, task, run, 0, nil)
	if dr.Dialog == nil || dr.PendingPrompt == "" {
		t.Fatalf("dashboard run = %+v, want its dialog and prompt", dr)
	}
	if leak := dialogLeaks(dr.Dialog, value); leak != "" || strings.Contains(dr.PendingPrompt, value) {
		t.Fatalf("dashboard shows the token: dialog %q, prompt %q", leak, dr.PendingPrompt)
	}
}
