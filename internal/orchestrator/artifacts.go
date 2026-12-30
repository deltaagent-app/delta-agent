package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	maxArtifactTitle       = 200
	maxArtifactDescription = 1000
)

// ArtifactInput is the API create/update payload. Pointer fields let PATCH keep
// stored values for absent members.
type ArtifactInput struct {
	Title       *string `json:"title"`
	Description *string `json:"description"`
	Type        *string `json:"type"`
	HTML        *string `json:"html"`
	// ImageID names an image uploaded with POST /api/images. Its bytes are
	// copied into an image artifact, so the upload may be pruned later. It
	// implies type image when the payload names no type.
	ImageID *string `json:"image_id"`
	// TaskID links a human-created artifact to a task. Agent-created artifacts
	// set this from the run instead.
	TaskID *string `json:"task_id"`
}

// ArtifactTypes returns the supported artifact kinds in a stable order.
func ArtifactTypes() []string {
	return append([]string(nil), artifactspkg.Types...)
}

// ListArtifacts returns project-scoped artifacts without their HTML bodies.
func (o *Orchestrator) ListArtifacts(ctx context.Context, projectID, kind, query string, limit int) ([]model.ArtifactSummary, error) {
	kind = strings.TrimSpace(kind)
	if kind != "" {
		normalized, ok := artifactspkg.NormalizeType(kind)
		if !ok {
			return nil, fmt.Errorf("%w: artifact type must be %s", ErrInvalid, strings.Join(artifactspkg.Types, ", "))
		}
		kind = normalized
	}
	return o.st.ListArtifacts(ctx, store.ArtifactFilter{
		ProjectID: strings.TrimSpace(projectID),
		Type:      kind,
		Query:     strings.TrimSpace(query),
		Limit:     limit,
	})
}

// TaskArtifacts returns the summaries a task produced or updated by id, newest
// first.
func (o *Orchestrator) TaskArtifacts(ctx context.Context, taskID string) ([]model.ArtifactSummary, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	return o.st.ListArtifacts(ctx, store.ArtifactFilter{TouchedByTask: taskID, Limit: 200})
}

// GetArtifact returns one artifact with its HTML.
func (o *Orchestrator) GetArtifact(ctx context.Context, id string) (*model.Artifact, error) {
	a, err := o.st.GetArtifact(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: artifact %s", ErrNotFound, id)
		}
		return nil, err
	}
	return a, nil
}

// CreateArtifact validates and stores a human-created deliverable.
func (o *Orchestrator) CreateArtifact(ctx context.Context, projectID string, in ArtifactInput) (*model.Artifact, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, fmt.Errorf("%w: select a project before creating an artifact", ErrInvalid)
	}
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	a := model.Artifact{
		ProjectID: projectID,
		CreatedBy: model.ArtifactByUser,
	}
	if err := o.applyArtifactInput(ctx, &a, in); err != nil {
		return nil, err
	}
	if err := o.validateArtifact(ctx, &a); err != nil {
		return nil, err
	}
	created, err := o.st.CreateArtifact(ctx, a)
	if err != nil {
		return nil, err
	}
	o.publishArtifact(events.ArtifactCreated, created.TaskID, "", created.ID)
	return created, nil
}

// UpdateArtifact applies a partial update. The body (HTML, or an image's
// bytes) is versioned: changing it increments Version, and the store keeps
// the replaced version as a revision; renaming or relabelling does not.
func (o *Orchestrator) UpdateArtifact(ctx context.Context, id string, in ArtifactInput) (*model.Artifact, error) {
	a, err := o.st.GetArtifact(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: artifact %s", ErrNotFound, id)
		}
		return nil, err
	}
	beforeHTML, beforeData := a.HTML, a.Data
	if err := o.applyArtifactInput(ctx, a, in); err != nil {
		return nil, err
	}
	if err := validateArtifactFields(a); err != nil {
		return nil, err
	}
	// The source task may be gone to retention; only a new link is checked.
	if in.TaskID != nil {
		if err := o.validateArtifactTask(ctx, a); err != nil {
			return nil, err
		}
	}
	a.UpdatedAt = time.Now().UTC()
	if a.HTML != beforeHTML || !bytes.Equal(a.Data, beforeData) {
		stampArtifactVersion(a, model.ArtifactByUser, "", "", 0)
	}
	updated, err := o.st.UpdateArtifact(ctx, *a)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: artifact %s", ErrNotFound, id)
		}
		return nil, err
	}
	o.publishArtifact(events.ArtifactUpdated, a.TaskID, "", a.ID)
	return updated, nil
}

// stampArtifactVersion makes a the next version, made by by (user or agent)
// in the given task and run, at a.UpdatedAt. restoredFrom names the version a
// restore copied, 0 otherwise.
func stampArtifactVersion(a *model.Artifact, by, taskID, runID string, restoredFrom int) {
	a.Version++
	a.VersionBy, a.VersionTaskID, a.VersionRunID = by, taskID, runID
	a.VersionAt = a.UpdatedAt
	a.RestoredFrom = restoredFrom
}

// publishArtifact notifies clients that an artifact was created, got a new
// version or was deleted.
func (o *Orchestrator) publishArtifact(t events.Type, taskID, runID, artifactID string) {
	o.bus.Publish(events.Event{Type: t, TaskID: taskID, RunID: runID, ArtifactID: artifactID})
}

// DeleteArtifact removes a deliverable.
func (o *Orchestrator) DeleteArtifact(ctx context.Context, id string) error {
	a, err := o.st.GetArtifact(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: artifact %s", ErrNotFound, id)
		}
		return err
	}
	if err := o.st.DeleteArtifact(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: artifact %s", ErrNotFound, id)
		}
		return err
	}
	o.publishArtifact(events.ArtifactUpdated, a.TaskID, "", a.ID)
	return nil
}

// applyArtifactInput copies the present members onto a. image_id loads the
// uploaded image's bytes; an image artifact takes no HTML and image_id needs
// the image type.
//
// The text it receives is masked (redact.go) like an agent's: a secret value
// or a credential pasted into an artifact is not stored. Fields the input
// leaves out keep their stored text, so a rename never re-versions the body.
func (o *Orchestrator) applyArtifactInput(ctx context.Context, a *model.Artifact, in ArtifactInput) error {
	var masker *secretMasker
	if in.Title != nil || in.Description != nil || in.HTML != nil {
		var err error
		if masker, err = o.maskerForWrite(ctx, a.ProjectID); err != nil {
			return err
		}
	}
	if in.Title != nil {
		a.Title = masker.Mask(strings.TrimSpace(*in.Title))
	}
	if in.Description != nil {
		a.Description = masker.Mask(strings.TrimSpace(*in.Description))
	}
	if in.Type != nil {
		a.Type = strings.TrimSpace(*in.Type)
	}
	if in.HTML != nil {
		a.HTML = masker.Mask(strings.TrimSpace(*in.HTML))
	}
	if in.TaskID != nil {
		a.TaskID = strings.TrimSpace(*in.TaskID)
	}
	if in.ImageID != nil {
		id := strings.TrimSpace(*in.ImageID)
		if id == "" {
			return fmt.Errorf("%w: image_id is empty", ErrInvalid)
		}
		img, data, err := o.st.GetImageData(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: image %s not found", ErrInvalid, id)
			}
			return err
		}
		if img.ProjectID != a.ProjectID {
			return fmt.Errorf("%w: image %s belongs to another project", ErrInvalid, id)
		}
		if in.Type == nil {
			a.Type = artifactspkg.TypeImage
		}
		a.Data, a.MIME = data, img.MIME
	}
	kind, known := artifactspkg.NormalizeType(a.Type)
	if !known {
		// validateArtifactFields names the allowed types.
		return nil
	}
	if artifactspkg.IsImage(kind) && in.HTML != nil && a.HTML != "" {
		return fmt.Errorf("%w: an image artifact has no HTML; send image_id to replace the image", ErrInvalid)
	}
	if !artifactspkg.IsImage(kind) && in.ImageID != nil {
		return fmt.Errorf("%w: image_id needs type image", ErrInvalid)
	}
	return nil
}

// validateArtifact checks the fields and the task link of a human-written
// artifact.
func (o *Orchestrator) validateArtifact(ctx context.Context, a *model.Artifact) error {
	if err := validateArtifactFields(a); err != nil {
		return err
	}
	return o.validateArtifactTask(ctx, a)
}

// validateArtifactFields normalizes the type and checks title, description
// and body. An image needs accepted image bytes and drops any HTML; every
// other type needs HTML and drops any image bytes, so a type change leaves no
// stale body behind. It needs no store: the agent capture path uses it alone,
// because an artifact's source task may already be gone to retention.
func validateArtifactFields(a *model.Artifact) error {
	kind, ok := artifactspkg.NormalizeType(a.Type)
	if !ok {
		return fmt.Errorf("%w: artifact type must be %s", ErrInvalid, strings.Join(artifactspkg.Types, ", "))
	}
	a.Type = kind
	if strings.TrimSpace(a.Title) == "" {
		return fmt.Errorf("%w: artifact title is required", ErrInvalid)
	}
	if len([]rune(a.Title)) > maxArtifactTitle {
		return fmt.Errorf("%w: artifact title is longer than %d characters", ErrInvalid, maxArtifactTitle)
	}
	if len([]rune(a.Description)) > maxArtifactDescription {
		return fmt.Errorf("%w: artifact description is longer than %d characters", ErrInvalid, maxArtifactDescription)
	}
	if artifactspkg.IsImage(kind) {
		if len(a.Data) == 0 {
			return fmt.Errorf("%w: an image artifact needs a PNG, JPEG, GIF or WebP image", ErrInvalid)
		}
		if len(a.Data) > artifactspkg.MaxImageBytes {
			return fmt.Errorf("%w: artifact image is larger than %d MiB", ErrInvalid, artifactspkg.MaxImageBytes>>20)
		}
		mime, ok := artifactspkg.SniffImage(a.Data)
		if !ok {
			return fmt.Errorf("%w: artifact image is %s; use PNG, JPEG, GIF or WebP", ErrInvalid, mime)
		}
		a.MIME = mime
		a.HTML = ""
		return nil
	}
	if strings.TrimSpace(a.HTML) == "" {
		return fmt.Errorf("%w: artifact html is required", ErrInvalid)
	}
	if len(a.HTML) > artifactspkg.MaxHTMLBytes {
		return fmt.Errorf("%w: artifact html is larger than %d KiB", ErrInvalid, artifactspkg.MaxHTMLBytes/1024)
	}
	a.Data, a.MIME = nil, ""
	return nil
}

// validateArtifactTask checks that a linked task exists in the same project.
func (o *Orchestrator) validateArtifactTask(ctx context.Context, a *model.Artifact) error {
	if a.TaskID != "" {
		task, err := o.st.GetTask(ctx, a.TaskID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: task %s not found", ErrInvalid, a.TaskID)
			}
			return err
		}
		if task == nil {
			return fmt.Errorf("%w: task %s not found", ErrInvalid, a.TaskID)
		}
		if !sameProject(task.ProjectID, a.ProjectID) {
			return fmt.Errorf("%w: task %s belongs to another project", ErrInvalid, a.TaskID)
		}
	}
	return nil
}

// captureArtifacts parses artifact blocks from an agent message and creates or
// revises project artifacts. A block names its HTML inline or as a file in the
// run's working directory, and an image always as a file; it revises by id
// (any artifact of the project) or by key (one this task created). An
// unchanged revision is a no-op.
//
// Each block is handled once. reply is where the message stands in the
// agent's log, and the store marks its blocks in order, an artifact write and
// its mark in one transaction. So reading the log again neither repeats a
// block nor loses one a crash left over. A block that failed is marked too:
// the conversation says why, and trying it at a later restart could put an
// old version over newer work. A message without a source key cannot be told
// from another one and is not marked.
//
// A block whose file is on a runner that is away waits for the runner, and the
// reader with it: it has nothing to read until then either.
func (o *Orchestrator) captureArtifacts(ctx context.Context, taskID string, reply replyRef, content string) {
	runID := reply.runID
	handled, done, err := o.st.ReplyCaptured(ctx, runID, reply.sourceKey, modules.Artifacts, reply.at)
	if err != nil {
		// Unknown is not "new": the next read of the log tries again.
		if ctx.Err() == nil {
			o.log.Warn("artifacts: read reply mark", "task", taskID, "run", runID, "err", err)
		}
		return
	}
	if done {
		return
	}
	_, proposals := artifactspkg.Extract(content)
	if len(proposals) == 0 {
		if artifactspkg.Contains(content) {
			o.appendRunStatus(ctx, taskID, runID, msgArtifactBlockUnread, nil)
		}
		o.markReplyCaptured(ctx, reply, modules.Artifacts)
		return
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		if err != nil {
			o.log.Debug("artifacts: load task", "task", taskID, "err", err)
		}
		return
	}
	cwd := o.runCwd(ctx, *task, runID)
	// One masker for the message's blocks: a block's HTML, and a file it
	// names, is masked like the reply itself before it is stored.
	masker := o.maskerFor(ctx, task.ProjectID)
	var notes []statusLine
	var problems []string
	// say reports the blocks handled so far, also for a reader that was
	// stopped meanwhile: the next one skips them.
	say := func() {
		ctx := context.WithoutCancel(ctx)
		// One line per artifact, so each is a whole sentence in any language.
		for _, line := range notes {
			o.appendStatusLine(ctx, taskID, runID, line)
		}
		if len(problems) > 0 {
			o.appendRunStatus(ctx, taskID, runID, msgArtifactBlockIgnored, i18n.Args{"problems": strings.Join(problems, "; ")})
		}
		notes, problems = nil, nil
	}
	defer say()
	for i := handled; i < len(proposals); i++ {
		p := proposals[i]
		from := store.ReplyBlock{RunID: runID, SourceKey: reply.sourceKey, Module: modules.Artifacts, Index: i}
		runner := o.runnerConn(task.RunnerID)
		note, err := o.applyArtifactProposal(ctx, *task, from, cwd, masker, p)
		if errors.Is(err, store.ErrReplyBlockApplied) {
			// Another reader of the same log was first and says so.
			continue
		}
		if ctx.Err() != nil {
			// The next reader goes on from here, and skips a block this one
			// still got applied.
			if err == nil {
				notes = append(notes, note)
			}
			return
		}
		if err != nil && p.File != "" && task.RunnerID != "" && reply.sourceKey != "" &&
			(runner == nil || runner.ctx.Err() != nil) {
			say()
			o.log.Info("artifacts: a block waits for its runner", "task", taskID, "run", runID, "runner", task.RunnerID)
			if !o.waitRunner(ctx, task.RunnerID, runner) {
				return
			}
			i--
			continue
		}
		if merr := o.st.MarkReplyBlock(ctx, from); merr != nil {
			o.log.Warn("artifacts: mark block", "task", taskID, "run", runID, "err", merr)
		}
		if err != nil {
			o.log.Info("artifacts: block ignored", "task", taskID, "err", err)
			problems = append(problems, err.Error())
			continue
		}
		notes = append(notes, note)
	}
	o.markReplyCaptured(ctx, reply, modules.Artifacts)
}

// waitRunner waits until a runner has another connection than gone, which
// ended or is nil. It returns false when ctx ended first.
func (o *Orchestrator) waitRunner(ctx context.Context, runnerID string, gone *runnerConn) bool {
	t := time.NewTicker(o.timing.tailTick)
	defer t.Stop()
	for {
		if rc := o.runnerConn(runnerID); rc != nil && rc != gone {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
}

// runCwd is the working directory of a run: its worktree, else the task's
// checkout.
func (o *Orchestrator) runCwd(ctx context.Context, task model.Task, runID string) string {
	if runID != "" {
		if run, err := o.st.GetRun(ctx, runID); err == nil && run != nil {
			return workspaceCwd(task, *run)
		}
	}
	return task.RepoPath
}

var (
	msgArtifactBlockUnread = i18n.Define("server.status.artifactBlockUnread",
		"An artifact block was ignored. Use four backticks, a known type, and either a file: line or the HTML after a --- line; an image needs a file: line.",
		"Status line in a task's conversation, for the agent's block that could not be read. file: and --- are what the agent types: keep them.")
	msgArtifactBlockIgnored = i18n.Define("server.status.artifactBlockIgnored",
		"Artifact block ignored: {problems}.",
		"Status line in a task's conversation. {problems} says why for each block, in English, separated by semicolons.")
	msgArtifactCreated = i18n.Define("server.status.artifactCreated",
		`Artifacts: created "{title}" ({type}). Open the Artifacts tab to view them.`,
		"Status line in a task's conversation. {title} is the artifact's title; {type} its type, a keyword (html, doc, slides, image, …).")
	msgArtifactUpdated = i18n.Define("server.status.artifactUpdated",
		`Artifacts: updated "{title}" to v{version}. Open the Artifacts tab to view them.`,
		"Status line in a task's conversation. {title} is the artifact's title; v{version} its new version (v3).")
)

// applyArtifactProposal stores one parsed block. It returns the status line
// that says what changed (the zero line when nothing did), or an error naming
// why the block was ignored. from is the block's place in the agent's log; the
// write that applies it marks it.
func (o *Orchestrator) applyArtifactProposal(ctx context.Context, task model.Task, from store.ReplyBlock, cwd string, masker *secretMasker, p artifactspkg.Proposal) (statusLine, error) {
	runID := from.RunID
	p.Title, p.Description = masker.Mask(p.Title), masker.Mask(p.Description)
	var existing *model.Artifact
	switch {
	case p.ID != "":
		a, err := o.st.GetArtifact(ctx, p.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return statusLine{}, fmt.Errorf("artifact %s was not found", p.ID)
			}
			return statusLine{}, err
		}
		if a.ProjectID != task.ProjectID {
			return statusLine{}, fmt.Errorf("artifact %s belongs to another project", p.ID)
		}
		existing = a
	case p.Key != "":
		a, err := o.st.GetArtifactByKey(ctx, task.ID, p.Key)
		if err == nil {
			existing = a
		} else if !errors.Is(err, store.ErrNotFound) {
			return statusLine{}, err
		}
	}

	// The file is read as the type the artifact will have: the block's, else
	// the stored one's.
	kind := p.Type
	if kind == "" && existing != nil {
		kind = existing.Type
	}
	if kind == "" {
		kind = model.ArtifactTypeHTML
	}
	html := p.HTML
	var (
		data []byte
		mime string
	)
	if p.File != "" {
		root, file := cwd, p.File
		if task.RunnerID != "" {
			// The file is on the runner: fetch it into a staging folder and
			// read it there with the same checks.
			staged, rel, cleanup, err := o.stageRunnerFile(ctx, task.RunnerID, cwd, p.File)
			if err != nil {
				return statusLine{}, err
			}
			defer cleanup()
			root, file = staged, rel
		}
		var err error
		if artifactspkg.IsImage(kind) {
			data, mime, err = artifactspkg.ReadImageFile(root, file)
		} else {
			html, err = artifactspkg.ReadFile(root, file)
		}
		if err != nil {
			return statusLine{}, err
		}
	}
	// Masked before the comparison below, so publishing the same file again
	// is still no new version.
	html = masker.Mask(html)

	if existing == nil {
		a := model.Artifact{
			ProjectID:   task.ProjectID,
			TaskID:      task.ID,
			RunID:       runID,
			Key:         p.Key,
			Type:        kind,
			Title:       p.Title,
			Description: p.Description,
			HTML:        html,
			MIME:        mime,
			Data:        data,
			Version:     1,
			CreatedBy:   model.ArtifactByAgent,
		}
		if a.Title == "" {
			if artifactspkg.IsImage(kind) {
				a.Title = artifactspkg.TitleFromFile(p.File)
			} else {
				a.Title = artifactspkg.DeriveTitle(html)
			}
		}
		if err := validateArtifactFields(&a); err != nil {
			return statusLine{}, fmt.Errorf("%q: %s", a.Title, invalidReason(err))
		}
		created, err := o.st.CreateArtifactFrom(ctx, a, &from)
		if err != nil {
			return statusLine{}, fmt.Errorf("%q: %w", a.Title, err)
		}
		o.timeline(ctx, task.ID, runID, "artifact.created", map[string]any{
			"artifact": created.ID, "type": created.Type, "title": created.Title,
		})
		o.publishArtifact(events.ArtifactCreated, task.ID, runID, created.ID)
		return sayStatus(msgArtifactCreated, i18n.Args{"title": created.Title, "type": created.Type}), nil
	}

	before := *existing
	existing.Type = kind
	if p.Title != "" {
		existing.Title = p.Title
	}
	if p.Description != "" {
		existing.Description = p.Description
	}
	bodyChanged := false
	if artifactspkg.IsImage(kind) {
		if len(data) > 0 && !bytes.Equal(data, existing.Data) {
			existing.Data, existing.MIME = data, mime
			bodyChanged = true
		}
	} else if html != "" && html != existing.HTML {
		existing.HTML = html
		bodyChanged = true
	}
	if !bodyChanged && existing.Type == before.Type && existing.Title == before.Title &&
		existing.Description == before.Description {
		return statusLine{}, nil
	}
	if err := validateArtifactFields(existing); err != nil {
		return statusLine{}, fmt.Errorf("%q: %s", before.Title, invalidReason(err))
	}
	existing.UpdatedAt = time.Now().UTC()
	if bodyChanged {
		// The store keeps the replaced version as a revision.
		stampArtifactVersion(existing, model.ArtifactByAgent, task.ID, runID, 0)
	}
	updated, err := o.st.UpdateArtifactFrom(ctx, *existing, &from)
	if err != nil {
		return statusLine{}, fmt.Errorf("%q: %w", before.Title, err)
	}
	existing = updated
	o.timeline(ctx, task.ID, runID, "artifact.updated", map[string]any{
		"artifact": existing.ID, "key": existing.Key, "type": existing.Type,
		"title": existing.Title, "version": existing.Version,
	})
	o.publishArtifact(events.ArtifactUpdated, task.ID, runID, existing.ID)
	return sayStatus(msgArtifactUpdated, i18n.Args{"title": existing.Title, "version": existing.Version}), nil
}

// invalidReason strips the ErrInvalid prefix for a status line.
func invalidReason(err error) string {
	return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
}
