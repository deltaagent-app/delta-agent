package runner

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync"

	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The event stream (runnerapi.PathEvents): the destinations a
// container gateway refused, pushed to the server as they happen, so its
// timeline shows them at once instead of at its next container sweep. A
// gateway queues each one (runnerGateway.noteBlocked); whichever takes the
// queue first reports it, this stream or the gateway call of the server's
// sweep, so none is reported twice and none is lost while no stream is
// open.

// eventSignal wakes the open event streams. It has a mutex of its own: a
// gateway signals while it holds nothing, and a stream waits while it
// holds nothing.
type eventSignal struct {
	mu   sync.Mutex
	wake chan struct{}
}

// wait returns a channel closed at the next notify.
func (s *eventSignal) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wake == nil {
		s.wake = make(chan struct{})
	}
	return s.wake
}

// notify wakes every stream waiting.
func (s *eventSignal) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wake != nil {
		close(s.wake)
		s.wake = nil
	}
}

// pendingEvents is one gateway's queued destinations as events.
type pendingEvents struct {
	gw     *runnerGateway
	blocks []runnerapi.EgressBlock
}

// takeEvents hands over every open gateway's queued destinations, in the
// order of their keys.
func (r *Runner) takeEvents() []pendingEvents {
	r.ctr.mu.Lock()
	gws := make([]*runnerGateway, 0, len(r.ctr.gateways))
	for _, gw := range r.ctr.gateways {
		gws = append(gws, gw)
	}
	r.ctr.mu.Unlock()
	sort.Slice(gws, func(i, j int) bool { return gws[i].key < gws[j].key })
	var out []pendingEvents
	for _, gw := range gws {
		if blocks := gw.takePending(); len(blocks) > 0 {
			out = append(out, pendingEvents{gw: gw, blocks: blocks})
		}
	}
	return out
}

// events streams events to the server until it hangs up: one JSON
// runnerapi.Event a line, flushed as it is written. What it could not write
// goes back on its gateway's queue.
func (r *Runner) events(w http.ResponseWriter, req *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	enc := json.NewEncoder(w)
	for {
		// Waiting starts before the queues are read, so a destination
		// queued in between wakes the next round.
		wake := r.ctr.events.wait()
		batch := r.takeEvents()
		for i, p := range batch {
			for j, b := range p.blocks {
				err := enc.Encode(runnerapi.Event{Type: runnerapi.EventEgressBlocked, RunID: p.gw.key, Egress: &b})
				if err != nil {
					batch[i].blocks = p.blocks[j:]
					requeueEvents(batch[i:])
					return
				}
			}
		}
		if len(batch) > 0 && rc.Flush() != nil {
			// Written but maybe not sent: queued again, the server may
			// hear of one twice rather than never.
			requeueEvents(batch)
			return
		}
		select {
		case <-req.Context().Done():
			return
		case <-wake:
		}
	}
}

// requeueEvents puts back what a stream could not deliver.
func requeueEvents(batch []pendingEvents) {
	for _, p := range batch {
		p.gw.requeue(p.blocks)
	}
}
