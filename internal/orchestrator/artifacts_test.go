package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestArtifactCreateUpdateAndValidation(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())

	a, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title:       strp("Release plan"),
		Description: strp("The 1.4 cut"),
		Type:        strp("document"),
		HTML:        strp("<html><body>plan</body></html>"),
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	if a.Type != model.ArtifactTypeDoc || a.Version != 1 || a.CreatedBy != model.ArtifactByUser {
		t.Fatalf("created = %+v", a)
	}

	// Renaming does not bump the content version.
	renamed, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{Title: strp("Release plan v1")})
	if err != nil {
		t.Fatalf("UpdateArtifact title: %v", err)
	}
	if renamed.Version != 1 || renamed.Title != "Release plan v1" {
		t.Fatalf("renamed = %+v", renamed)
	}
	// Changing the HTML does.
	updated, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{
		HTML: strp("<html><body>plan v2</body></html>"),
	})
	if err != nil {
		t.Fatalf("UpdateArtifact html: %v", err)
	}
	if updated.Version != 2 || !strings.Contains(updated.HTML, "plan v2") {
		t.Fatalf("updated = %+v", updated)
	}

	list, err := o.ListArtifacts(ctx, project.ID, "doc", "", 20)
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	if len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("list = %+v", list)
	}
	if _, err := o.ListArtifacts(ctx, project.ID, "hologram", "", 20); err == nil {
		t.Fatal("unknown type filter was accepted")
	}

	if _, err := o.CreateArtifact(ctx, "", ArtifactInput{
		Title: strp("No project"), HTML: strp("<html></html>"),
	}); err == nil {
		t.Fatal("artifact without a project was accepted")
	}
	if _, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("Bad type"), Type: strp("hologram"), HTML: strp("<html></html>"),
	}); err == nil {
		t.Fatal("unknown artifact type was accepted")
	}
	if _, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("No body"), Type: strp("html"),
	}); err == nil {
		t.Fatal("empty artifact html was accepted")
	}
	if _, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("Huge"), HTML: strp(strings.Repeat("x", 2*1024*1024)),
	}); err == nil {
		t.Fatal("oversized artifact was accepted")
	}
}

func TestCaptureArtifactsCreatesAndRevises(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	now := time.Now().UTC()
	task := model.Task{
		ID: "tsk_art", Title: "Make a deck", Prompt: "make it", RepoPath: t.TempDir(),
		ProjectID: project.ID, AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_art", TaskID: task.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	message := "Deck is ready.\n\n" +
		"````delta-agent:artifact\n" +
		"key: launch-deck\n" +
		"type: slides\n" +
		"title: Launch deck\n" +
		"description: Five slides\n" +
		"---\n" +
		"<html><body><section>Slide</section></body></html>\n" +
		"````\n"
	o.captureArtifacts(ctx, task.ID, replyRef{runID: "run_art"}, message)
	list, err := o.TaskArtifacts(ctx, task.ID)
	if err != nil {
		t.Fatalf("TaskArtifacts: %v", err)
	}
	if len(list) != 1 || list[0].Type != model.ArtifactTypeSlides || list[0].Version != 1 {
		t.Fatalf("created artifacts = %+v", list)
	}
	if list[0].ProjectID != project.ID {
		t.Fatalf("artifact project = %q", list[0].ProjectID)
	}

	// Reusing the key revises the same artifact instead of creating another.
	revised := strings.Replace(message, "<section>Slide</section>", "<section>Slide two</section>", 1)
	o.captureArtifacts(ctx, task.ID, replyRef{runID: "run_art"}, revised)
	list, err = o.TaskArtifacts(ctx, task.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("after revise = %+v, %v", list, err)
	}
	if list[0].Version != 2 {
		t.Fatalf("revised version = %d, want 2", list[0].Version)
	}
	full, err := o.GetArtifact(ctx, list[0].ID)
	if err != nil || !strings.Contains(full.HTML, "Slide two") {
		t.Fatalf("revised html = %+v, %v", full, err)
	}
	if full.CreatedBy != model.ArtifactByAgent {
		t.Fatalf("created_by = %q", full.CreatedBy)
	}

	// A new key creates a second artifact.
	second := strings.Replace(message, "key: launch-deck", "key: appendix", 1)
	o.captureArtifacts(ctx, task.ID, replyRef{runID: "run_art"}, second)
	if list, err := o.TaskArtifacts(ctx, task.ID); err != nil || len(list) != 2 {
		t.Fatalf("second artifact = %+v, %v", list, err)
	}
}

func TestArtifactsAreProjectScoped(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	one := createTestProject(t, o, "One", t.TempDir())
	two := createTestProject(t, o, "Two", t.TempDir())

	if _, err := o.CreateArtifact(ctx, one.ID, ArtifactInput{
		Title: strp("One page"), HTML: strp("<html>one</html>"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateArtifact(ctx, two.ID, ArtifactInput{
		Title: strp("Two page"), HTML: strp("<html>two</html>"),
	}); err != nil {
		t.Fatal(err)
	}
	list, err := o.ListArtifacts(ctx, one.ID, "", "", 20)
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	if len(list) != 1 || list[0].Title != "One page" {
		t.Fatalf("project scope = %+v", list)
	}
}
