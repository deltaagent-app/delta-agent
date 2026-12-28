package transcript

import (
	"sort"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// BackgroundReader is implemented by sources that follow the background work
// an agent starts: Claude's background Bash commands, monitors and async
// subagents, Codex's unified-exec processes that outlive their call,
// OpenCode's background shells, and Antigravity CLI's background tasks,
// schedules and subagents. Background reflects every record Read has consumed
// so far, so the tailer asks for it after each Read.
type BackgroundReader interface {
	Background() []model.BackgroundJob
}

var (
	_ BackgroundReader = (*claudeSource)(nil)
	_ BackgroundReader = (*codexSource)(nil)
	_ BackgroundReader = (*opencodeV2Source)(nil)
	_ BackgroundReader = (*agySource)(nil)
)

// maxTrackedCalls bounds the tool calls a tracker remembers while it waits for
// their results. Results normally follow their call within a few records; the
// cap only matters for a malformed log that never answers its calls.
const maxTrackedCalls = 512

// backgroundTracker follows job starts and ends as records are parsed. A job
// whose end was seen first (records can be logged out of order) is never
// started afterwards.
type backgroundTracker struct {
	mu      sync.Mutex
	running map[string]trackedJob
	ended   map[string]struct{}
}

type trackedJob struct {
	job model.BackgroundJob
	// expires is when the agent itself stops the job (a Claude monitor's
	// timeout). Zero means it runs until it ends or is stopped.
	expires time.Time
}

func (t *backgroundTracker) start(job model.BackgroundJob, expires time.Time) {
	job.ID = strings.TrimSpace(job.ID)
	if job.ID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, done := t.ended[job.ID]; done {
		return
	}
	if t.running == nil {
		t.running = make(map[string]trackedJob)
	}
	if prev, ok := t.running[job.ID]; ok {
		// A later sighting of a job already known (a Codex poll) only fills
		// in what the first one lacked.
		if prev.job.Command == "" {
			prev.job.Command = job.Command
		}
		if prev.job.Description == "" {
			prev.job.Description = job.Description
		}
		t.running[job.ID] = prev
		return
	}
	t.running[job.ID] = trackedJob{job: job, expires: expires}
}

// restart starts a job whose id ended before: a finished subagent goes on
// under its own id when it gets another message.
func (t *backgroundTracker) restart(job model.BackgroundJob) {
	t.mu.Lock()
	delete(t.ended, strings.TrimSpace(job.ID))
	t.mu.Unlock()
	t.start(job, time.Time{})
}

func (t *backgroundTracker) end(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.running, id)
	if t.ended == nil {
		t.ended = make(map[string]struct{})
	}
	t.ended[id] = struct{}{}
}

// known reports whether id was already started or ended.
func (t *backgroundTracker) known(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.running[id]; ok {
		return true
	}
	_, ok := t.ended[id]
	return ok
}

func (t *backgroundTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running = nil
	t.ended = nil
}

// jobs returns the running jobs oldest first. Jobs past their expiry are left
// out: the agent has stopped them even if no end record was written.
func (t *backgroundTracker) jobs(now time.Time) []model.BackgroundJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.running) == 0 {
		return nil
	}
	out := make([]model.BackgroundJob, 0, len(t.running))
	for _, tj := range t.running {
		if !tj.expires.IsZero() && !now.Before(tj.expires) {
			continue
		}
		out = append(out, tj.job)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}
