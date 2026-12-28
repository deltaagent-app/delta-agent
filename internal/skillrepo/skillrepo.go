// Package skillrepo reads agent skills from a GitHub repository: it parses
// the address a human pastes, makes a shallow clone with the git CLI and
// finds every SKILL.md below the requested folder.
//
// A skill is a folder holding SKILL.md (the Claude Code / Agent Skills
// layout): the frontmatter gives its name, description and optional
// when_to_use, and the Markdown body is the instructions. Other files in the
// folder (scripts, references) are the skill's supporting files: ReadFiles
// loads them, within FileLimits, so a task can find them on disk.
//
// The clone is untrusted. It is checked out with core.symlinks=false, read
// only through an os.Root so nothing outside the clone can be reached, and
// bounded in depth, file size and skill count. The package never writes
// outside the directory it is handed.
package skillrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentskills"
	"deltaagent.app/delta-agent/internal/childproc"
)

const (
	// MaxSkills bounds one scan, so a huge monorepo cannot flood the dialog.
	MaxSkills = 300
	// MaxSkillBytes is the largest SKILL.md read; bigger files are skipped.
	MaxSkillBytes = 512 * 1024
	// maxDepth bounds the walk below the scanned folder.
	maxDepth = 8
	// maxFiles bounds how many paths the walk visits in total.
	maxFiles = 50000
	// CloneTimeout bounds one clone.
	CloneTimeout = 2 * time.Minute
)

// ErrInvalid marks an address that is not a GitHub repository.
var ErrInvalid = errors.New("skillrepo: invalid repository address")

// ErrNotFound marks a repository, ref or folder that does not exist or that
// the local git credentials cannot read.
var ErrNotFound = errors.New("skillrepo: repository not found")

// ErrFetch marks any other clone failure (network, git missing, timeout).
var ErrFetch = errors.New("skillrepo: fetch failed")

// Repo identifies a GitHub repository and optionally a ref and a folder.
type Repo struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	// Ref is a branch, tag or full commit SHA; empty means the default branch.
	Ref string `json:"ref"`
	// Path is a folder relative to the repository root, slash separated and
	// clean; empty means the root.
	Path string `json:"path"`
}

// FullName is owner/repo.
func (r Repo) FullName() string { return r.Owner + "/" + r.Repo }

var (
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	refRe   = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,200}$`)
	shaRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Parse reads the forms a human pastes:
//
//	owner/repo
//	github.com/owner/repo
//	https://github.com/owner/repo(.git)
//	https://github.com/owner/repo/tree/<ref>/<folder>
//	https://github.com/owner/repo/blob/<ref>/<folder>/SKILL.md
//	git@github.com:owner/repo.git
//
// A ref in a /tree/ or /blob/ address is its first segment; the rest is the
// folder. Branch names containing a slash cannot be told apart from a folder
// there, so such a branch must be the whole ref (…/tree/feature/x reads ref
// "feature", folder "x").
func Parse(raw string) (Repo, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Repo{}, fmt.Errorf("%w: enter a GitHub repository URL", ErrInvalid)
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	switch {
	case strings.HasPrefix(s, "git@github.com:"):
		s = strings.TrimPrefix(s, "git@github.com:")
	case strings.HasPrefix(s, "ssh://git@github.com/"):
		s = strings.TrimPrefix(s, "ssh://git@github.com/")
	default:
		lower := strings.ToLower(s)
		for _, prefix := range []string{"https://", "http://"} {
			if strings.HasPrefix(lower, prefix) {
				s = s[len(prefix):]
				lower = lower[len(prefix):]
				break
			}
		}
		if strings.HasPrefix(lower, "www.") {
			s = s[len("www."):]
			lower = lower[len("www."):]
		}
		if strings.HasPrefix(lower, "github.com/") {
			s = s[len("github.com/"):]
		} else if strings.Contains(strings.SplitN(s, "/", 2)[0], ".") {
			return Repo{}, fmt.Errorf("%w: only github.com repositories are supported", ErrInvalid)
		}
	}
	s = strings.Trim(s, "/")
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return Repo{}, fmt.Errorf("%w: expected github.com/<owner>/<repo>", ErrInvalid)
	}
	r := Repo{Owner: parts[0], Repo: strings.TrimSuffix(parts[1], ".git")}
	if !ownerRe.MatchString(r.Owner) {
		return Repo{}, fmt.Errorf("%w: %q is not a GitHub owner", ErrInvalid, r.Owner)
	}
	if !repoRe.MatchString(r.Repo) || r.Repo == "." || r.Repo == ".." {
		return Repo{}, fmt.Errorf("%w: %q is not a GitHub repository name", ErrInvalid, r.Repo)
	}
	rest := parts[2:]
	if len(rest) == 0 {
		return r, nil
	}
	kind := rest[0]
	if kind != "tree" && kind != "blob" {
		return Repo{}, fmt.Errorf("%w: expected a repository, /tree/ or /blob/ address", ErrInvalid)
	}
	if len(rest) < 2 {
		return Repo{}, fmt.Errorf("%w: the address names no branch or tag", ErrInvalid)
	}
	ref, err := CleanRef(rest[1])
	if err != nil {
		return Repo{}, err
	}
	r.Ref = ref
	folder := strings.Join(rest[2:], "/")
	if kind == "blob" {
		// A file address: scan the folder that holds it.
		folder = path.Dir(folder)
	}
	if r.Path, err = CleanPath(folder); err != nil {
		return Repo{}, err
	}
	return r, nil
}

// CleanRef validates a branch, tag or commit name. Empty stays empty.
func CleanRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if !refRe.MatchString(ref) || strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") ||
		strings.HasSuffix(ref, "/") || strings.Contains(ref, "..") || strings.Contains(ref, "//") ||
		strings.HasSuffix(ref, ".lock") {
		return "", fmt.Errorf("%w: %q is not a branch, tag or commit", ErrInvalid, ref)
	}
	return ref, nil
}

// CleanPath validates a folder inside the repository and returns it slash
// separated, without leading or trailing slashes; "" and "." are the root.
func CleanPath(p string) (string, error) {
	p = strings.Trim(strings.TrimSpace(p), "/")
	if p == "" || p == "." {
		return "", nil
	}
	clean := path.Clean(p)
	if clean != p || !fs.ValidPath(clean) || strings.Contains(clean, "\\") {
		return "", fmt.Errorf("%w: %q is not a folder in the repository", ErrInvalid, p)
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == ".git" {
			return "", fmt.Errorf("%w: %q is not a folder in the repository", ErrInvalid, p)
		}
	}
	return clean, nil
}

// Fetcher clones repositories with the git CLI.
type Fetcher struct {
	// Git is the git binary; empty means "git" on PATH.
	Git string
	// BaseURL is prefixed to owner/repo.git; empty means https://github.com/.
	// Tests point it at a local folder of bare repositories.
	BaseURL string
}

// CloneURL is the address git fetches for r.
func (f Fetcher) CloneURL(r Repo) string {
	base := f.BaseURL
	if base == "" {
		base = "https://github.com/"
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + r.Owner + "/" + r.Repo + ".git"
}

// Clone makes a shallow checkout of r's ref into dir, which must be empty or
// absent, and returns the commit it checked out.
func (f Fetcher) Clone(ctx context.Context, r Repo, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	url := f.CloneURL(r)
	safe := []string{
		"-c", "core.symlinks=false",
		"-c", "advice.detachedHead=false",
		"-c", "credential.interactive=false",
	}
	if shaRe.MatchString(r.Ref) {
		// A commit cannot be named by --branch: fetch it by id.
		if _, err := f.run(ctx, "", append(safe, "init", "--quiet", "--", dir)...); err != nil {
			return "", err
		}
		if _, err := f.run(ctx, dir, append(safe, "fetch", "--quiet", "--depth", "1", "--no-tags", "--", url, r.Ref)...); err != nil {
			return "", err
		}
		if _, err := f.run(ctx, dir, append(safe, "checkout", "--quiet", "FETCH_HEAD")...); err != nil {
			return "", err
		}
	} else {
		args := append(safe, "clone", "--quiet", "--depth", "1", "--single-branch", "--no-tags")
		if r.Ref != "" {
			args = append(args, "--branch", r.Ref)
		}
		args = append(args, "--", url, dir)
		if _, err := f.run(ctx, "", args...); err != nil {
			return "", err
		}
	}
	out, err := f.run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (f Fetcher) run(ctx context.Context, dir string, args ...string) (string, error) {
	bin := f.Git
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"GIT_LFS_SKIP_SMUDGE=1",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%w: git timed out", ErrFetch)
		}
		return "", classify(stderr.String(), err)
	}
	return stdout.String(), nil
}

// classify turns git's stderr into a sentinel with a short, credential-free
// message.
func classify(stderr string, err error) error {
	msg := strings.ToLower(stderr)
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return fmt.Errorf("%w: git is not installed", ErrFetch)
	case strings.Contains(msg, "repository not found"),
		strings.Contains(msg, "could not read username"),
		strings.Contains(msg, "authentication failed"),
		strings.Contains(msg, "does not appear to be a git repository"),
		strings.Contains(msg, "terminal prompts disabled"):
		return fmt.Errorf("%w: the repository does not exist or is private", ErrNotFound)
	case strings.Contains(msg, "remote branch") && strings.Contains(msg, "not found"),
		strings.Contains(msg, "couldn't find remote ref"),
		strings.Contains(msg, "not our ref"):
		return fmt.Errorf("%w: that branch, tag or commit does not exist", ErrNotFound)
	case strings.Contains(msg, "could not resolve host"),
		strings.Contains(msg, "unable to access"):
		return fmt.Errorf("%w: GitHub could not be reached", ErrFetch)
	}
	line := strings.TrimSpace(stderr)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimPrefix(line, "fatal: ")
	if line == "" {
		line = err.Error()
	}
	if len(line) > 200 {
		line = line[:200]
	}
	return fmt.Errorf("%w: %s", ErrFetch, line)
}

// Skill is one SKILL.md found by a scan.
type Skill struct {
	// Path is the folder that holds SKILL.md, relative to the repository
	// root; "" for a SKILL.md at the root.
	Path         string `json:"path"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	WhenToUse    string `json:"when_to_use"`
	Instructions string `json:"instructions"`
	// Files counts the other files in the skill's folder: its supporting
	// files, not counting those of a skill nested below it.
	Files int `json:"files"`
	// FileBytes is their total size.
	FileBytes int64 `json:"file_bytes"`
	// FilePaths lists them, relative to the repository root, in path order.
	FilePaths []string `json:"-"`
}

// Result is a scan's outcome.
type Result struct {
	Skills []Skill `json:"skills"`
	// Truncated is true when the scan stopped at MaxSkills or maxFiles.
	Truncated bool `json:"truncated"`
	// Skipped counts SKILL.md files over MaxSkillBytes or unreadable.
	Skipped int `json:"skipped"`
}

// Scan finds every SKILL.md at or below folder (a CleanPath value) in the
// checkout at dir. fallback names a skill whose folder is the root.
func Scan(dir, folder, fallback string) (*Result, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fsys := root.FS()
	start := folder
	if start == "" {
		start = "."
	}
	info, err := fs.Stat(fsys, start)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: folder %q is not in the repository", ErrNotFound, folder)
	}
	startDepth := depth(start)
	res := &Result{Skills: []Skill{}}
	var files []walkedFile
	visited := 0
	err = fs.WalkDir(fsys, start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == start {
				return err
			}
			return nil
		}
		visited++
		if visited > maxFiles {
			res.Truncated = true
			return fs.SkipAll
		}
		if d.IsDir() {
			name := d.Name()
			if p != start && (name == ".git" || name == "node_modules") {
				return fs.SkipDir
			}
			if depth(p)-startDepth > maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if !strings.EqualFold(d.Name(), "SKILL.md") {
			var size int64
			if info, err := d.Info(); err == nil {
				size = info.Size()
			}
			files = append(files, walkedFile{path: p, size: size})
			return nil
		}
		if len(res.Skills) >= MaxSkills {
			res.Truncated = true
			return fs.SkipAll
		}
		skill, ok := readSkill(fsys, p, fallback)
		if !ok {
			res.Skipped++
			return nil
		}
		res.Skills = append(res.Skills, skill)
		return nil
	})
	if err != nil {
		return nil, err
	}
	countFiles(res.Skills, files)
	sort.Slice(res.Skills, func(i, j int) bool { return res.Skills[i].Path < res.Skills[j].Path })
	return res, nil
}

func readSkill(fsys fs.FS, p, fallback string) (Skill, bool) {
	f, err := fsys.Open(p)
	if err != nil {
		return Skill{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxSkillBytes+1))
	if err != nil || len(data) > MaxSkillBytes {
		return Skill{}, false
	}
	text := strings.ToValidUTF8(string(data), "�")
	meta := agentskills.ParseFrontmatter(text)
	folder := path.Dir(p)
	if folder == "." {
		folder = ""
	}
	name := strings.TrimSpace(meta["name"])
	if name == "" {
		name = path.Base(folder)
		if folder == "" {
			name = fallback
		}
	}
	when := meta["when_to_use"]
	if when == "" {
		when = meta["when-to-use"]
	}
	return Skill{
		Path:         folder,
		Name:         clip(name, 120),
		Description:  strings.TrimSpace(meta["description"]),
		WhenToUse:    strings.TrimSpace(when),
		Instructions: strings.TrimSpace(agentskills.Body(text)),
	}, true
}

type walkedFile struct {
	path string
	size int64
}

// countFiles credits each file to the deepest skill folder that holds it.
func countFiles(skills []Skill, files []walkedFile) {
	if len(skills) == 0 {
		return
	}
	index := make(map[string]int, len(skills))
	for i, s := range skills {
		index[s.Path] = i
	}
	for _, file := range files {
		dir := path.Dir(file.path)
		for {
			if dir == "." {
				dir = ""
			}
			if i, ok := index[dir]; ok {
				skills[i].Files++
				skills[i].FileBytes += file.size
				skills[i].FilePaths = append(skills[i].FilePaths, file.path)
				break
			}
			if dir == "" {
				break
			}
			dir = path.Dir(dir)
		}
	}
}

func depth(p string) int {
	if p == "." || p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// FileLimits bound the supporting files loaded for one skill.
type FileLimits struct {
	// MaxFiles is the most files kept.
	MaxFiles int
	// MaxFileBytes is the largest single file kept.
	MaxFileBytes int64
	// MaxTotalBytes bounds the files kept together.
	MaxTotalBytes int64
}

// DefaultFileLimits are the caps Delta Agent applies to one skill's files.
var DefaultFileLimits = FileLimits{MaxFiles: 200, MaxFileBytes: 1 << 20, MaxTotalBytes: 4 << 20}

// File is one supporting file of a skill.
type File struct {
	// Path is relative to the skill's folder, slash separated.
	Path string
	// Executable is true when the checkout marks the file executable.
	Executable bool
	Data       []byte
}

// FileSet is the supporting files of one skill that fit the limits.
type FileSet struct {
	Files []File
	// Omitted counts the files left out: over a limit or unreadable.
	Omitted int
}

// ReadFiles loads skill's supporting files from the checkout at dir, in path
// order, keeping each file that fits the limits. It reads through an os.Root,
// so nothing outside the clone is reachable.
func ReadFiles(dir string, skill Skill, limits FileLimits) (*FileSet, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	set := &FileSet{Files: []File{}}
	var total int64
	for _, p := range skill.FilePaths {
		rel := p
		if skill.Path != "" {
			rel = strings.TrimPrefix(p, skill.Path+"/")
		}
		if rel == p && skill.Path != "" || !fs.ValidPath(rel) {
			set.Omitted++
			continue
		}
		if len(set.Files) >= limits.MaxFiles {
			set.Omitted++
			continue
		}
		file, ok := readFile(root, p, limits.MaxFileBytes)
		if !ok || total+int64(len(file.Data)) > limits.MaxTotalBytes {
			set.Omitted++
			continue
		}
		file.Path = rel
		total += int64(len(file.Data))
		set.Files = append(set.Files, file)
	}
	return set, nil
}

func readFile(root *os.Root, p string, limit int64) (File, bool) {
	f, err := root.Open(p)
	if err != nil {
		return File{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return File{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return File{}, false
	}
	return File{Executable: info.Mode().Perm()&0o111 != 0, Data: data}, true
}
