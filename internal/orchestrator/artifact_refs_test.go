package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func createAgentTask(t *testing.T, st *store.Store, id, projectID, repo string) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "agent task " + id, Prompt: "work", RepoPath: repo,
		ProjectID: projectID, AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := st.CreateRun(context.Background(), model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
}

func statusLines(t *testing.T, o *Orchestrator, taskID string) []string {
	t.Helper()
	msgs, _, err := o.Conversation(context.Background(), taskID, 0, 100)
	if err != nil {
		t.Fatalf("Conversation: %v", err)
	}
	var out []string
	for _, m := range msgs {
		if m.Kind == model.KindStatus {
			out = append(out, m.Content)
		}
	}
	return out
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEveryProjectTaskCarriesTheArtifactsSkill(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "plain brief", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// The context points at the guide every run writes; the guide itself, with
	// the publishing block and the type guides, stays out of it.
	if !strings.Contains(task.Context, "## Delta Agent artifacts\n") ||
		!strings.Contains(task.Context, "\nGuide: "+artifactspkg.GuidePath(artifactsSkillKey)+" (read it first)") {
		t.Fatalf("context lacks the artifacts guide pointer:\n%s", task.Context)
	}
	if strings.Contains(task.Context, "delta-agent:artifact") || strings.Contains(task.Context, artifactspkg.GuidePath("artifact-slides")) {
		t.Fatalf("context carries the artifacts guide's body:\n%s", task.Context)
	}
	if !strings.HasSuffix(taskDeliveryPrompt(task.Task), "## Task\nplain brief") {
		t.Fatalf("delivery = %q", taskDeliveryPrompt(task.Task))
	}

	// A follow-up inherits the parent's project, so it gets the skill too.
	child, err := o.FollowUp(ctx, task.ID, FollowupInput{Prompt: "next"})
	if err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	if !strings.Contains(child.Context, "## Delta Agent artifacts\n") {
		t.Fatalf("follow-up context lacks the artifacts skill:\n%s", child.Context)
	}

	// Archiving the row is the operator's opt-out.
	skill, err := o.st.GetSkillByBuiltinKey(ctx, project.ID, artifactsSkillKey)
	if err != nil {
		t.Fatalf("GetSkillByBuiltinKey: %v", err)
	}
	if _, err := o.UpdateSkill(ctx, skill.ID, SkillInput{Archived: boolp(true)}); err != nil {
		t.Fatalf("archive: %v", err)
	}
	plain, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "plain brief", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask after archive: %v", err)
	}
	if strings.Contains(plain.Context, "Delta Agent artifacts") {
		t.Fatalf("archived skill still composed:\n%s", plain.Context)
	}
}

func TestEveryProjectTaskPointsAtThePlatformAPI(t *testing.T) {
	installFakeAgent(t, "codex")
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "set up a nightly check", ProjectID: project.ID, AgentKind: "codex", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	guide := artifactspkg.GuidePath(automationSkillKey)
	if !strings.Contains(task.Context, "## Delta Agent API") || !strings.Contains(task.Context, guide) {
		t.Fatalf("context lacks the API pointer:\n%s", task.Context)
	}

	// The guide it points at is written next to the artifact guides.
	if err := o.writeArtifactGuides(ctx, project.ID, repo); err != nil {
		t.Fatalf("writeArtifactGuides: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(guide)))
	if err != nil {
		t.Fatalf("guide not written: %v", err)
	}
	for _, want := range []string{"DELTA_AGENT_URL", "X-Platform-Project", "/api/schedules"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("guide lacks %q", want)
		}
	}

	// Archiving the automation skill (with the artifacts and work-tracking
	// skills) opts out: the pointer goes, the guide file is pruned and
	// nothing else is composed but the secrets, which are no skill's.
	for _, key := range []string{automationSkillKey, artifactsSkillKey, workTrackingSkillKey} {
		skill, err := o.st.GetSkillByBuiltinKey(ctx, project.ID, key)
		if err != nil {
			t.Fatalf("GetSkillByBuiltinKey %s: %v", key, err)
		}
		if _, err := o.UpdateSkill(ctx, skill.ID, SkillInput{Archived: boolp(true)}); err != nil {
			t.Fatalf("archive %s: %v", key, err)
		}
	}
	plain, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "plain brief", ProjectID: project.ID, AgentKind: "codex", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask after archive: %v", err)
	}
	secrets, err := o.secretsSection(ctx, project.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain.Context, "## Subtasks\n") ||
		!strings.HasSuffix(plain.Context, "\n\n"+renderRepliesGuide()+"\n\n"+secrets) ||
		strings.Count(plain.Context, "\n## ") != 2 {
		t.Fatalf("archived skills still composed:\n%s", plain.Context)
	}
	if err := o.writeArtifactGuides(ctx, project.ID, repo); err != nil {
		t.Fatalf("writeArtifactGuides: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(guide))); !os.IsNotExist(err) {
		t.Fatalf("archived guide still on disk: %v", err)
	}
}

// The API guide must name every human gate, and no built-in may still forbid
// the API it documents.
func TestAutomationSkillOpensTheAPIAndKeepsHumanGates(t *testing.T) {
	var automation string
	for _, def := range platformBuiltinSkills() {
		if strings.Contains(def.Instructions, "Do not call Delta Agent's HTTP API") ||
			strings.Contains(def.Instructions, "Do not write library rows, the database or the API") {
			t.Errorf("%s still forbids the API", def.BuiltinKey)
		}
		if def.BuiltinKey == automationSkillKey {
			automation = def.Instructions
		}
	}
	for _, want := range []string{
		"DELTA_AGENT_URL", "DELTA_AGENT_TOKEN", "DELTA_AGENT_PROJECT_ID", "DELTA_AGENT_TASK_ID",
		"X-Platform-Project", "Authorization: Bearer",
		"/api/schedules", "/api/templates", "/api/tasks", "/api/profiles", "/api/skills",
		"/api/memories", "/api/rubrics",
		"/done", "/rubric", "/answer", "/keys", "/terminal/size", "/merge", "/handback", "/api/admin/",
	} {
		if !strings.Contains(automation, want) {
			t.Errorf("automation skill lacks %q", want)
		}
	}
}

func TestTypeGuidesLeavePublishingToTheArtifactsSkill(t *testing.T) {
	for _, def := range platformBuiltinSkills() {
		switch {
		case def.BuiltinKey == artifactsSkillKey:
			for _, want := range []string{"````delta-agent:artifact", "file:", "id: art_", artifactspkg.WorkDir} {
				if !strings.Contains(def.Instructions, want) {
					t.Errorf("artifacts skill lacks %q", want)
				}
			}
			for _, key := range artifactGuideKeys {
				if !strings.Contains(def.Instructions, artifactspkg.GuidePath(key)) {
					t.Errorf("artifacts skill does not point at %s", key)
				}
			}
		case strings.HasPrefix(def.BuiltinKey, "artifact-"):
			if strings.Contains(def.Instructions, "delta-agent:artifact") {
				t.Errorf("%s still carries the publishing block", def.BuiltinKey)
			}
			if !strings.Contains(def.Instructions, "Delta Agent artifacts skill\n("+artifactspkg.GuidePath(artifactsSkillKey)+")") {
				t.Errorf("%s does not point at the artifacts skill", def.BuiltinKey)
			}
		}
	}
	// The example blocks must not publish anything if an agent echoes them:
	// the id is a placeholder and the files do not exist.
	for _, def := range platformBuiltinSkills() {
		_, proposals := artifactspkg.Extract(def.Instructions)
		for _, p := range proposals {
			if p.HTML != "" {
				t.Fatalf("%s example carries an inline body: %+v", def.BuiltinKey, p)
			}
		}
	}
}

func TestSeedRefreshesUntouchedBuiltinsOnly(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())

	// Replace two seeded rows with what a version-1 release left behind: one
	// untouched (updated_at == created_at), one an operator edited.
	v1 := func(key string, edited bool) *model.Skill {
		t.Helper()
		seeded, err := st.GetSkillByBuiltinKey(ctx, project.ID, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteSkill(ctx, seeded.ID); err != nil {
			t.Fatal(err)
		}
		created := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
		updated := created
		if edited {
			updated = created.Add(time.Minute)
		}
		row, err := st.CreateSkill(ctx, model.Skill{
			ProjectID: project.ID, BuiltinKey: key, BuiltinVersion: 1,
			Name: seeded.Name, Instructions: "old seed", CreatedAt: created, UpdatedAt: updated,
		})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	pristine := v1("artifact-slides", false)
	edited := v1("artifact-doc", true)

	if _, err := o.EnsureBuiltinSkills(ctx); err != nil {
		t.Fatalf("EnsureBuiltinSkills: %v", err)
	}
	got, err := st.GetSkill(ctx, pristine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BuiltinVersion != builtinSkillVersion || got.Instructions == "old seed" {
		t.Fatalf("untouched builtin was not refreshed: %+v", got)
	}
	if !got.UpdatedAt.Equal(got.CreatedAt) {
		t.Fatal("refresh marked the row as edited")
	}
	kept, err := st.GetSkill(ctx, edited.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Instructions != "old seed" || kept.BuiltinVersion != 1 {
		t.Fatalf("edited builtin was overwritten: %+v", kept)
	}
}

func TestCaptureArtifactFromFileAndUpdateByID(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	createAgentTask(t, st, "tsk_file", project.ID, repo)

	writeTestFile(t, filepath.Join(repo, artifactspkg.WorkDir, "deck.html"),
		"<!doctype html><title>Deck</title><section>one</section>")
	o.captureArtifacts(ctx, "tsk_file", replyRef{runID: "run_tsk_file"}, "Done.\n\n"+
		"````delta-agent:artifact\nkey: deck\ntype: slides\ntitle: Launch deck\nfile: .delta-agent-artifacts/deck.html\n````\n")
	list, err := o.TaskArtifacts(ctx, "tsk_file")
	if err != nil || len(list) != 1 {
		t.Fatalf("created = %+v, %v", list, err)
	}
	deck := list[0]
	if deck.Type != model.ArtifactTypeSlides || deck.Title != "Launch deck" || deck.Version != 1 {
		t.Fatalf("deck = %+v", deck)
	}

	// Republishing an unchanged file is a no-op: a replayed transcript must
	// not bump the version.
	o.captureArtifacts(ctx, "tsk_file", replyRef{runID: "run_tsk_file"},
		"````delta-agent:artifact\nkey: deck\ntype: slides\ntitle: Launch deck\nfile: .delta-agent-artifacts/deck.html\n````\n")
	if a, _ := o.GetArtifact(ctx, deck.ID); a.Version != 1 {
		t.Fatalf("unchanged republish bumped version to %d", a.Version)
	}

	// Another task updates it by id from its own working directory.
	other := t.TempDir()
	createAgentTask(t, st, "tsk_edit", project.ID, other)
	writeTestFile(t, filepath.Join(other, artifactspkg.RefPath(deck.ID)),
		"<!doctype html><title>Deck</title><section>two</section>")
	o.captureArtifacts(ctx, "tsk_edit", replyRef{runID: "run_tsk_edit"},
		"````delta-agent:artifact\nid: "+deck.ID+"\nfile: "+artifactspkg.RefPath(deck.ID)+"\n````\n")
	updated, err := o.GetArtifact(ctx, deck.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 2 || !strings.Contains(updated.HTML, "two") {
		t.Fatalf("update by id = %+v", updated)
	}
	if updated.Title != "Launch deck" || updated.Type != model.ArtifactTypeSlides || updated.TaskID != "tsk_file" {
		t.Fatalf("update by id dropped stored fields: %+v", updated)
	}
	// The editing task lists the artifact it updated.
	touched, err := o.TaskArtifacts(ctx, "tsk_edit")
	if err != nil || len(touched) != 1 || touched[0].ID != deck.ID {
		t.Fatalf("editing task artifacts = %+v, %v", touched, err)
	}
	if lines := statusLines(t, o, "tsk_edit"); len(lines) != 1 || !strings.Contains(lines[0], `updated "Launch deck" to v2`) {
		t.Fatalf("status lines = %q", lines)
	}
}

func TestCaptureArtifactRejectsBadFilesAndForeignIDs(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	foreignProject := createTestProject(t, o, "Pulse", t.TempDir())
	foreign, err := o.CreateArtifact(ctx, foreignProject.ID, ArtifactInput{
		Title: strp("Theirs"), HTML: strp("<html>theirs</html>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	createAgentTask(t, st, "tsk_bad", project.ID, repo)

	outside := filepath.Join(t.TempDir(), "secret.html")
	writeTestFile(t, outside, "<html>outside</html>")
	if err := os.Symlink(outside, filepath.Join(repo, "link.html")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "ok.html"), "<html>mine</html>")
	for _, header := range []string{
		"file: .delta-agent-artifacts/nope.html", // missing
		"file: " + outside,                       // absolute, outside the checkout
		"file: link.html",                        // symlink that escapes
		"id: " + foreign.ID + "\nfile: ok.html",  // another project's artifact
		"id: art_…\ntitle: renamed",              // placeholder id from the skill
	} {
		o.captureArtifacts(ctx, "tsk_bad", replyRef{runID: "run_tsk_bad"}, "````delta-agent:artifact\n"+header+"\n````\n")
	}
	if list, _ := o.TaskArtifacts(ctx, "tsk_bad"); len(list) != 0 {
		t.Fatalf("bad blocks created artifacts: %+v", list)
	}
	if a, _ := o.GetArtifact(ctx, foreign.ID); a.Version != 1 || a.Title != "Theirs" {
		t.Fatalf("foreign artifact changed: %+v", a)
	}
	lines := strings.Join(statusLines(t, o, "tsk_bad"), "\n")
	for _, want := range []string{"was not found; write it", "outside the working directory",
		"belongs to another project", "artifact art_… was not found"} {
		if !strings.Contains(lines, want) {
			t.Errorf("status lines lack %q:\n%s", want, lines)
		}
	}
}

func TestArtifactReferencesReachTheAgent(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	deck, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("Launch deck"), Type: strp("slides"), HTML: strp("<html><body>deck v1</body></html>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	brief, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("Pricing brief"), Type: strp("doc"), HTML: strp("<html><body>prices</body></html>"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Validation: unknown ids and other projects are invalid input.
	other := createTestProject(t, o, "Pulse", t.TempDir())
	theirs, err := o.CreateArtifact(ctx, other.ID, ArtifactInput{Title: strp("Theirs"), HTML: strp("<html>x</html>")})
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]string{{"art_missing"}, {theirs.ID}} {
		if _, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "x", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false), ArtifactIDs: ids,
		}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("artifact_ids %v: err = %v, want ErrInvalid", ids, err)
		}
	}

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "Update the deck", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), ArtifactIDs: []string{deck.ID, deck.ID},
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if len(task.ArtifactRefs) != 1 || task.ArtifactRefs[0] != (model.ArtifactRef{ID: deck.ID, Title: "Launch deck", Type: "slides"}) {
		t.Fatalf("artifact refs = %+v", task.ArtifactRefs)
	}
	if _, err := o.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}

	// The brief lists the reference and the file holds the current HTML.
	prompts := fake.promptsCopy()
	if len(prompts) != 1 {
		t.Fatalf("prompts = %q", prompts)
	}
	wantLine := "- Launch deck (slides, id " + deck.ID + ") → " + artifactspkg.RefPath(deck.ID)
	if !strings.Contains(prompts[0], "## Task\nUpdate the deck\n\n"+artifactRefsHeading) || !strings.Contains(prompts[0], wantLine) {
		t.Fatalf("initial prompt =\n%s", prompts[0])
	}
	exported, err := os.ReadFile(filepath.Join(repo, artifactspkg.RefPath(deck.ID)))
	if err != nil || !strings.Contains(string(exported), "deck v1") {
		t.Fatalf("export = %q, %v", exported, err)
	}
	// The guides the skill points at are there, and git ignores the folder.
	for _, key := range append([]string{artifactsSkillKey}, artifactGuideKeys...) {
		if _, err := os.Stat(filepath.Join(repo, artifactspkg.GuidePath(key))); err != nil {
			t.Errorf("guide %s: %v", key, err)
		}
	}
	if ignore, err := os.ReadFile(filepath.Join(repo, artifactspkg.WorkDir, ".gitignore")); err != nil ||
		!strings.Contains(string(ignore), "\n*\n") {
		t.Fatalf(".gitignore = %q, %v", ignore, err)
	}

	// A follow-up message references another artifact.
	waitTaskStatus(t, st, task.ID, model.TaskReview)
	if _, err := o.SendMessage(ctx, task.ID, "Use the pricing too", []string{brief.ID}, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	prompts = fake.promptsCopy()
	last := prompts[len(prompts)-1]
	if !strings.HasPrefix(last, "Use the pricing too\n\n"+artifactRefsHeading) ||
		!strings.Contains(last, "- Pricing brief (doc, id "+brief.ID+")") {
		t.Fatalf("follow-up prompt =\n%s", last)
	}
	if body, err := os.ReadFile(filepath.Join(repo, artifactspkg.RefPath(brief.ID))); err != nil || !strings.Contains(string(body), "prices") {
		t.Fatalf("follow-up export = %q, %v", body, err)
	}
	if _, err := o.SendMessage(ctx, task.ID, "and theirs", []string{theirs.ID}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign reference: err = %v, want ErrInvalid", err)
	}
}
