package orchestrator

import (
	"context"
	"errors"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The conversation of a run on a remote runner. The runner opens
// the agent's native log with the same transcript package and keeps it open
// under a handle; this side reads it through the tunnel with the tailer's
// own cursor, so the tail loop in run.go is the same for both machines.

// remoteSource is a transcript.Source whose log is on a runner.
type remoteSource struct {
	o        *Orchestrator
	runnerID string
	open     runnerapi.TranscriptOpenRequest

	mu            sync.Mutex
	handle        string
	behind        bool
	hasBackground bool
	background    []model.BackgroundJob
}

var (
	_ transcript.Source           = (*remoteSource)(nil)
	_ transcript.BacklogReader    = (*remoteSource)(nil)
	_ transcript.BackgroundReader = (*remoteSource)(nil)
	_ transcript.ExitUsageReader  = (*remoteSource)(nil)
)

// errRunnerAway is what a remote source's calls see while the runner is not
// connected. Read turns it into "nothing new": the tailer keeps its cursor
// and reads on once the runner is back.
var errRunnerAway = errors.New("runner not connected")

func (s *remoteSource) conn() (*runnerConn, error) {
	rc := s.o.runnerConn(s.runnerID)
	if rc == nil {
		return nil, errRunnerAway
	}
	return rc, nil
}

// ensureHandle opens the log on the runner again when its handle was lost:
// the runner restarted, or the connection was replaced.
func (s *remoteSource) ensureHandle(ctx context.Context, rc *runnerConn) (string, error) {
	s.mu.Lock()
	h := s.handle
	s.mu.Unlock()
	if h != "" {
		return h, nil
	}
	var resp runnerapi.TranscriptOpenResponse
	if err := rc.call(ctx, runnerapi.PathTranscriptOpen, s.open, &resp); err != nil {
		return "", err
	}
	if !resp.Found {
		return "", errors.New("the agent's log is not on the runner any more")
	}
	s.mu.Lock()
	s.handle = resp.Handle
	s.mu.Unlock()
	return resp.Handle, nil
}

func (s *remoteSource) dropHandle(h string) {
	s.mu.Lock()
	if s.handle == h {
		s.handle = ""
	}
	s.mu.Unlock()
}

// withHandle runs call with the open handle, opening the log again once if
// the runner no longer knows it.
func (s *remoteSource) withHandle(ctx context.Context, call func(rc *runnerConn, handle string) error) error {
	for attempt := 0; ; attempt++ {
		rc, err := s.conn()
		if err != nil {
			return err
		}
		h, err := s.ensureHandle(ctx, rc)
		if err != nil {
			return err
		}
		err = call(rc, h)
		if attempt == 0 && runnerapi.IsCode(err, runnerapi.CodeUnknownHandle) {
			s.dropHandle(h)
			continue
		}
		return err
	}
}

// Read returns what the log gained after c.
func (s *remoteSource) Read(ctx context.Context, c transcript.Cursor) ([]model.Message, transcript.Cursor, error) {
	var resp runnerapi.TranscriptReadResponse
	err := s.withHandle(ctx, func(rc *runnerConn, h string) error {
		return rc.call(ctx, runnerapi.PathTranscriptRead, runnerapi.TranscriptReadRequest{
			Handle: h, Cursor: runnerapi.Cursor{Path: c.Path, Offset: c.Offset},
		}, &resp)
	})
	if errors.Is(err, errRunnerAway) {
		return nil, c, nil
	}
	if err != nil {
		return nil, c, err
	}
	s.mu.Lock()
	s.behind = resp.Behind
	s.hasBackground = resp.HasBackground
	s.background = resp.Background
	s.mu.Unlock()
	return resp.Messages, transcript.Cursor{Path: resp.Cursor.Path, Offset: resp.Cursor.Offset}, nil
}

// Behind reports whether the last read left records unread.
func (s *remoteSource) Behind() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.behind
}

// Background returns the agent's background jobs as of the last read; none
// for a log whose agent reports none.
func (s *remoteSource) Background() []model.BackgroundJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasBackground {
		return nil
	}
	return append([]model.BackgroundJob(nil), s.background...)
}

// Usage returns the log's usage so far; zero (stored by nobody) while the
// runner is away or for a log without usage.
func (s *remoteSource) Usage(ctx context.Context) (transcript.Usage, error) {
	u, _, err := s.usage(ctx, false)
	return u, err
}

// ExitUsage returns the usage and whether the agent's closing record is in.
// A runner that is away, or a log without one, gives up at once.
func (s *remoteSource) ExitUsage(ctx context.Context) (transcript.Usage, bool, error) {
	return s.usage(ctx, true)
}

func (s *remoteSource) usage(ctx context.Context, exit bool) (transcript.Usage, bool, error) {
	var resp runnerapi.TranscriptUsageResponse
	err := s.withHandle(ctx, func(rc *runnerConn, h string) error {
		return rc.call(ctx, runnerapi.PathTranscriptUsage, runnerapi.TranscriptUsageRequest{Handle: h, Exit: exit}, &resp)
	})
	if errors.Is(err, errRunnerAway) {
		return transcript.Usage{}, true, nil
	}
	if err != nil {
		return transcript.Usage{}, false, err
	}
	if !resp.Supported {
		return transcript.Usage{}, true, nil
	}
	return resp.Usage.Transcript(), resp.Closed, nil
}

// Close closes the log on the runner, if it is still there.
func (s *remoteSource) Close() error {
	s.mu.Lock()
	h := s.handle
	s.handle = ""
	s.mu.Unlock()
	rc := s.o.runnerConn(s.runnerID)
	if h == "" || rc == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return rc.call(ctx, runnerapi.PathTranscriptClose, runnerapi.HandleRequest{Handle: h}, nil)
}

// openRunnerTranscript is openTranscript for a run on a runner: it asks the
// runner for the agent's log until it is there or the run ends, following
// the agent's session id as the runner's terminal host reports it, and says
// once in the conversation when the log is late.
func (o *Orchestrator) openRunnerTranscript(ctx context.Context, task model.Task, run model.Run, ref transcript.RunRef) (transcript.Source, transcript.Cursor, error) {
	taskID, runID := task.ID, run.ID
	req := runnerapi.TranscriptOpenRequest{
		Ref: runnerapi.RunRef{
			AgentKind:       ref.AgentKind,
			AgentSessionID:  ref.AgentSessionID,
			RepoPath:        ref.RepoPath,
			Cwd:             ref.Cwd,
			PricingProvider: ref.PricingProvider,
		},
		Prompt:    task.Prompt,
		StartedAt: run.StartedAt,
		Since:     ref.Since,
	}
	located := false
	deadline := time.Now().Add(nativeTranscriptWait)
	interval := o.timing.transcriptPoll
	for {
		if rc := o.runnerConn(run.RunnerID); rc != nil {
			if !located {
				// Where on the runner the agent keeps its logs: its agent
				// user's or container's home, its Claude account's folder.
				located = o.locateRunnerLogs(ctx, task, run, &req.Ref)
			}
			var resp runnerapi.TranscriptOpenResponse
			err := rc.call(ctx, runnerapi.PathTranscriptOpen, req, &resp)
			switch {
			case err == nil && resp.Found:
				if resp.Session != "" {
					req.Ref.AgentSessionID = resp.Session
				}
				o.recordTranscript(ctx, taskID, runID, req.Ref.AgentSessionID, resp.Path)
				src := &remoteSource{o: o, runnerID: run.RunnerID, open: req, handle: resp.Handle}
				return src, transcript.Cursor{Path: resp.Cursor.Path, Offset: resp.Cursor.Offset}, nil
			case err != nil && ctx.Err() == nil:
				o.log.Debug("runner transcript open", "task", taskID, "runner", run.RunnerID, "err", err)
			}
			if o.hasPendingInitial(taskID) {
				// No log is due before the agent has its brief.
				deadline = time.Now().Add(nativeTranscriptWait)
			}
			if interval == o.timing.transcriptPoll && time.Now().After(deadline) {
				interval = o.timing.transcriptSlowPoll
				o.log.Info("native transcript not found yet on the runner; still looking",
					"task", taskID, "runner", run.RunnerID, "agent", ref.AgentKind, "session", req.Ref.AgentSessionID)
				o.timeline(ctx, taskID, runID, "transcript.missing", map[string]any{"session": req.Ref.AgentSessionID, "runner": run.RunnerID})
				o.appendStatusLine(ctx, taskID, runID, o.missingTranscriptNotice(taskID, ref.AgentKind))
			}
			if ref.PaneID != "" {
				if a, err := o.routeOf(run.Transport).status(ctx, ref.PaneID); err == nil {
					if sid := sessionID(*a); sid != "" && sid != req.Ref.AgentSessionID {
						req.Ref.AgentSessionID = sid
						o.log.Info("agent session id changed", "task", taskID, "session", sid)
						o.recordTranscript(ctx, taskID, runID, sid, "")
						continue
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, transcript.Cursor{}, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// locateRunnerLogs sets where on the runner a run's logs are: the home its
// agent reads and writes (an agent user's view, a container home, both under
// the runner's data directory) and a Claude run's account folder. It reports
// whether it could ask the runner.
func (o *Orchestrator) locateRunnerLogs(ctx context.Context, task model.Task, run model.Run, ref *runnerapi.RunRef) bool {
	h, legacy, err := o.launchHost(task)
	if err != nil {
		return false
	}
	if legacy {
		return true
	}
	ref.ACPLogDir = acpLogDir(h, run)
	ref.Home = h.forRun(run).readHome()
	dir, err := o.runnerClaudeConfigDir(ctx, h, task, run)
	if err != nil {
		return false
	}
	ref.ConfigDir = dir
	return true
}

// runnerRunHome is the home of a run on a runner when its task has one of its
// own, "" otherwise or when the runner is away.
func (o *Orchestrator) runnerRunHome(run model.Run) string {
	rc := o.runnerConn(run.RunnerID)
	if rc == nil || rc.facts == nil {
		return ""
	}
	return (&host{o: o, rc: rc}).forRun(run).home
}
