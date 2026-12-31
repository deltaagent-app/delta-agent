package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// Whatever Delta Agent stores from a task, or that a person writes into
// the backlog, the library or an artifact, is masked before it is stored.
func TestTaskAndAPIWritesAreMasked(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	p := createTestProject(t, o, "Vault", repo)
	const value = "hunter2-printed-value"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	gh := fakeCred("ghp_", 36)
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_paths", ProjectID: p.ID, Title: "t", Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_paths", TaskID: "tsk_paths", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	leak := func(s string) bool { return strings.Contains(s, value) || strings.Contains(s, gh) }

	// An artifact the agent publishes from a file: the file is never masked
	// on disk, the stored copy is.
	file := filepath.Join(repo, ".delta-agent-artifacts", "report.html")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "<!doctype html><title>r</title><p>db " + value + " &amp; gh " + gh + "</p>"
	if err := os.WriteFile(file, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	block := "````delta-agent:artifact\nkey: report\ntype: doc\ntitle: Report for " + value + "\nfile: .delta-agent-artifacts/report.html\n````\n"
	o.captureArtifacts(ctx, "tsk_paths", replyRef{runID: "run_paths"}, block)
	list, err := o.TaskArtifacts(ctx, "tsk_paths")
	if err != nil || len(list) != 1 {
		t.Fatalf("published artifacts = %+v, %v", list, err)
	}
	art, err := o.GetArtifact(ctx, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if leak(art.HTML) || leak(art.Title) || !strings.Contains(art.HTML, "db [secret DB_PASS] &amp; gh [token github]") ||
		art.Title != "Report for [secret DB_PASS]" {
		t.Fatalf("stored artifact: title %q html %q", art.Title, art.HTML)
	}
	// Publishing the same file again is no new version.
	o.captureArtifacts(ctx, "tsk_paths", replyRef{runID: "run_paths"}, block)
	if again, _ := o.GetArtifact(ctx, art.ID); again.Version != 1 {
		t.Fatalf("republishing an unchanged file made v%d", again.Version)
	}

	// A person's artifact, issue, comment and memory.
	human, err := o.CreateArtifact(ctx, p.ID, ArtifactInput{Type: sp("html"), Title: sp("Notes"), HTML: sp("<p>" + value + "</p>")})
	if err != nil || leak(human.HTML) {
		t.Fatalf("human artifact = %+v, %v", human, err)
	}
	iss, err := o.CreateIssue(ctx, p.ID, IssueInput{Title: sp("Rotate " + value), Description: sp("token " + gh)})
	if err != nil {
		t.Fatal(err)
	}
	if iss.Title != "Rotate [secret DB_PASS]" || iss.Description != "token [token github]" {
		t.Fatalf("issue = %q / %q", iss.Title, iss.Description)
	}
	upd, err := o.UpdateIssue(ctx, p.ID, iss.ID, IssueInput{Description: sp("again " + value)})
	if err != nil || upd.Description != "again [secret DB_PASS]" {
		t.Fatalf("updated issue = %+v, %v", upd, err)
	}
	withComment, err := o.AddIssueComment(ctx, p.ID, iss.ID, IssueCommentInput{Body: "pw " + value})
	if err != nil || len(withComment.Comments) != 1 || withComment.Comments[0].Body != "pw [secret DB_PASS]" {
		t.Fatalf("comment = %+v, %v", withComment, err)
	}
	mem, err := o.CreateMemory(ctx, p.ID, MemoryInput{Content: sp("staging key " + gh)})
	if err != nil || mem.Content != "staging key [token github]" {
		t.Fatalf("memory = %+v, %v", mem, err)
	}

	exp, err := o.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(exp)
	if leak(string(raw)) {
		t.Error("the export holds a value")
	}
	lib, err := st.SearchLibrary(ctx, p.ID, "hunter2", 20)
	if err != nil {
		t.Fatal(err)
	}
	for kind, hits := range lib {
		if len(hits) > 0 {
			t.Errorf("library search finds the value in %d %s row(s)", len(hits), kind)
		}
	}
}

// While the key is locked a write that cannot be masked is refused, as the
// tailer waits, rather than stored unmasked.
func TestLockedKeyRefusesUnmaskableWrites(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	o.UnlockSecrets(keyTestToken)
	p := createTestProject(t, o, "Vault", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-locked")}); err != nil {
		t.Fatal(err)
	}
	o.forgetSecretsKey() // a restart: locked until the operator signs in
	if _, err := o.CreateIssue(ctx, p.ID, IssueInput{Title: sp("hunter2-locked")}); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("CreateIssue with a locked key: %v", err)
	}
	if _, err := o.CreateMemory(ctx, p.ID, MemoryInput{Content: sp("hunter2-locked")}); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("CreateMemory with a locked key: %v", err)
	}
	o.UnlockSecrets(keyTestToken)
	iss, err := o.CreateIssue(ctx, p.ID, IssueInput{Title: sp("hunter2-locked")})
	if err != nil || iss.Title != "[secret DB_PASS]" {
		t.Fatalf("CreateIssue once open = %+v, %v", iss, err)
	}
}

func TestWebhookPayloadIsMasked(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatGeneric
		cfg.Notifications.WebhookEvents = config.WebhookEventNames()
	})
	gh := fakeCred("ghp_", 36)
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_hookmask", Title: "Deploy with " + gh, Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskRunning, Error: "curl: Authorization: Bearer " + gh,
	}); err != nil {
		t.Fatal(err)
	}
	o.notifyWebhook("tsk_hookmask", "run_1", "", model.TaskFailed, "")
	got := waitWebhook(t, ch)
	if strings.Contains(string(got.body), gh) || !strings.Contains(string(got.body), "[token github]") {
		t.Fatalf("sent payload: %s", got.body)
	}
	deadline := time.Now().Add(testWaitBound(t))
	for {
		ds, err := o.ListWebhookDeliveries(ctx, WebhookDeliveryQuery{})
		if err != nil {
			t.Fatal(err)
		}
		if len(ds) == 1 {
			if strings.Contains(string(ds[0].Payload), gh) || strings.Contains(ds[0].TaskTitle, gh) {
				t.Fatalf("stored delivery: %q %s", ds[0].TaskTitle, ds[0].Payload)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deliveries = %+v", ds)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCheckOutputIsMasked(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	gh := fakeCred("ghp_", 36)
	createCheck(t, o, project, "env", "echo GH_TOKEN="+gh, testCheckTimeoutSeconds, true)
	createCheckTask(t, st, project, "tsk_checkmask", model.TaskFailed, nil)
	if _, err := o.RunChecks(context.Background(), "tsk_checkmask", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, st, "tsk_checkmask", allStatus(model.CheckPassed, 1))
	if out := runs[0].Output; strings.Contains(out, gh) || !strings.Contains(out, "GH_TOKEN=[token github]") {
		t.Fatalf("stored output = %q", out)
	}
}

// The tracker sees masked text both ways: a row stored before masking is
// pushed masked, a value written in the tracker is stored masked, and the
// next sync finds nothing to send or adopt.
func TestTrackerSyncMasksBothWays(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, true)
	ctx := context.Background()
	gh := fakeCred("ghp_", 36)

	// As a row written before masking would be: straight to the store.
	old, _, err := o.st.CreateIssue(ctx, model.Issue{
		ProjectID: projectID, Title: "Old " + gh, Description: "body " + gh,
		Status: model.IssueBacklog, Source: model.IssueSourceHuman,
	}, "TRK")
	if err != nil {
		t.Fatal(err)
	}
	o.noteIssueTracker(old.ID, true)
	o.FlushIssueTrackers(ctx)
	got, _ := o.st.GetIssue(ctx, old.ID)
	if got.External == nil {
		t.Fatalf("the old issue was not exported: %+v", got)
	}
	remote := fake.get(got.External.ID)
	if strings.Contains(remote.Title+remote.Body, gh) || remote.Title != "Old [token github]" {
		t.Fatalf("pushed %q / %q", remote.Title, remote.Body)
	}
	if strings.Contains(got.External.Snapshot, gh) {
		t.Fatalf("snapshot holds the credential: %s", got.External.Snapshot)
	}

	id := fake.add("Upstream "+gh, "pasted "+gh, true)
	mustSync(t, o, projectID)
	imported := issueByKey(t, o, projectID, id)
	if strings.Contains(imported.Title+imported.Description+imported.External.Snapshot, gh) {
		t.Fatalf("imported issue holds the credential: %+v", imported)
	}
	if imported.Title != "Upstream [token github]" {
		t.Fatalf("imported title = %q", imported.Title)
	}

	updates := fake.updateCount()
	if res := mustSync(t, o, projectID); res.Updated != 0 {
		t.Fatalf("a quiet sync adopted %d remote change(s)", res.Updated)
	}
	o.FlushIssueTrackers(ctx)
	if n := fake.updateCount(); n != updates {
		t.Fatalf("a quiet sync pushed %d update(s)", n-updates)
	}
	if remote := fake.get(id); remote.Body != "pasted "+gh {
		t.Fatalf("Delta Agent rewrote a remote issue nobody edited: %q", remote.Body)
	}

	// A comment row from before masking goes out masked.
	if _, err := o.st.CreateIssueComment(ctx, model.IssueComment{IssueID: old.ID, Source: model.CommentSourcePlatform, Body: "note " + gh}); err != nil {
		t.Fatal(err)
	}
	mustSync(t, o, projectID)
	for _, c := range fake.commentsOn(got.External.ID) {
		if strings.Contains(c.Body, gh) {
			t.Fatalf("pushed comment %q", c.Body)
		}
	}
	if len(fake.commentsOn(got.External.ID)) != 1 {
		t.Fatalf("comments pushed = %+v", fake.commentsOn(got.External.ID))
	}
}
