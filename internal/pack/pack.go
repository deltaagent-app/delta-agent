// Package pack defines Delta Agent's portable, versioned, secret-free pack
// format for sharing named agents, skills (with supporting files), memories,
// rubrics and task templates as a single YAML/JSON file, a directory, or a
// git repository.
//
// Packs never carry secrets, credentials, personal accounts, local checkout
// paths (repo_path) or project-local IDs (check_ids, agent_account). Cross
// references between items inside a pack use human-readable names.
package pack

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// Version is the current pack schema version.
	Version = 1
	// Kind identifies a Delta Agent pack manifest.
	Kind = "platform-pack"

	// MaxPackBytes bounds a single pack file or serialized payload.
	MaxPackBytes = 16 << 20
	// MaxProfiles bounds profiles per pack.
	MaxProfiles = 50
	// MaxSkills bounds skills per pack.
	MaxSkills = 100
	// MaxMemories bounds memories (global or per profile) per pack.
	MaxMemories = 100
	// MaxRubrics bounds rubrics per pack.
	MaxRubrics = 50
	// MaxTemplates bounds templates per pack.
	MaxTemplates = 50

	// MaxSkillFiles matches skillrepo.DefaultFileLimits.
	MaxSkillFiles = 200
	// MaxSkillFileBytes matches skillrepo.DefaultFileLimits.
	MaxSkillFileBytes = 1 << 20
	// MaxSkillTotalBytes matches skillrepo.DefaultFileLimits.
	MaxSkillTotalBytes = 4 << 20

	// MaxSkillGroupRunes matches orchestrator.maxSkillGroupLen.
	MaxSkillGroupRunes = 64
	// MaxRubricCriteria matches orchestrator.maxRubricCriteria.
	MaxRubricCriteria = 12
	// MaxRubricCriterionRunes matches orchestrator.maxRubricCriterion.
	MaxRubricCriterionRunes = 300
	// MaxRubricNameRunes matches orchestrator.maxRubricName.
	MaxRubricNameRunes = 120
	// MaxRubricDescRunes matches orchestrator.maxRubricDesc.
	MaxRubricDescRunes = 1000
)

// ErrInvalid marks a malformed or unsupported pack or source URL.
var ErrInvalid = errors.New("pack: invalid")

// ErrNotFound marks a missing pack file, directory, repository or ref.
var ErrNotFound = errors.New("pack: not found")

// ErrFetch marks a git clone failure other than a missing repository.
var ErrFetch = errors.New("pack: fetch failed")

// Pack is a versioned, portable bundle of Delta Agent library items.
type Pack struct {
	Version     int        `json:"version" yaml:"version"`
	Kind        string     `json:"kind" yaml:"kind"`
	Name        string     `json:"name,omitempty" yaml:"name,omitempty"`
	Description string     `json:"description,omitempty" yaml:"description,omitempty"`
	Profiles    []Profile  `json:"profiles,omitempty" yaml:"profiles,omitempty"`
	Skills      []Skill    `json:"skills,omitempty" yaml:"skills,omitempty"`
	Memories    []Memory   `json:"memories,omitempty" yaml:"memories,omitempty"`
	Rubrics     []Rubric   `json:"rubrics,omitempty" yaml:"rubrics,omitempty"`
	Templates   []Template `json:"templates,omitempty" yaml:"templates,omitempty"`
}

// Profile is a portable named agent without local repo_path or agent_account.
type Profile struct {
	Name              string   `json:"name" yaml:"name"`
	Role              string   `json:"role,omitempty" yaml:"role,omitempty"`
	Instructions      string   `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	Emoji             string   `json:"emoji,omitempty" yaml:"emoji,omitempty"`
	Accent            string   `json:"accent,omitempty" yaml:"accent,omitempty"`
	AgentKind         string   `json:"agent_kind,omitempty" yaml:"agent_kind,omitempty"`
	AgentModel        string   `json:"agent_model,omitempty" yaml:"agent_model,omitempty"`
	AgentEffort       string   `json:"agent_effort,omitempty" yaml:"agent_effort,omitempty"`
	Worktree          *bool    `json:"worktree,omitempty" yaml:"worktree,omitempty"`
	PlatformCore      bool     `json:"platform_core,omitempty" yaml:"platform_core,omitempty"`
	AutocompactTokens int64    `json:"autocompact_tokens,omitempty" yaml:"autocompact_tokens,omitempty"`
	PermissionMode    string   `json:"permission_mode,omitempty" yaml:"permission_mode,omitempty"`
	Rubric            string   `json:"rubric,omitempty" yaml:"rubric,omitempty"`
	Skills            []string `json:"skills,omitempty" yaml:"skills,omitempty"`
	Memories          []Memory `json:"memories,omitempty" yaml:"memories,omitempty"`
}

// Skill is a portable skill with optional supporting files.
type Skill struct {
	Name         string      `json:"name" yaml:"name"`
	Description  string      `json:"description,omitempty" yaml:"description,omitempty"`
	WhenToUse    string      `json:"when_to_use,omitempty" yaml:"when_to_use,omitempty"`
	Instructions string      `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	Tags         []string    `json:"tags,omitempty" yaml:"tags,omitempty"`
	Group        string      `json:"group,omitempty" yaml:"group,omitempty"`
	Path         string      `json:"path,omitempty" yaml:"path,omitempty"`
	Files        []SkillFile `json:"files,omitempty" yaml:"files,omitempty"`
}

// SkillFile is one supporting file inside a skill. Text files store Content;
// binary files store base64 Content with Encoding set to "base64".
type SkillFile struct {
	Path       string `json:"path" yaml:"path"`
	Executable bool   `json:"executable,omitempty" yaml:"executable,omitempty"`
	Encoding   string `json:"encoding,omitempty" yaml:"encoding,omitempty"` // ""|"utf8"|"base64"
	Content    string `json:"content,omitempty" yaml:"content,omitempty"`
}

// Bytes decodes a supporting file's raw contents.
func (f SkillFile) Bytes() ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(f.Encoding)) {
	case "", "utf8", "utf-8", "text":
		return []byte(f.Content), nil
	case "base64":
		data, err := base64.StdEncoding.DecodeString(f.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: skill file %q has invalid base64 content", ErrInvalid, f.Path)
		}
		return data, nil
	default:
		return nil, fmt.Errorf("%w: skill file %q has unsupported encoding %q", ErrInvalid, f.Path, f.Encoding)
	}
}

// NewSkillFile wraps raw bytes as a SkillFile, using UTF-8 text when valid and
// free of NUL bytes, else base64.
func NewSkillFile(relPath string, executable bool, data []byte) SkillFile {
	f := SkillFile{
		Path:       path.Clean(strings.TrimPrefix(filepathSlash(relPath), "./")),
		Executable: executable,
	}
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
		f.Content = string(data)
	} else {
		f.Encoding = "base64"
		f.Content = base64.StdEncoding.EncodeToString(data)
	}
	return f
}

// Memory is a portable standing fact (global or attached to a profile).
type Memory struct {
	Content    string   `json:"content" yaml:"content"`
	Category   string   `json:"category,omitempty" yaml:"category,omitempty"`
	Importance int      `json:"importance,omitempty" yaml:"importance,omitempty"`
	Pinned     bool     `json:"pinned,omitempty" yaml:"pinned,omitempty"`
	Tags       []string `json:"tags,omitempty" yaml:"tags,omitempty"`
	WhenToUse  string   `json:"when_to_use,omitempty" yaml:"when_to_use,omitempty"`
}

// Rubric is a portable definition of done without project-local check_ids.
type Rubric struct {
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Criteria    []string `json:"criteria" yaml:"criteria"`
}

// Template is a portable task preset without local repo_path or agent_account.
type Template struct {
	Name           string `json:"name" yaml:"name"`
	Prompt         string `json:"prompt" yaml:"prompt"`
	AgentKind      string `json:"agent_kind,omitempty" yaml:"agent_kind,omitempty"`
	AgentModel     string `json:"agent_model,omitempty" yaml:"agent_model,omitempty"`
	AgentEffort    string `json:"agent_effort,omitempty" yaml:"agent_effort,omitempty"`
	Worktree       *bool  `json:"worktree,omitempty" yaml:"worktree,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty" yaml:"permission_mode,omitempty"`
}

// Empty reports whether p contains no items.
func (p Pack) Empty() bool {
	return len(p.Profiles) == 0 && len(p.Skills) == 0 && len(p.Memories) == 0 &&
		len(p.Rubrics) == 0 && len(p.Templates) == 0
}

// ItemCount returns the total number of top-level items (including profile
// memories).
func (p Pack) ItemCount() int {
	n := len(p.Profiles) + len(p.Skills) + len(p.Memories) + len(p.Rubrics) + len(p.Templates)
	for _, prof := range p.Profiles {
		n += len(prof.Memories)
	}
	return n
}

// Parse decodes a YAML or JSON pack payload and validates it.
func Parse(data []byte) (*Pack, error) {
	if len(data) > MaxPackBytes {
		return nil, fmt.Errorf("%w: pack exceeds %d bytes", ErrInvalid, MaxPackBytes)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: pack is empty", ErrInvalid)
	}
	var p Pack
	if trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &p); err != nil {
			return nil, fmt.Errorf("%w: parse json pack: %v", ErrInvalid, err)
		}
	} else {
		if err := yaml.Unmarshal(trimmed, &p); err != nil {
			return nil, fmt.Errorf("%w: parse yaml pack: %v", ErrInvalid, err)
		}
	}
	if err := p.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// EncodeYAML encodes p as human-readable YAML with 2-space indentation.
func (p Pack) EncodeYAML() ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// EncodeJSON encodes p as indented JSON with a trailing newline.
func (p Pack) EncodeJSON() ([]byte, error) {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// NormalizeAndValidate fills safe defaults and validates every field and cap.
func (p *Pack) NormalizeAndValidate() error {
	if p.Version == 0 {
		return fmt.Errorf("%w: pack version is required (expected %d)", ErrInvalid, Version)
	}
	if p.Version != Version {
		return fmt.Errorf("%w: unsupported pack version %d (this build supports version %d)", ErrInvalid, p.Version, Version)
	}
	if p.Kind == "" {
		p.Kind = Kind
	} else if p.Kind != Kind {
		return fmt.Errorf("%w: unexpected pack kind %q (expected %q)", ErrInvalid, p.Kind, Kind)
	}
	p.Name = strings.TrimSpace(p.Name)
	p.Description = strings.TrimSpace(p.Description)
	if p.Empty() {
		return fmt.Errorf("%w: pack contains no profiles, skills, memories, rubrics or templates", ErrInvalid)
	}
	if len(p.Profiles) > MaxProfiles {
		return fmt.Errorf("%w: pack has %d profiles (max %d)", ErrInvalid, len(p.Profiles), MaxProfiles)
	}
	if len(p.Skills) > MaxSkills {
		return fmt.Errorf("%w: pack has %d skills (max %d)", ErrInvalid, len(p.Skills), MaxSkills)
	}
	if len(p.Memories) > MaxMemories {
		return fmt.Errorf("%w: pack has %d memories (max %d)", ErrInvalid, len(p.Memories), MaxMemories)
	}
	if len(p.Rubrics) > MaxRubrics {
		return fmt.Errorf("%w: pack has %d rubrics (max %d)", ErrInvalid, len(p.Rubrics), MaxRubrics)
	}
	if len(p.Templates) > MaxTemplates {
		return fmt.Errorf("%w: pack has %d templates (max %d)", ErrInvalid, len(p.Templates), MaxTemplates)
	}

	seenRubrics := map[string]bool{}
	for i := range p.Rubrics {
		r := &p.Rubrics[i]
		r.Name = strings.TrimSpace(r.Name)
		r.Description = strings.TrimSpace(r.Description)
		if err := validateRubric(r); err != nil {
			return fmt.Errorf("%w: rubric %d: %v", ErrInvalid, i+1, err)
		}
		key := strings.ToLower(r.Name)
		if seenRubrics[key] {
			return fmt.Errorf("%w: duplicate rubric name %q", ErrInvalid, r.Name)
		}
		seenRubrics[key] = true
	}

	seenSkills := map[string]bool{}
	for i := range p.Skills {
		s := &p.Skills[i]
		s.Name = strings.TrimSpace(s.Name)
		s.Description = strings.TrimSpace(s.Description)
		s.WhenToUse = strings.TrimSpace(s.WhenToUse)
		s.Instructions = strings.TrimSpace(s.Instructions)
		s.Group = strings.TrimSpace(s.Group)
		s.Tags = cleanTags(s.Tags)
		if s.Name == "" {
			return fmt.Errorf("%w: skill %d: name is required", ErrInvalid, i+1)
		}
		if utf8.RuneCountInString(s.Group) > MaxSkillGroupRunes {
			return fmt.Errorf("%w: skill %q: group must be at most %d characters", ErrInvalid, s.Name, MaxSkillGroupRunes)
		}
		key := strings.ToLower(s.Name)
		if seenSkills[key] {
			return fmt.Errorf("%w: duplicate skill name %q", ErrInvalid, s.Name)
		}
		seenSkills[key] = true
		if err := validateSkillFiles(s.Name, s.Files); err != nil {
			return err
		}
	}

	for i := range p.Memories {
		if err := normalizeMemory(&p.Memories[i]); err != nil {
			return fmt.Errorf("%w: memory %d: %v", ErrInvalid, i+1, err)
		}
	}

	seenProfiles := map[string]bool{}
	for i := range p.Profiles {
		prof := &p.Profiles[i]
		prof.Name = strings.TrimSpace(prof.Name)
		prof.Role = strings.TrimSpace(prof.Role)
		prof.Instructions = strings.TrimSpace(prof.Instructions)
		prof.Emoji = strings.TrimSpace(prof.Emoji)
		prof.Accent = strings.TrimSpace(prof.Accent)
		prof.AgentKind = strings.TrimSpace(prof.AgentKind)
		prof.AgentModel = strings.TrimSpace(prof.AgentModel)
		prof.AgentEffort = strings.TrimSpace(prof.AgentEffort)
		prof.PermissionMode = strings.TrimSpace(prof.PermissionMode)
		prof.Rubric = strings.TrimSpace(prof.Rubric)
		prof.Skills = cleanTags(prof.Skills)
		if prof.Name == "" {
			return fmt.Errorf("%w: profile %d: name is required", ErrInvalid, i+1)
		}
		key := strings.ToLower(prof.Name)
		if seenProfiles[key] {
			return fmt.Errorf("%w: duplicate profile name %q", ErrInvalid, prof.Name)
		}
		seenProfiles[key] = true
		if len(prof.Memories) > MaxMemories {
			return fmt.Errorf("%w: profile %q: has %d memories (max %d)", ErrInvalid, prof.Name, len(prof.Memories), MaxMemories)
		}
		for j := range prof.Memories {
			if err := normalizeMemory(&prof.Memories[j]); err != nil {
				return fmt.Errorf("%w: profile %q memory %d: %v", ErrInvalid, prof.Name, j+1, err)
			}
		}
	}

	seenTemplates := map[string]bool{}
	for i := range p.Templates {
		t := &p.Templates[i]
		t.Name = strings.TrimSpace(t.Name)
		t.Prompt = strings.TrimSpace(t.Prompt)
		t.AgentKind = strings.TrimSpace(t.AgentKind)
		t.AgentModel = strings.TrimSpace(t.AgentModel)
		t.AgentEffort = strings.TrimSpace(t.AgentEffort)
		t.PermissionMode = strings.TrimSpace(t.PermissionMode)
		if t.Name == "" {
			return fmt.Errorf("%w: template %d: name is required", ErrInvalid, i+1)
		}
		if t.Prompt == "" {
			return fmt.Errorf("%w: template %q: prompt is required", ErrInvalid, t.Name)
		}
		key := strings.ToLower(t.Name)
		if seenTemplates[key] {
			return fmt.Errorf("%w: duplicate template name %q", ErrInvalid, t.Name)
		}
		seenTemplates[key] = true
	}
	return nil
}

func validateRubric(r *Rubric) error {
	if r.Name == "" {
		return errors.New("name is required")
	}
	if utf8.RuneCountInString(r.Name) > MaxRubricNameRunes {
		return fmt.Errorf("name is longer than %d characters", MaxRubricNameRunes)
	}
	if utf8.RuneCountInString(r.Description) > MaxRubricDescRunes {
		return fmt.Errorf("description is longer than %d characters", MaxRubricDescRunes)
	}
	if len(r.Criteria) == 0 {
		return errors.New("at least one criterion is required")
	}
	if len(r.Criteria) > MaxRubricCriteria {
		return fmt.Errorf("at most %d criteria allowed", MaxRubricCriteria)
	}
	seen := map[string]bool{}
	for i, c := range r.Criteria {
		c = strings.TrimSpace(c)
		if c == "" {
			return fmt.Errorf("criterion %d is empty", i+1)
		}
		if utf8.RuneCountInString(c) > MaxRubricCriterionRunes {
			return fmt.Errorf("criterion %d is longer than %d characters", i+1, MaxRubricCriterionRunes)
		}
		key := strings.ToLower(c)
		if seen[key] {
			return fmt.Errorf("criterion %d duplicates an earlier one", i+1)
		}
		seen[key] = true
		r.Criteria[i] = c
	}
	return nil
}

func validateSkillFiles(skillName string, files []SkillFile) error {
	if len(files) > MaxSkillFiles {
		return fmt.Errorf("%w: skill %q has %d files (max %d)", ErrInvalid, skillName, len(files), MaxSkillFiles)
	}
	var total int64
	seen := map[string]bool{}
	for i := range files {
		rel := strings.TrimSpace(filepathSlash(files[i].Path))
		if rel == "" || path.Clean(rel) != rel || !fs.ValidPath(rel) || strings.Contains(rel, "\\") {
			return fmt.Errorf("%w: skill %q file %d has invalid path %q", ErrInvalid, skillName, i+1, files[i].Path)
		}
		for _, seg := range strings.Split(rel, "/") {
			if seg == ".git" {
				return fmt.Errorf("%w: skill %q file %q cannot be inside .git", ErrInvalid, skillName, rel)
			}
		}
		if seen[rel] {
			return fmt.Errorf("%w: skill %q has duplicate file %q", ErrInvalid, skillName, rel)
		}
		seen[rel] = true
		data, err := files[i].Bytes()
		if err != nil {
			return err
		}
		if int64(len(data)) > MaxSkillFileBytes {
			return fmt.Errorf("%w: skill %q file %q exceeds %d bytes", ErrInvalid, skillName, rel, MaxSkillFileBytes)
		}
		total += int64(len(data))
		if total > MaxSkillTotalBytes {
			return fmt.Errorf("%w: skill %q supporting files exceed %d bytes", ErrInvalid, skillName, MaxSkillTotalBytes)
		}
	}
	return nil
}

func normalizeMemory(m *Memory) error {
	m.Content = strings.TrimSpace(m.Content)
	if m.Content == "" {
		return errors.New("content is required")
	}
	m.Category = strings.TrimSpace(m.Category)
	if m.Category == "" {
		m.Category = "project"
	}
	if m.Importance == 0 {
		m.Importance = 3
	}
	if m.Importance < 1 || m.Importance > 5 {
		return errors.New("importance must be between 1 and 5")
	}
	m.WhenToUse = strings.TrimSpace(m.WhenToUse)
	m.Tags = cleanTags(m.Tags)
	return nil
}

func cleanTags(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			continue
		}
		key := strings.ToLower(tag)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, tag)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filepathSlash(p string) string {
	return strings.ReplaceAll(p, "\\", "/")
}

var slugNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// Slug returns a clean lowercase filename stem for a pack or item name.
func Slug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = slugNonAlnum.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "pack"
	}
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	return s
}

// BoolPtr returns a pointer to b.
func BoolPtr(b bool) *bool { return &b }
