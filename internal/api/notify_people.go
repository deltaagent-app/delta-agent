package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

// --- each person's own notifications ---------------------------------

// personOf is who a personal view or setting is for: the signed-in account,
// or the operator (the operator token, or an instance without accounts).
func personOf(r *http.Request) orchestrator.Person {
	c := callerOf(r)
	if c.user == nil {
		return orchestrator.Person{}
	}
	return orchestrator.Person{UserID: c.user.ID, Admin: c.user.Role == userauth.RoleAdmin}
}

// handleMyNotifications answers GET /api/me/notifications.
func (s *Server) handleMyNotifications(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.signedInUser(w, r); !ok {
		return
	}
	prefs, err := s.orch.NotifyPrefs(r.Context(), personOf(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, prefs)
}

// handleUpdateMyNotifications answers PATCH /api/me/notifications.
func (s *Server) handleUpdateMyNotifications(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.signedInUser(w, r); !ok {
		return
	}
	var in orchestrator.NotifyPrefsPatch
	if !decode(w, r, &in) {
		return
	}
	prefs, err := s.orch.UpdateNotifyPrefs(r.Context(), personOf(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, prefs)
}

// handleWaiting answers GET /api/waiting: what waits on the person asking,
// in ?project_id= or across every project without one. The list of a person
// limited to some projects holds only those. An agent has no account to go
// by, so it asks as the operator would, about its own task's project only.
func (s *Server) handleWaiting(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project_id")
	if callerOf(r).task {
		project = projectID(r)
		if !s.projectAllowed(w, r, project) {
			return
		}
	}
	waiting, err := s.orch.WaitingOn(r.Context(), personOf(r), project)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, waiting)
}

// handleNotifications answers GET /api/notifications: the notification tray of
// the person asking, across every project they reach.
func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	tray, err := s.orch.NotificationsFor(r.Context(), personOf(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, tray)
}

// readNotificationsInput is the POST /api/notifications/read body: the entries
// that were read, each with the time it was shown with.
type readNotificationsInput struct {
	Items []orchestrator.NotificationRead `json:"items"`
}

// handleReadNotifications answers POST /api/notifications/read.
func (s *Server) handleReadNotifications(w http.ResponseWriter, r *http.Request) {
	var in readNotificationsInput
	if !decode(w, r, &in) {
		return
	}
	tray, err := s.orch.MarkNotificationsRead(r.Context(), personOf(r), in.Items)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, tray)
}

// handleTaskWatchers answers GET /api/tasks/{id}/watchers.
func (s *Server) handleTaskWatchers(w http.ResponseWriter, r *http.Request) {
	view, err := s.orch.TaskWatchers(r.Context(), personOf(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

// handleWatchTask answers PUT (watch) and DELETE (stop watching)
// /api/tasks/{id}/watch for the signed-in person.
func (s *Server) handleWatchTask(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.signedInUser(w, r); !ok {
		return
	}
	view, err := s.orch.WatchTask(r.Context(), personOf(r), r.PathValue("id"), r.Method == http.MethodPut)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}
