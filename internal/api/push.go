package api

import (
	"mime"
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

func init() {
	// The PWA manifest (web/public/manifest.webmanifest) is served from the
	// embedded build; Go's built-in table does not know the extension.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// --- push devices and held notifications -----------------------------------

func (s *Server) handlePushInfo(w http.ResponseWriter, r *http.Request) {
	info, err := s.orch.PushInfo(r.Context(), personOf(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, info)
}

// handleSubscribePush registers this browser's push subscription. The page
// origin comes from the request's Origin header, never from the body.
func (s *Server) handleSubscribePush(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PushSubscribeInput
	if !decode(w, r, &in) {
		return
	}
	in.Origin = r.Header.Get("Origin")
	device, created, err := s.orch.SubscribePush(r.Context(), personOf(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeJSON(w, status, device)
}

func (s *Server) handleUpdatePushDevice(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PushDevicePatch
	if !decode(w, r, &in) {
		return
	}
	device, err := s.orch.UpdatePushDevice(r.Context(), personOf(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, device)
}

func (s *Server) handleDeletePushDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.orch.DeletePushDevice(r.Context(), personOf(r), r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTestPushDevice(w http.ResponseWriter, r *http.Request) {
	result, err := s.orch.TestPushDevice(r.Context(), personOf(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleHeldNotifications(w http.ResponseWriter, r *http.Request) {
	held, err := s.orch.HeldNotifications(r.Context(), personOf(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, held)
}

// handleDesktopAlert tells a Delta Agent tab whether to raise its browser
// notification about ?event= of ?task_id= (else a task of ?project_id=) now.
// Without an account: [ui] notifications, the desktop project filter and
// quiet hours, as for herdr's popup. A signed-in person's tab follows their
// own preferences, and only alerts about a task that concerns them.
func (s *Server) handleDesktopAlert(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.writeJSON(w, http.StatusOK,
		s.orch.DesktopAlertFor(r.Context(), personOf(r), q.Get("project_id"), q.Get("task_id"), q.Get("event")))
}

// releaseHeldInput is the optional POST /api/notifications/held/release
// body; an empty channel releases every channel.
type releaseHeldInput struct {
	Channel string `json:"channel"`
}

func (s *Server) handleReleaseHeld(w http.ResponseWriter, r *http.Request) {
	var in releaseHeldInput
	if !decode(w, r, &in) {
		return
	}
	n, err := s.orch.ReleaseHeld(r.Context(), personOf(r), in.Channel)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]int{"released": n})
}
