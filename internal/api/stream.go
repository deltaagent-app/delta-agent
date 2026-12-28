package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
)

// EventReady is the first frame of every stream. The browser saves its id
// for reconnects but does not dispatch it to application listeners.
const EventReady = "ready"

// EventResync is a synthetic frame the API emits itself when a client
// reconnects with a last event id. It means "refetch everything": the bus is a
// thin notification channel with no replay log, so a gap can only be repaired
// by a full read. The orchestrator publishes the same type through the bus
// after a write to the database from outside the server.
const EventResync = string(events.Resync)

// ServerEvent is the JSON payload of API-generated SSE frames.
type ServerEvent struct {
	Type string `json:"type"`
}

// handleStream is a thin SSE channel. Frames carry only IDs, so a reconnecting
// client converges by refetching rather than by replaying a log.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	// A stream opened on a kept-alive connection after shutdown began would
	// hold Shutdown just like one opened before it.
	select {
	case <-s.streamsDone:
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "server is shutting down")
		return
	default:
	}

	// Subscribe before the first frame is flushed so no event published while
	// the client is still reading headers is lost.
	ch, unsubscribe := s.orch.Bus().Subscribe()
	defer unsubscribe()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	s.writeServerEvent(w, flusher, EventReady)
	// A reconnect carries the id of the last frame the client saw. Rather than
	// pretending the gap can be replayed, tell it to refetch state and reload
	// the conversation from zero.
	if wantsResync(r) {
		s.writeServerEvent(w, flusher, EventResync)
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.streamsDone:
			// The server is shutting down. Returning ends the response, the
			// connection goes idle and Shutdown closes it; the browser's
			// EventSource reconnects once a server listens again.
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if ev.Type == events.ThreadUpdated || ev.Type == events.AgentScheduleRun || ev.Type == events.AgentWaiting {
				// Pin the audience at subscribe time and check it again on
				// delivery. A revoked session, or an open installation that
				// now requires sign-in, must not keep receiving private ids.
				if ev.ThreadOwner == "" || callerOf(r).threadOwner() != ev.ThreadOwner {
					continue
				}
				current, ok, err := s.identify(r)
				if err != nil || !ok || current.threadOwner() != ev.ThreadOwner {
					return
				}
			}
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			s.writeSSE(w, flusher, string(ev.Type), payload)
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

// wantsResync reports whether this stream is a reconnect: either the standard
// Last-Event-ID header or the query-parameter form older clients used.
func wantsResync(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("Last-Event-ID")) != "" {
		return true
	}
	return strings.TrimSpace(r.URL.Query().Get("last_event_id")) != ""
}

func (s *Server) writeServerEvent(w http.ResponseWriter, f http.Flusher, typ string) {
	payload, err := json.Marshal(ServerEvent{Type: typ})
	if err != nil {
		return
	}
	s.writeSSE(w, f, typ, payload)
}

// writeSSE frames one event with the next server-wide monotonic id. The id
// line must precede the event line so clients can persist it before dispatch.
func (s *Server) writeSSE(w http.ResponseWriter, f http.Flusher, event string, payload []byte) {
	id := s.sseID.Add(1)
	fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", id, event, payload)
	f.Flush()
}
