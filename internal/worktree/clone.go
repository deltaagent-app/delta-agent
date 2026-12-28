package worktree

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/childproc"
)

// Cloning a repository for a new project (New project › Clone a repository,
// and first-run setup).

// ErrCloneURL is a repository URL or branch name Clone does not take.
// ErrClone is a clone git could not finish; its message is short and never
// carries git's output whole.
var (
	ErrCloneURL = errors.New("worktree: unsupported repository URL")
	ErrClone    = errors.New("worktree: clone failed")
)

// cloneEnv keeps git and ssh from prompting: the server has no terminal to
// answer on, so a repository that needs a sign-in fails at once instead of
// hanging (or raising an askpass window on the desktop). LC_ALL=C keeps
// git's messages in English, which cloneError and the progress reader read.
var cloneEnv = []string{"GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "SSH_ASKPASS_REQUIRE=never", "LC_ALL=C"}

// scpRE is git's scp-like form, [user@]host:path. The path may not start with
// a second colon: "ext::…" and other transport-helper forms are refused.
// The host has two characters at least, so a drive letter (C:/repo) is not
// read as one.
var scpRE = regexp.MustCompile(`^(?:[A-Za-z0-9._~-]+@)?[A-Za-z0-9][A-Za-z0-9.-]+:[A-Za-z0-9._~/-][^\s]*$`)

// CloneURL checks a repository URL and returns it trimmed. It takes
// https://, http://, ssh:// and git:// URLs and git's user@host:path form.
// Local paths, file:// and transport helpers (ext::, fd::) are refused: a
// project on this machine is picked as a folder, and a helper runs commands.
// An http(s) URL with a user name or password is refused too, so a token is
// never written to the clone's .git/config; git's credential helper supplies
// one instead.
func CloneURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	switch {
	case u == "":
		return "", fmt.Errorf("%w: enter the repository's URL", ErrCloneURL)
	case strings.HasPrefix(u, "-"):
		return "", fmt.Errorf("%w: a URL cannot start with -", ErrCloneURL)
	case strings.ContainsFunc(u, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return "", fmt.Errorf("%w: a URL has no spaces or control characters", ErrCloneURL)
	case strings.Contains(u, "::"):
		return "", fmt.Errorf("%w: transport helpers (such as ext::) are not allowed", ErrCloneURL)
	}
	if strings.Contains(u, "://") {
		parsed, err := url.Parse(u)
		if err != nil || parsed.Host == "" {
			return "", fmt.Errorf("%w: %q is not a URL git can clone", ErrCloneURL, u)
		}
		switch strings.ToLower(parsed.Scheme) {
		case "https", "http":
			if parsed.User != nil {
				return "", fmt.Errorf("%w: leave the user name and token out of the URL; git asks its credential helper for them", ErrCloneURL)
			}
		case "ssh", "git":
			if _, hasPassword := parsed.User.Password(); hasPassword {
				return "", fmt.Errorf("%w: leave the password out of the URL", ErrCloneURL)
			}
		default:
			return "", fmt.Errorf("%w: use an https:// or ssh:// URL, or user@host:owner/repo", ErrCloneURL)
		}
		return u, nil
	}
	if scpRE.MatchString(u) {
		return u, nil
	}
	return "", fmt.Errorf("%w: use an https:// or ssh:// URL, or user@host:owner/repo; to use a folder on this machine, choose it instead", ErrCloneURL)
}

// folderRE is what a clone's folder name keeps.
var folderRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// RepoName is the folder a clone of rawURL goes to by default: the last path
// segment without ".git", as git itself names it.
func RepoName(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if parsed, err := url.Parse(u); err == nil && parsed.Host != "" {
		u = parsed.Path
	} else if i := strings.Index(u, ":"); i >= 0 {
		u = u[i+1:]
	}
	name := FolderName(strings.TrimSuffix(path.Base(strings.TrimRight(u, "/")), ".git"))
	if name == "" {
		return "repository"
	}
	return name
}

// FolderName turns a name into one ValidFolderName takes, "" when nothing of
// it is left.
func FolderName(name string) string {
	name = strings.Trim(folderRE.ReplaceAllString(name, "-"), "-.")
	return strings.TrimRight(name[:min(len(name), 128)], "-.")
}

// ValidFolderName reports whether name is a single folder name a clone can
// use: letters, digits, dot, dash and underscore, not starting with a dot.
func ValidFolderName(name string) bool {
	return name != "" && len(name) <= 128 && !strings.HasPrefix(name, ".") && !folderRE.MatchString(name)
}

// CloneBranch checks the branch a clone checks out and returns it trimmed;
// empty is the repository's default branch. It keeps to the names git
// accepts for a branch, and a name never starts with "-", so it cannot be
// read as an option.
func CloneBranch(raw string) (string, error) {
	b := strings.TrimSpace(raw)
	switch {
	case b == "":
		return "", nil
	case len(b) > 200,
		strings.HasPrefix(b, "-"), strings.HasPrefix(b, "/"), strings.HasSuffix(b, "/"),
		strings.HasSuffix(b, "."), strings.HasSuffix(b, ".lock"),
		strings.Contains(b, ".."), strings.Contains(b, "//"), strings.Contains(b, "@{"),
		strings.Contains(b, "/."), strings.HasPrefix(b, "."),
		!branchRE.MatchString(b):
		return "", fmt.Errorf("%w: %q is not a branch name git accepts", ErrCloneURL, b)
	}
	return b, nil
}

// branchRE is what a branch name may hold: no spaces, control characters or
// the characters git refuses in a ref (~ ^ : ? * [ \).
var branchRE = regexp.MustCompile(`^[A-Za-z0-9._/+#=,%-]+$`)

// HTTPSHost is the host (with its port, when it has one) of an https:// URL,
// lowercased, or "" for any other URL. A credential is bound to it.
func HTTPSHost(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

// CloneCredential is a token a clone signs in with over https. It reaches
// git through a credential helper that reads it from the environment, so it
// never appears in argv or in the clone's .git/config, and the helper answers
// only for Host: a redirect to another host gets nothing.
type CloneCredential struct {
	// Host is host[:port] of the https URL the token is for, as HTTPSHost
	// gives it.
	Host string
	// Username goes with the token: x-access-token for GitHub, oauth2 for
	// GitLab.
	Username string
	Token    string
}

// credentialHelper answers git's "get" with the token in the environment,
// for the bound host over https only. It ignores "store" and "erase", so git
// keeps nothing.
const credentialHelper = `!f() { test "$1" = get || exit 0; h=; p=; ` +
	`while IFS= read -r l; do case "$l" in host=*) h="${l#host=}";; protocol=*) p="${l#protocol=}";; esac; done; ` +
	`if test "$p" = https && test -n "$h" && test "$h" = "$DELTA_AGENT_CLONE_HOST"; then ` +
	`printf 'username=%s\npassword=%s\n' "$DELTA_AGENT_CLONE_USER" "$DELTA_AGENT_CLONE_TOKEN"; fi; }; f`

// credentialArgs and credentialEnv are what a git command needs to sign in
// with cred: the user's own helpers are reset first, so the token is never
// handed to a keychain that would keep it.
func credentialArgs() []string {
	return []string{"-c", "credential.helper=", "-c", "credential.helper=" + credentialHelper}
}

func credentialEnv(cred CloneCredential) []string {
	return []string{
		"DELTA_AGENT_CLONE_HOST=" + strings.ToLower(cred.Host),
		"DELTA_AGENT_CLONE_USER=" + cred.Username,
		"DELTA_AGENT_CLONE_TOKEN=" + cred.Token,
	}
}

// Clone progress phases, in the order git goes through them.
const (
	// CloneConnecting is before git reports anything: the connection and
	// the sign-in.
	CloneConnecting = "connecting"
	// ClonePreparing is the remote counting and compressing objects.
	ClonePreparing = "preparing"
	CloneReceiving = "receiving"
	CloneResolving = "resolving"
	// CloneCheckout is writing the files of the branch.
	CloneCheckout = "checkout"
)

// CloneProgress is one progress report of a clone.
type CloneProgress struct {
	Phase string
	// Percent is the phase's, 0 to 100, or -1 when git gives none.
	Percent int
	// Transfer is git's own "1.20 MiB | 2.30 MiB/s" while receiving.
	Transfer string
}

// progressRE is a git progress line with a percentage, progressBareRE one
// with a count only ("remote: Enumerating objects: 1234, done.").
var (
	progressRE     = regexp.MustCompile(`^(?:remote: )?([A-Z][a-z]+(?: [a-z]+)*):\s+(\d{1,3})% \(\d+/\d+\)(?:,\s*(.*?))?(?:,\s*done\.)?\s*$`)
	progressBareRE = regexp.MustCompile(`^(?:remote: )?([A-Z][a-z]+(?: [a-z]+)*):\s+\d+(?:,\s*done\.)?\s*$`)
)

// clonePhases maps git's progress titles to phases.
var clonePhases = map[string]string{
	"Enumerating objects": ClonePreparing,
	"Counting objects":    ClonePreparing,
	"Compressing objects": ClonePreparing,
	"Receiving objects":   CloneReceiving,
	"Resolving deltas":    CloneResolving,
	"Updating files":      CloneCheckout,
	"Checking out files":  CloneCheckout,
	"Filtering content":   CloneCheckout,
}

// ParseCloneProgress reads one line of git clone --progress output (git
// separates updates with \r). ok is false for a line that is no progress.
func ParseCloneProgress(line string) (CloneProgress, bool) {
	line = strings.TrimSpace(line)
	if m := progressRE.FindStringSubmatch(line); m != nil {
		phase, known := clonePhases[m[1]]
		if !known {
			return CloneProgress{}, false
		}
		pct := 0
		for _, c := range m[2] {
			pct = pct*10 + int(c-'0')
		}
		transfer := ""
		// A pack small enough to arrive at once ends "100% (7/7), done."
		// with no size or rate.
		if t := strings.TrimSpace(m[3]); phase == CloneReceiving && t != "done." {
			transfer = t
		}
		return CloneProgress{Phase: phase, Percent: min(pct, 100), Transfer: transfer}, true
	}
	if m := progressBareRE.FindStringSubmatch(line); m != nil {
		if phase, known := clonePhases[m[1]]; known {
			return CloneProgress{Phase: phase, Percent: -1}, true
		}
	}
	return CloneProgress{}, false
}

// CloneOptions is one clone. URL is checked by CloneURL and Branch by
// CloneBranch first; Dir exists and is empty (PrepareClone).
type CloneOptions struct {
	URL    string
	Dir    string
	Branch string
	// Credential, when set, signs in over https; nil leaves git to its own
	// credential helper and ssh keys.
	Credential *CloneCredential
	// Progress, when set, receives each progress report, on the goroutine
	// that reads git's output.
	Progress func(CloneProgress)
}

// Clone clones rawURL (checked by CloneURL first) into parent/name, which
// must not exist yet. Clone creates that folder itself, so an existing one is
// refused rather than touched, and a failed clone removes only the folder it
// created.
func Clone(ctx context.Context, rawURL, parent, name string) error {
	dest, err := PrepareClone(parent, name)
	if err != nil {
		return err
	}
	return CloneInto(ctx, CloneOptions{URL: rawURL, Dir: dest})
}

// PrepareClone creates parent/name for a clone and returns its path. The
// folder must not exist: an existing one is refused rather than touched.
func PrepareClone(parent, name string) (string, error) {
	dest := filepath.Join(parent, name)
	if err := os.Mkdir(dest, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("%w: %s already exists", ErrClone, dest)
		}
		return "", fmt.Errorf("%w: cannot create %s: %v", ErrClone, dest, err)
	}
	return dest, nil
}

// CloneInto clones opts.URL into opts.Dir, the empty folder PrepareClone
// made, as this process's user and without a terminal: git and ssh fail
// instead of asking for anything. A failed or cancelled clone removes
// opts.Dir.
func CloneInto(ctx context.Context, opts CloneOptions) error {
	args := []string{"-c", "credential.interactive=false"}
	env := append(os.Environ(), cloneEnv...)
	if opts.Credential != nil {
		args = append(args, credentialArgs()...)
		env = append(env, credentialEnv(*opts.Credential)...)
	}
	args = append(args, "clone", "--progress")
	if opts.Branch != "" {
		args = append(args, "--branch", opts.Branch)
	}
	args = append(args, "--", opts.URL, opts.Dir)

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = filepath.Dir(opts.Dir)
	cmd.Env = env
	childproc.Bound(cmd)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(opts.Dir)
		return fmt.Errorf("%w: %v", ErrClone, err)
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(opts.Dir)
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrCloneCanceled, ctx.Err())
		}
		return fmt.Errorf("%w: cannot run git: %v", ErrClone, err)
	}
	tail := readCloneOutput(stderr, opts.Progress)
	err = childproc.Settle(cmd.Wait())
	if err == nil {
		return nil
	}
	_ = os.RemoveAll(opts.Dir)
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: the clone did not finish in time; clone it in a terminal, then choose its folder", ErrClone)
		}
		return fmt.Errorf("%w: %w", ErrCloneCanceled, ctx.Err())
	}
	return cloneError(tail, opts.Branch, opts.Credential != nil)
}

// ErrCloneCanceled is a clone stopped before it finished.
var ErrCloneCanceled = errors.New("worktree: clone cancelled")

// cloneTailLines bounds the lines of git's output a failed clone keeps.
const cloneTailLines = 40

// readCloneOutput reads git's stderr to its end, reporting progress and
// returning the last lines that were not progress.
func readCloneOutput(r io.Reader, progress func(CloneProgress)) string {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	sc.Split(splitCR)
	var tail []string
	for sc.Scan() {
		line := sc.Text()
		if p, ok := ParseCloneProgress(line); ok {
			if progress != nil {
				progress(p)
			}
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		tail = append(tail, line)
		if len(tail) > cloneTailLines {
			tail = tail[1:]
		}
	}
	// Drain what a scanner error left, so git never blocks on a full pipe.
	_, _ = io.Copy(io.Discard, r)
	return strings.Join(tail, "\n")
}

// splitCR splits on \n and \r alike: git rewrites a progress line in place
// with \r.
func splitCR(data []byte, atEOF bool) (int, []byte, error) {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// cloneError turns git's output into a short reason. branch is the branch
// asked for, if any; token says the clone signed in with a stored token.
func cloneError(stderr, branch string, token bool) error {
	msg := strings.ToLower(stderr)
	auth := strings.Contains(msg, "could not read username") ||
		strings.Contains(msg, "could not read password") ||
		strings.Contains(msg, "authentication failed") ||
		strings.Contains(msg, "terminal prompts disabled") ||
		strings.Contains(msg, "returned error: 401") ||
		strings.Contains(msg, "returned error: 403")
	missing := notFoundRE.MatchString(msg)
	switch {
	case branch != "" && strings.Contains(msg, "not found in upstream"):
		return fmt.Errorf("%w: the repository has no branch %s", ErrClone, branch)
	case token && (auth || missing):
		return fmt.Errorf("%w: the repository does not exist, or the connection's token cannot read it; check the URL and the token's repositories and permissions (Contents: read)", ErrClone)
	case auth, missing,
		strings.Contains(msg, "does not appear to be a git repository"):
		return fmt.Errorf("%w: the repository does not exist, or it is private and needs a sign-in git cannot ask for here; sign in with a connection that holds a token for this host, or clone it in a terminal and choose its folder", ErrClone)
	case strings.Contains(msg, "host key verification failed"),
		strings.Contains(msg, "permission denied (publickey"):
		return fmt.Errorf("%w: ssh refused the connection; connect once in a terminal (ssh -T to the host) to accept its key and check yours, or use the https URL", ErrClone)
	case strings.Contains(msg, "could not resolve host"),
		strings.Contains(msg, "unable to access"),
		strings.Contains(msg, "connection refused"),
		strings.Contains(msg, "connection timed out"):
		return fmt.Errorf("%w: the host could not be reached", ErrClone)
	}
	if line := lastLine(stderr); line != "" {
		return &GitSaidError{Line: line}
	}
	return ErrClone
}

// GitSaidError is an ErrClone that no known reason explains: Line is the last
// line git wrote, which can name anything.
type GitSaidError struct{ Line string }

func (e *GitSaidError) Error() string { return ErrClone.Error() + ": " + e.Line }
func (e *GitSaidError) Unwrap() error { return ErrClone }

// notFoundRE is a host's "Repository not found." and git's own "repository
// 'https://…' not found", lowercased.
var notFoundRE = regexp.MustCompile(`repository (?:'[^']*' )?not found`)

// lastLine is stderr's last non-empty line, cut to a readable length.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	line = strings.TrimPrefix(line, "fatal: ")
	if len(line) > 200 {
		line = line[:200] + "…"
	}
	return line
}
