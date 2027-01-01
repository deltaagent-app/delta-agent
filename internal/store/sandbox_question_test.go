package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A question is answered once, counts while its run is live, and stays untold
// until the agent heard the answer; so does consent to a secret.
func TestSandboxQuestions(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	p, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_1", ProjectID: p.ID, Title: "t", Prompt: "p", RepoPath: p.Path, AgentKind: "claude", Status: model.TaskRunning}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{ID: "run_1", TaskID: "tsk_1", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ask := func(q model.SandboxQuestion) *model.SandboxQuestion {
		t.Helper()
		q.ProjectID, q.TaskID, q.RunID = p.ID, "tsk_1", "run_1"
		out, err := st.CreateSandboxQuestion(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	host := ask(model.SandboxQuestion{Kind: model.SandboxQuestionHost, Host: "a.test", Port: 443, Private: true, Own: true, Address: "127.0.0.1", Doing: "curl"})
	push := ask(model.SandboxQuestion{Kind: model.SandboxQuestionPush, Branch: "b", Commit: "c", Commits: 2, Reason: "ci"})
	if host.Status != model.SandboxQuestionPending || !host.Own || host.Address != "127.0.0.1" || push.Commits != 2 || push.Reason != "ci" {
		t.Errorf("stored %+v and %+v", host, push)
	}
	pending := func(want int) {
		t.Helper()
		if n, err := st.PendingSandboxQuestionCounts(ctx); err != nil || n["tsk_1"] != want {
			t.Errorf("%v pending, %v, want %d", n, err, want)
		}
	}
	untold := func(want int) {
		t.Helper()
		if ids, err := st.UntoldAnswerTasks(ctx); err != nil || len(ids) != want {
			t.Errorf("untold = %v, %v, want %d", ids, err, want)
		}
	}
	pending(2)
	untold(0)
	if project, err := st.RowProject(ctx, "sandbox_question", host.ID); err != nil || project != p.ID {
		t.Errorf("project = %q, %v", project, err)
	}
	if ok, err := st.DecideSandboxQuestion(ctx, host.ID, model.SandboxQuestionAllowed, model.SandboxScopeTask, "usr_1", ""); err != nil || !ok {
		t.Fatalf("decide = %v, %v", ok, err)
	}
	if ok, err := st.DecideSandboxQuestion(ctx, host.ID, model.SandboxQuestionDenied, "", "", ""); err != nil || ok {
		t.Errorf("a second answer = %v, %v", ok, err)
	}
	pending(1)
	untold(1)
	if err := st.MarkSandboxQuestionsTold(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	untold(0)
	got, err := st.GetSandboxQuestion(ctx, host.ID)
	if err != nil || got.Status != model.SandboxQuestionAllowed || got.Scope != model.SandboxScopeTask || got.DecidedBy != "usr_1" || got.DecidedAt == nil || got.ToldAt == nil {
		t.Errorf("answered = %+v, %v", got, err)
	}
	if _, err := st.GetSandboxQuestion(ctx, "sbq_gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
	if list, err := st.ListRunSandboxQuestions(ctx, "run_1"); err != nil || len(list) != 2 || list[0].ID != push.ID {
		t.Errorf("list = %+v, %v", list, err)
	}

	secret, err := st.CreateSecretRequest(ctx, model.SecretRequest{ProjectID: p.ID, TaskID: "tsk_1", RunID: "run_1",
		SecretID: "sec_1", SecretName: "KEY", Reason: "r", Status: model.SecretRequestPending})
	if err != nil {
		t.Fatal(err)
	}
	untold(0)
	if _, err := st.db.Exec(`UPDATE secret_request SET status = 'approved' WHERE id = ?`, secret.ID); err != nil {
		t.Fatal(err)
	}
	untold(1)
	if list, err := st.UntoldSecretRequests(ctx, "run_1"); err != nil || len(list) != 1 {
		t.Errorf("untold secrets = %+v, %v", list, err)
	}
	if err := st.MarkSecretRequestsTold(ctx, secret.ID); err != nil {
		t.Fatal(err)
	}
	untold(0)
	if _, err := st.db.Exec(`UPDATE run SET ended_at = 1 WHERE id = 'run_1'`); err != nil {
		t.Fatal(err)
	}
	pending(0)
}
