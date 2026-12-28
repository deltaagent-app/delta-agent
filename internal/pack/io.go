package pack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ManifestNames are the manifest filenames recognised in a pack directory.
var ManifestNames = []string{"pack.yaml", "pack.yml", "pack.json"}

// ReadPath reads a pack from either a single YAML/JSON file or a directory.
func ReadPath(target string) (*Pack, error) {
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, target)
		}
		return nil, err
	}
	if info.IsDir() {
		return ReadDir(target, "")
	}
	return ReadFile(target)
}

// ReadFile reads and validates a single YAML or JSON pack file.
func ReadFile(filePath string) (*Pack, error) {
	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, filePath)
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxPackBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxPackBytes {
		return nil, fmt.Errorf("%w: pack file exceeds %d bytes", ErrInvalid, MaxPackBytes)
	}
	return Parse(data)
}

// ReadDir reads a pack from subpath inside dir (empty means dir itself) using
// os.Root so symlinks or .. cannot escape dir. subpath may name either a
// directory pack or a single pack file inside dir.
func ReadDir(dir, subpath string) (*Pack, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, dir)
		}
		return nil, err
	}
	defer root.Close()
	fsys := root.FS()

	start := strings.Trim(strings.TrimSpace(filepathSlash(subpath)), "/")
	if start == "" || start == "." {
		start = "."
	} else {
		start = path.Clean(start)
		if !fs.ValidPath(start) {
			return nil, fmt.Errorf("%w: invalid subpath %q", ErrInvalid, subpath)
		}
	}
	info, err := fs.Stat(fsys, start)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %q is not in the repository", ErrNotFound, subpath)
		}
		return nil, err
	}
	if !info.IsDir() {
		data, err := readLimited(fsys, start, MaxPackBytes)
		if err != nil {
			return nil, err
		}
		return Parse(data)
	}

	var p Pack
	hasManifest := false
	for _, name := range ManifestNames {
		candidate := path.Join(start, name)
		data, err := readLimited(fsys, candidate, MaxPackBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			if err := json.Unmarshal(trimmed, &p); err != nil {
				return nil, fmt.Errorf("%w: parse %s: %v", ErrInvalid, candidate, err)
			}
		} else {
			if err := yaml.Unmarshal(trimmed, &p); err != nil {
				return nil, fmt.Errorf("%w: parse %s: %v", ErrInvalid, candidate, err)
			}
		}
		hasManifest = true
		break
	}

	// Track skills already listed inline or by path in pack.yaml.
	skillByName := map[string]int{}
	skillPaths := map[string]bool{}
	for i := range p.Skills {
		s := &p.Skills[i]
		if s.Path != "" {
			rel := path.Join(start, path.Clean(strings.Trim(filepathSlash(s.Path), "/")))
			loaded, err := readSkillDir(root, fsys, rel, path.Base(rel))
			if err != nil {
				return nil, fmt.Errorf("%w: skill %q: %v", ErrInvalid, s.Name, err)
			}
			mergeSkillMeta(s, loaded)
			skillPaths[rel] = true
		}
		if s.Name != "" {
			skillByName[strings.ToLower(strings.TrimSpace(s.Name))] = i
		}
	}

	// Discover skills/*/SKILL.md not already referenced.
	skillsDir := path.Join(start, "skills")
	hasSubdirs := false
	if entries, err := fs.ReadDir(fsys, skillsDir); err == nil {
		hasSubdirs = true
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name() == ".git" {
				continue
			}
			rel := path.Join(skillsDir, entry.Name())
			if skillPaths[rel] {
				continue
			}
			loaded, err := readSkillDir(root, fsys, rel, entry.Name())
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("%w: skill folder %s: %v", ErrInvalid, rel, err)
			}
			if idx, ok := skillByName[strings.ToLower(loaded.Name)]; ok {
				mergeSkillMeta(&p.Skills[idx], loaded)
			} else {
				skillByName[strings.ToLower(loaded.Name)] = len(p.Skills)
				p.Skills = append(p.Skills, loaded)
			}
		}
	}

	// Discover profiles/*.yaml|*.json, rubrics/*.yaml|*.json, templates/*.yaml|*.json.
	if found, err := readItemFiles(fsys, path.Join(start, "profiles"), func(raw []byte) (Profile, error) {
		var item Profile
		return item, unmarshalAny(raw, &item)
	}); err == nil && len(found) > 0 {
		hasSubdirs = true
		existing := map[string]bool{}
		for _, item := range p.Profiles {
			existing[strings.ToLower(strings.TrimSpace(item.Name))] = true
		}
		for _, item := range found {
			if !existing[strings.ToLower(strings.TrimSpace(item.Name))] {
				p.Profiles = append(p.Profiles, item)
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if found, err := readItemFiles(fsys, path.Join(start, "rubrics"), func(raw []byte) (Rubric, error) {
		var item Rubric
		return item, unmarshalAny(raw, &item)
	}); err == nil && len(found) > 0 {
		hasSubdirs = true
		existing := map[string]bool{}
		for _, item := range p.Rubrics {
			existing[strings.ToLower(strings.TrimSpace(item.Name))] = true
		}
		for _, item := range found {
			if !existing[strings.ToLower(strings.TrimSpace(item.Name))] {
				p.Rubrics = append(p.Rubrics, item)
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if found, err := readItemFiles(fsys, path.Join(start, "templates"), func(raw []byte) (Template, error) {
		var item Template
		return item, unmarshalAny(raw, &item)
	}); err == nil && len(found) > 0 {
		hasSubdirs = true
		existing := map[string]bool{}
		for _, item := range p.Templates {
			existing[strings.ToLower(strings.TrimSpace(item.Name))] = true
		}
		for _, item := range found {
			if !existing[strings.ToLower(strings.TrimSpace(item.Name))] {
				p.Templates = append(p.Templates, item)
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if !hasManifest && !hasSubdirs {
		return nil, fmt.Errorf("%w: no pack.yaml (or pack.json) found", ErrNotFound)
	}
	if !hasManifest && p.Version == 0 {
		p.Version = Version
		p.Kind = Kind
	}
	if err := p.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// WriteFile writes p as a single YAML or JSON file (inferred from format or
// extension).
func WriteFile(filePath string, p Pack, format string) error {
	if err := p.NormalizeAndValidate(); err != nil {
		return err
	}
	if format == "" {
		if strings.EqualFold(filepath.Ext(filePath), ".json") {
			format = "json"
		} else {
			format = "yaml"
		}
	}
	var (
		raw []byte
		err error
	)
	switch strings.ToLower(format) {
	case "json":
		raw, err = p.EncodeJSON()
	case "yaml", "yml":
		raw, err = p.EncodeYAML()
	default:
		return fmt.Errorf("%w: unsupported format %q (expected yaml, json or dir)", ErrInvalid, format)
	}
	if err != nil {
		return err
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(filePath, raw, 0o644)
}

// WriteDir writes p as a human-readable directory pack: pack.yaml plus
// skills/<slug>/SKILL.md and any supporting files.
func WriteDir(dir string, p Pack) error {
	if err := p.NormalizeAndValidate(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	manifest := p
	manifest.Skills = nil
	if len(p.Skills) > 0 {
		manifest.Skills = make([]Skill, 0, len(p.Skills))
		usedSlugs := map[string]bool{}
		for _, s := range p.Skills {
			slug := uniqueSlug(Slug(s.Name), usedSlugs)
			relDir := path.Join("skills", slug)
			skillDir := filepath.Join(dir, filepath.FromSlash(relDir))
			if err := os.MkdirAll(skillDir, 0o755); err != nil {
				return err
			}
			skillMD, err := MarshalSkillMD(s)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), skillMD, 0o644); err != nil {
				return err
			}
			for _, f := range s.Files {
				data, err := f.Bytes()
				if err != nil {
					return err
				}
				dest := filepath.Join(skillDir, filepath.FromSlash(f.Path))
				if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
					return err
				}
				perm := os.FileMode(0o644)
				if f.Executable {
					perm = 0o755
				}
				if err := os.WriteFile(dest, data, perm); err != nil {
					return err
				}
			}
			manifest.Skills = append(manifest.Skills, Skill{
				Name:  s.Name,
				Tags:  s.Tags,
				Group: s.Group,
				Path:  relDir,
			})
		}
	}
	raw, err := manifest.EncodeYAML()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pack.yaml"), raw, 0o644)
}

type skillFrontmatter struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description,omitempty"`
	WhenToUse   string   `yaml:"when_to_use,omitempty"`
	Tags        []string `yaml:"tags,omitempty"`
	Group       string   `yaml:"group,omitempty"`
}

// MarshalSkillMD formats a skill as SKILL.md (YAML frontmatter + Markdown body).
func MarshalSkillMD(s Skill) ([]byte, error) {
	fm := skillFrontmatter{
		Name:        s.Name,
		Description: s.Description,
		WhenToUse:   s.WhenToUse,
		Tags:        s.Tags,
		Group:       s.Group,
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(fm); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	buf.WriteString("---\n")
	if strings.TrimSpace(s.Instructions) != "" {
		buf.WriteByte('\n')
		buf.WriteString(strings.TrimSpace(s.Instructions))
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// ParseSkillMD parses a SKILL.md file's YAML frontmatter and Markdown body.
func ParseSkillMD(text, fallbackName string) Skill {
	var s Skill
	body := text
	trimmed := strings.TrimPrefix(text, "\xef\xbb\xbf")
	if strings.HasPrefix(trimmed, "---\n") || strings.HasPrefix(trimmed, "---\r\n") {
		norm := strings.ReplaceAll(trimmed, "\r\n", "\n")
		rest := norm[4:]
		if idx := strings.Index(rest, "\n---\n"); idx >= 0 {
			var fm skillFrontmatter
			if err := yaml.Unmarshal([]byte(rest[:idx]), &fm); err == nil {
				s.Name = strings.TrimSpace(fm.Name)
				s.Description = strings.TrimSpace(fm.Description)
				s.WhenToUse = strings.TrimSpace(fm.WhenToUse)
				s.Tags = cleanTags(fm.Tags)
				s.Group = strings.TrimSpace(fm.Group)
			}
			body = rest[idx+5:]
		} else if strings.HasSuffix(rest, "\n---") {
			var fm skillFrontmatter
			if err := yaml.Unmarshal([]byte(strings.TrimSuffix(rest, "\n---")), &fm); err == nil {
				s.Name = strings.TrimSpace(fm.Name)
				s.Description = strings.TrimSpace(fm.Description)
				s.WhenToUse = strings.TrimSpace(fm.WhenToUse)
				s.Tags = cleanTags(fm.Tags)
				s.Group = strings.TrimSpace(fm.Group)
			}
			body = ""
		}
	}
	if s.Name == "" {
		s.Name = fallbackName
	}
	s.Instructions = strings.TrimSpace(body)
	return s
}

func readSkillDir(root *os.Root, fsys fs.FS, relDir, fallbackName string) (Skill, error) {
	info, err := fs.Stat(fsys, relDir)
	if err != nil {
		return Skill{}, err
	}
	if !info.IsDir() {
		return Skill{}, fmt.Errorf("%s is not a directory", relDir)
	}
	mdPath := path.Join(relDir, "SKILL.md")
	data, err := readLimited(fsys, mdPath, MaxSkillFileBytes)
	if err != nil {
		return Skill{}, err
	}
	s := ParseSkillMD(strings.ToValidUTF8(string(data), ""), fallbackName)
	var total int64
	err = fs.WalkDir(fsys, relDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != relDir && d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.EqualFold(p, mdPath) {
			return nil
		}
		rel := strings.TrimPrefix(p, relDir+"/")
		if !fs.ValidPath(rel) {
			return nil
		}
		if len(s.Files) >= MaxSkillFiles {
			return fmt.Errorf("too many supporting files (max %d)", MaxSkillFiles)
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		if fi.Size() > MaxSkillFileBytes {
			return fmt.Errorf("file %s exceeds %d bytes", rel, MaxSkillFileBytes)
		}
		content, err := io.ReadAll(io.LimitReader(f, MaxSkillFileBytes+1))
		if err != nil || int64(len(content)) > MaxSkillFileBytes {
			return fmt.Errorf("file %s exceeds %d bytes", rel, MaxSkillFileBytes)
		}
		total += int64(len(content))
		if total > MaxSkillTotalBytes {
			return fmt.Errorf("supporting files exceed %d bytes", MaxSkillTotalBytes)
		}
		s.Files = append(s.Files, NewSkillFile(rel, fi.Mode().Perm()&0o111 != 0, content))
		return nil
	})
	if err != nil {
		return Skill{}, err
	}
	sort.Slice(s.Files, func(i, j int) bool { return s.Files[i].Path < s.Files[j].Path })
	return s, nil
}

func mergeSkillMeta(dst *Skill, loaded Skill) {
	if dst.Name == "" {
		dst.Name = loaded.Name
	}
	if dst.Description == "" {
		dst.Description = loaded.Description
	}
	if dst.WhenToUse == "" {
		dst.WhenToUse = loaded.WhenToUse
	}
	if dst.Instructions == "" {
		dst.Instructions = loaded.Instructions
	}
	if len(dst.Tags) == 0 {
		dst.Tags = loaded.Tags
	}
	if dst.Group == "" {
		dst.Group = loaded.Group
	}
	if len(dst.Files) == 0 {
		dst.Files = loaded.Files
	}
	dst.Path = ""
}

func readItemFiles[T any](fsys fs.FS, dir string, decode func([]byte) (T, error)) ([]T, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []T
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(path.Ext(entry.Name()))
		if ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		data, err := readLimited(fsys, path.Join(dir, entry.Name()), MaxPackBytes)
		if err != nil {
			return nil, err
		}
		item, err := decode(data)
		if err != nil {
			return nil, fmt.Errorf("%w: parse %s: %v", ErrInvalid, path.Join(dir, entry.Name()), err)
		}
		out = append(out, item)
	}
	return out, nil
}

func readLimited(fsys fs.FS, p string, limit int64) ([]byte, error) {
	f, err := fsys.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalid, p, limit)
	}
	return data, nil
}

func unmarshalAny(raw []byte, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return json.Unmarshal(trimmed, dst)
	}
	return yaml.Unmarshal(trimmed, dst)
}

func uniqueSlug(base string, used map[string]bool) string {
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
	return base
}
