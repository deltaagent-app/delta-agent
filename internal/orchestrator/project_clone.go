package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Cloning a repository for a new project: New project › Clone a repository,
// and the first-run setup. A clone is a job held in memory: POST
// /api/projects/clone starts it and answers at once, the SPA polls it for
// git's progress and may cancel it, and once it is done the SPA creates the
// project from its folder with POST /api/projects. Jobs are not kept across
// a restart: a server that stops cancels its clones and removes their
// folders.

const (
	// cloneTimeout bounds one clone. A repository too large for it is cloned
	// in a terminal and picked as a folder.
	cloneTimeout = 30 * time.Minute
	// cloneKeep is how long a finished job stays readable.
	cloneKeep = 15 * time.Minute
	// maxRunningClones bounds the clones running at once.
	maxRunningClones = 3
	// cloneCancelWait bounds how long a cancel waits for git to stop.
	cloneCancelWait = 10 * time.Second
)

// Clone job states.
const (
	CloneRunning  = "running"
	CloneDone     = "done"
	CloneFailed   = "failed"
	CloneCanceled = "canceled"
)

// CloneInput is POST /api/projects/clone: a repository to clone for a new
// project. It only clones; the project is created from the job's path with
// POST /api/projects.
type CloneInput struct {
	URL string `json:"url"`
	// Branch is the branch to check out; empty is the repository's default.
	Branch string `json:"branch,omitempty"`
	// Parent is the folder the clone goes in; empty is the projects root
	// ([git] projects_root, else the home folder).
	Parent string `json:"parent,omitempty"`
	// Name is the clone's folder in Parent; empty takes the repository's
	// name from the URL.
	Name string `json:"name,omitempty"`
	// ConnectionID names a connection whose token signs in to the URL's
	// host over https (CloneOptions lists them). Empty leaves git to its own
	// credential helper and the server user's ssh keys.
	ConnectionID string `json:"connection_id,omitempty"`
	// RunsIn is ProjectInput.RunsIn for the project that is made from the
	// clone. It is asked and checked before git runs, and the job repeats it.
	RunsIn string `json:"runs_in"`
}

// CloneJob is one clone, as GET /api/projects/clone/jobs/{id} reports it.
type CloneJob struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	// Path is the clone's folder; Name is its folder name, which the SPA
	// suggests as the project name.
	Path string `json:"path"`
	Name string `json:"name"`
	// Connection is the name of the connection whose token signed in.
	Connection string `json:"connection,omitempty"`
	// RunsIn is what the person chose for the project (CloneInput.RunsIn).
	RunsIn string `json:"runs_in,omitempty"`
	// State is running, done, failed or canceled.
	State string `json:"state"`
	// Phase is where git is: connecting, preparing, receiving, resolving or
	// checkout (worktree.Clone*).
	Phase string `json:"phase"`
	// Percent is the phase's, 0 to 100, or -1 when git gives none.
	Percent int `json:"percent"`
	// Transfer is git's own "1.20 MiB | 2.30 MiB/s" while receiving.
	Transfer string `json:"transfer,omitempty"`
	// Error is why a failed clone failed, short and without git's output
	// whole.
	Error     string     `json:"error,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// CloneOptions is GET /api/projects/clone/options: where a clone goes by
// default and which connections can sign in to the URL asked about.
type CloneOptions struct {
	// Root is the folder a clone goes in unless another is chosen.
	Root string `json:"root"`
	// Credentials are the switched-on connections holding a token for the
	// URL's host; empty for no URL, or one that is not https://.
	Credentials []CloneCredentialOption `json:"credentials"`
	// Locked is set while the secrets key is locked: no connection's token
	// can be read until it is unlocked.
	Locked bool `json:"locked,omitempty"`
}

// CloneCredentialOption is a connection a clone can sign in with. Its token
// and host are never returned.
type CloneCredentialOption struct {
	ConnectionID string `json:"connection_id"`
	Name         string `json:"name"`
	// Template is the catalogue entry the connection came from (github,
	// gitlab, …), for its icon.
	Template string `json:"template,omitempty"`
}

// cloneJobs are the clone jobs of this process. mu guards byID, closed and
// every job's view; it is a leaf lock. wg counts the running clones; it is
// added to under mu while closed is false only, so Close's wait never races
// an Add.
type cloneJobs struct {
	mu     sync.Mutex
	byID   map[string]*cloneJob
	closed bool
	wg     sync.WaitGroup
}

type cloneJob struct {
	view   CloneJob
	cancel context.CancelFunc
	done   chan struct{}
	// by is the Agent action it is for, nil for one from the dialog.
	by *cloneAction
}

// cloneAction is what an Agent action adds to a clone
// (thread_project_actions.go).
type cloneAction struct {
	id, owner, thread string
	// dir is the empty folder git fills, instead of the job's path.
	dir string
	// end takes the clone from there, or cleans up after err, and returns the
	// job's error along with an optional settle step to record the outcome on
	// the action or plan. The job counts as running until end returns; settle
	// runs after the job's state is recorded, so a retry right after settle
	// never meets the finished job.
	end func(ctx context.Context, err error) (settle func(), jobErr error)
}

// ProjectsRoot is where a clone goes unless another folder is chosen:
// [git] projects_root, else the server user's home folder.
func (o *Orchestrator) ProjectsRoot() string {
	if root := o.conf().Git.ProjectsRoot; root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return home
}

// CloneOptions answers GET /api/projects/clone/options for rawURL (which may
// be empty or half typed).
func (o *Orchestrator) CloneOptions(ctx context.Context, rawURL string) (CloneOptions, error) {
	out := CloneOptions{Root: o.ProjectsRoot(), Credentials: []CloneCredentialOption{}}
	conns, err := o.loadConnections(ctx)
	if err != nil {
		return out, err
	}
	host := ""
	if u, err := worktree.CloneURL(rawURL); err == nil {
		host = worktree.HTTPSHost(u)
	}
	for _, c := range conns {
		if !c.Enabled {
			continue
		}
		if c.Locked {
			out.Locked = true
			continue
		}
		if cred, ok := gitCredential(c); ok && host != "" && cred.Host == host {
			out.Credentials = append(out.Credentials, CloneCredentialOption{
				ConnectionID: c.ID, Name: c.Name, Template: c.Template,
			})
		}
	}
	sort.Slice(out.Credentials, func(i, j int) bool { return out.Credentials[i].Name < out.Credentials[j].Name })
	return out, nil
}

// checkedClone is a clone that may start.
type checkedClone struct {
	newFolder
	url, branch string
	// connection is the name of the one whose token cred is.
	connection string
	cred       *worktree.CloneCredential
	// runsIn is where the person has the project run, set by StartClone.
	runsIn string
}

// checkClone checks all of in but whether its folder is free, and changes
// nothing.
func (o *Orchestrator) checkClone(ctx context.Context, in CloneInput) (checkedClone, error) {
	var c checkedClone
	if o.Offline() {
		return c, ErrOffline
	}
	var err error
	if c.url, err = worktree.CloneURL(in.URL); err != nil {
		return c, fmt.Errorf("%w: %v", ErrInvalid, cloneReason(err))
	}
	if c.branch, err = worktree.CloneBranch(in.Branch); err != nil {
		return c, fmt.Errorf("%w: %v", ErrInvalid, cloneReason(err))
	}
	if id := strings.TrimSpace(in.ConnectionID); id != "" {
		conn, found, err := o.cloneCredential(ctx, id, c.url)
		if err != nil {
			return c, err
		}
		c.cred, c.connection = &found, conn.Name
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = worktree.RepoName(c.url)
	}
	c.newFolder, err = o.newFolderIn(in.Parent, name)
	return c, err
}

// StartClone checks in and starts cloning in.URL into in.Parent/in.Name as
// the server's own user, without a terminal: a repository that needs a
// sign-in git cannot find fails with a reason instead of waiting. The folder
// must not exist. Every refusal comes back here, before anything runs.
func (o *Orchestrator) StartClone(ctx context.Context, in CloneInput) (CloneJob, error) {
	if _, err := checkRunsIn(in.RunsIn); err != nil {
		return CloneJob{}, err
	}
	c, err := o.checkClone(ctx, in)
	if err != nil {
		return CloneJob{}, err
	}
	if c.runsIn, err = o.canRunIn(ctx, in.RunsIn, sandboxPlace{}, "nothing was cloned"); err != nil {
		return CloneJob{}, err
	}
	if err := c.free(); err != nil {
		return CloneJob{}, err
	}
	if c.makeParent {
		if err := os.MkdirAll(c.parent, 0o755); err != nil {
			return CloneJob{}, fmt.Errorf("%w: cannot create the projects folder %s: %v", ErrInvalid, c.parent, err)
		}
	}
	return o.startClone(c, nil)
}

// startClone runs a checked clone in the background: into the folder it
// makes, or the one by names.
func (o *Orchestrator) startClone(c checkedClone, by *cloneAction) (CloneJob, error) {
	dest := c.path()
	o.clones.mu.Lock()
	if o.Offline() {
		o.clones.mu.Unlock()
		return CloneJob{}, ErrOffline
	}
	o.pruneClonesLocked(time.Now())
	running := 0
	for _, j := range o.clones.byID {
		if j.view.State != CloneRunning {
			continue
		}
		if j.view.Path == dest {
			o.clones.mu.Unlock()
			return CloneJob{}, conflict("a repository is being cloned into %s already", dest)
		}
		running++
	}
	if running >= maxRunningClones {
		o.clones.mu.Unlock()
		return CloneJob{}, fmt.Errorf("%w: %d clones are already running; wait for one to finish", ErrConflict, running)
	}
	if o.clones.closed {
		o.clones.mu.Unlock()
		return CloneJob{}, fmt.Errorf("%w: the server is stopping", ErrUnavailable)
	}
	dir := dest
	if by != nil {
		dir = by.dir
	} else if _, err := worktree.PrepareClone(c.parent, c.name); err != nil {
		// The folder is made under the lock, so a second request for the same
		// one is refused rather than racing it.
		o.clones.mu.Unlock()
		return CloneJob{}, err
	}
	jobCtx, cancel := context.WithTimeout(o.schedCtx, cloneTimeout)
	job := &cloneJob{
		view: CloneJob{
			ID: newID("cln_"), URL: c.url, Branch: c.branch, Path: dest, Name: c.name,
			Connection: c.connection, RunsIn: c.runsIn, State: CloneRunning, Phase: worktree.CloneConnecting,
			Percent: -1, StartedAt: time.Now().UTC(),
		},
		cancel: cancel,
		done:   make(chan struct{}),
		by:     by,
	}
	if o.clones.byID == nil {
		o.clones.byID = map[string]*cloneJob{}
	}
	o.clones.byID[job.view.ID] = job
	o.clones.wg.Add(1)
	view := job.view
	o.clones.mu.Unlock()

	o.log.Info("cloning a repository for a new project", "job", view.ID, "dest", dest, "branch", c.branch, "connection", c.connection)
	go o.runClone(jobCtx, job, worktree.CloneOptions{
		URL: c.url, Dir: dir, Branch: c.branch, Credential: c.cred,
		Progress: func(p worktree.CloneProgress) { o.cloneProgress(job, p) },
	})
	return view, nil
}

// runClone runs one job's clone to its end and records how it ended.
func (o *Orchestrator) runClone(ctx context.Context, job *cloneJob, opts worktree.CloneOptions) {
	defer o.clones.wg.Done()
	defer close(job.done)
	defer job.cancel()
	clone := o.cloneInto
	if clone == nil {
		clone = worktree.CloneInto
	}
	err := clone(ctx, opts)
	cause := err
	var settle func()
	if job.by != nil {
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(o.schedCtx), actionTimeout)
		defer cancel()
		if settle, err = job.by.end(endCtx, err); cause == nil {
			cause = err
		}
	}
	now := time.Now().UTC()
	o.clones.mu.Lock()
	job.view.EndedAt = &now
	switch {
	case err == nil:
		job.view.State = CloneDone
		job.view.Percent = 100
	case errors.Is(err, worktree.ErrCloneCanceled):
		job.view.State = CloneCanceled
	default:
		job.view.State = CloneFailed
		job.view.Error = cloneReason(err)
	}
	view := job.view
	o.clones.mu.Unlock()
	if settle != nil {
		settle()
	}
	if err != nil {
		o.log.Warn("clone ended", "job", view.ID, "dest", view.Path, "state", view.State, "err", cause)
		return
	}
	o.log.Info("clone finished", "job", view.ID, "dest", view.Path)
}

// active reports whether runClone has not returned yet (including while it is
// settling its action or plan).
func (j *cloneJob) active() bool {
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

// cloneProgress records a job's latest progress report.
func (o *Orchestrator) cloneProgress(job *cloneJob, p worktree.CloneProgress) {
	o.clones.mu.Lock()
	defer o.clones.mu.Unlock()
	job.view.Phase, job.view.Percent = p.Phase, p.Percent
	if p.Phase == worktree.CloneReceiving {
		job.view.Transfer = p.Transfer
	}
}

// GetCloneJob answers GET /api/projects/clone/jobs/{id}.
func (o *Orchestrator) GetCloneJob(id string) (CloneJob, error) {
	o.clones.mu.Lock()
	defer o.clones.mu.Unlock()
	o.pruneClonesLocked(time.Now())
	job, ok := o.clones.byID[id]
	if !ok {
		return CloneJob{}, fmt.Errorf("%w: clone %s", ErrNotFound, id)
	}
	return job.view, nil
}

// CancelCloneJob answers DELETE /api/projects/clone/jobs/{id}: it stops a
// running clone, waits a little for git to end and its folder to go, and
// returns the job. A job that already ended is returned as it is.
func (o *Orchestrator) CancelCloneJob(ctx context.Context, id string) (CloneJob, error) {
	o.clones.mu.Lock()
	job, ok := o.clones.byID[id]
	o.clones.mu.Unlock()
	if !ok {
		return CloneJob{}, fmt.Errorf("%w: clone %s", ErrNotFound, id)
	}
	job.cancel()
	wait := time.NewTimer(cloneCancelWait)
	defer wait.Stop()
	select {
	case <-job.done:
	case <-wait.C:
	case <-ctx.Done():
	}
	o.clones.mu.Lock()
	defer o.clones.mu.Unlock()
	return job.view, nil
}

// pruneClonesLocked drops the jobs that ended more than cloneKeep ago.
func (o *Orchestrator) pruneClonesLocked(now time.Time) {
	for id, j := range o.clones.byID {
		if j.view.EndedAt != nil && now.Sub(*j.view.EndedAt) > cloneKeep {
			delete(o.clones.byID, id)
		}
	}
}

// closeClones refuses new clones and waits for the running ones, which the
// cancelled schedule context is stopping, to remove their folders.
func (o *Orchestrator) closeClones() {
	o.clones.mu.Lock()
	o.clones.closed = true
	o.clones.mu.Unlock()
	o.clones.wg.Wait()
}

// cloneCredential finds the token connection id holds for rawURL's host.
// A token goes only to the host it was stored for, and only over https.
func (o *Orchestrator) cloneCredential(ctx context.Context, id, rawURL string) (*model.Connection, worktree.CloneCredential, error) {
	c, err := o.GetConnection(ctx, id)
	if err != nil {
		return nil, worktree.CloneCredential{}, err
	}
	switch {
	case !c.Enabled:
		return nil, worktree.CloneCredential{}, fmt.Errorf("%w: connection %s is switched off", ErrInvalid, c.Name)
	case c.Locked:
		return nil, worktree.CloneCredential{}, ErrSecretsLocked
	case c.Unreadable:
		return nil, worktree.CloneCredential{}, fmt.Errorf("%w: connection %s cannot be opened with this instance's key; enter its token again", ErrInvalid, c.Name)
	}
	cred, ok := gitCredential(*c)
	if !ok {
		return nil, worktree.CloneCredential{}, fmt.Errorf("%w: connection %s holds no token for GitHub or GitLab", ErrInvalid, c.Name)
	}
	host := worktree.HTTPSHost(rawURL)
	if host == "" {
		return nil, worktree.CloneCredential{}, fmt.Errorf("%w: a connection's token signs in over https only; use the repository's https:// URL", ErrInvalid)
	}
	if cred.Host != host {
		return nil, worktree.CloneCredential{}, fmt.Errorf("%w: connection %s holds a token for another host than %s", ErrInvalid, c.Name, host)
	}
	return c, cred, nil
}

// Environment variables that hold a GitHub or GitLab token, and the ones
// that say which host it is for.
var (
	githubTokenEnv = []string{"GH_TOKEN", "GITHUB_TOKEN", "GITHUB_PERSONAL_ACCESS_TOKEN"}
	gitlabTokenEnv = []string{"GITLAB_TOKEN", "GL_TOKEN", "GITLAB_PERSONAL_ACCESS_TOKEN"}
	gitlabHostEnv  = []string{"GITLAB_HOST", "GITLAB_API_URL", "GITLAB_URI"}
)

// gitCredential is the token a connection holds for a git host, with that
// host: GitHub's (GH_TOKEN, GITHUB_TOKEN or GITHUB_PERSONAL_ACCESS_TOKEN, at
// GH_HOST or github.com, or the bearer token of GitHub's MCP server) and
// GitLab's (GITLAB_TOKEN, GL_TOKEN or GITLAB_PERSONAL_ACCESS_TOKEN, at
// GITLAB_HOST, GITLAB_API_URL or GITLAB_URI, else gitlab.com). These are
// the catalogue's GitHub and GitLab connections and the common MCP servers'
// variables.
func gitCredential(c model.Connection) (worktree.CloneCredential, bool) {
	if tok := firstEnv(c.Env, gitlabTokenEnv); tok != "" {
		host := gitHost(firstEnv(c.Env, gitlabHostEnv))
		if host == "" {
			host = "gitlab.com"
		}
		return worktree.CloneCredential{Host: host, Username: "oauth2", Token: tok}, true
	}
	if tok := firstEnv(c.Env, githubTokenEnv); tok != "" {
		host := gitHost(c.Env["GH_HOST"])
		if host == "" {
			host = "github.com"
		}
		return worktree.CloneCredential{Host: host, Username: "x-access-token", Token: tok}, true
	}
	if api := gitHost(c.URL); api == "api.githubcopilot.com" || api == "api.github.com" {
		for k, v := range c.Headers {
			if !strings.EqualFold(k, "Authorization") {
				continue
			}
			scheme, tok, ok := strings.Cut(strings.TrimSpace(v), " ")
			if ok && strings.EqualFold(scheme, "Bearer") && strings.TrimSpace(tok) != "" {
				return worktree.CloneCredential{Host: "github.com", Username: "x-access-token", Token: strings.TrimSpace(tok)}, true
			}
		}
	}
	return worktree.CloneCredential{}, false
}

// firstEnv is the first non-empty value of keys in env.
func firstEnv(env map[string]string, keys []string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(env[k]); v != "" {
			return v
		}
	}
	return ""
}

// gitHost reduces "gitlab.example.com", "https://gitlab.example.com/" or
// "https://gitlab.example.com/api/v4" to its lowercased host[:port].
func gitHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// cloneParent resolves the folder a clone goes in: absolute, ~ expanded, an
// existing directory. Empty is the projects root, the one that may be
// missing: whoever fills it creates it first.
func (o *Orchestrator) cloneParent(raw string) (parent string, missing bool, err error) {
	home, _ := os.UserHomeDir()
	root := o.ProjectsRoot()
	parent = strings.TrimSpace(raw)
	switch {
	case parent == "":
		parent = root
	case parent == "~":
		parent = home
	case strings.HasPrefix(parent, "~/"):
		parent = filepath.Join(home, parent[2:])
	}
	if parent == "" || !filepath.IsAbs(parent) {
		return "", false, fmt.Errorf("%w: choose the folder the clone goes in (an absolute path)", ErrInvalid)
	}
	parent = filepath.Clean(parent)
	info, err := os.Stat(parent)
	if errors.Is(err, fs.ErrNotExist) && parent == filepath.Clean(root) {
		return parent, true, nil
	}
	if err != nil || !info.IsDir() {
		return "", false, fmt.Errorf("%w: %s is not a folder on this machine", ErrInvalid, parent)
	}
	return parent, false, nil
}

// cloneReason drops the package prefix from a refusal or failure.
func cloneReason(err error) string {
	msg := err.Error()
	for _, sentinel := range []error{worktree.ErrCloneURL, worktree.ErrClone} {
		if errors.Is(err, sentinel) {
			msg = strings.TrimPrefix(msg, sentinel.Error()+": ")
		}
	}
	return msg
}
