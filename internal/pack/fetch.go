package pack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/childproc"
)

// CloneTimeout bounds one git clone.
const CloneTimeout = 2 * time.Minute

// Source describes a git repository containing a pack.
type Source struct {
	// URL is the canonical clone URL passed to git.
	URL string `json:"url"`
	// Ref is a branch, tag or full commit SHA; empty means the default branch.
	Ref string `json:"ref,omitempty"`
	// Path is a directory or pack file relative to the repo root; empty means root.
	Path string `json:"path,omitempty"`
}

var (
	refRe    = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,200}$`)
	shaRe    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ownerRe  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	scpGitRe = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._/-]+$`)
)

// ParseURL parses a git repository URL or shorthand into a Source:
//
//   - owner/repo (expands to https://github.com/owner/repo.git)
//   - https://github.com/owner/repo(/tree|blob/<ref>/<path>)
//   - https://gitlab.com/group/repo(/-/tree|blob/<ref>/<path>)
//   - https://host/path/repo.git(#ref) or ?ref=<ref>&path=<subpath>
//   - git@host:path/repo.git(#ref)
//   - ssh://git@host/path/repo.git(#ref)
//   - file:///path/to/repo (only when allowLocal is true)
func ParseURL(raw string, allowLocal bool) (Source, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Source{}, fmt.Errorf("%w: enter a git URL", ErrInvalid)
	}
	if strings.HasPrefix(s, "-") {
		return Source{}, fmt.Errorf("%w: git URL cannot start with '-'", ErrInvalid)
	}

	// Extract optional #ref fragment before parsing.
	var fragRef string
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		fragRef = strings.TrimSpace(s[idx+1:])
		s = s[:idx]
	}

	// Extract optional ?ref=...&path=... query parameters.
	var queryRef, queryPath string
	if idx := strings.IndexByte(s, '?'); idx >= 0 {
		if q, err := url.ParseQuery(s[idx+1:]); err == nil {
			queryRef = strings.TrimSpace(q.Get("ref"))
			queryPath = strings.TrimSpace(q.Get("path"))
		}
		s = s[:idx]
	}

	var src Source
	switch {
	case strings.HasPrefix(strings.ToLower(s), "file://"):
		if !allowLocal {
			return Source{}, fmt.Errorf("%w: local file:// git URLs are not allowed", ErrInvalid)
		}
		src.URL = s
	case scpGitRe.MatchString(s):
		src.URL = s
	case strings.HasPrefix(strings.ToLower(s), "ssh://"):
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			return Source{}, fmt.Errorf("%w: invalid ssh git URL", ErrInvalid)
		}
		src.URL = s
	case strings.HasPrefix(strings.ToLower(s), "https://") || strings.HasPrefix(strings.ToLower(s), "http://"):
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			return Source{}, fmt.Errorf("%w: invalid git URL", ErrInvalid)
		}
		parsed, err := parseHTTPGitURL(u)
		if err != nil {
			return Source{}, err
		}
		src = parsed
	default:
		// Support GitHub shorthand owner/repo or github.com/owner/repo(/tree/...).
		trimmed := strings.TrimPrefix(s, "www.")
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "github.com/") {
			u, err := url.Parse("https://" + trimmed)
			if err != nil {
				return Source{}, fmt.Errorf("%w: invalid GitHub URL", ErrInvalid)
			}
			parsed, err := parseHTTPGitURL(u)
			if err != nil {
				return Source{}, err
			}
			src = parsed
		} else {
			parts := strings.Split(strings.Trim(trimmed, "/"), "/")
			if len(parts) == 2 && !strings.Contains(parts[0], ".") && ownerRe.MatchString(parts[0]) && repoRe.MatchString(strings.TrimSuffix(parts[1], ".git")) && parts[1] != "." && parts[1] != ".." {
				repo := strings.TrimSuffix(parts[1], ".git")
				src.URL = "https://github.com/" + parts[0] + "/" + repo + ".git"
			} else {
				return Source{}, fmt.Errorf("%w: expected https://, ssh://, git@host:repo or owner/repo", ErrInvalid)
			}
		}
	}

	if queryRef != "" {
		src.Ref = queryRef
	} else if fragRef != "" {
		src.Ref = fragRef
	}
	if queryPath != "" {
		src.Path = queryPath
	}

	var err error
	if src.Ref, err = CleanRef(src.Ref); err != nil {
		return Source{}, err
	}
	if src.Path, err = CleanSubpath(src.Path); err != nil {
		return Source{}, err
	}
	return src, nil
}

// IsGitURL reports whether raw looks like a remote git URL or owner/repo
// shorthand rather than a local filesystem path.
func IsGitURL(raw string) bool {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "ssh://") ||
		strings.HasPrefix(lower, "git@") ||
		strings.HasPrefix(lower, "file://") ||
		strings.HasPrefix(lower, "github.com/") {
		return true
	}
	if _, err := os.Stat(s); err == nil {
		return false
	}
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) == 2 && !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, ".") &&
		ownerRe.MatchString(parts[0]) && repoRe.MatchString(strings.TrimSuffix(parts[1], ".git")) {
		return true
	}
	return false
}

func parseHTTPGitURL(u *url.URL) (Source, error) {
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return Source{}, fmt.Errorf("%w: git URL must include owner and repository", ErrInvalid)
	}
	// Look for GitLab "/-/tree/<ref>/<path>" or "/-/blob/<ref>/<path>".
	for i := 0; i < len(parts); i++ {
		if parts[i] == "-" && i+1 < len(parts) && (parts[i+1] == "tree" || parts[i+1] == "blob") {
			if i+2 >= len(parts) {
				return Source{}, fmt.Errorf("%w: URL names no branch or tag", ErrInvalid)
			}
			repoPath := strings.Join(parts[:i], "/")
			if !strings.HasSuffix(repoPath, ".git") {
				repoPath += ".git"
			}
			sub := strings.Join(parts[i+3:], "/")
			return Source{
				URL:  u.Scheme + "://" + u.Host + "/" + repoPath,
				Ref:  parts[i+2],
				Path: sub,
			}, nil
		}
	}
	// Look for GitHub/Gitea/Codeberg "/tree/<ref>/<path>" or "/blob/<ref>/<path>".
	if len(parts) >= 3 && (parts[2] == "tree" || parts[2] == "blob") {
		if len(parts) < 4 {
			return Source{}, fmt.Errorf("%w: URL names no branch or tag", ErrInvalid)
		}
		repo := strings.TrimSuffix(parts[1], ".git")
		sub := strings.Join(parts[4:], "/")
		return Source{
			URL:  u.Scheme + "://" + u.Host + "/" + parts[0] + "/" + repo + ".git",
			Ref:  parts[3],
			Path: sub,
		}, nil
	}
	repoPath := strings.Join(parts, "/")
	return Source{
		URL: u.Scheme + "://" + u.Host + "/" + repoPath,
	}, nil
}

// CleanRef validates a git branch, tag or commit SHA.
func CleanRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if !refRe.MatchString(ref) || strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") ||
		strings.HasSuffix(ref, "/") || strings.Contains(ref, "..") || strings.Contains(ref, "//") ||
		strings.HasSuffix(ref, ".lock") {
		return "", fmt.Errorf("%w: %q is not a valid git ref", ErrInvalid, ref)
	}
	return ref, nil
}

// CleanSubpath validates a relative directory or file path inside a repo.
func CleanSubpath(p string) (string, error) {
	p = strings.Trim(strings.TrimSpace(filepathSlash(p)), "/")
	if p == "" || p == "." {
		return "", nil
	}
	clean := path.Clean(p)
	if clean != p || !fs.ValidPath(clean) || strings.Contains(clean, "\\") {
		return "", fmt.Errorf("%w: %q is not a valid path inside the repository", ErrInvalid, p)
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == ".git" {
			return "", fmt.Errorf("%w: %q is not a valid path inside the repository", ErrInvalid, p)
		}
	}
	return clean, nil
}

// Fetcher clones git repositories with safe defaults.
type Fetcher struct {
	// Git is the git binary; empty means "git" on PATH.
	Git string
	// AllowLocal allows file:// URLs (used in tests and offline CLI imports).
	AllowLocal bool
}

// Clone performs a shallow checkout of src into dir and returns its commit SHA.
func (f Fetcher) Clone(ctx context.Context, src Source, dir string) (string, error) {
	if strings.HasPrefix(strings.ToLower(src.URL), "file://") && !f.AllowLocal {
		return "", fmt.Errorf("%w: local file:// git URLs are not allowed", ErrInvalid)
	}
	if strings.HasPrefix(src.URL, "-") {
		return "", fmt.Errorf("%w: git URL cannot start with '-'", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	safe := []string{
		"-c", "core.symlinks=false",
		"-c", "advice.detachedHead=false",
		"-c", "credential.interactive=false",
	}
	if shaRe.MatchString(src.Ref) {
		if _, err := f.run(ctx, "", append(safe, "init", "--quiet", "--", dir)...); err != nil {
			return "", err
		}
		if _, err := f.run(ctx, dir, append(safe, "fetch", "--quiet", "--depth", "1", "--no-tags", "--", src.URL, src.Ref)...); err != nil {
			return "", err
		}
		if _, err := f.run(ctx, dir, append(safe, "checkout", "--quiet", "FETCH_HEAD")...); err != nil {
			return "", err
		}
	} else {
		args := append(safe, "clone", "--quiet", "--depth", "1", "--single-branch", "--no-tags")
		if src.Ref != "" {
			args = append(args, "--branch", src.Ref)
		}
		args = append(args, "--", src.URL, dir)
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
		return "", classifyGitError(stderr.String(), err)
	}
	return stdout.String(), nil
}

func classifyGitError(stderr string, err error) error {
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
		return fmt.Errorf("%w: repository host could not be reached", ErrFetch)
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
