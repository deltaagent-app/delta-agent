package orchestrator

import (
	"context"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// dbWatchInterval is how often the server checks whether another process
// committed to its database.
const dbWatchInterval = 10 * time.Second

// dbWatch tracks writes to delta-agent.db that did not come through the server.
// An agent running as the operator's user can open the database
// itself and mark a task done or accept a triage issue without any of the
// API's human gates. The server cannot stop a process with the same rights
// from writing the file; running agents as a separate user ([agent_user])
// is what closes it. Without that, the server at least notices: SQLite's
// data_version moves only for commits by other connections, and the store's
// single connection never changes, so any movement is an outside write.
type dbWatch struct {
	mu   sync.Mutex
	have bool
	base int64
	seen model.ExternalDBWrites
}

func (o *Orchestrator) startDBWatch() {
	if o.st == nil {
		return
	}
	// The baseline comes first, so a write right after start is caught.
	o.CheckExternalDBWrites(o.schedCtx)
	go func() {
		t := time.NewTicker(dbWatchInterval)
		defer t.Stop()
		for {
			select {
			case <-o.schedCtx.Done():
				return
			case <-t.C:
				o.CheckExternalDBWrites(o.schedCtx)
			}
		}
	}()
}

// CheckExternalDBWrites runs one check and reports whether the database
// changed outside the server since the previous one. A change is logged and
// tells every client to refetch, since the outside write sent no
// notification of its own. The loop calls it; tests call it directly.
func (o *Orchestrator) CheckExternalDBWrites(ctx context.Context) bool {
	v, err := o.st.DataVersion(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Debug("db watch: data_version", "err", err)
		}
		return false
	}
	w := &o.dbWatch
	w.mu.Lock()
	changed := w.have && v != w.base
	w.have, w.base = true, v
	if changed {
		now := time.Now().UTC()
		if w.seen.Count == 0 {
			w.seen.First = now
		}
		w.seen.Count++
		w.seen.Last = now
	}
	count := w.seen.Count
	w.mu.Unlock()
	if !changed {
		return false
	}
	o.log.Warn("database changed outside the server: something wrote the database directly, bypassing the API",
		"db", o.conf().Server.DB, "times", count,
		"hint", "set [agent_user] so agents cannot open the database")
	o.bus.Publish(events.Event{Type: events.Resync})
	return true
}

// ExternalDBWrites reports the outside writes seen since start, or nil when
// there were none.
func (o *Orchestrator) ExternalDBWrites() *model.ExternalDBWrites {
	w := &o.dbWatch
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen.Count == 0 {
		return nil
	}
	seen := w.seen
	return &seen
}
