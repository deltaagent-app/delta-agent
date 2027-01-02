package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pack"
	"deltaagent.app/delta-agent/internal/store"
)

// Conflict policy values for ImportPack.
const (
	PackConflictSkip    = "skip"
	PackConflictRename  = "rename"
	PackConflictReplace = "replace"
)

// Preview actions reported per item before importing a pack.
const (
	PackActionAdd       = "add"
	PackActionUnchanged = "unchanged"
	PackActionConflict  = "conflict"
	// PackActionSkip: a named agent of an older pack. Named agents were
	// archived, so the import leaves it out and says so.
	PackActionSkip = "skip"
)

// PackExportRequest selects which items from a project go into an exported pack.
type PackExportRequest struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// ProfileIDs is refused: named agents were archived.
	ProfileIDs  []string `json:"profile_ids,omitempty"`
	SkillIDs    []string `json:"skill_ids,omitempty"`
	MemoryIDs   []string `json:"memory_ids,omitempty"`
	RubricIDs   []string `json:"rubric_ids,omitempty"`
	TemplateIDs []string `json:"template_ids,omitempty"`
	All         bool     `json:"all,omitempty"`
}

// PackImportOptions controls how conflicting items are handled during import.
type PackImportOptions struct {
	// OnConflict is "skip" (default), "rename" or "replace".
	OnConflict string `json:"on_conflict,omitempty"`
	// ClearUnavailableAgent drops agent_kind/model/effort instead of failing
	// when a template names an agent CLI disabled on this install.
	ClearUnavailableAgent bool `json:"clear_unavailable_agent,omitempty"`
}

// PackFieldDiff describes one differing field between an existing item and a
// pack item.
type PackFieldDiff struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// PackPreviewItem is one row in a pre-import diff preview.
type PackPreviewItem struct {
	Kind       string          `json:"kind"` // profile|skill|memory|rubric|template
	Name       string          `json:"name"`
	Action     string          `json:"action"` // add|unchanged|conflict|skip
	ExistingID string          `json:"existing_id,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Files      int             `json:"files,omitempty"`
	Notes      []string        `json:"notes,omitempty"`
	Changes    []PackFieldDiff `json:"changes,omitempty"`
}

// PackPreviewCounts summarizes preview actions.
type PackPreviewCounts struct {
	Add       int `json:"add"`
	Unchanged int `json:"unchanged"`
	Conflict  int `json:"conflict"`
	Skip      int `json:"skip"`
	Total     int `json:"total"`
}

// PackPreview shows exactly what importing a pack into a project will do,
// without writing anything.
type PackPreview struct {
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Version     int               `json:"version"`
	Counts      PackPreviewCounts `json:"counts"`
	Items       []PackPreviewItem `json:"items"`
	Warnings    []string          `json:"warnings,omitempty"`
}

// PackScan is the preview returned for a git URL pack source.
type PackScan struct {
	Source    pack.Source `json:"source"`
	CommitSHA string      `json:"commit_sha"`
	Preview   PackPreview `json:"preview"`
}

// PackImportResult summarizes what an import wrote.
type PackImportResult struct {
	Name      string           `json:"name,omitempty"`
	Skills    []model.Skill    `json:"skills"`
	Memories  []model.Memory   `json:"memories"`
	Rubrics   []model.Rubric   `json:"rubrics"`
	Templates []model.Template `json:"templates"`
	Created   int              `json:"created"`
	Updated   int              `json:"updated"`
	Skipped   int              `json:"skipped"`
	Warnings  []string         `json:"warnings,omitempty"`
}

// PackURLImportInput imports a pack directly from a git URL.
type PackURLImportInput struct {
	URL string `json:"url"`
	PackImportOptions
}

// PackURLImportResult extends PackImportResult with the fetched git source.
type PackURLImportResult struct {
	Source    pack.Source `json:"source"`
	CommitSHA string      `json:"commit_sha"`
	PackImportResult
}

type packOps struct {
	st     *store.Store
	cfg    config.Config
	log    *slog.Logger
	maskFn func(ctx context.Context, projectID, text string) string
}

func (o *Orchestrator) packOps() packOps {
	return packOps{
		st:  o.st,
		cfg: *o.conf(),
		log: o.log,
		maskFn: func(ctx context.Context, projectID, text string) string {
			if masker, err := o.maskerForWrite(ctx, projectID); err == nil {
				return masker.Mask(text)
			}
			return maskTokenShapes(text)
		},
	}
}

func offlinePackOps(cfg config.Config, st *store.Store) packOps {
	return packOps{
		st:  st,
		cfg: cfg,
		log: slog.Default(),
		maskFn: func(_ context.Context, _ string, text string) string {
			return maskTokenShapes(text)
		},
	}
}

// ExportPack exports the requested items from a project into a portable pack.
func (o *Orchestrator) ExportPack(ctx context.Context, projectID string, req PackExportRequest) (*pack.Pack, error) {
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	return o.packOps().exportPack(ctx, strings.TrimSpace(projectID), req)
}

// ExportPackOffline exports a project pack directly from the store (for CLI use).
func ExportPackOffline(ctx context.Context, st *store.Store, projectID string, req PackExportRequest) (*pack.Pack, error) {
	return offlinePackOps(config.Defaults(), st).exportPack(ctx, strings.TrimSpace(projectID), req)
}

// PreviewPack computes a read-only diff of p against the target project.
func (o *Orchestrator) PreviewPack(ctx context.Context, projectID string, p *pack.Pack) (*PackPreview, error) {
	if err := o.requirePackProject(ctx, projectID); err != nil {
		return nil, err
	}
	return o.packOps().previewPack(ctx, strings.TrimSpace(projectID), p)
}

// PreviewPackOffline previews a pack directly against the store (for CLI use).
func PreviewPackOffline(ctx context.Context, cfg config.Config, st *store.Store, projectID string, p *pack.Pack) (*PackPreview, error) {
	if strings.TrimSpace(projectID) != "" {
		if _, err := st.GetProject(ctx, strings.TrimSpace(projectID)); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
			}
			return nil, err
		}
	}
	return offlinePackOps(cfg, st).previewPack(ctx, strings.TrimSpace(projectID), p)
}

// ImportPack writes p into the target project according to opts.
func (o *Orchestrator) ImportPack(ctx context.Context, projectID string, p *pack.Pack, opts PackImportOptions) (*PackImportResult, error) {
	if err := o.requirePackProject(ctx, projectID); err != nil {
		return nil, err
	}
	o.skillRepoMu.Lock()
	defer o.skillRepoMu.Unlock()
	res, err := o.packOps().importPack(ctx, strings.TrimSpace(projectID), p, opts)
	if err != nil {
		return nil, err
	}
	o.log.Info("pack imported", "project", projectID, "name", res.Name,
		"created", res.Created, "updated", res.Updated, "skipped", res.Skipped)
	return res, nil
}

// ImportPackOffline imports a pack directly into the store (for CLI use).
func ImportPackOffline(ctx context.Context, cfg config.Config, st *store.Store, projectID string, p *pack.Pack, opts PackImportOptions) (*PackImportResult, error) {
	if strings.TrimSpace(projectID) != "" {
		if _, err := st.GetProject(ctx, strings.TrimSpace(projectID)); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
			}
			return nil, err
		}
	}
	return offlinePackOps(cfg, st).importPack(ctx, strings.TrimSpace(projectID), p, opts)
}

// PreviewPackFromURL clones a git URL, reads its pack and computes a read-only
// preview against the target project.
func (o *Orchestrator) PreviewPackFromURL(ctx context.Context, projectID, rawURL string) (*PackScan, error) {
	if err := o.requirePackProject(ctx, projectID); err != nil {
		return nil, err
	}
	src, err := pack.ParseURL(rawURL, o.packFetcher.AllowLocal)
	if err != nil {
		return nil, packError(err)
	}
	commit, p, err := o.fetchPack(ctx, src)
	if err != nil {
		return nil, err
	}
	preview, err := o.packOps().previewPack(ctx, strings.TrimSpace(projectID), p)
	if err != nil {
		return nil, err
	}
	return &PackScan{Source: src, CommitSHA: commit, Preview: *preview}, nil
}

// ImportPackFromURL clones a git URL, reads its pack and imports it into the
// target project.
func (o *Orchestrator) ImportPackFromURL(ctx context.Context, projectID string, in PackURLImportInput) (*PackURLImportResult, error) {
	if err := o.requirePackProject(ctx, projectID); err != nil {
		return nil, err
	}
	src, err := pack.ParseURL(in.URL, o.packFetcher.AllowLocal)
	if err != nil {
		return nil, packError(err)
	}
	commit, p, err := o.fetchPack(ctx, src)
	if err != nil {
		return nil, err
	}
	res, err := o.ImportPack(ctx, projectID, p, in.PackImportOptions)
	if err != nil {
		return nil, err
	}
	return &PackURLImportResult{
		Source:           src,
		CommitSHA:        commit,
		PackImportResult: *res,
	}, nil
}

func (o *Orchestrator) requirePackProject(ctx context.Context, projectID string) error {
	if strings.TrimSpace(projectID) == "" {
		return fmt.Errorf("%w: select a project before importing a pack", ErrInvalid)
	}
	_, err := o.projectFor(ctx, projectID)
	return err
}

func (o *Orchestrator) fetchPack(ctx context.Context, src pack.Source) (string, *pack.Pack, error) {
	if o.Offline() {
		return "", nil, ErrOffline
	}
	select {
	case o.skillRepoSem <- struct{}{}:
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	defer func() { <-o.skillRepoSem }()

	tmp, err := os.MkdirTemp("", "platform-pack-*")
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			o.log.Warn("remove pack clone", "dir", tmp, "err", err)
		}
	}()
	dir := filepath.Join(tmp, "repo")
	if o.Offline() {
		return "", nil, ErrOffline
	}
	commit, err := o.packFetcher.Clone(ctx, src, dir)
	if err != nil {
		return "", nil, packError(err)
	}
	p, err := pack.ReadDir(dir, src.Path)
	if err != nil {
		return "", nil, packError(err)
	}
	return commit, p, nil
}

func packError(err error) error {
	detail := func(sentinel error) string {
		return strings.TrimPrefix(err.Error(), sentinel.Error()+": ")
	}
	switch {
	case errors.Is(err, pack.ErrInvalid):
		return fmt.Errorf("%w: %s", ErrInvalid, detail(pack.ErrInvalid))
	case errors.Is(err, pack.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrNotFound, detail(pack.ErrNotFound))
	case errors.Is(err, pack.ErrFetch):
		return fmt.Errorf("%w: %s", ErrFetchFailed, detail(pack.ErrFetch))
	}
	return err
}

// --- export ----------------------------------------------------------------

func (ops packOps) exportPack(ctx context.Context, projectID string, req PackExportRequest) (*pack.Pack, error) {
	p := &pack.Pack{
		Version:     pack.Version,
		Kind:        pack.Kind,
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(req.Description),
	}

	if len(dedupeIDs(req.ProfileIDs)) > 0 {
		return nil, errNamedAgentsArchived()
	}
	skillIDs := dedupeIDs(req.SkillIDs)
	memoryIDs := dedupeIDs(req.MemoryIDs)
	rubricIDs := dedupeIDs(req.RubricIDs)
	templateIDs := dedupeIDs(req.TemplateIDs)

	if req.All {
		skills, err := ops.st.ListSkills(ctx, store.SkillFilter{ProjectID: projectID})
		if err != nil {
			return nil, err
		}
		for _, s := range skills {
			if s.BuiltinKey == "" {
				skillIDs = append(skillIDs, s.ID)
			}
		}
		memories, err := ops.st.ListMemories(ctx, store.MemoryFilter{ProjectID: projectID, Scope: model.MemoryScopeGlobal})
		if err != nil {
			return nil, err
		}
		for _, m := range memories {
			memoryIDs = append(memoryIDs, m.ID)
		}
		rubrics, err := ops.st.ListRubrics(ctx, store.RubricFilter{ProjectID: projectID})
		if err != nil {
			return nil, err
		}
		for _, r := range rubrics {
			rubricIDs = append(rubricIDs, r.ID)
		}
		templates, err := ops.st.ListTemplates(ctx, projectID)
		if err != nil {
			return nil, err
		}
		for _, t := range templates {
			templateIDs = append(templateIDs, t.ID)
		}
		skillIDs = dedupeIDs(skillIDs)
		memoryIDs = dedupeIDs(memoryIDs)
		rubricIDs = dedupeIDs(rubricIDs)
		templateIDs = dedupeIDs(templateIDs)
	}

	if len(skillIDs) == 0 && len(memoryIDs) == 0 && len(rubricIDs) == 0 && len(templateIDs) == 0 {
		return nil, fmt.Errorf("%w: select at least one skill, memory, rubric or template to export", ErrInvalid)
	}

	rubricAdded := map[string]string{} // id -> name
	addRubric := func(id string) (string, error) {
		if name, ok := rubricAdded[id]; ok {
			return name, nil
		}
		r, err := ops.st.GetRubric(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", fmt.Errorf("%w: rubric %s", ErrNotFound, id)
			}
			return "", err
		}
		if projectID != "" && !sameProject(r.ProjectID, projectID) {
			return "", fmt.Errorf("%w: rubric %s belongs to another project", ErrInvalid, id)
		}
		rubricAdded[id] = r.Name
		p.Rubrics = append(p.Rubrics, pack.Rubric{
			Name:        r.Name,
			Description: r.Description,
			Criteria:    append([]string(nil), r.Criteria...),
		})
		return r.Name, nil
	}

	skillAdded := map[string]string{} // id -> name
	addSkill := func(s model.Skill) (string, error) {
		if s.BuiltinKey != "" {
			return "", nil
		}
		if name, ok := skillAdded[s.ID]; ok {
			return name, nil
		}
		if projectID != "" && !sameProject(s.ProjectID, projectID) {
			return "", fmt.Errorf("%w: skill %s belongs to another project", ErrInvalid, s.ID)
		}
		storedFiles, err := ops.st.ListSkillFiles(ctx, s.ID)
		if err != nil {
			return "", err
		}
		var files []pack.SkillFile
		for _, f := range storedFiles {
			files = append(files, pack.NewSkillFile(f.Path, f.Executable, f.Data))
		}
		skillAdded[s.ID] = s.Name
		p.Skills = append(p.Skills, pack.Skill{
			Name:         s.Name,
			Description:  s.Description,
			WhenToUse:    s.WhenToUse,
			Instructions: s.Instructions,
			Tags:         append([]string(nil), s.Tags...),
			Group:        s.Group,
			Files:        files,
		})
		return s.Name, nil
	}

	for _, id := range skillIDs {
		s, err := ops.st.GetSkill(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: skill %s", ErrNotFound, id)
			}
			return nil, err
		}
		if _, err := addSkill(*s); err != nil {
			return nil, err
		}
	}

	for _, id := range rubricIDs {
		if _, err := addRubric(id); err != nil {
			return nil, err
		}
	}

	for _, id := range memoryIDs {
		m, err := ops.st.GetMemory(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: memory %s", ErrNotFound, id)
			}
			return nil, err
		}
		if projectID != "" && !sameProject(m.ProjectID, projectID) {
			return nil, fmt.Errorf("%w: memory %s belongs to another project", ErrInvalid, id)
		}
		p.Memories = append(p.Memories, ops.exportMemory(ctx, projectID, *m))
	}

	for _, id := range templateIDs {
		t, err := ops.st.GetTemplate(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: template %s", ErrNotFound, id)
			}
			return nil, err
		}
		if projectID != "" && !sameProject(t.ProjectID, projectID) {
			return nil, fmt.Errorf("%w: template %s belongs to another project", ErrInvalid, id)
		}
		p.Templates = append(p.Templates, pack.Template{
			Name:           t.Name,
			Prompt:         t.Prompt,
			AgentKind:      t.AgentKind,
			AgentModel:     t.AgentModel,
			AgentEffort:    t.AgentEffort,
			Worktree:       pack.BoolPtr(t.Worktree),
			PermissionMode: t.PermissionMode,
		})
	}

	if p.Name == "" {
		switch {
		case projectID != "":
			if proj, err := ops.st.GetProject(ctx, projectID); err == nil {
				p.Name = pack.Slug(proj.Name) + "-pack"
			}
		default:
			p.Name = "platform-pack"
		}
	}

	if err := p.NormalizeAndValidate(); err != nil {
		return nil, packError(err)
	}
	return p, nil
}

func (ops packOps) exportMemory(ctx context.Context, projectID string, m model.Memory) pack.Memory {
	return pack.Memory{
		Content:    ops.maskFn(ctx, projectID, m.Content),
		Category:   m.Category,
		Importance: m.Importance,
		Pinned:     m.Pinned,
		Tags:       append([]string(nil), m.Tags...),
		WhenToUse:  ops.maskFn(ctx, projectID, m.WhenToUse),
	}
}

// --- preview ---------------------------------------------------------------

func (ops packOps) previewPack(ctx context.Context, projectID string, p *pack.Pack) (*PackPreview, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: pack is required", ErrInvalid)
	}
	copyPack := *p
	if err := copyPack.NormalizeAndValidate(); err != nil {
		return nil, packError(err)
	}
	p = &copyPack

	existingSkills, err := ops.st.ListSkills(ctx, store.SkillFilter{ProjectID: projectID, IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	existingRubrics, err := ops.st.ListRubrics(ctx, store.RubricFilter{ProjectID: projectID, IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	existingTemplates, err := ops.st.ListTemplates(ctx, projectID)
	if err != nil {
		return nil, err
	}
	existingGlobalMemories, err := ops.st.ListMemories(ctx, store.MemoryFilter{
		ProjectID:       projectID,
		Scope:           model.MemoryScopeGlobal,
		IncludeArchived: true,
	})
	if err != nil {
		return nil, err
	}

	skillByName := map[string]model.Skill{}
	for _, item := range existingSkills {
		skillByName[strings.ToLower(item.Name)] = item
	}
	rubricByName := map[string]model.Rubric{}
	for _, item := range existingRubrics {
		rubricByName[strings.ToLower(item.Name)] = item
	}
	templateByName := map[string]model.Template{}
	for _, item := range existingTemplates {
		templateByName[strings.ToLower(item.Name)] = item
	}
	globalMemByContent := map[string]model.Memory{}
	for _, item := range existingGlobalMemories {
		globalMemByContent[strings.ToLower(strings.TrimSpace(item.Content))] = item
	}
	out := &PackPreview{
		Name:        p.Name,
		Description: p.Description,
		Version:     p.Version,
		Items:       []PackPreviewItem{},
	}
	addItem := func(item PackPreviewItem) {
		out.Counts.Total++
		switch item.Action {
		case PackActionAdd:
			out.Counts.Add++
		case PackActionUnchanged:
			out.Counts.Unchanged++
		case PackActionConflict:
			out.Counts.Conflict++
		case PackActionSkip:
			out.Counts.Skip++
		}
		out.Items = append(out.Items, item)
	}

	for _, prof := range p.Profiles {
		addItem(PackPreviewItem{Kind: "profile", Name: prof.Name, Action: PackActionSkip, Summary: prof.Role})
		out.Warnings = append(out.Warnings, packAgentSkipped(prof))
	}

	for _, s := range p.Skills {
		item := PackPreviewItem{
			Kind:    "skill",
			Name:    s.Name,
			Action:  PackActionAdd,
			Summary: s.Description,
			Files:   len(s.Files),
		}
		if len(s.Files) > 0 {
			item.Notes = append(item.Notes, fmt.Sprintf("%d file(s)", len(s.Files)))
		}
		if existing, ok := skillByName[strings.ToLower(s.Name)]; ok {
			item.ExistingID = existing.ID
			changes := diffSkill(existing, s)
			if len(changes) == 0 {
				item.Action = PackActionUnchanged
			} else {
				item.Action = PackActionConflict
				item.Changes = changes
			}
		}
		addItem(item)
	}

	for _, r := range p.Rubrics {
		item := PackPreviewItem{
			Kind:    "rubric",
			Name:    r.Name,
			Action:  PackActionAdd,
			Summary: fmt.Sprintf("%d criteria", len(r.Criteria)),
		}
		if existing, ok := rubricByName[strings.ToLower(r.Name)]; ok {
			item.ExistingID = existing.ID
			changes := diffRubric(existing, r)
			if len(changes) == 0 {
				item.Action = PackActionUnchanged
			} else {
				item.Action = PackActionConflict
				item.Changes = changes
			}
		}
		addItem(item)
	}

	for _, t := range p.Templates {
		item := PackPreviewItem{
			Kind:    "template",
			Name:    t.Name,
			Action:  PackActionAdd,
			Summary: clipPreview(t.Prompt, 120),
		}
		if t.AgentKind != "" && !ops.cfg.AllowedAgent(t.AgentKind) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("template %q uses %q which is not enabled on this install", t.Name, t.AgentKind))
		}
		if t.PermissionMode != "" {
			if !model.ValidPermissionMode(t.PermissionMode) {
				out.Warnings = append(out.Warnings, fmt.Sprintf("template %q uses unknown permission mode %q", t.Name, t.PermissionMode))
			} else {
				item.Notes = append(item.Notes, "permission: "+t.PermissionMode)
			}
		}
		if existing, ok := templateByName[strings.ToLower(t.Name)]; ok {
			item.ExistingID = existing.ID
			changes := diffTemplate(existing, t)
			if len(changes) == 0 {
				item.Action = PackActionUnchanged
			} else {
				item.Action = PackActionConflict
				item.Changes = changes
			}
		}
		addItem(item)
	}

	for _, m := range p.Memories {
		item := PackPreviewItem{
			Kind:    "memory",
			Name:    clipPreview(m.Content, 80),
			Action:  PackActionAdd,
			Summary: m.Category,
		}
		if existing, ok := globalMemByContent[strings.ToLower(strings.TrimSpace(m.Content))]; ok {
			item.ExistingID = existing.ID
			item.Action = PackActionUnchanged
		}
		addItem(item)
	}

	return out, nil
}

// packAgentSkipped says that a pack's named agent was left out.
func packAgentSkipped(prof pack.Profile) string {
	left := "agent %q was left out: named agents were archived, and agents are made in Agent mode"
	if n := len(prof.Memories); n > 0 {
		left += fmt.Sprintf("; its %d memory item(s) were left out with it", n)
	}
	return fmt.Sprintf(left, prof.Name)
}

// --- import ----------------------------------------------------------------

func (ops packOps) importPack(ctx context.Context, projectID string, p *pack.Pack, opts PackImportOptions) (*PackImportResult, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: pack is required", ErrInvalid)
	}
	copyPack := *p
	if err := copyPack.NormalizeAndValidate(); err != nil {
		return nil, packError(err)
	}
	p = &copyPack

	policy := strings.ToLower(strings.TrimSpace(opts.OnConflict))
	if policy == "" {
		policy = PackConflictSkip
	}
	switch policy {
	case PackConflictSkip, PackConflictRename, PackConflictReplace:
	default:
		return nil, fmt.Errorf("%w: on_conflict must be skip, rename or replace", ErrInvalid)
	}

	res := &PackImportResult{
		Name:      p.Name,
		Skills:    []model.Skill{},
		Memories:  []model.Memory{},
		Rubrics:   []model.Rubric{},
		Templates: []model.Template{},
	}

	// 1. Rubrics.
	existingRubrics, err := ops.st.ListRubrics(ctx, store.RubricFilter{ProjectID: projectID, IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	rubricByName := map[string]model.Rubric{}
	for _, r := range existingRubrics {
		key := strings.ToLower(r.Name)
		rubricByName[key] = r
	}
	for _, r := range p.Rubrics {
		key := strings.ToLower(r.Name)
		existing, exists := rubricByName[key]
		if exists {
			if len(diffRubric(existing, r)) == 0 {
				res.Skipped++
				continue
			}
			switch policy {
			case PackConflictSkip:
				res.Skipped++
				continue
			case PackConflictReplace:
				existing.Description = r.Description
				existing.Criteria = append([]string(nil), r.Criteria...)
				existing.UpdatedAt = time.Now().UTC()
				updated, err := ops.st.UpdateRubric(ctx, existing)
				if err != nil {
					return nil, err
				}
				res.Rubrics = append(res.Rubrics, *updated)
				res.Updated++
				continue
			case PackConflictRename:
				name := freeItemName(usedRubricNames(existingRubrics), r.Name)
				created, err := ops.st.CreateRubric(ctx, model.Rubric{
					ProjectID:   projectID,
					Name:        name,
					Description: r.Description,
					Criteria:    append([]string(nil), r.Criteria...),
				})
				if err != nil {
					return nil, err
				}
				existingRubrics = append(existingRubrics, *created)
				res.Rubrics = append(res.Rubrics, *created)
				res.Created++
				continue
			}
		}
		created, err := ops.st.CreateRubric(ctx, model.Rubric{
			ProjectID:   projectID,
			Name:        r.Name,
			Description: r.Description,
			Criteria:    append([]string(nil), r.Criteria...),
		})
		if err != nil {
			return nil, err
		}
		existingRubrics = append(existingRubrics, *created)
		rubricByName[key] = *created
		res.Rubrics = append(res.Rubrics, *created)
		res.Created++
	}

	// 2. Skills (including supporting files).
	existingSkills, err := ops.st.ListSkills(ctx, store.SkillFilter{ProjectID: projectID, IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	skillByName := map[string]model.Skill{}
	for _, s := range existingSkills {
		key := strings.ToLower(s.Name)
		skillByName[key] = s
	}
	for _, s := range p.Skills {
		key := strings.ToLower(s.Name)
		existing, exists := skillByName[key]
		files, err := toModelSkillFiles(s.Files)
		if err != nil {
			return nil, packError(err)
		}
		if exists {
			if len(diffSkill(existing, s)) == 0 {
				if len(files) > 0 {
					changed, err := ops.st.ReplaceSkillFiles(ctx, existing.ID, files)
					if err != nil {
						return nil, err
					}
					if changed {
						res.Updated++
						fresh, err := ops.st.GetSkill(ctx, existing.ID)
						if err == nil {
							res.Skills = append(res.Skills, *fresh)
						}
						continue
					}
				}
				res.Skipped++
				continue
			}
			switch policy {
			case PackConflictSkip:
				res.Skipped++
				continue
			case PackConflictReplace:
				existing.Description = s.Description
				existing.WhenToUse = s.WhenToUse
				existing.Instructions = s.Instructions
				existing.Tags = append([]string(nil), s.Tags...)
				existing.Group = store.NormalizeSkillGroup(s.Group)
				existing.UpdatedAt = time.Now().UTC()
				updated, err := ops.st.UpdateSkill(ctx, existing)
				if err != nil {
					return nil, err
				}
				if _, err := ops.st.ReplaceSkillFiles(ctx, updated.ID, files); err != nil {
					return nil, err
				}
				if fresh, err := ops.st.GetSkill(ctx, updated.ID); err == nil {
					updated = fresh
				}
				res.Skills = append(res.Skills, *updated)
				res.Updated++
				continue
			case PackConflictRename:
				name := freeItemName(usedSkillNames(existingSkills), s.Name)
				created, err := ops.st.CreateSkill(ctx, model.Skill{
					ProjectID:    projectID,
					Name:         name,
					Description:  s.Description,
					WhenToUse:    s.WhenToUse,
					Instructions: s.Instructions,
					Tags:         append([]string(nil), s.Tags...),
					Group:        store.NormalizeSkillGroup(s.Group),
				})
				if err != nil {
					return nil, err
				}
				if len(files) > 0 {
					if _, err := ops.st.ReplaceSkillFiles(ctx, created.ID, files); err != nil {
						return nil, err
					}
					if fresh, err := ops.st.GetSkill(ctx, created.ID); err == nil {
						created = fresh
					}
				}
				existingSkills = append(existingSkills, *created)
				res.Skills = append(res.Skills, *created)
				res.Created++
				continue
			}
		}
		created, err := ops.st.CreateSkill(ctx, model.Skill{
			ProjectID:    projectID,
			Name:         s.Name,
			Description:  s.Description,
			WhenToUse:    s.WhenToUse,
			Instructions: s.Instructions,
			Tags:         append([]string(nil), s.Tags...),
			Group:        store.NormalizeSkillGroup(s.Group),
		})
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			if _, err := ops.st.ReplaceSkillFiles(ctx, created.ID, files); err != nil {
				return nil, err
			}
			if fresh, err := ops.st.GetSkill(ctx, created.ID); err == nil {
				created = fresh
			}
		}
		existingSkills = append(existingSkills, *created)
		skillByName[key] = *created
		res.Skills = append(res.Skills, *created)
		res.Created++
	}

	// 3. The named agents of an older pack are left out, with their memories.
	for _, prof := range p.Profiles {
		res.Skipped++
		res.Warnings = append(res.Warnings, packAgentSkipped(prof))
	}

	// 4. Global memories.
	if len(p.Memories) > 0 {
		existingMems, err := ops.st.ListMemories(ctx, store.MemoryFilter{
			ProjectID:       projectID,
			Scope:           model.MemoryScopeGlobal,
			IncludeArchived: true,
		})
		if err != nil {
			return nil, err
		}
		haveMem := map[string]bool{}
		for _, m := range existingMems {
			haveMem[strings.ToLower(strings.TrimSpace(m.Content))] = true
		}
		for _, m := range p.Memories {
			content := ops.maskFn(ctx, projectID, m.Content)
			if haveMem[strings.ToLower(strings.TrimSpace(content))] {
				res.Skipped++
				continue
			}
			created, err := ops.st.CreateMemory(ctx, model.Memory{
				ProjectID:  projectID,
				Content:    content,
				Category:   m.Category,
				Importance: m.Importance,
				Pinned:     m.Pinned,
				Tags:       append([]string(nil), m.Tags...),
				WhenToUse:  ops.maskFn(ctx, projectID, m.WhenToUse),
				Scope:      model.MemoryScopeGlobal,
				Source:     model.MemorySourceUser,
			})
			if err != nil {
				return nil, err
			}
			haveMem[strings.ToLower(strings.TrimSpace(content))] = true
			res.Memories = append(res.Memories, *created)
			res.Created++
		}
	}

	// 5. Templates.
	existingTemplates, err := ops.st.ListTemplates(ctx, projectID)
	if err != nil {
		return nil, err
	}
	templateByName := map[string]model.Template{}
	for _, t := range existingTemplates {
		templateByName[strings.ToLower(t.Name)] = t
	}
	defaultRepoPath := ""
	if proj, err := ops.st.GetProject(ctx, projectID); err == nil {
		defaultRepoPath = proj.Path
	}
	for _, t := range p.Templates {
		key := strings.ToLower(t.Name)
		worktree := true
		if t.Worktree != nil {
			worktree = *t.Worktree
		}
		agentKind, agentModel, agentEffort, warn, err := ops.resolveAgentDefaults(t.Name, "template", t.AgentKind, t.AgentModel, t.AgentEffort, opts.ClearUnavailableAgent)
		if err != nil {
			return nil, err
		}
		if warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
		if t.PermissionMode != "" && !model.ValidPermissionMode(t.PermissionMode) {
			return nil, fmt.Errorf("%w: template %q has invalid permission_mode %q", ErrInvalid, t.Name, t.PermissionMode)
		}
		mdl, effort, err := validateDefaultAgentModel(&ops.cfg, agentKind, agentModel, agentEffort)
		if err != nil {
			return nil, err
		}
		agentModel, agentEffort = mdl, effort

		existing, exists := templateByName[key]
		if exists {
			if len(diffTemplate(existing, t)) == 0 {
				res.Skipped++
				continue
			}
			switch policy {
			case PackConflictSkip:
				res.Skipped++
				continue
			case PackConflictReplace:
				existing.Prompt = t.Prompt
				existing.AgentKind = agentKind
				existing.AgentModel = agentModel
				existing.AgentEffort = agentEffort
				existing.Worktree = worktree
				existing.PermissionMode = t.PermissionMode
				existing.UpdatedAt = time.Now().UTC()
				updated, err := ops.st.UpdateTemplate(ctx, existing)
				if err != nil {
					return nil, err
				}
				res.Templates = append(res.Templates, *updated)
				res.Updated++
				continue
			case PackConflictRename:
				name := freeItemName(usedTemplateNames(existingTemplates), t.Name)
				created, err := ops.st.CreateTemplate(ctx, model.Template{
					ProjectID:      projectID,
					Name:           name,
					Prompt:         t.Prompt,
					RepoPath:       defaultRepoPath,
					AgentKind:      agentKind,
					AgentModel:     agentModel,
					AgentEffort:    agentEffort,
					Worktree:       worktree,
					PermissionMode: t.PermissionMode,
				})
				if err != nil {
					return nil, err
				}
				existingTemplates = append(existingTemplates, *created)
				res.Templates = append(res.Templates, *created)
				res.Created++
				continue
			}
		}
		created, err := ops.st.CreateTemplate(ctx, model.Template{
			ProjectID:      projectID,
			Name:           t.Name,
			Prompt:         t.Prompt,
			RepoPath:       defaultRepoPath,
			AgentKind:      agentKind,
			AgentModel:     agentModel,
			AgentEffort:    agentEffort,
			Worktree:       worktree,
			PermissionMode: t.PermissionMode,
		})
		if err != nil {
			return nil, err
		}
		existingTemplates = append(existingTemplates, *created)
		templateByName[key] = *created
		res.Templates = append(res.Templates, *created)
		res.Created++
	}

	return res, nil
}

func (ops packOps) resolveAgentDefaults(name, kind, agentKind, agentModel, agentEffort string, clearUnavailable bool) (string, string, string, string, error) {
	if agentKind == "" || ops.cfg.AllowedAgent(agentKind) {
		return agentKind, agentModel, agentEffort, "", nil
	}
	if clearUnavailable {
		return "", "", "", fmt.Sprintf("%s %q cleared unavailable agent_kind %q", kind, name, agentKind), nil
	}
	return "", "", "", "", errAgentNotEnabled(agentKind)
}

func toModelSkillFiles(files []pack.SkillFile) ([]model.SkillFile, error) {
	if len(files) == 0 {
		return nil, nil
	}
	out := make([]model.SkillFile, 0, len(files))
	for _, f := range files {
		data, err := f.Bytes()
		if err != nil {
			return nil, err
		}
		out = append(out, model.SkillFile{
			Path:       f.Path,
			Executable: f.Executable,
			Data:       data,
		})
	}
	return out, nil
}

// --- diffs -----------------------------------------------------------------

func diffSkill(existing model.Skill, incoming pack.Skill) []PackFieldDiff {
	var diffs []PackFieldDiff
	add := func(field, before, after string) {
		if before != after {
			diffs = append(diffs, PackFieldDiff{Field: field, Before: before, After: after})
		}
	}
	add("description", existing.Description, incoming.Description)
	add("when_to_use", existing.WhenToUse, incoming.WhenToUse)
	add("instructions", existing.Instructions, incoming.Instructions)
	add("group", existing.Group, store.NormalizeSkillGroup(incoming.Group))
	add("tags", sortedJoin(existing.Tags), sortedJoin(incoming.Tags))
	return diffs
}

func diffRubric(existing model.Rubric, incoming pack.Rubric) []PackFieldDiff {
	var diffs []PackFieldDiff
	if existing.Description != incoming.Description {
		diffs = append(diffs, PackFieldDiff{Field: "description", Before: existing.Description, After: incoming.Description})
	}
	before := strings.Join(existing.Criteria, "\n")
	after := strings.Join(incoming.Criteria, "\n")
	if before != after {
		diffs = append(diffs, PackFieldDiff{Field: "criteria", Before: before, After: after})
	}
	return diffs
}

func diffTemplate(existing model.Template, incoming pack.Template) []PackFieldDiff {
	var diffs []PackFieldDiff
	add := func(field, before, after string) {
		if before != after {
			diffs = append(diffs, PackFieldDiff{Field: field, Before: before, After: after})
		}
	}
	add("prompt", existing.Prompt, incoming.Prompt)
	add("agent_kind", existing.AgentKind, incoming.AgentKind)
	add("agent_model", existing.AgentModel, incoming.AgentModel)
	add("agent_effort", existing.AgentEffort, incoming.AgentEffort)
	worktree := true
	if incoming.Worktree != nil {
		worktree = *incoming.Worktree
	}
	add("worktree", strconv.FormatBool(existing.Worktree), strconv.FormatBool(worktree))
	add("permission_mode", existing.PermissionMode, incoming.PermissionMode)
	return diffs
}

func sortedJoin(in []string) string {
	if len(in) == 0 {
		return ""
	}
	c := append([]string(nil), in...)
	sort.Slice(c, func(i, j int) bool { return strings.ToLower(c[i]) < strings.ToLower(c[j]) })
	return strings.Join(c, ", ")
}

func clipPreview(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func usedRubricNames(items []model.Rubric) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[strings.ToLower(it.Name)] = true
	}
	return m
}

func usedSkillNames(items []model.Skill) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[strings.ToLower(it.Name)] = true
	}
	return m
}

func usedTemplateNames(items []model.Template) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[strings.ToLower(it.Name)] = true
	}
	return m
}

func freeItemName(used map[string]bool, source string) string {
	if !used[strings.ToLower(source)] {
		return source
	}
	for i := 1; i < 100; i++ {
		candidate := source + " (imported)"
		if i > 1 {
			candidate = fmt.Sprintf("%s (imported %d)", source, i)
		}
		if !used[strings.ToLower(candidate)] {
			return candidate
		}
	}
	return source
}
