package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"deltaagent.app/delta-agent/internal/herdr"
)

// The terminal size bounds the built-in host's pane.set_size enforces
// (termhost.MinRows, MaxRows, MinCols, MaxCols). The orchestrator never
// imports the host, so they are repeated here; a test in internal/api keeps
// the two in step.
const (
	TerminalMinRows = 10
	TerminalMaxRows = 500
	TerminalMinCols = 40
	TerminalMaxCols = 1000
)

// ErrResizeUnsupported means the runtime cannot set a pane's size: herdr
// answers pane.set_size with unknown_method, and only Delta Agent's built-in
// terminal host serves it.
var ErrResizeUnsupported = errors.New("resize unsupported")

// TerminalSize is a pane's terminal size in character cells.
type TerminalSize struct {
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

// SetTerminalSize resizes the pane of the task's latest run so a client that
// shows it can match its own size, and returns the size the pane now has.
// The pane has one size, so the last client to set it wins.
func (o *Orchestrator) SetTerminalSize(ctx context.Context, taskID string, size TerminalSize) (TerminalSize, error) {
	if size.Rows < TerminalMinRows || size.Rows > TerminalMaxRows ||
		size.Cols < TerminalMinCols || size.Cols > TerminalMaxCols {
		return TerminalSize{}, fmt.Errorf("%w: rows must be %d to %d and cols %d to %d, got %dx%d",
			ErrInvalid, TerminalMinRows, TerminalMaxRows, TerminalMinCols, TerminalMaxCols, size.Rows, size.Cols)
	}
	if o.client() == nil {
		return TerminalSize{}, ErrUnavailable
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return TerminalSize{}, err
	}
	if run == nil || run.PaneID == "" {
		return TerminalSize{}, fmt.Errorf("%w: task has no pane", ErrNotFound)
	}
	if !o.runOnCurrentRuntime(*run) {
		return TerminalSize{}, o.foreignRunError(*run)
	}
	got, err := o.client().PaneSetSize(ctx, run.PaneID, herdr.PaneSize{Rows: size.Rows, Cols: size.Cols})
	if herdr.IsCode(err, "unknown_method") {
		return TerminalSize{}, fmt.Errorf("%w: only the built-in terminal host can resize a pane; herdr cannot", ErrResizeUnsupported)
	}
	if err != nil {
		return TerminalSize{}, err
	}
	return TerminalSize{Rows: got.Rows, Cols: got.Cols}, nil
}
