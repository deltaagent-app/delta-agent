package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// maxArtifactRefs bounds the artifacts one brief or message may reference.
const maxArtifactRefs = 8

// artifactRefsHeading starts the list appended to a brief or message. The web
// UI splits a user message on it to render the references as links, so the
// heading and the line format below are a contract with web/src/lib/artifacts.ts.
const artifactRefsHeading = "## Referenced artifacts"

// resolveArtifactRefs loads the referenced artifacts in request order. Every
// id must exist and belong to projectID; anything else is invalid input.
func (o *Orchestrator) resolveArtifactRefs(ctx context.Context, projectID string, ids []string) ([]model.Artifact, error) {
	ids = dedupeIDs(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > maxArtifactRefs {
		return nil, fmt.Errorf("%w: reference at most %d artifacts", ErrInvalid, maxArtifactRefs)
	}
	out := make([]model.Artifact, 0, len(ids))
	for _, id := range ids {
		a, err := o.st.GetArtifact(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: artifact %s not found", ErrInvalid, id)
			}
			return nil, err
		}
		if a.ProjectID != projectID {
			return nil, fmt.Errorf("%w: artifact %s belongs to another project", ErrInvalid, id)
		}
		out = append(out, *a)
	}
	return out, nil
}

func artifactRefsOf(arts []model.Artifact) []model.ArtifactRef {
	if len(arts) == 0 {
		return nil
	}
	out := make([]model.ArtifactRef, 0, len(arts))
	for _, a := range arts {
		out = append(out, artifactRefOf(a))
	}
	return out
}

// artifactRefOf is the reference snapshot of one artifact. The MIME of an
// image picks the exported file's extension.
func artifactRefOf(a model.Artifact) model.ArtifactRef {
	return model.ArtifactRef{ID: a.ID, Title: a.Title, Type: a.Type, MIME: a.MIME}
}

func artifactIDsOf(arts []model.Artifact) []string {
	out := make([]string, 0, len(arts))
	for _, a := range arts {
		out = append(out, a.ID)
	}
	return out
}

// withArtifactRefs appends the reference list to a brief or message.
func withArtifactRefs(text string, refs []model.ArtifactRef) string {
	if len(refs) == 0 {
		return text
	}
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + renderArtifactRefs(refs)
}

// renderArtifactRefs is the list the agent reads. One line per artifact:
//
//   - <title> (<type>, id <id>) → <file>
func renderArtifactRefs(refs []model.ArtifactRef) string {
	var b strings.Builder
	b.WriteString(artifactRefsHeading)
	b.WriteString("\nDelta Agent wrote the current version of each artifact to the file shown. Read it")
	b.WriteString(" (open an image with your image tool) for context; to change it, edit or replace")
	b.WriteString(" the file and publish it by id (" + artifactspkg.GuidePath(artifactsSkillKey) + ").")
	for _, ref := range refs {
		title := strings.Join(strings.Fields(ref.Title), " ")
		if title == "" {
			title = "Untitled artifact"
		}
		fmt.Fprintf(&b, "\n- %s (%s, id %s) → %s", title, ref.Type, ref.ID,
			artifactspkg.RefPathFor(ref.ID, ref.Type, ref.MIME))
	}
	return b.String()
}

// exportArtifacts writes each artifact's current body into the working
// directory, where the reference list says it is.
func exportArtifacts(cwd string, arts []model.Artifact) error {
	for _, a := range arts {
		if err := exportArtifact(cwd, a); err != nil {
			return fmt.Errorf("export artifact %s: %w", a.ID, err)
		}
	}
	return nil
}

// exportArtifact writes one artifact to artifactspkg.RefPathFor: its HTML, or
// an image's bytes.
func exportArtifact(cwd string, a model.Artifact) error {
	if artifactspkg.IsImage(a.Type) {
		return artifactspkg.ExportImageArtifact(cwd, a.ID, a.MIME, a.Data)
	}
	return artifactspkg.Export(cwd, a.ID, a.HTML)
}

var (
	msgSkillFilesNotWritten = i18n.Define("server.status.skillFilesNotWritten",
		"Could not write skill files: {problems}.",
		"Status line in a task's conversation. {problems} lists each skill id with the error, in English, separated by semicolons.")
	msgArtifactRefsNotExported = i18n.Define("server.status.artifactRefsNotExported",
		"Could not export referenced artifacts: {problems}.",
		"Status line in a task's conversation. {problems} lists each artifact's quoted title with the error, in English, separated by semicolons.")
)

// prepareArtifactWorkspace runs before the agent starts. It writes the
// self-ignoring artifact folder, the project's current type guides (the files
// the delta-agent-artifacts skill points at), the brief's attached images and, on
// a fresh run, the artifacts the brief references. It is best effort: a read-only checkout must not stop
// the run, so problems become a status line the human can see.
func (o *Orchestrator) prepareArtifactWorkspace(ctx context.Context, task model.Task, run model.Run) {
	cwd := workspaceCwd(task, run)
	if strings.TrimSpace(cwd) == "" {
		return
	}
	// On a runner the folder is written here, in a staging copy, and copied
	// to the working directory there (runner_files.go).
	if err := o.writeWorkdir(ctx, run.RunnerID, cwd, func(dir string) error {
		o.fillArtifactWorkspace(ctx, task, run, dir)
		return nil
	}); err != nil {
		o.log.Warn("artifact workspace on runner", "task", task.ID, "runner", run.RunnerID, "err", err)
		o.appendRunStatus(ctx, task.ID, run.ID, msgArtifactRefsNotExported, i18n.Args{"problems": err.Error()})
	}
}

// fillArtifactWorkspace writes the artifact folder of a run into cwd.
func (o *Orchestrator) fillArtifactWorkspace(ctx context.Context, task model.Task, run model.Run, cwd string) {
	if err := o.writeArtifactGuides(ctx, task.ProjectID, cwd); err != nil {
		o.log.Warn("artifact guides", "task", task.ID, "cwd", cwd, "err", err)
	}
	if problems := o.exportContextSkillFiles(ctx, task, cwd); len(problems) > 0 {
		o.appendRunStatus(ctx, task.ID, run.ID, msgSkillFilesNotWritten, i18n.Args{"problems": strings.Join(problems, "; ")})
	}
	o.prepareBriefImages(ctx, task, run, cwd)
	// A resumed run already has the brief and its files; re-exporting would
	// overwrite edits the agent has not published yet.
	if run.Resumed || len(task.ArtifactRefs) == 0 {
		return
	}
	var missing []string
	for _, ref := range task.ArtifactRefs {
		a, err := o.st.GetArtifact(ctx, ref.ID)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%q (%v)", ref.Title, err))
			continue
		}
		if err := exportArtifact(cwd, *a); err != nil {
			missing = append(missing, fmt.Sprintf("%q (%v)", ref.Title, err))
			continue
		}
		o.timeline(ctx, task.ID, run.ID, "artifact.referenced", map[string]any{
			"artifact": a.ID, "title": a.Title, "version": a.Version,
		})
	}
	if len(missing) > 0 {
		o.appendRunStatus(ctx, task.ID, run.ID, msgArtifactRefsNotExported, i18n.Args{"problems": strings.Join(missing, "; ")})
	}
}

// writeArtifactGuides writes the guides guideFileKeys names (the task and
// workspace protocols, the Delta Agent API guide, the work-tracking guide, the
// delta-agent-artifacts skill and its type guides) from the project's current
// rows, so an operator's edits reach the agent. Archived guides, and the
// guides of a module that is off in the project (Artifacts, Issues), are
// removed.
func (o *Orchestrator) writeArtifactGuides(ctx context.Context, projectID, cwd string) error {
	if strings.TrimSpace(projectID) == "" {
		return nil
	}
	keys := guideFileKeys(true, o.projectModules(ctx, projectID))
	guides := make(map[string]string, len(keys))
	for key := range keys {
		skill, err := o.st.GetSkillByBuiltinKey(ctx, projectID, key)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return err
		}
		if skill.Archived {
			continue
		}
		guides[key] = renderSkillFile(*skill)
	}
	return artifactspkg.WriteGuides(cwd, guides)
}

// guideFileKeys are the built-in skills whose guide every run of a project
// writes to its working directory (writeArtifactGuides), so a task's context
// lists them as pointers to the file. The protocols and the API guide are
// written whatever the modules; a task without a project gets none.
func guideFileKeys(inProject bool, mods modules.Set) map[string]bool {
	if !inProject {
		return nil
	}
	keys := map[string]bool{automationSkillKey: true, taskProtocolSkillKey: true, workspaceProtocolSkillKey: true}
	if mods.On(modules.Issues) {
		keys[workTrackingSkillKey] = true
	}
	if mods.On(modules.Artifacts) {
		keys[artifactsSkillKey] = true
		for _, key := range artifactGuideKeys {
			keys[key] = true
		}
	}
	return keys
}

// renderSkillFile renders one skill as a standalone Markdown guide.
func renderSkillFile(skill model.Skill) string {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(strings.TrimSpace(skill.Name))
	if description := strings.TrimSpace(skill.Description); description != "" {
		b.WriteString("\n\n")
		b.WriteString(description)
	}
	if when := strings.TrimSpace(skill.WhenToUse); when != "" {
		b.WriteString("\n\nWhen to use: ")
		b.WriteString(when)
	}
	if note := skillFilesNote(skill); note != "" {
		b.WriteString("\n\n")
		b.WriteString(note)
	}
	instructions := strings.TrimSpace(skill.Instructions)
	// The built-in guides open with their own H1; the name is already the
	// file's title.
	if strings.HasPrefix(instructions, "# ") {
		if nl := strings.IndexByte(instructions, '\n'); nl >= 0 {
			instructions = strings.TrimSpace(instructions[nl+1:])
		} else {
			instructions = ""
		}
	}
	if instructions != "" {
		b.WriteString("\n\n")
		b.WriteString(instructions)
	}
	b.WriteString("\n")
	return b.String()
}

// skillFilesRefRe finds the skill-files folders a task's context points at.
var skillFilesRefRe = regexp.MustCompile(regexp.QuoteMeta(artifactspkg.SkillFilesPath("")) + `([A-Za-z0-9_-]+)/`)

// exportContextSkillFiles writes the supporting files of every skill the
// task's context snapshot points at (skillFilesNote), from the skill's
// current rows, so an update pulled since the task was created reaches the
// next run. It returns one line per skill it could not write.
func (o *Orchestrator) exportContextSkillFiles(ctx context.Context, task model.Task, cwd string) []string {
	seen := map[string]bool{}
	var problems []string
	for _, m := range skillFilesRefRe.FindAllStringSubmatch(task.Context, -1) {
		id := m[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := o.exportSkillFiles(ctx, task.ProjectID, id, cwd); err != nil {
			o.log.Warn("skill files", "task", task.ID, "skill", id, "err", err)
			problems = append(problems, fmt.Sprintf("%s (%v)", id, err))
		}
	}
	return problems
}

// exportSkillFiles writes one skill's stored supporting files to
// artifactspkg.SkillFilesPath under cwd. The skill must belong to projectID.
func (o *Orchestrator) exportSkillFiles(ctx context.Context, projectID, skillID, cwd string) error {
	skill, err := o.st.GetSkill(ctx, skillID)
	if err != nil {
		return err
	}
	if skill.ProjectID != projectID {
		return fmt.Errorf("skill %s belongs to another project", skillID)
	}
	stored, err := o.st.ListSkillFiles(ctx, skillID)
	if err != nil {
		return err
	}
	files := make([]artifactspkg.SkillFile, 0, len(stored))
	for _, f := range stored {
		files = append(files, artifactspkg.SkillFile{Path: f.Path, Executable: f.Executable, Data: f.Data})
	}
	return artifactspkg.WriteSkillFiles(cwd, skillID, files)
}
