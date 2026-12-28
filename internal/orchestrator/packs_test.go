package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pack"
)

func TestPackExportPreviewImportAcrossInstalls(t *testing.T) {
	ctx := context.Background()

	// Install A: a rubric and a skill with a file.
	oA, _ := newTestOrchestrator(t)
	projA := createTestProject(t, oA, "Alpha", t.TempDir())
	rubric, err := oA.CreateRubric(ctx, projA.ID, RubricInput{
		Name:        strPtr("Go PR review"),
		Description: strPtr("Definition of done"),
		Criteria:    &[]string{"gofmt clean", "tests pass"},
	})
	if err != nil {
		t.Fatalf("CreateRubric: %v", err)
	}
	skill, err := oA.CreateSkill(ctx, projA.ID, SkillInput{
		Name:         strPtr("Go checklist"),
		Description:  strPtr("Checklist for Go reviews"),
		WhenToUse:    strPtr("Reviewing Go code"),
		Instructions: strPtr("Run gofmt, go vet and go test."),
		Tags:         &[]string{"go", "review"},
		Group:        strPtr("Quality"),
	})
	if err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	if _, err := oA.st.ReplaceSkillFiles(ctx, skill.ID, []model.SkillFile{
		{Path: "scripts/vet.sh", Executable: true, Data: []byte("#!/bin/sh\ngo vet ./...\n")},
	}); err != nil {
		t.Fatalf("ReplaceSkillFiles: %v", err)
	}
	agent := testAgent(t, oA, projA.ID, model.AgentProfile{Name: "Review gate", Role: "Code reviewer"}, skill.ID)
	if _, err := oA.ExportPack(ctx, projA.ID, PackExportRequest{ProfileIDs: []string{agent.ID}}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "named agents were archived") {
		t.Fatalf("export of an agent = %v, want a refusal", err)
	}

	exported, err := oA.ExportPack(ctx, projA.ID, PackExportRequest{Name: "Review gate", All: true})
	if err != nil {
		t.Fatalf("ExportPack: %v", err)
	}
	if len(exported.Profiles) != 0 || len(exported.Skills) != 1 || len(exported.Rubrics) != 1 {
		t.Fatalf("exported = %+v", exported)
	}
	if len(exported.Skills[0].Files) != 1 || exported.Skills[0].Files[0].Path != "scripts/vet.sh" {
		t.Fatalf("expected supporting file in export: %+v", exported.Skills[0].Files)
	}

	// A pack from before named agents were archived carries one, with the
	// skill and rubric it uses.
	exported.Profiles = []pack.Profile{{
		Name: "Review gate", Role: "Code reviewer", AgentKind: "claude",
		Rubric: rubric.Name, Skills: []string{skill.Name},
		Memories: []pack.Memory{{Content: "Always check migrations are additive.", Category: "workflow"}},
	}}
	raw, err := exported.EncodeYAML()
	if err != nil {
		t.Fatalf("EncodeYAML: %v", err)
	}
	if strings.Contains(string(raw), projA.Path) {
		t.Fatalf("exported pack leaked local project path %q:\n%s", projA.Path, raw)
	}
	parsed, err := pack.Parse(raw)
	if err != nil {
		t.Fatalf("pack.Parse: %v", err)
	}

	// Install B: separate database / orchestrator.
	oB, _ := newTestOrchestrator(t)
	projB := createTestProject(t, oB, "Beta", t.TempDir())

	preview, err := oB.PreviewPack(ctx, projB.ID, parsed)
	if err != nil {
		t.Fatalf("PreviewPack: %v", err)
	}
	if preview.Counts.Add != 2 || preview.Counts.Skip != 1 || preview.Counts.Conflict != 0 || preview.Counts.Unchanged != 0 {
		t.Fatalf("unexpected initial preview counts: %+v", preview)
	}

	imported, err := oB.ImportPack(ctx, projB.ID, parsed, PackImportOptions{})
	if err != nil {
		t.Fatalf("ImportPack: %v", err)
	}
	if imported.Created != 2 || imported.Skipped != 1 { // a rubric and a skill, not the agent
		t.Fatalf("imported = %+v, want 2 created and 1 skipped", imported)
	}
	if len(imported.Warnings) != 1 || !strings.Contains(imported.Warnings[0], `agent "Review gate" was left out`) ||
		!strings.Contains(imported.Warnings[0], "1 memory item") {
		t.Fatalf("warnings = %q, want the agent and its memory named", imported.Warnings)
	}
	if left, err := oB.ListProfiles(ctx, projB.ID, true, ""); err != nil || len(left) != 0 {
		t.Fatalf("import made agents: %+v, %v", left, err)
	}
	gotSkill := imported.Skills[0]
	files, err := oB.st.ListSkillFiles(ctx, gotSkill.ID)
	if err != nil || len(files) != 1 || !files[0].Executable || string(files[0].Data) != "#!/bin/sh\ngo vet ./...\n" {
		t.Fatalf("imported skill files mismatch: %v %+v", err, files)
	}

	// Re-previewing identical pack reports all unchanged.
	preview2, err := oB.PreviewPack(ctx, projB.ID, parsed)
	if err != nil {
		t.Fatalf("PreviewPack 2: %v", err)
	}
	if preview2.Counts.Unchanged != 2 || preview2.Counts.Add != 0 || preview2.Counts.Conflict != 0 {
		t.Fatalf("expected all unchanged on second preview: %+v", preview2)
	}

	// Modify incoming pack and check diff + conflict policies.
	modified := *parsed
	modified.Skills = append([]pack.Skill(nil), parsed.Skills...)
	modified.Skills[0].WhenToUse = "Before every merge"
	preview3, err := oB.PreviewPack(ctx, projB.ID, &modified)
	if err != nil {
		t.Fatalf("PreviewPack 3: %v", err)
	}
	if preview3.Counts.Conflict != 1 {
		t.Fatalf("expected 1 conflict, got %+v", preview3)
	}
	for _, item := range preview3.Items {
		if item.Action == PackActionConflict && (len(item.Changes) == 0 || item.Changes[0].Field != "when_to_use") {
			t.Fatalf("expected when_to_use diff, got %+v", item.Changes)
		}
	}

	whenToUse := func() string {
		t.Helper()
		got, err := oB.st.GetSkill(ctx, gotSkill.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.WhenToUse
	}
	// Skip leaves the existing skill untouched.
	if _, err := oB.ImportPack(ctx, projB.ID, &modified, PackImportOptions{OnConflict: PackConflictSkip}); err != nil {
		t.Fatalf("ImportPack skip: %v", err)
	}
	if got := whenToUse(); got != "Reviewing Go code" {
		t.Fatalf("skip overwrote the skill: %q", got)
	}

	// Rename creates a second skill.
	renRes, err := oB.ImportPack(ctx, projB.ID, &modified, PackImportOptions{OnConflict: PackConflictRename})
	if err != nil {
		t.Fatalf("ImportPack rename: %v", err)
	}
	if len(renRes.Skills) != 1 || !strings.Contains(renRes.Skills[0].Name, "(imported)") {
		t.Fatalf("expected renamed copy, got %+v", renRes.Skills)
	}

	// Replace updates the original skill.
	if _, err := oB.ImportPack(ctx, projB.ID, &modified, PackImportOptions{OnConflict: PackConflictReplace}); err != nil {
		t.Fatalf("ImportPack replace: %v", err)
	}
	if got := whenToUse(); got != "Before every merge" {
		t.Fatalf("replace did not update the skill: %q", got)
	}
}

func TestPackPreviewAndImportFromURL(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	o, _ := newTestOrchestrator(t)
	o.packFetcher = pack.Fetcher{AllowLocal: true}
	project := createTestProject(t, o, "Target", t.TempDir())

	// Build a local git repository containing a starter pack.
	repoDir := t.TempDir()
	starter, ok := pack.FindStarter("go-review-gate")
	if !ok {
		t.Fatal("missing go-review-gate starter")
	}
	if err := pack.WriteDir(repoDir, starter.Pack); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("add", ".")
	runGit("commit", "-m", "pack")

	url := "file://" + repoDir
	scan, err := o.PreviewPackFromURL(ctx, project.ID, url)
	if err != nil {
		t.Fatalf("PreviewPackFromURL: %v", err)
	}
	if scan.CommitSHA == "" || scan.Preview.Counts.Add != 3 {
		t.Fatalf("unexpected scan: %+v", scan)
	}
	// Verify preview wrote nothing.
	profiles, _ := o.ListProfiles(ctx, project.ID, true, "")
	if len(profiles) != 0 {
		t.Fatalf("preview must not write profiles, found %d", len(profiles))
	}

	res, err := o.ImportPackFromURL(ctx, project.ID, PackURLImportInput{URL: url})
	if err != nil {
		t.Fatalf("ImportPackFromURL: %v", err)
	}
	if res.Created != 3 || res.CommitSHA != scan.CommitSHA {
		t.Fatalf("unexpected import result: %+v", res)
	}
}

func TestPackUnavailableAgentKind(t *testing.T) {
	ctx := context.Background()
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "OnlyClaude", t.TempDir())
	p := &pack.Pack{
		Version: pack.Version,
		Kind:    pack.Kind,
		Name:    "disabled-agent",
		Templates: []pack.Template{
			{Name: "Unknown", Prompt: "p", AgentKind: "no-such-cli"},
		},
	}
	preview, err := o.PreviewPack(ctx, project.ID, p)
	if err != nil {
		t.Fatalf("PreviewPack: %v", err)
	}
	if len(preview.Warnings) == 0 {
		t.Fatalf("expected warning for unavailable agent_kind")
	}
	if _, err := o.ImportPack(ctx, project.ID, p, PackImportOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for unavailable agent_kind, got %v", err)
	}
	res, err := o.ImportPack(ctx, project.ID, p, PackImportOptions{ClearUnavailableAgent: true})
	if err != nil {
		t.Fatalf("ImportPack ClearUnavailableAgent: %v", err)
	}
	if res.Templates[0].AgentKind != "" || len(res.Warnings) == 0 {
		t.Fatalf("expected cleared agent_kind with warning: %+v", res)
	}
}
