package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/skillrepo"
	"deltaagent.app/delta-agent/internal/store"
)

// ErrFetchFailed marks a GitHub clone that failed for a reason other than a
// missing repository: the network, git itself or a timeout.
var ErrFetchFailed = errors.New("fetch failed")

// skillPreviewChars bounds the instructions excerpt a scan returns per skill.
const skillPreviewChars = 400

// SkillRepoEntry is one skill a repository scan found.
type SkillRepoEntry struct {
	// Path is the folder holding SKILL.md, relative to the repository root.
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
	WhenToUse   string `json:"when_to_use"`
	// Preview is the start of the instructions; InstructionsChars their length.
	Preview           string `json:"preview"`
	InstructionsChars int    `json:"instructions_chars"`
	// Files counts the supporting files in the skill's folder (scripts,
	// references) and FileBytes their size. They are loaded with the skill
	// within skillrepo.DefaultFileLimits.
	Files     int   `json:"files"`
	FileBytes int64 `json:"file_bytes"`
	// SkillID is the project's skill already loaded from this folder, if any.
	SkillID string `json:"skill_id,omitempty"`
}

// SkillRepoScan is what a GitHub repository offers a project.
type SkillRepoScan struct {
	Repo      skillrepo.Repo `json:"repo"`
	URL       string         `json:"url"`
	CommitSHA string         `json:"commit_sha"`
	// Source is the project's existing source for this repository, ref and
	// folder, when skills were loaded from it before.
	Source    *model.SkillSource `json:"source,omitempty"`
	Skills    []SkillRepoEntry   `json:"skills"`
	Truncated bool               `json:"truncated"`
	Skipped   int                `json:"skipped"`
}

// SkillRepoImportInput names a repository and the skill folders to load.
type SkillRepoImportInput struct {
	URL   string   `json:"url"`
	Paths []string `json:"paths"`
}

// SkillRepoImport is the outcome of an import.
type SkillRepoImport struct {
	Source *model.SkillSource `json:"source"`
	// Skills are the created and refreshed skills, in the order asked.
	Skills  []model.Skill `json:"skills"`
	Created int           `json:"created"`
	Updated int           `json:"updated"`
	// OmittedFiles counts supporting files left out for being over the size
	// caps or unreadable.
	OmittedFiles int `json:"omitted_files"`
}

// SkillSourcePull is the outcome of pulling a source again.
type SkillSourcePull struct {
	Source *model.SkillSource `json:"source"`
	// Updated names the skills whose text changed; Unchanged counts the rest.
	Updated   []string `json:"updated"`
	Unchanged int      `json:"unchanged"`
	// Missing names the skills whose folder is gone from the repository. They
	// stay in the library untouched.
	Missing []string `json:"missing"`
	// Available are skills in the repository that the project has not loaded.
	Available []SkillRepoEntry `json:"available"`
	// OmittedFiles counts supporting files left out for being over the size
	// caps or unreadable.
	OmittedFiles int `json:"omitted_files"`
}

// ListSkillSources returns a project's GitHub skill sources.
func (o *Orchestrator) ListSkillSources(ctx context.Context, projectID string) ([]model.SkillSource, error) {
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	return o.st.ListSkillSources(ctx, strings.TrimSpace(projectID))
}

// ScanSkillRepo clones a GitHub repository and lists the skills in it,
// marking the ones the project already loaded. It writes nothing.
func (o *Orchestrator) ScanSkillRepo(ctx context.Context, projectID, rawURL string) (*SkillRepoScan, error) {
	if err := o.requireSkillProject(ctx, projectID); err != nil {
		return nil, err
	}
	repo, err := skillrepo.Parse(rawURL)
	if err != nil {
		return nil, skillRepoError(err)
	}
	commit, found, _, err := o.fetchSkillRepo(ctx, repo, nil)
	if err != nil {
		return nil, err
	}
	scan := &SkillRepoScan{
		Repo:      repo,
		URL:       store.SkillSourceURL(repo.Owner, repo.Repo, repo.Ref, repo.Path),
		CommitSHA: commit,
		Skills:    make([]SkillRepoEntry, 0, len(found.Skills)),
		Truncated: found.Truncated,
		Skipped:   found.Skipped,
	}
	imported := map[string]string{}
	source, err := o.st.FindSkillSource(ctx, projectID, repo.Owner, repo.Repo, repo.Ref, repo.Path)
	switch {
	case err == nil:
		scan.Source = source
		skills, err := o.st.ListSkills(ctx, store.SkillFilter{
			ProjectID: projectID, SourceID: source.ID, IncludeArchived: true,
		})
		if err != nil {
			return nil, err
		}
		for _, skill := range skills {
			imported[skill.SourcePath] = skill.ID
		}
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	for _, skill := range found.Skills {
		entry := repoEntry(skill)
		entry.SkillID = imported[skill.Path]
		scan.Skills = append(scan.Skills, entry)
	}
	return scan, nil
}

// ImportSkillRepo loads the chosen skill folders of a GitHub repository into
// a project. New skills are grouped under owner/repo; a folder loaded before
// is refreshed in place, keeping its tags, group, archive state and agents.
func (o *Orchestrator) ImportSkillRepo(ctx context.Context, projectID string, in SkillRepoImportInput) (*SkillRepoImport, error) {
	if err := o.requireSkillProject(ctx, projectID); err != nil {
		return nil, err
	}
	repo, err := skillrepo.Parse(in.URL)
	if err != nil {
		return nil, skillRepoError(err)
	}
	var paths []string
	seen := map[string]bool{}
	for _, p := range in.Paths {
		clean, err := skillrepo.CleanPath(p)
		if err != nil {
			return nil, skillRepoError(err)
		}
		if !seen[clean] {
			seen[clean] = true
			paths = append(paths, clean)
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%w: choose at least one skill to import", ErrInvalid)
	}
	commit, found, files, err := o.fetchSkillRepo(ctx, repo, seen)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]skillrepo.Skill, len(found.Skills))
	for _, skill := range found.Skills {
		byPath[skill.Path] = skill
	}
	var missing []string
	for _, p := range paths {
		if _, ok := byPath[p]; !ok {
			missing = append(missing, displayPath(p))
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: no SKILL.md in %s at the latest commit", ErrInvalid, strings.Join(missing, ", "))
	}

	o.skillRepoMu.Lock()
	defer o.skillRepoMu.Unlock()
	source, err := o.st.FindSkillSource(ctx, projectID, repo.Owner, repo.Repo, repo.Ref, repo.Path)
	if errors.Is(err, store.ErrNotFound) {
		source, err = o.st.CreateSkillSource(ctx, model.SkillSource{
			ProjectID: projectID, Owner: repo.Owner, Repo: repo.Repo,
			Ref: repo.Ref, Path: repo.Path, CommitSHA: commit,
		})
	}
	if err != nil {
		return nil, err
	}
	existing, err := o.st.ListSkills(ctx, store.SkillFilter{
		ProjectID: projectID, SourceID: source.ID, IncludeArchived: true,
	})
	if err != nil {
		return nil, err
	}
	have := make(map[string]model.Skill, len(existing))
	for _, skill := range existing {
		have[skill.SourcePath] = skill
	}

	result := &SkillRepoImport{Skills: make([]model.Skill, 0, len(paths))}
	group := skillSourceGroup(repo)
	for _, p := range paths {
		upstream := byPath[p]
		if current, ok := have[p]; ok {
			current.Name = upstream.Name
			current.Description = upstream.Description
			current.WhenToUse = upstream.WhenToUse
			current.Instructions = upstream.Instructions
			changed, err := o.st.UpdateSkillFromSource(ctx, current)
			if err != nil {
				return nil, err
			}
			filesChanged, omitted, err := o.storeSkillFiles(ctx, current.ID, files[p])
			if err != nil {
				return nil, err
			}
			result.OmittedFiles += omitted
			if changed || filesChanged {
				result.Updated++
			}
			fresh, err := o.st.GetSkill(ctx, current.ID)
			if err != nil {
				return nil, err
			}
			result.Skills = append(result.Skills, *fresh)
			continue
		}
		created, err := o.st.CreateSkill(ctx, model.Skill{
			ProjectID:    projectID,
			Name:         upstream.Name,
			Description:  upstream.Description,
			WhenToUse:    upstream.WhenToUse,
			Instructions: upstream.Instructions,
			Group:        group,
			SourceID:     source.ID,
			SourcePath:   p,
		})
		if err != nil {
			return nil, err
		}
		_, omitted, err := o.storeSkillFiles(ctx, created.ID, files[p])
		if err != nil {
			return nil, err
		}
		result.OmittedFiles += omitted
		if created, err = o.st.GetSkill(ctx, created.ID); err != nil {
			return nil, err
		}
		result.Created++
		result.Skills = append(result.Skills, *created)
	}
	if err := o.st.MarkSkillSourcePulled(ctx, source.ID, commit, time.Now().UTC()); err != nil {
		return nil, err
	}
	if result.Source, err = o.st.GetSkillSource(ctx, source.ID); err != nil {
		return nil, err
	}
	o.log.Info("skills imported from github", "project", projectID,
		"repo", repo.FullName(), "commit", commit, "created", result.Created, "updated", result.Updated,
		"omitted_files", result.OmittedFiles)
	return result, nil
}

// PullSkillSource clones a source again and refreshes every skill loaded from
// it with the latest text. Tags, group, archive state and agent attachments
// are kept; a skill whose folder is gone is reported, not deleted.
func (o *Orchestrator) PullSkillSource(ctx context.Context, id string) (*SkillSourcePull, error) {
	source, err := o.st.GetSkillSource(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: skill source %s", ErrNotFound, id)
		}
		return nil, err
	}
	repo := skillrepo.Repo{Owner: source.Owner, Repo: source.Repo, Ref: source.Ref, Path: source.Path}
	before, err := o.st.ListSkills(ctx, store.SkillFilter{
		ProjectID: source.ProjectID, SourceID: source.ID, IncludeArchived: true,
	})
	if err != nil {
		return nil, err
	}
	want := make(map[string]bool, len(before))
	for _, skill := range before {
		want[skill.SourcePath] = true
	}
	commit, found, files, err := o.fetchSkillRepo(ctx, repo, want)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]skillrepo.Skill, len(found.Skills))
	for _, skill := range found.Skills {
		byPath[skill.Path] = skill
	}

	o.skillRepoMu.Lock()
	defer o.skillRepoMu.Unlock()
	skills, err := o.st.ListSkills(ctx, store.SkillFilter{
		ProjectID: source.ProjectID, SourceID: source.ID, IncludeArchived: true,
	})
	if err != nil {
		return nil, err
	}
	result := &SkillSourcePull{
		Updated: []string{}, Missing: []string{}, Available: []SkillRepoEntry{},
	}
	loaded := map[string]bool{}
	for _, skill := range skills {
		loaded[skill.SourcePath] = true
		upstream, ok := byPath[skill.SourcePath]
		if !ok {
			result.Missing = append(result.Missing, skill.Name)
			continue
		}
		skill.Name = upstream.Name
		skill.Description = upstream.Description
		skill.WhenToUse = upstream.WhenToUse
		skill.Instructions = upstream.Instructions
		changed, err := o.st.UpdateSkillFromSource(ctx, skill)
		if err != nil {
			return nil, err
		}
		// A skill imported while this pull was cloning has no file set here;
		// it keeps the files its import stored.
		filesChanged := false
		if set, ok := files[skill.SourcePath]; ok {
			var omitted int
			if filesChanged, omitted, err = o.storeSkillFiles(ctx, skill.ID, set); err != nil {
				return nil, err
			}
			result.OmittedFiles += omitted
		}
		if changed || filesChanged {
			result.Updated = append(result.Updated, skill.Name)
		} else {
			result.Unchanged++
		}
	}
	for _, skill := range found.Skills {
		if !loaded[skill.Path] {
			result.Available = append(result.Available, repoEntry(skill))
		}
	}
	if err := o.st.MarkSkillSourcePulled(ctx, source.ID, commit, time.Now().UTC()); err != nil {
		return nil, err
	}
	if result.Source, err = o.st.GetSkillSource(ctx, source.ID); err != nil {
		return nil, err
	}
	o.log.Info("skill source pulled", "source", source.ID, "repo", repo.FullName(),
		"commit", commit, "updated", len(result.Updated), "missing", len(result.Missing),
		"omitted_files", result.OmittedFiles)
	return result, nil
}

// requireSkillProject checks that a project is selected and exists: a skill
// source belongs to exactly one project.
func (o *Orchestrator) requireSkillProject(ctx context.Context, projectID string) error {
	if strings.TrimSpace(projectID) == "" {
		return fmt.Errorf("%w: select a project before loading skills from GitHub", ErrInvalid)
	}
	_, err := o.projectFor(ctx, projectID)
	return err
}

// fetchSkillRepo clones repo into a temporary folder, scans it and removes
// the clone. For every skill folder in withFiles it also reads the supporting
// files, within skillrepo.DefaultFileLimits, keyed by folder. At most two
// clones run at once.
func (o *Orchestrator) fetchSkillRepo(ctx context.Context, repo skillrepo.Repo, withFiles map[string]bool) (string, *skillrepo.Result, map[string]*skillrepo.FileSet, error) {
	if o.Offline() {
		return "", nil, nil, ErrOffline
	}
	select {
	case o.skillRepoSem <- struct{}{}:
	case <-ctx.Done():
		return "", nil, nil, ctx.Err()
	}
	defer func() { <-o.skillRepoSem }()

	tmp, err := os.MkdirTemp("", "platform-skillrepo-*")
	if err != nil {
		return "", nil, nil, err
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			o.log.Warn("remove skill repository clone", "dir", tmp, "err", err)
		}
	}()
	dir := filepath.Join(tmp, "repo")
	if o.Offline() {
		return "", nil, nil, ErrOffline
	}
	commit, err := o.skillRepos.Clone(ctx, repo, dir)
	if err != nil {
		return "", nil, nil, skillRepoError(err)
	}
	found, err := skillrepo.Scan(dir, repo.Path, repo.Repo)
	if err != nil {
		return "", nil, nil, skillRepoError(err)
	}
	files := make(map[string]*skillrepo.FileSet, len(withFiles))
	for _, skill := range found.Skills {
		if !withFiles[skill.Path] {
			continue
		}
		set, err := skillrepo.ReadFiles(dir, skill, skillrepo.DefaultFileLimits)
		if err != nil {
			return "", nil, nil, skillRepoError(err)
		}
		files[skill.Path] = set
	}
	return commit, found, files, nil
}

// storeSkillFiles makes set the skill's stored supporting files. It reports
// whether they changed and how many files the caps left out; a nil set
// stores none.
func (o *Orchestrator) storeSkillFiles(ctx context.Context, skillID string, set *skillrepo.FileSet) (bool, int, error) {
	var (
		files   []model.SkillFile
		omitted int
	)
	if set != nil {
		omitted = set.Omitted
		files = make([]model.SkillFile, 0, len(set.Files))
		for _, f := range set.Files {
			files = append(files, model.SkillFile{Path: f.Path, Executable: f.Executable, Data: f.Data})
		}
	}
	changed, err := o.st.ReplaceSkillFiles(ctx, skillID, files)
	return changed, omitted, err
}

// skillRepoError maps skillrepo's sentinels onto the orchestrator's, keeping
// the human-readable detail.
func skillRepoError(err error) error {
	detail := func(sentinel error) string {
		return strings.TrimPrefix(err.Error(), sentinel.Error()+": ")
	}
	switch {
	case errors.Is(err, skillrepo.ErrInvalid):
		return fmt.Errorf("%w: %s", ErrInvalid, detail(skillrepo.ErrInvalid))
	case errors.Is(err, skillrepo.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrNotFound, detail(skillrepo.ErrNotFound))
	case errors.Is(err, skillrepo.ErrFetch):
		return fmt.Errorf("%w: %s", ErrFetchFailed, detail(skillrepo.ErrFetch))
	}
	return err
}

// skillSourceGroup is the library heading for a repository's skills:
// owner/repo, cut to the group length limit.
func skillSourceGroup(repo skillrepo.Repo) string {
	group := repo.FullName()
	if utf8.RuneCountInString(group) > maxSkillGroupLen {
		group = string([]rune(group)[:maxSkillGroupLen])
	}
	return store.NormalizeSkillGroup(group)
}

func repoEntry(skill skillrepo.Skill) SkillRepoEntry {
	preview := skill.Instructions
	if utf8.RuneCountInString(preview) > skillPreviewChars {
		preview = strings.TrimSpace(string([]rune(preview)[:skillPreviewChars])) + "…"
	}
	return SkillRepoEntry{
		Path:              skill.Path,
		Name:              skill.Name,
		Description:       skill.Description,
		WhenToUse:         skill.WhenToUse,
		Preview:           preview,
		InstructionsChars: utf8.RuneCountInString(skill.Instructions),
		Files:             skill.Files,
		FileBytes:         skill.FileBytes,
	}
}

func displayPath(p string) string {
	if p == "" {
		return "the repository root"
	}
	return p
}
