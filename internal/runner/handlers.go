package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/runnersys"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

const (
	// gitTimeout bounds a git operation the server asked for; the server's
	// own call may give up sooner.
	gitTimeout = 5 * time.Minute
	// maxWriteBytes bounds one files/write request.
	maxWriteBytes = 64 << 20
	// maxReadBytes bounds one files/read answer.
	maxReadBytes = 32 << 20
	// maxOpenLogs bounds the logs one connection keeps open.
	maxOpenLogs = 256
	// gitProbeTimeout bounds asking git whether a folder is a checkout.
	gitProbeTimeout = 5 * time.Second
)

// Handler serves runnerapi to the server.
func (r *Runner) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+runnerapi.PathInfo, r.info)
	mux.HandleFunc("POST "+runnerapi.PathAgentVersions, r.readAgentVersions)
	mux.HandleFunc("POST "+runnerapi.PathHerdr, r.herdrStream)
	mux.HandleFunc("POST "+runnerapi.PathCodexBridge, r.agentBridge)
	mux.HandleFunc("POST "+runnerapi.PathTranscriptOpen, r.transcriptOpen)
	mux.HandleFunc("POST "+runnerapi.PathTranscriptRead, r.transcriptRead)
	mux.HandleFunc("POST "+runnerapi.PathTranscriptUsage, r.transcriptUsage)
	mux.HandleFunc("POST "+runnerapi.PathTranscriptClose, r.transcriptClose)
	mux.HandleFunc("POST "+runnerapi.PathTranscriptPending, r.transcriptPending)
	mux.HandleFunc("POST "+runnerapi.PathOpenCodeMCP, r.opencodeMCP)
	mux.HandleFunc("POST "+runnerapi.PathOpenCodeCredential, r.opencodeCredential)
	// The server's background jobs on this runner's runs (upkeep.go).
	mux.HandleFunc("POST "+runnerapi.PathAgentServer, r.agentServer)
	mux.HandleFunc("POST "+runnerapi.PathScratchpadClean, r.scratchpadClean)
	mux.HandleFunc("POST "+runnerapi.PathClaudeLogRecount, r.claudeLogRecount)
	// A run held at its memory_high (scopememory.go).
	mux.HandleFunc("POST "+runnerapi.PathScopeMemory, r.scopeMemory)
	mux.HandleFunc("POST "+runnerapi.PathScopeMemoryLift, r.scopeMemoryLift)
	// What an ended run left running (scopeend.go).
	mux.HandleFunc("POST "+runnerapi.PathScopeEnd, r.scopeEnd)
	mux.HandleFunc("POST "+runnerapi.PathWorktreePrepare, r.worktreePrepare)
	mux.HandleFunc("POST "+runnerapi.PathWorktreeRemove, r.worktreeRemove)
	mux.HandleFunc("POST "+runnerapi.PathPathExists, r.pathExists)
	mux.HandleFunc("POST "+runnerapi.PathSnapshot, r.snapshot)
	mux.HandleFunc("POST "+runnerapi.PathDiff, r.diff)
	mux.HandleFunc("POST "+runnerapi.PathCurrentBranch, r.currentBranch)
	mux.HandleFunc("POST "+runnerapi.PathGitGuard, r.gitGuard)
	mux.HandleFunc("POST "+runnerapi.PathGitTask, r.gitTask)
	mux.HandleFunc("POST "+runnerapi.PathGitKept, r.gitKept)
	mux.HandleFunc("POST "+runnerapi.PathGitLook, r.gitLook)
	mux.HandleFunc("POST "+runnerapi.PathFilesWrite, r.filesWrite)
	mux.HandleFunc("POST "+runnerapi.PathFileRead, r.fileRead)
	// The review operations (review.go).
	mux.HandleFunc("POST "+runnerapi.PathGitMainCheckout, r.gitMainCheckout)
	mux.HandleFunc("POST "+runnerapi.PathGitDefaultBranch, r.gitDefaultBranch)
	mux.HandleFunc("POST "+runnerapi.PathGitCheckouts, r.gitCheckouts)
	mux.HandleFunc("POST "+runnerapi.PathGitBranchStatus, r.gitBranchStatus)
	mux.HandleFunc("POST "+runnerapi.PathGitMerge, r.gitMerge)
	mux.HandleFunc("POST "+runnerapi.PathGitStatus, r.gitStatus)
	mux.HandleFunc("POST "+runnerapi.PathRequestTarget, r.requestTarget)
	mux.HandleFunc("POST "+runnerapi.PathRequestOpen, r.requestOpen)
	mux.HandleFunc("POST "+runnerapi.PathRequestFind, r.requestFind)
	mux.HandleFunc("POST "+runnerapi.PathFSList, r.fsList)
	mux.HandleFunc("POST "+runnerapi.PathFSRead, r.fsRead)
	mux.HandleFunc("POST "+runnerapi.PathCheckRun, r.checkRun)
	mux.HandleFunc("POST "+runnerapi.PathLimits, r.limitsRead)
	mux.HandleFunc("POST "+runnerapi.PathFolders, r.folders)
	mux.HandleFunc("GET "+runnerapi.PathPressure, r.pressure)
	// The Branches page, the project checkout and request status reads
	// (branches.go).
	r.branchRoutes(mux)
	// A task that continues a branch or worktree here (start_target.go).
	r.startTargetRoutes(mux)
	// A task that an agent finishes by itself (exact.go).
	r.exactRoutes(mux)
	// Moving a task to or from this runner (move.go).
	mux.HandleFunc("POST "+runnerapi.PathMoveCheck, r.moveCheck)
	mux.HandleFunc("POST "+runnerapi.PathMoveBundle, r.moveBundle)
	mux.HandleFunc("POST "+runnerapi.PathMoveImport, r.moveImport)
	mux.HandleFunc("POST "+runnerapi.PathMoveRemove, r.moveRemove)
	// The machine and container operations a run's launch uses
	// (runnersys, container.go).
	r.machine().Routes(mux)
	r.containerRoutes(mux)
	mux.HandleFunc("GET "+runnerapi.PathEvents, r.events)
	return mux
}

func (r *Runner) info(w http.ResponseWriter, _ *http.Request) {
	runnerapi.WriteJSON(w, http.StatusOK, r.hello)
}

func (r *Runner) readAgentVersions(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.AgentVersionsRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	kinds := agentcheck.Kinds()
	if in.Kind != "" {
		if _, ok := agentcheck.RangeFor(in.Kind); !ok {
			runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "unknown agent kind")
			return
		}
		kinds = []string{in.Kind}
	}
	if in.Container != "" {
		if in.Kind == "" || !strings.HasPrefix(in.Container, "platform-run_") || !safeKeyRE.MatchString(in.Container) ||
			(in.Runtime != "" && in.Runtime != container.Docker && in.Runtime != container.Podman) {
			runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "invalid agent container probe")
			return
		}
		ctx := req.Context()
		rt, err := r.engine(ctx, runnerapi.ContainerPolicy{Runtime: in.Runtime})
		if err != nil {
			writeContainerError(w, err)
			return
		}
		id, err := container.RunImageID(ctx, rt, in.Container)
		if err != nil {
			writeContainerError(w, err)
			return
		}
		versions := make(map[string]string)
		out, err := container.AgentVersionOutput(ctx, rt, id, in.Kind, container.Instance(r.opts.DataDir))
		if v := agentcheck.ParseVersion(string(out)); err == nil && v != "" {
			versions[in.Kind] = v
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.AgentVersionsResponse{Versions: versions})
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.AgentVersionsResponse{Versions: agentVersions(req.Context(), kinds)})
}

// herdrStream pipes one herdr connection of the server into the terminal
// host.
func (r *Runner) herdrStream(w http.ResponseWriter, req *http.Request) {
	tunnel.ServeStream(w, req, r.dialHost)
}

// --- transcripts ---

// openLog is a native log the server reads through a handle.
type openLog struct {
	src transcript.Source
	mu  sync.Mutex // one read at a time: a source keeps state
}

type logTable struct {
	mu   sync.Mutex
	open map[string]*openLog
}

func (t *logTable) add(src transcript.Source) (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	h := hex.EncodeToString(buf)
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.open) >= maxOpenLogs {
		return "", errors.New("too many open logs")
	}
	t.open[h] = &openLog{src: src}
	return h, nil
}

func (t *logTable) get(h string) *openLog {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.open[h]
}

func (t *logTable) close(h string) {
	t.mu.Lock()
	l := t.open[h]
	delete(t.open, h)
	t.mu.Unlock()
	if l != nil {
		l.mu.Lock()
		_ = l.src.Close()
		l.mu.Unlock()
	}
}

func (t *logTable) closeAll() {
	t.mu.Lock()
	all := t.open
	t.open = make(map[string]*openLog)
	t.mu.Unlock()
	for _, l := range all {
		l.mu.Lock()
		_ = l.src.Close()
		l.mu.Unlock()
	}
}

// findLog finds a run's native log: by its session id, else by the brief it
// started with, within the run's time.
func (r *Runner) findLog(req runnerapi.TranscriptOpenRequest) (session, path, configDir string, err error) {
	repo := req.Ref.Cwd
	if repo == "" {
		repo = req.Ref.RepoPath
	}
	session = req.Ref.AgentSessionID
	home := r.readHome(req.Ref)
	if dir := req.Ref.ACPLogDir; dir != "" {
		// The bridge on this runner keeps it, whatever the agent's kind.
		if !within(dir, r.opts.DataDir) {
			return "", "", "", fmt.Errorf("%w: %s is outside the runner's data directory", transcript.ErrNoTranscript, dir)
		}
		path, ok := r.tr.DetectLog(transcript.RunRef{AgentKind: req.Ref.AgentKind, AgentSessionID: session, ACPLogDir: dir})
		if !ok {
			return "", "", "", fmt.Errorf("%w: no ACP log of session %q", transcript.ErrNoTranscript, session)
		}
		return session, path, "", nil
	}
	switch req.Ref.AgentKind {
	case transcript.AgentClaude:
		configDir = filepath.Join(home, ".claude")
		if req.Ref.ConfigDir != "" {
			configDir = filepath.Clean(req.Ref.ConfigDir)
		}
		if session != "" {
			path, err = transcript.DetectClaudeLogIn(configDir, repo, session)
		} else {
			session, path, err = transcript.FindClaudeSessionByPrompt(configDir, repo, req.Prompt, req.StartedAt, req.Until)
		}
	case transcript.AgentCodex:
		if session != "" {
			path, err = transcript.DetectCodexLog(home, repo, session)
		} else {
			session, path, err = transcript.FindCodexSessionByPrompt(home, repo, req.Prompt, req.StartedAt, req.Until)
		}
	case transcript.AgentOpenCode:
		if session == "" {
			session, err = transcript.FindOpenCodeSessionByPrompt(home, repo, req.Prompt, req.StartedAt, req.Until)
		}
		if err == nil {
			path, err = transcript.DetectOpenCodeDB(home, repo, session)
		}
	case transcript.AgentAgy:
		if session != "" {
			path, err = transcript.DetectAgyLog(home, repo, session)
		} else {
			session, path, err = transcript.FindAgySessionByPrompt(home, repo, req.Prompt, req.StartedAt, req.Until)
		}
	default:
		err = fmt.Errorf("%w: %s has no native log", transcript.ErrNoTranscript, req.Ref.AgentKind)
	}
	return session, path, configDir, err
}

func (r *Runner) transcriptOpen(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.TranscriptOpenRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	session, path, configDir, err := r.findLog(in)
	if err != nil {
		// Not there yet: the server asks again.
		r.log.Debug("transcript not found", "agent", in.Ref.AgentKind, "session", in.Ref.AgentSessionID, "err", err)
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.TranscriptOpenResponse{})
		return
	}
	repo := in.Ref.Cwd
	if repo == "" {
		repo = in.Ref.RepoPath
	}
	src, err := r.registry(in.Ref).For(transcript.RunRef{
		AgentKind: in.Ref.AgentKind, AgentSessionID: session,
		RepoPath: repo, Cwd: repo, ConfigDir: configDir, Since: in.Since,
		ContextUntil: in.ContextUntil, PricingProvider: in.Ref.PricingProvider,
		ACPLogDir: in.Ref.ACPLogDir,
	})
	if err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	h, err := r.logs.add(src)
	if err != nil {
		_ = src.Close()
		runnerapi.WriteError(w, http.StatusServiceUnavailable, "", err.Error())
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.TranscriptOpenResponse{
		Found: true, Handle: h, Session: session, Path: path,
	})
}

// readHome is the home a run's logs are read under: the one the server
// names (an agent user's view, a container home), else this runner's.
func (r *Runner) readHome(ref runnerapi.RunRef) string {
	if ref.Home != "" && filepath.IsAbs(ref.Home) {
		return filepath.Clean(ref.Home)
	}
	return r.home
}

// registry is the transcript registry for a run's logs: this runner's own,
// or one reading under the home the server names.
func (r *Runner) registry(ref runnerapi.RunRef) *transcript.Registry {
	home := r.readHome(ref)
	if home == r.home {
		return r.tr
	}
	return r.tr.At(home)
}

func (r *Runner) logFor(w http.ResponseWriter, h string) *openLog {
	l := r.logs.get(h)
	if l == nil {
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeUnknownHandle, "no open log "+h)
	}
	return l
}

func (r *Runner) transcriptRead(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.TranscriptReadRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	l := r.logFor(w, in.Handle)
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	msgs, cur, err := l.src.Read(req.Context(), transcript.Cursor{Path: in.Cursor.Path, Offset: in.Cursor.Offset})
	if err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	out := runnerapi.TranscriptReadResponse{
		Messages: msgs,
		Cursor:   runnerapi.Cursor{Path: cur.Path, Offset: cur.Offset},
	}
	if bl, ok := l.src.(transcript.BacklogReader); ok {
		out.Behind = bl.Behind()
	}
	if br, ok := l.src.(transcript.BackgroundReader); ok {
		out.HasBackground = true
		out.Background = br.Background()
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func (r *Runner) transcriptUsage(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.TranscriptUsageRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	l := r.logFor(w, in.Handle)
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out runnerapi.TranscriptUsageResponse
	switch src := l.src.(type) {
	case transcript.ExitUsageReader:
		out.Supported = true
		var (
			u   transcript.Usage
			err error
		)
		if in.Exit {
			u, out.Closed, err = src.ExitUsage(req.Context())
		} else {
			u, err = src.Usage(req.Context())
			out.Closed = false
		}
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		out.Usage = runnerapi.UsageFrom(u)
	case transcript.UsageReader:
		u, err := src.Usage(req.Context())
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		out.Supported, out.Closed, out.Usage = true, true, runnerapi.UsageFrom(u)
	default:
		out.Closed = true
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func (r *Runner) transcriptClose(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.HandleRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	r.logs.close(in.Handle)
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

// --- git ---

// gitContext is the context of a git operation: not ended by the server
// giving up mid-way, so git can finish what it started, but bounded.
func gitContext(req *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(req.Context()), gitTimeout)
}

// writeGitError answers with a refusal the server maps back onto the same
// error: the code of a worktree or projectfs error (runnerapi.CodeFor), a
// merge into a busy checkout, or a missing path.
func writeGitError(w http.ResponseWriter, err error) {
	var busy *busyError
	switch code := runnerapi.CodeFor(err); {
	case errors.As(err, &busy):
		runnerapi.WriteError(w, http.StatusConflict, runnerapi.CodeBusy, err.Error())
	case code != "":
		runnerapi.WriteError(w, http.StatusConflict, code, err.Error())
	case errors.Is(err, fs.ErrNotExist):
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, err.Error())
	default:
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
	}
}

// absolute refuses a path that is not absolute on this machine.
func absolute(w http.ResponseWriter, what, path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, what+" must be an absolute path")
		return false
	}
	return true
}

func (r *Runner) worktreePrepare(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.WorktreePrepareRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	if strings.TrimSpace(in.TaskID) == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "task_id is required")
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	if _, err := worktree.HeadCommit(ctx, in.Repo); err != nil {
		// Not a git checkout with a commit: the run works in the folder.
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.WorktreePrepareResponse{})
		return
	}
	dirty, derr := r.wt.Dirty(ctx, in.Repo)
	if derr != nil {
		r.log.Debug("worktree: check main checkout", "repo", in.Repo, "err", derr)
	}
	wt, err := r.wt.AdoptOrCreateFrom(ctx, in.Repo, in.TaskID, in.Title, in.From)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.WorktreePrepareResponse{
		Path: wt.Path, Branch: wt.Branch, BaseCommit: wt.BaseCommit, BaseBranch: wt.BaseBranch, Dirty: dirty,
	})
}

func (r *Runner) worktreeRemove(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.WorktreeRemoveRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) || !absolute(w, "path", in.Path) {
		return
	}
	// Only a worktree this runner made.
	if !below(r.wt.Root, in.Path) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeOutsideWorkspace, in.Path+" is not one of this runner's worktrees")
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	removed, err := r.wt.RemoveWithResult(ctx, in.Repo, in.Path, in.Force)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.RemovedResponse{Removed: removed})
}

func (r *Runner) pathExists(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.PathRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	exists, err := worktree.ExistsChecked(in.Path)
	if err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	resp := runnerapi.ExistsResponse{Exists: exists}
	if exists {
		// A project's folder: whether a task there gets its own worktree.
		ctx, cancel := context.WithTimeout(req.Context(), gitProbeTimeout)
		_, gerr := worktree.HeadCommit(ctx, in.Path)
		cancel()
		resp.Git = gerr == nil
	}
	runnerapi.WriteJSON(w, http.StatusOK, resp)
}

func (r *Runner) snapshot(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	tree, err := worktree.Snapshot(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.SnapshotResponse{Tree: tree})
}

func (r *Runner) currentBranch(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.BranchResponse{Branch: worktree.CheckedOutBranch(ctx, in.Repo)})
}

func (r *Runner) diff(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.DiffRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), gitTimeout)
	defer cancel()
	switch in.Kind {
	case runnerapi.DiffWorktree:
		if !absolute(w, "worktree", in.Worktree) {
			return
		}
		exists, err := worktree.ExistsChecked(in.Worktree)
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		if !exists {
			runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, "the worktree was removed")
			return
		}
		var diff *model.DiffResult
		if in.Summary {
			diff, err = r.wt.DiffSummary(ctx, in.Worktree, in.BaseCommit)
		} else {
			diff, err = r.wt.Diff(ctx, in.Repo, in.Worktree, in.BaseCommit)
		}
		if err != nil {
			writeGitError(w, err)
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, diff)
	case runnerapi.DiffSnapshot:
		compare := worktree.SnapshotDiff
		if in.Summary {
			compare = worktree.SnapshotDiffSummary
		}
		diff, err := compare(ctx, in.Repo, in.BaseTree)
		if err != nil {
			writeGitError(w, err)
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, diff)
	default:
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "kind must be worktree or snapshot")
	}
}

// --- files ---

// below reports whether path is strictly below root, lexically.
func below(root, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// filesWrite writes files under a run's working directory, confined to it
// by os.Root: a path or a link in it cannot leave the folder.
func (r *Runner) filesWrite(w http.ResponseWriter, req *http.Request) {
	req.Body = http.MaxBytesReader(w, req.Body, maxWriteBytes)
	var in runnerapi.FilesWriteRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "root", in.Root) {
		return
	}
	root, err := os.OpenRoot(in.Root)
	if err != nil {
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, err.Error())
		return
	}
	defer root.Close()
	// Every path is checked before anything is written, so a refused batch
	// leaves nothing behind.
	for _, f := range in.Files {
		name := filepath.FromSlash(f.Path)
		if name == "" || filepath.IsAbs(name) || !filepath.IsLocal(name) {
			runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeOutsideWorkspace, f.Path+" is not a path inside the working directory")
			return
		}
	}
	for _, f := range in.Files {
		name := filepath.FromSlash(f.Path)
		if dir := filepath.Dir(name); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
				return
			}
		}
		mode := os.FileMode(f.Mode).Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := root.WriteFile(name, f.Data, mode); err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

// fileRead serves a file the agent published, with the checks the server
// applies to a file on its own machine.
func (r *Runner) fileRead(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.FileReadRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "root", in.Root) {
		return
	}
	limit := in.Max
	if limit <= 0 || limit > maxReadBytes {
		limit = maxReadBytes
	}
	data, err := artifacts.ReadBytes(in.Root, in.Path, limit)
	if err != nil {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, err.Error())
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.FileReadResponse{Data: data})
}

// machine is this runner's machine for the machine operations.
func (r *Runner) machine() *runnersys.Machine {
	exe, _ := ownExecutable()
	return &runnersys.Machine{DataDir: r.opts.DataDir, Home: r.home, Executable: exe}
}

// ownExecutable is this runner's binary with its links resolved; a seam for
// tests.
var ownExecutable = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}
