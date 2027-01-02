package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// ProjectInput is the create/update payload for a project. Pointer fields let
// PATCH keep the stored value for absent members.
type ProjectInput struct {
	Name        *string `json:"name"`
	Path        *string `json:"path"`
	Description *string `json:"description"`
	Archived    *bool   `json:"archived"`
	// CleanupClaudeScratchpads defaults to true on create. False opts this
	// project out when an external script treats a session scratchpad as a
	// durable render/output directory.
	CleanupClaudeScratchpads *bool `json:"cleanup_claude_scratchpads"`
	// PermissionMode is the default mode for tasks people start in the
	// project (default cli); UnattendedPermissionMode the default for new
	// schedules and triggers (default sandbox). Neither may be "".
	PermissionMode           *string `json:"permission_mode"`
	UnattendedPermissionMode *string `json:"unattended_permission_mode"`
	// ContainerImageSource is the image the project's task containers run
	// in when [container] is on: auto (the default: the repository's
	// devcontainer when it has one, else the instance's image), default or
	// image. ContainerImage is the image for "image", required with it.
	ContainerImageSource *string `json:"container_image_source"`
	ContainerImage       *string `json:"container_image"`
	// Modules replaces the project's own module switches: a key set to true
	// turns that module on here, false off, and a module left out follows
	// the global set. {} clears every switch.
	Modules *map[string]bool `json:"modules"`
	// ProtectedBranches replaces the branches no agent of Agent mode merges
	// into by itself: names, where * stands for any text. [] protects none.
	ProtectedBranches *[]string `json:"protected_branches"`
	// CloseMergedTasks has Delta Agent mark a task done once a person merged
	// its request on the Git host (merged_done.go). Only merges from the
	// moment it is switched on count, or every merge with
	// CloseMergedExisting, which says so about the tasks in review now.
	CloseMergedTasks    *bool `json:"close_merged_tasks"`
	CloseMergedExisting *bool `json:"close_merged_existing"`
	// RunnerID runs the project's new tasks on a remote runner; "" on this
	// server. RunnerPath is the checkout's folder there; "" is the same
	// path as the project's working directory.
	RunnerID   *string `json:"runner_id"`
	RunnerPath *string `json:"runner_path"`
	// RunnerPool runs the project's new tasks on any connected runner that
	// carries every label in RunnerLabels (any runner when there is none);
	// it and a non-empty RunnerID are exclusive. RunnerPath may start
	// with "~" for each runner's own home.
	RunnerPool   *bool     `json:"runner_pool"`
	RunnerLabels *[]string `json:"runner_labels"`
	// NewFolder, for a new project on this server only, makes Path: a folder
	// that must not exist yet, with a Git repository in it. A bare name goes
	// in the projects root. When creating the project fails it goes again.
	NewFolder bool `json:"new_folder"`
	// RunsIn, for a new project only and required there, is where its tasks
	// run: model.SandboxStateOn or model.SandboxStateHost. A move changes it
	// later.
	RunsIn string `json:"runs_in"`
}

// applyProjectRunner validates and applies a project's runner settings:
// one runner, a pool, or this machine.
func (o *Orchestrator) applyProjectRunner(ctx context.Context, p *model.Project, in ProjectInput) error {
	pool := in.RunnerPool != nil && *in.RunnerPool
	wasPool, wasLabels := p.RunnerPool, p.RunnerLabels
	if in.RunnerID != nil {
		id := strings.TrimSpace(*in.RunnerID)
		if id != "" {
			if pool {
				return fmt.Errorf("%w: give runner_id or runner_pool, not both", ErrInvalid)
			}
			if _, err := o.st.GetRunner(ctx, id); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("%w: runner %s not found", ErrInvalid, id)
				}
				return err
			}
			p.RunnerPool, p.RunnerLabels = false, nil
		}
		p.RunnerID = id
	}
	if in.RunnerPool != nil {
		p.RunnerPool = pool
		if pool {
			p.RunnerID = ""
		}
	}
	if in.RunnerLabels != nil {
		labels, err := cleanRunnerLabels(*in.RunnerLabels)
		if err != nil {
			return err
		}
		p.RunnerLabels = labels
	}
	if !p.RunnerPool {
		p.RunnerLabels = nil
	} else if !wasPool || !slices.Equal(wasLabels, p.RunnerLabels) {
		// A pool sent back unchanged is not checked again: a project whose
		// runners were relabelled can still be renamed.
		if err := o.checkPoolExists(ctx, p.RunnerLabels); err != nil {
			return err
		}
	}
	if in.RunnerPath != nil {
		path := strings.TrimSpace(*in.RunnerPath)
		if path != "" {
			if _, ok := expandRunnerHome(path, "/"); !ok {
				return fmt.Errorf("%w: runner_path must be an absolute path on the runner, or start with ~ for its home", ErrInvalid)
			}
		}
		if len(path) > 1 {
			path = strings.TrimRight(path, "/")
		}
		p.RunnerPath = path
	}
	if p.RunnerID == "" && !p.RunnerPool {
		p.RunnerPath = ""
	}
	return nil
}

// applyProjectContainerImage validates and applies a project's container
// image settings.
func applyProjectContainerImage(p *model.Project, in ProjectInput) error {
	if in.ContainerImageSource != nil {
		source, ok := container.NormalizeSource(*in.ContainerImageSource)
		if !ok {
			return fmt.Errorf("%w: container_image_source %q must be auto, default or image", ErrInvalid, *in.ContainerImageSource)
		}
		p.ContainerImageSource = source
	}
	if in.ContainerImage != nil {
		image := strings.TrimSpace(*in.ContainerImage)
		if image != "" && !container.ValidImageRef(image) {
			return fmt.Errorf("%w: container_image %q is not an image reference", ErrInvalid, image)
		}
		p.ContainerImage = image
	}
	if p.ContainerImageSource == model.ContainerImageNamed && p.ContainerImage == "" {
		return fmt.Errorf("%w: container_image is required when container_image_source is image", ErrInvalid)
	}
	return nil
}

// applyProjectModules validates and applies a project's module switches.
func applyProjectModules(p *model.Project, in ProjectInput) error {
	if in.Modules == nil {
		return nil
	}
	mods, err := normalizeProjectModules(*in.Modules)
	if err != nil {
		return err
	}
	p.Modules = mods
	return nil
}

// applyProjectPermissions validates and applies a project's permission
// defaults.
func applyProjectPermissions(p *model.Project, in ProjectInput) error {
	if in.PermissionMode != nil {
		m, err := normalizePermissionMode(*in.PermissionMode, false)
		if err != nil {
			return err
		}
		p.PermissionMode = m
	}
	if in.UnattendedPermissionMode != nil {
		m, err := normalizePermissionMode(*in.UnattendedPermissionMode, false)
		if err != nil {
			return fmt.Errorf("unattended_permission_mode: %w", err)
		}
		p.UnattendedPermissionMode = m
	}
	return nil
}

const (
	maxProtectedBranches   = 50
	maxProtectedBranchName = 200
)

// applyProjectMerges switches on or off that a task is marked done after its
// merge. Switched on already, it stays as it is unless the person chooses
// again about earlier merges.
func applyProjectMerges(p *model.Project, in ProjectInput) error {
	was := p.CloseMergedTasks
	if in.CloseMergedTasks != nil {
		p.CloseMergedTasks = *in.CloseMergedTasks
	}
	switch {
	case !p.CloseMergedTasks:
		if in.CloseMergedExisting != nil && *in.CloseMergedExisting {
			return fmt.Errorf("%w: close_merged_existing needs close_merged_tasks", ErrInvalid)
		}
		p.CloseMergedSince = nil
	case in.CloseMergedExisting != nil && *in.CloseMergedExisting:
		p.CloseMergedSince = nil
	case !was || in.CloseMergedExisting != nil && p.CloseMergedSince == nil:
		p.CloseMergedSince = new(time.Now().UTC())
	}
	return nil
}

// applyProjectProtectedBranches validates and applies the branches no agent
// merges into. A name that no branch can have is refused rather than kept: it
// would protect nothing.
func applyProjectProtectedBranches(p *model.Project, in ProjectInput) error {
	if in.ProtectedBranches == nil {
		return nil
	}
	names := []string{}
	for _, name := range *in.ProtectedBranches {
		name = strings.TrimPrefix(strings.TrimSpace(name), "refs/heads/")
		if name == "" || slices.Contains(names, name) {
			continue
		}
		if len(name) > maxProtectedBranchName || strings.ContainsAny(name, " ~^:?[\\") || strings.ContainsFunc(name, unicode.IsControl) {
			return fmt.Errorf("%w: %q is not a branch name; use * for any text", ErrInvalid, truncate(name, 80))
		}
		names = append(names, name)
	}
	if len(names) > maxProtectedBranches {
		return fmt.Errorf("%w: a project protects at most %d branches; use * for several at once", ErrInvalid, maxProtectedBranches)
	}
	p.ProtectedBranches = names
	return nil
}

// ImportRequest names the skills to copy into a project. ProfileIDs are
// skipped: named agents were archived.
type ImportRequest struct {
	ProfileIDs []string `json:"profile_ids"`
	SkillIDs   []string `json:"skill_ids"`
}

// ImportResult reports what an import produced. Rows that already existed in
// the target by name are returned in place of a duplicate copy; Skipped holds
// the ids that were not imported.
type ImportResult struct {
	Skills  []model.Skill `json:"skills"`
	Skipped []string      `json:"skipped,omitempty"`
}

// ImportableProject is one other project's reusable rows, ready to import.
type ImportableProject struct {
	Project model.Project `json:"project"`
	Skills  []model.Skill `json:"skills"`
}

// ListProjects returns projects ordered by name with their counts.
func (o *Orchestrator) ListProjects(ctx context.Context, includeArchived bool) ([]model.Project, error) {
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: includeArchived})
	if err != nil {
		return nil, err
	}
	// One slow runner must not hold the list up for each of its projects:
	// their probes share one budget, and a project not answered in it shows
	// no git checkout until a later list (an answer is cached).
	runnerCtx, cancel := context.WithTimeout(ctx, runnerListProbeBudget)
	defer cancel()
	for i := range projects {
		o.markProjectFolderWithin(ctx, runnerCtx, &projects[i])
		o.markSampleProject(&projects[i])
		o.fillProjectModules(&projects[i])
	}
	return projects, nil
}

// GetProject returns one project for the API, with Git filled in.
func (o *Orchestrator) GetProject(ctx context.Context, id string) (*model.Project, error) {
	p, err := o.getProject(ctx, id)
	if err != nil {
		return nil, err
	}
	o.markProjectFolder(ctx, p)
	o.markSampleProject(p)
	o.fillProjectModules(p)
	return p, nil
}

// markProjectFolder fills the response-only Git and RunnerOnly flags from
// the project folder: on this server, or, for a project on runners whose
// folder is not here, on a connected runner (runner_pool.go).
func (o *Orchestrator) markProjectFolder(ctx context.Context, p *model.Project) {
	o.markProjectFolderWithin(ctx, ctx, p)
}

// markProjectFolderWithin is markProjectFolder with the runner probes bound
// by runnerCtx.
func (o *Orchestrator) markProjectFolderWithin(ctx, runnerCtx context.Context, p *model.Project) {
	if p == nil {
		return
	}
	if p.RunnerID == "" && !p.RunnerPool {
		p.Git = isGitCheckout(ctx, p.Path)
		return
	}
	if p.RunnerPath == "" && dirExists(p.Path) {
		p.Git = isGitCheckout(ctx, p.Path)
		return
	}
	p.RunnerOnly = !dirExists(p.Path)
	_, p.Git, _ = o.projectFolderOnRunners(runnerCtx, p, projectRunnerFolder(p))
}

// dirExists reports whether path is a directory on this server.
func dirExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// getProject returns one stored project. Callers that only need the row use
// it, so they do not pay for the git probe.
func (o *Orchestrator) getProject(ctx context.Context, id string) (*model.Project, error) {
	p, err := o.st.GetProject(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
		}
		return nil, err
	}
	return p, nil
}

// CreateProject validates the working directory and stores the project. The
// first project adopts rows written before projects existed.
func (o *Orchestrator) CreateProject(ctx context.Context, in ProjectInput) (*model.Project, error) {
	var by projectMaker
	if in.NewFolder {
		by.key = newID("")
	}
	return o.createProject(ctx, in, by)
}

// projectMaker says who a project is made for, and under which key.
type projectMaker struct {
	// key names this one creation: the project's id and the work folder of
	// ProjectInput.NewFolder follow from it, so what it made is found again.
	key string
	// agent, one of owner's, gets a link to the project in the same step.
	owner, agent string
}

// projectIDFor is the id of the project created under key. It does not give
// the key away.
func projectIDFor(key string) string {
	sum := sha256.Sum256([]byte("project\n" + key))
	return "prj_" + hex.EncodeToString(sum[:12])
}

func (o *Orchestrator) createProject(ctx context.Context, in ProjectInput, by projectMaker) (*model.Project, error) {
	// First of all, so that an answer without it names nothing else.
	if _, err := checkRunsIn(in.RunsIn); err != nil {
		return nil, err
	}
	p := model.Project{}
	if by.key != "" {
		p.ID = projectIDFor(by.key)
	}
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Path != nil {
		p.Path = strings.TrimSpace(*in.Path)
	}
	if in.Description != nil {
		p.Description = strings.TrimSpace(*in.Description)
	}
	if in.Archived != nil {
		p.Archived = *in.Archived
	}
	p.CleanupClaudeScratchpads = true
	if in.CleanupClaudeScratchpads != nil {
		p.CleanupClaudeScratchpads = *in.CleanupClaudeScratchpads
	}
	p.PermissionMode, p.UnattendedPermissionMode = model.PermissionCLI, model.PermissionSandbox
	if err := applyProjectPermissions(&p, in); err != nil {
		return nil, err
	}
	p.ContainerImageSource = model.ContainerImageAuto
	if err := applyProjectContainerImage(&p, in); err != nil {
		return nil, err
	}
	if err := applyProjectProtectedBranches(&p, in); err != nil {
		return nil, err
	}
	if err := applyProjectMerges(&p, in); err != nil {
		return nil, err
	}
	if err := applyProjectModules(&p, in); err != nil {
		return nil, err
	}
	if err := o.applyProjectRunner(ctx, &p, in); err != nil {
		return nil, err
	}
	var folder newFolder
	var err error
	if in.NewFolder {
		if folder, err = o.newProjectFolder(&p); err == nil {
			p.Path, err = folder.path(), folder.free()
		}
	} else {
		p.Path, err = o.validateProjectFolder(ctx, &p, p.Path)
	}
	if err != nil {
		return nil, err
	}
	if p.Name == "" {
		p.Name = filepath.Base(p.Path)
	}
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	for _, other := range projects {
		if other.Path == p.Path {
			return nil, fmt.Errorf("%w: %s is already the working directory of %q", ErrInvalid, p.Path, other.Name)
		}
	}
	if in.RunsIn, err = o.canRunIn(ctx, in.RunsIn, placeOf(&p), "the project was not created"); err != nil {
		return nil, err
	}
	if in.RunsIn == model.SandboxStateOn {
		startInSandbox(&p)
	}
	var made *folderWork
	if in.NewFolder {
		if made, err = makeProjectFolder(ctx, folder, by.key); err != nil {
			return nil, err
		}
	}
	created, err := o.storeProject(ctx, p, by)
	if err != nil {
		if made != nil && !errors.Is(err, errProjectUnsure) {
			made.discard()
		}
		return nil, err
	}
	// Built-in platform skills are part of the project's starting library. A
	// seed failure must not fail the project creation: the rows are recoverable
	// on the next boot.
	if _, seedErr := o.seedBuiltinSkills(ctx, created.ID); seedErr != nil {
		o.log.Warn("seed builtin skills for new project", "project", created.ID, "err", seedErr)
	}
	// Refresh the stats so the response reflects the seeded skills.
	if withStats, err := o.st.GetProject(ctx, created.ID); err == nil {
		created = withStats
	}
	o.markProjectFolder(ctx, created)
	o.markSampleProject(created)
	o.fillProjectModules(created)
	return created, nil
}

// newProjectFolder is where ProjectInput.NewFolder puts p's folder.
func (o *Orchestrator) newProjectFolder(p *model.Project) (newFolder, error) {
	if p.RunnerID != "" || p.RunnerPool {
		return newFolder{}, fmt.Errorf("%w: a new folder is made on this server; a project on a runner needs one that exists", ErrInvalid)
	}
	path, err := o.resolveFolder(p.Path)
	if err != nil {
		return newFolder{}, err
	}
	return o.newFolderIn(filepath.Dir(path), filepath.Base(path))
}

// errProjectUnsure is a project that may or may not have been stored: its
// folder has to stay.
var errProjectUnsure = errors.New("the project may have been created")

// storeProject writes a new project, with its agent's link. A write whose
// answer was lost is looked up by the project's id, so after any error but
// errProjectUnsure it is not there.
func (o *Orchestrator) storeProject(ctx context.Context, p model.Project, by projectMaker) (created *model.Project, err error) {
	if by.agent == "" {
		created, err = o.st.CreateProject(ctx, p)
	} else {
		created, err = o.st.CreateLinkedProject(ctx, p, by.owner, by.agent, MaxAgentProjects)
	}
	if err != nil && p.ID != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		found, lookErr := o.st.GetProject(ctx, p.ID)
		if lookErr == nil {
			return found, nil
		}
		if !errors.Is(lookErr, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", errProjectUnsure, err)
		}
	}
	switch {
	case errors.Is(err, store.ErrAgentLinksFull):
		return nil, errAgentLinksFull
	case by.agent != "" && errors.Is(err, store.ErrNotFound):
		return nil, conflict("the agent to link the project to is gone")
	}
	return created, err
}

// UpdateProject applies a partial update. Moving a project's working directory
// does not rewrite the repo_path of existing tasks: they, their follow-ups and
// their subtasks keep the checkout they were created with (isParentRepo).
func (o *Orchestrator) UpdateProject(ctx context.Context, id string, in ProjectInput) (*model.Project, error) {
	if in.NewFolder {
		return nil, fmt.Errorf("%w: new_folder is for creating a project", ErrInvalid)
	}
	if in.RunsIn != "" {
		return nil, fmt.Errorf("%w: runs_in is for creating a project; an admin changes it with POST /api/projects/{id}/sandbox/move", ErrInvalid)
	}
	p, err := o.st.GetProject(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
		}
		return nil, err
	}
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		p.Description = strings.TrimSpace(*in.Description)
	}
	if in.Archived != nil {
		p.Archived = *in.Archived
	}
	if in.CleanupClaudeScratchpads != nil {
		p.CleanupClaudeScratchpads = *in.CleanupClaudeScratchpads
	}
	if err := applyProjectPermissions(p, in); err != nil {
		return nil, err
	}
	if err := applyProjectContainerImage(p, in); err != nil {
		return nil, err
	}
	if err := applyProjectProtectedBranches(p, in); err != nil {
		return nil, err
	}
	if err := applyProjectMerges(p, in); err != nil {
		return nil, err
	}
	if err := applyProjectModules(p, in); err != nil {
		return nil, err
	}
	if err := o.applyProjectRunner(ctx, p, in); err != nil {
		return nil, err
	}
	if in.Path != nil {
		path, err := o.validateProjectFolder(ctx, p, strings.TrimSpace(*in.Path))
		if err != nil {
			return nil, err
		}
		projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
		if err != nil {
			return nil, err
		}
		for _, other := range projects {
			if other.ID != id && other.Path == path {
				return nil, fmt.Errorf("%w: %s is already the working directory of %q", ErrInvalid, path, other.Name)
			}
		}
		p.Path = path
	}
	if strings.TrimSpace(p.Name) == "" {
		return nil, fmt.Errorf("%w: project name is required", ErrInvalid)
	}
	// The row was read with its previous updated_at; stamp the edit so the
	// store does not write the old value back and hide the change.
	p.UpdatedAt = time.Now().UTC()
	updated, err := o.writeProject(ctx, p, in)
	if err != nil {
		return nil, err
	}
	o.markProjectFolder(ctx, updated)
	o.markSampleProject(updated)
	o.fillProjectModules(updated)
	if in.Modules != nil {
		// The rail and dialogs of every open tab follow the project's modules.
		o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	}
	return updated, nil
}

// writeProject stores a project that in edited. The protected branches and the
// permissions stay as they are by now where the edit is not about them
// (keepOthers), not as they were when it began.
func (o *Orchestrator) writeProject(ctx context.Context, p *model.Project, in ProjectInput) (*model.Project, error) {
	o.protectedBranches.Lock()
	defer o.protectedBranches.Unlock()
	now, err := o.st.GetProject(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	keepOthers(p, now, in)
	return o.st.UpdateProject(ctx, *p)
}

// DeleteProject removes a project and the profiles, skills, memories,
// schedules and templates that belong to it. A project that still owns tasks
// is refused: work history outlives the project view.
func (o *Orchestrator) DeleteProject(ctx context.Context, id string) error {
	if err := o.st.DeleteProject(ctx, id); err != nil {
		return projectDeleteError(id, err)
	}
	o.projectDeleted(ctx, id)
	return nil
}

// projectDeleteError turns a refusal of the store into the API error.
func projectDeleteError(id string, err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: project %s", ErrNotFound, id)
	case errors.Is(err, store.ErrProjectNotEmpty):
		return fmt.Errorf("%w: this project still has tasks; keep it or remove its tasks first", ErrConflict)
	}
	return err
}

// projectDeleted is what follows the deletion of a project.
func (o *Orchestrator) projectDeleted(ctx context.Context, id string) {
	o.cancelThreadAgentSetups(id)
	o.agentSharingChanged(ctx) // no thread waits for anything there any more
}

// Importable returns the skills of every other project, so the operator can
// copy proven ones into the selected project.
func (o *Orchestrator) Importable(ctx context.Context, targetID string) ([]ImportableProject, error) {
	if _, err := o.getProject(ctx, targetID); err != nil {
		return nil, err
	}
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]ImportableProject, 0, len(projects))
	for _, project := range projects {
		if project.ID == targetID {
			continue
		}
		skills, err := o.st.ListSkills(ctx, store.SkillFilter{ProjectID: project.ID})
		if err != nil {
			return nil, err
		}
		// Built-in platform guides already exist in every project. Importing
		// one would create a user copy without its stable key, so they are not
		// offered as importable rows.
		userSkills := make([]model.Skill, 0, len(skills))
		for _, skill := range skills {
			if skill.BuiltinKey == "" {
				userSkills = append(userSkills, skill)
			}
		}
		skills = userSkills
		if len(skills) == 0 {
			continue
		}
		out = append(out, ImportableProject{Project: project, Skills: skills})
	}
	return out, nil
}

// ImportInto copies the requested skills into a project. One whose name already
// exists in the target is reused instead of duplicated. Named agents were
// archived, so any the request names are skipped.
func (o *Orchestrator) ImportInto(ctx context.Context, targetID string, in ImportRequest) (*ImportResult, error) {
	if _, err := o.getProject(ctx, targetID); err != nil {
		return nil, err
	}
	result := &ImportResult{Skills: []model.Skill{}}

	for _, skillID := range dedupeIDs(in.SkillIDs) {
		skill, err := o.st.GetSkill(ctx, skillID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				result.Skipped = append(result.Skipped, skillID)
				continue
			}
			return nil, err
		}
		copied, err := o.importSkill(ctx, targetID, *skill)
		if err != nil {
			return nil, err
		}
		result.Skills = append(result.Skills, *copied)
	}

	result.Skipped = append(result.Skipped, dedupeIDs(in.ProfileIDs)...)
	return result, nil
}

// importSkill copies one skill into the target project, reusing a same-named
// skill that is already there.
func (o *Orchestrator) importSkill(ctx context.Context, targetID string, source model.Skill) (*model.Skill, error) {
	existing, err := o.st.ListSkills(ctx, store.SkillFilter{
		ProjectID:       targetID,
		IncludeArchived: true,
	})
	if err != nil {
		return nil, err
	}
	for _, candidate := range existing {
		if strings.EqualFold(candidate.Name, source.Name) {
			return &candidate, nil
		}
	}
	return o.st.CreateSkill(ctx, model.Skill{
		ProjectID:    targetID,
		Name:         source.Name,
		Description:  source.Description,
		WhenToUse:    source.WhenToUse,
		Instructions: source.Instructions,
		Tags:         source.Tags,
		Group:        source.Group,
	})
}

// validateProjectPath expands ~, requires an absolute path to an existing
// directory and returns it cleaned.
func (o *Orchestrator) validateProjectPath(ctx context.Context, raw string) (string, error) {
	_ = ctx
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: working directory is required", ErrInvalid)
	}
	path := config.Expand(strings.TrimSpace(raw))
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: working directory must be an absolute path", ErrInvalid)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrInvalid, path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a directory", ErrInvalid, path)
	}
	cleaned := filepath.Clean(path)
	if cleaned != "/" {
		cleaned = strings.TrimRight(cleaned, "/")
	}
	return cleaned, nil
}

// validateProjectFolder is validateProjectPath for a project that may run
// on runners: its working directory need not exist on this server
// when the project runs on a runner or a pool. It is then the folder on the
// runners (unless runner_path names another), checked on those connected;
// "~" is a connected runner's home. With none connected the path is taken
// as given, and checked again when a task is placed.
func (o *Orchestrator) validateProjectFolder(ctx context.Context, p *model.Project, raw string) (string, error) {
	if p.RunnerID == "" && !p.RunnerPool {
		return o.validateProjectPath(ctx, raw)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("%w: working directory is required", ErrInvalid)
	}
	if local := config.Expand(raw); filepath.IsAbs(local) && dirExists(local) {
		return o.validateProjectPath(ctx, raw)
	}
	path := raw
	if path == "~" || strings.HasPrefix(path, "~/") {
		home := ""
		for _, rc := range o.projectRunnerConns(ctx, p) {
			if rc.hello.Home != "" {
				home = rc.hello.Home
				break
			}
		}
		expanded, ok := expandRunnerHome(path, home)
		if !ok {
			return "", fmt.Errorf("%w: no runner of the project is connected to say where ~ is; give an absolute path", ErrInvalid)
		}
		path = expanded
	}
	if _, ok := expandRunnerHome(path, ""); !ok {
		return "", fmt.Errorf("%w: working directory must be an absolute path", ErrInvalid)
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	if p.RunnerPath == "" {
		probe := *p
		probe.Path = path
		exists, _, checked := o.projectFolderOnRunners(ctx, &probe, path)
		if checked && !exists {
			return "", fmt.Errorf("%w: %s is not a folder on this server or on a connected runner of the project", ErrInvalid, path)
		}
	}
	return path, nil
}

// projectRunnerConns are the connected runners a project's tasks may run
// on: its runner, or the members of its pool.
func (o *Orchestrator) projectRunnerConns(ctx context.Context, p *model.Project) []*runnerConn {
	if p.RunnerID != "" {
		if rc := o.runnerConn(p.RunnerID); rc != nil {
			return []*runnerConn{rc}
		}
		return nil
	}
	if !p.RunnerPool {
		return nil
	}
	var out []*runnerConn
	for _, r := range o.poolRunners(ctx) {
		if carriesLabels(r.labels, p.RunnerLabels) {
			out = append(out, r.conn)
		}
	}
	return out
}

// projectFolderOnRunners asks the connected runners of a project whether
// folder ("~" for each one's home) is there: exists when one has it, git
// when one has it as a git checkout, checked when one answered.
func (o *Orchestrator) projectFolderOnRunners(ctx context.Context, p *model.Project, folder string) (exists, git, checked bool) {
	for _, rc := range o.projectRunnerConns(ctx, p) {
		path, ok := expandRunnerHome(folder, rc.hello.Home)
		if !ok {
			continue
		}
		e, g, err := o.runnerFolder(ctx, rc.id, path)
		if err != nil {
			continue
		}
		checked = true
		if e {
			exists = true
			git = git || g
		}
	}
	return exists, git, checked
}

// projectFor resolves a project by id for callers that accept an optional one.
func (o *Orchestrator) projectFor(ctx context.Context, id string) (*model.Project, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	return o.getProject(ctx, id)
}
