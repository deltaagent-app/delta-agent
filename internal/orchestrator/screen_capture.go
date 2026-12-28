package orchestrator

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// Screen captures.
//
// A task stuck on a screen Delta Agent cannot read (a dialog the parser does not
// recognise, a status it reads wrong) is most often a CLI release that drew
// it differently. What fixes it is that screen, exactly as the agent drew
// it: internal/prompt's tests run on such captures (testdata/*.ansi). GET
// /api/tasks/{id}/screen-capture returns the screen of the task's latest run
// with its ANSI styling, the agent's version against the range Delta Agent was
// tested with, and what the parser made of it, for the person to attach to a
// bug report. It only reads, and masks the screen like the terminal view.

// ScreenCaptureFormat names the capture's layout, so a later Delta Agent can
// still read an old report.
const ScreenCaptureFormat = "platform-screen-capture/1"

// ScreenCapture is GET /api/tasks/{id}/screen-capture.
type ScreenCapture struct {
	Format     string    `json:"format"`
	CapturedAt time.Time `json:"captured_at"`
	TaskID     string    `json:"task_id"`
	RunID      string    `json:"run_id"`
	// TaskStatus is the task's status, and AgentStatus the runtime's last
	// report of the agent (idle, working, blocked, done or unknown).
	TaskStatus  model.TaskStatus `json:"task_status"`
	AgentStatus string           `json:"agent_status,omitempty"`
	AgentKind   string           `json:"agent_kind"`
	// AgentVersion and AgentCompat are the run's (agentversion.go); Tested
	// is the range this Delta Agent was tested with.
	AgentVersion string                   `json:"agent_version,omitempty"`
	AgentCompat  string                   `json:"agent_compat,omitempty"`
	Tested       *model.AgentVersionRange `json:"tested,omitempty"`
	// PlatformVersion, OS and Arch are this server's.
	PlatformVersion string `json:"platform_version,omitempty"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	// Runtime is where the agent runs: "herdr", "direct" (the built-in
	// terminal host) or "runner".
	Runtime string `json:"runtime"`
	// Recognised reports whether the dialog parser read a dialog on this
	// screen; DialogTitle is its title when it did.
	Recognised  bool   `json:"recognised"`
	DialogTitle string `json:"dialog_title,omitempty"`
	// Screen is the visible screen with ANSI styling, as the parser reads
	// it; Plain is the same without styling.
	Screen string `json:"screen"`
	Plain  string `json:"plain"`
}

// CaptureScreen reads the screen of taskID's latest run for a bug report.
func (o *Orchestrator) CaptureScreen(ctx context.Context, taskID string) (*ScreenCapture, error) {
	if o.client() == nil {
		return nil, ErrUnavailable
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.PaneID == "" {
		return nil, fmt.Errorf("%w: task has no pane", ErrNotFound)
	}
	if run.EndedAt != nil {
		return nil, fmt.Errorf("%w: the task's agent is no longer running", ErrConflict)
	}
	if !o.runOnCurrentRuntime(*run) {
		return nil, o.foreignRunError(*run)
	}
	raw, err := o.readScreen(ctx, run.PaneID)
	if err != nil {
		return nil, err
	}
	if o.maskBlocked(ctx, task.ProjectID) {
		return nil, fmt.Errorf("%w: the screen cannot be masked before it opens", ErrSecretsLocked)
	}
	masker := o.maskerFor(ctx, task.ProjectID)
	screen, plain := captureMasked(masker.Mask, raw)

	out := &ScreenCapture{
		Format:          ScreenCaptureFormat,
		CapturedAt:      time.Now().UTC(),
		TaskID:          task.ID,
		RunID:           run.ID,
		TaskStatus:      task.Status,
		AgentKind:       run.AgentKind,
		AgentVersion:    run.AgentVersion,
		AgentCompat:     run.AgentCompat,
		PlatformVersion: o.build.Version,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		Runtime:         o.runRuntimeName(*run),
		Screen:          screen,
		Plain:           plain,
	}
	if r, ok := agentcheck.RangeFor(run.AgentKind); ok {
		out.Tested = &model.AgentVersionRange{Min: r.Min, Verified: r.Verified}
	}
	o.mu.Lock()
	if cur, ok := o.active[taskID]; ok && cur.run.ID == run.ID {
		out.AgentStatus = cur.lastStatus
		if out.AgentVersion == "" {
			out.AgentVersion, out.AgentCompat = cur.run.AgentVersion, cur.run.AgentCompat
		}
	}
	o.mu.Unlock()
	if d := prompt.Parse(run.AgentKind, raw); d != nil {
		out.Recognised = true
		out.DialogTitle = masker.Mask(d.Title)
	}
	o.timeline(ctx, taskID, run.ID, "screen.captured", map[string]any{
		"agent": run.AgentKind, "agent_version": out.AgentVersion, "recognised": out.Recognised,
	})
	return out, nil
}

// captureMasked masks a screen capture: the styled screen and its plain
// text. Styling can split a secret on the screen into pieces no mask
// matches, so when the plain text held one, the styled screen is given up
// for the masked plain text.
func captureMasked(mask func(string) string, raw string) (screen, plain string) {
	text := prompt.Plain(raw)
	plain = mask(text)
	if plain != text {
		return plain, plain
	}
	return mask(raw), plain
}

// runRuntimeName says where run's agent runs.
func (o *Orchestrator) runRuntimeName(run model.Run) string {
	switch {
	case run.RunnerID != "":
		return "runner"
	case o.conf().Runtime.Direct():
		return "direct"
	default:
		return "herdr"
	}
}
