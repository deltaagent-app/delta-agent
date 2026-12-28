package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/skillrepo"
)

// skillRepoFixture is a folder of bare repositories served to the fetcher as
// base/<owner>/<repo>.git, with a working copy to commit changes from.
type skillRepoFixture struct {
	t    *testing.T
	base string
	work string
	bare string
}

func newSkillRepoFixture(t *testing.T, files map[string]string) *skillRepoFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	f := &skillRepoFixture{t: t, base: t.TempDir(), work: t.TempDir()}
	f.bare = filepath.Join(f.base, "acme", "skills.git")
	f.git(f.work, "init", "--quiet", "-b", "main")
	f.commit(files)
	if err := os.MkdirAll(filepath.Dir(f.bare), 0o755); err != nil {
		t.Fatal(err)
	}
	f.git(f.base, "clone", "--quiet", "--bare", f.work, f.bare)
	return f
}

func (f *skillRepoFixture) git(dir string, args ...string) {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// commit writes files (an empty content removes the file) and commits them.
func (f *skillRepoFixture) commit(files map[string]string) {
	f.t.Helper()
	for rel, content := range files {
		p := filepath.Join(f.work, filepath.FromSlash(rel))
		if content == "" {
			if err := os.RemoveAll(p); err != nil {
				f.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.git(f.work, "add", "-A")
	f.git(f.work, "commit", "--quiet", "--allow-empty", "-m", "change")
}

func (f *skillRepoFixture) push() {
	f.t.Helper()
	f.git(f.work, "push", "--quiet", "--force", f.bare, "main")
}

func TestSkillSourceScanImportPull(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	fx := newSkillRepoFixture(t, map[string]string{
		"skills/pdf/SKILL.md":    "---\nname: pdf\ndescription: PDFs\n---\nUse pypdf.",
		"skills/pdf/scripts/a":   "x",
		"skills/slides/SKILL.md": "---\nname: slides\ndescription: Decks\n---\nUse pptx.",
		"skills/xlsx/SKILL.md":   "---\nname: xlsx\n---\nUse openpyxl.",
	})
	o.skillRepos = skillrepo.Fetcher{BaseURL: "file://" + fx.base}
	const url = "https://github.com/acme/skills"

	if _, err := o.ScanSkillRepo(ctx, "", url); !errors.Is(err, ErrInvalid) {
		t.Fatalf("scan without a project: %v, want ErrInvalid", err)
	}
	if _, err := o.ScanSkillRepo(ctx, project.ID, "https://gitlab.com/a/b"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("scan of a non-GitHub address: %v, want ErrInvalid", err)
	}
	if _, err := o.ScanSkillRepo(ctx, project.ID, "acme/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("scan of a missing repository: %v, want ErrNotFound", err)
	}

	scan, err := o.ScanSkillRepo(ctx, project.ID, url)
	if err != nil {
		t.Fatalf("ScanSkillRepo: %v", err)
	}
	if len(scan.Skills) != 3 || scan.Source != nil || scan.CommitSHA == "" {
		t.Fatalf("scan = %+v", scan)
	}
	if scan.Skills[0].Path != "skills/pdf" || scan.Skills[0].Files != 1 || scan.Skills[0].Preview != "Use pypdf." {
		t.Fatalf("first entry = %+v", scan.Skills[0])
	}

	if _, err := o.ImportSkillRepo(ctx, project.ID, SkillRepoImportInput{URL: url}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("import of nothing: %v, want ErrInvalid", err)
	}
	if _, err := o.ImportSkillRepo(ctx, project.ID, SkillRepoImportInput{URL: url, Paths: []string{"skills/nope"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("import of a missing folder: %v, want ErrInvalid", err)
	}
	imported, err := o.ImportSkillRepo(ctx, project.ID, SkillRepoImportInput{
		URL: url, Paths: []string{"skills/pdf", "skills/slides", "skills/pdf"},
	})
	if err != nil {
		t.Fatalf("ImportSkillRepo: %v", err)
	}
	if imported.Created != 2 || imported.Updated != 0 || len(imported.Skills) != 2 {
		t.Fatalf("import = %+v", imported)
	}
	if imported.Source.SkillCount != 2 || imported.Source.Owner != "acme" || imported.Source.CommitSHA != scan.CommitSHA {
		t.Fatalf("source = %+v", imported.Source)
	}
	pdf := imported.Skills[0]
	if pdf.Name != "pdf" || pdf.Group != "acme/skills" || pdf.SourceID != imported.Source.ID ||
		pdf.SourcePath != "skills/pdf" || pdf.Instructions != "Use pypdf." || pdf.Description != "PDFs" {
		t.Fatalf("pdf skill = %+v", pdf)
	}

	// A rescan marks what is loaded; a second import of a loaded folder
	// refreshes it in place instead of duplicating it.
	again, err := o.ScanSkillRepo(ctx, project.ID, "git@github.com:acme/skills.git")
	if err != nil {
		t.Fatalf("rescan: %v", err)
	}
	if again.Source == nil || again.Skills[0].SkillID != pdf.ID || again.Skills[2].SkillID != "" {
		t.Fatalf("rescan = %+v", again)
	}
	reimport, err := o.ImportSkillRepo(ctx, project.ID, SkillRepoImportInput{URL: url, Paths: []string{"skills/pdf"}})
	if err != nil || reimport.Created != 0 || reimport.Updated != 0 || reimport.Skills[0].ID != pdf.ID {
		t.Fatalf("reimport = %+v, %v", reimport, err)
	}

	// Local choices survive a pull; the upstream text wins.
	if _, err := o.UpdateSkill(ctx, pdf.ID, SkillInput{
		Tags: &[]string{"docs"}, Group: strp("Documents"), Instructions: strp("local edit"),
	}); err != nil {
		t.Fatal(err)
	}
	fx.commit(map[string]string{
		"skills/pdf/SKILL.md":    "---\nname: pdf\ndescription: PDF files\n---\nUse pypdf 5.",
		"skills/slides/SKILL.md": "",
		"skills/new/SKILL.md":    "---\nname: new\n---\nNew.",
	})
	fx.push()

	pull, err := o.PullSkillSource(ctx, imported.Source.ID)
	if err != nil {
		t.Fatalf("PullSkillSource: %v", err)
	}
	if strings.Join(pull.Updated, ",") != "pdf" || strings.Join(pull.Missing, ",") != "slides" || pull.Unchanged != 0 {
		t.Fatalf("pull = %+v", pull)
	}
	var available []string
	for _, entry := range pull.Available {
		available = append(available, entry.Path)
	}
	if strings.Join(available, ",") != "skills/new,skills/xlsx" {
		t.Fatalf("available = %v", available)
	}
	if pull.Source.CommitSHA == scan.CommitSHA {
		t.Fatal("pull did not record the new commit")
	}
	after, err := o.GetSkill(ctx, pdf.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Instructions != "Use pypdf 5." || after.Description != "PDF files" ||
		after.Group != "Documents" || strings.Join(after.Tags, ",") != "docs" {
		t.Fatalf("after pull = %+v", after)
	}
	slides, err := o.GetSkill(ctx, imported.Skills[1].ID)
	if err != nil || slides.Instructions != "Use pptx." {
		t.Fatalf("missing skill was changed: %+v, %v", slides, err)
	}

	second, err := o.PullSkillSource(ctx, imported.Source.ID)
	if err != nil || len(second.Updated) != 0 || second.Unchanged != 1 {
		t.Fatalf("second pull = %+v, %v", second, err)
	}
	if _, err := o.PullSkillSource(ctx, "sks_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pull of a missing source: %v, want ErrNotFound", err)
	}

	sources, err := o.ListSkillSources(ctx, project.ID)
	if err != nil || len(sources) != 1 || sources[0].SkillCount != 2 || sources[0].URL != url {
		t.Fatalf("sources = %+v, %v", sources, err)
	}
}

func TestSkillSourceNarrowedToAFolder(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	fx := newSkillRepoFixture(t, map[string]string{
		"a/one/SKILL.md": "one",
		"b/two/SKILL.md": "two",
	})
	o.skillRepos = skillrepo.Fetcher{BaseURL: "file://" + fx.base}

	scan, err := o.ScanSkillRepo(ctx, project.ID, "https://github.com/acme/skills/tree/main/b")
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Skills) != 1 || scan.Skills[0].Path != "b/two" || scan.Skills[0].Name != "two" {
		t.Fatalf("scan = %+v", scan.Skills)
	}
	if scan.URL != "https://github.com/acme/skills/tree/main/b" {
		t.Fatalf("url = %s", scan.URL)
	}
	if _, err := o.ScanSkillRepo(ctx, project.ID, "https://github.com/acme/skills/tree/main/c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing folder: %v, want ErrNotFound", err)
	}
}

func TestSkillSourceFilesReachTheTask(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	fx := newSkillRepoFixture(t, map[string]string{
		"skills/pdf/SKILL.md":        "---\nname: pdf\n---\nRun scripts/fill.py; see reference.md.",
		"skills/pdf/scripts/fill.py": "print('v1')",
		"skills/pdf/reference.md":    "ref v1",
		"skills/pdf/inner/SKILL.md":  "---\nname: inner\n---\nInner.",
		"skills/pdf/inner/inner.txt": "belongs to inner",
		"skills/plain/SKILL.md":      "---\nname: plain\n---\nNo files.",
	})
	o.skillRepos = skillrepo.Fetcher{BaseURL: "file://" + fx.base}
	const url = "https://github.com/acme/skills"

	imported, err := o.ImportSkillRepo(ctx, project.ID, SkillRepoImportInput{
		URL: url, Paths: []string{"skills/pdf", "skills/plain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pdf, plain := imported.Skills[0], imported.Skills[1]
	if pdf.FileCount != 2 || plain.FileCount != 0 || imported.OmittedFiles != 0 {
		t.Fatalf("file counts = %d/%d, omitted %d", pdf.FileCount, plain.FileCount, imported.OmittedFiles)
	}

	_, contextText, err := o.resolveTaskContext(ctx, CreateTaskInput{
		ProjectID: project.ID, SkillIDs: []string{pdf.ID, plain.ID},
	}, "", "claude")
	if err != nil {
		t.Fatal(err)
	}
	folder := ".delta-agent-artifacts/skill-files/" + pdf.ID + "/"
	if !strings.Contains(contextText, "this skill's 2 supporting files (scripts, references) are in "+folder) {
		t.Fatalf("context does not point at the files:\n%s", contextText)
	}
	if strings.Contains(contextText, plain.ID) {
		t.Fatal("a skill without files got a files pointer")
	}

	cwd := t.TempDir()
	task := model.Task{ProjectID: project.ID, Context: contextText}
	if problems := o.exportContextSkillFiles(ctx, task, cwd); len(problems) > 0 {
		t.Fatalf("export: %v", problems)
	}
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(folder+rel)))
		if err != nil {
			return "<missing>"
		}
		return string(data)
	}
	if read("scripts/fill.py") != "print('v1')" || read("reference.md") != "ref v1" || read("inner/inner.txt") != "<missing>" {
		t.Fatalf("exported = %q / %q / %q", read("scripts/fill.py"), read("reference.md"), read("inner/inner.txt"))
	}

	// An update that only changes the files counts as an update and reaches the
	// next run; a file removed upstream disappears from disk.
	fx.commit(map[string]string{
		"skills/pdf/scripts/fill.py": "print('v2')",
		"skills/pdf/reference.md":    "",
	})
	fx.push()
	pull, err := o.PullSkillSource(ctx, imported.Source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pull.Updated, ",") != "pdf" || pull.Unchanged != 1 {
		t.Fatalf("pull = %+v", pull)
	}
	if problems := o.exportContextSkillFiles(ctx, task, cwd); len(problems) > 0 {
		t.Fatalf("re-export: %v", problems)
	}
	if read("scripts/fill.py") != "print('v2')" || read("reference.md") != "<missing>" {
		t.Fatalf("after update = %q / %q", read("scripts/fill.py"), read("reference.md"))
	}

	// A context naming another project's skill writes nothing for it.
	other := createTestProject(t, o, "Other", t.TempDir())
	foreign := model.Task{ProjectID: other.ID, Context: contextText}
	if problems := o.exportContextSkillFiles(ctx, foreign, t.TempDir()); len(problems) != 1 {
		t.Fatalf("foreign export problems = %v, want one", problems)
	}
}
