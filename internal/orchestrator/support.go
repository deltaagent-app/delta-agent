package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"deltaagent.app/delta-agent/internal/bugreport"
)

// What a bug report bundle (internal/bugreport) reads from the orchestrator:
// a task's record and timeline, and which settings Settings stored. The
// bundle itself is assembled by the API (Report a problem) and by
// `delta-agent bug-report`.

// MaskCredentialShapes replaces text shaped like a well-known credential
// with a label naming its kind (redact_shapes.go). It needs no secrets key,
// so `delta-agent bug-report` masks with it while the server is down.
func MaskCredentialShapes(s string) string { return maskTokenShapes(s) }

// SupportTask reads what a bug report holds of a task: the task, its runs,
// its latest events and, with text, its messages, masked like everything the
// server serves from a task.
func (o *Orchestrator) SupportTask(ctx context.Context, taskID string, text bool) (*bugreport.Task, error) {
	t, err := bugreport.ReadTask(ctx, o.st, taskID, text, o.maskerForTask(ctx, taskID).Mask)
	if errors.Is(err, bugreport.ErrTaskNotFound) {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	return t, err
}

// SettingOverrideKeys lists the configuration keys Settings stored over
// config.toml, in order.
func (o *Orchestrator) SettingOverrideKeys(ctx context.Context) ([]string, error) {
	rows, err := o.st.ListSettingOverrides(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Key)
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}
