package orchestrator

import (
	"context"
	"time"
)

// InvokingTask is the task whose agent ran the command that started this
// server, as its environment named it.
type InvokingTask struct {
	ID string
	// Scope is the systemd scope its run is in; empty where runs have none.
	Scope string
}

// muteForeignDesktop keeps this server off the desktop when a task of another
// Delta Agent started it: an agent that tries Delta Agent out runs a server of
// its own, whose tasks are nobody's to answer, and its popups look just like
// the real ones. Everything else works as usual, an open tab's alert and push
// included. A server its own task restarted stays as loud as it was.
func (o *Orchestrator) muteForeignDesktop(by InvokingTask) {
	if by.ID == "" || o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if o.ownsInvokingTask(ctx, by) {
		return
	}
	o.desktopMuted = true
	o.log.Info("no desktop notifications: a task of another Delta Agent started this server", "task", by.ID)
}

// ownsInvokingTask reports whether the task runs on this server's data
// directory. Its scope's mark tells, which a copy of the data directory does
// not own; a run without a scope is known by the database alone.
func (o *Orchestrator) ownsInvokingTask(ctx context.Context, by InvokingTask) bool {
	task, err := o.st.GetTask(ctx, by.ID)
	if err != nil {
		// Only a task that is not there is another server's.
		return !isStoreNotFound(err)
	}
	if task == nil {
		return false
	}
	return by.Scope == "" || o.ownsScope(ctx, o.localHost(), by.ID, by.Scope)
}
