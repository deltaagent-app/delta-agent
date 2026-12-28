package api

import (
	"net/http"
	"strconv"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Reports of a private Agent thread: human-only (the /api/threads/** gate)
// and owner-only, as the thread itself. Every handler reads the owner from
// the caller; another person's report answers 404, as their thread does.

// reportCtx carries the caller as a Work sources reader: a report's basis
// is re-checked for them as the thread's turns are.
func reportCtx(r *http.Request) *http.Request {
	return r.WithContext(orchestrator.WithSourceReader(r.Context(), sourceReader(r)))
}

func (s *Server) handleListThreadReports(w http.ResponseWriter, r *http.Request) {
	reports, err := s.orch.ListReports(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"reports": reports})
}

func (s *Server) handleCreateThreadReport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClientID string `json:"client_id"`
	}
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	r = reportCtx(r)
	v, created, err := s.orch.CreateReport(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), in.ClientID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeJSON(w, status, v)
}

func (s *Server) handleGetThreadReport(w http.ResponseWriter, r *http.Request) {
	revision := 0
	if raw := r.URL.Query().Get("revision"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "revision must be a positive number")
			return
		}
		revision = n
	}
	r = reportCtx(r)
	v, err := s.orch.GetReport(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("report"), revision)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteThreadReport(w http.ResponseWriter, r *http.Request) {
	report := r.PathValue("report")
	if err := s.orch.DeleteReport(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), report); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": report, "deleted": true})
}

func (s *Server) handleStartThreadReportJob(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ReportJobInput
	if !decodeStrict(w, r, &in, 32<<10) {
		return
	}
	r = reportCtx(r)
	v, err := s.orch.StartReportJob(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("report"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// handleStopThreadReportJob answers PUT .../job with {"state":"cancelled"}:
// it stops the running job, or takes a failed one's notice off the report.
func (s *Server) handleStopThreadReportJob(w http.ResponseWriter, r *http.Request) {
	var in struct {
		State string `json:"state"`
	}
	if !decodeStrict(w, r, &in, 1<<10) {
		return
	}
	if in.State != "cancelled" {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "only cancellation is allowed")
		return
	}
	r = reportCtx(r)
	v, err := s.orch.StopReportJob(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("report"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// maxReportBody fits a 64 KiB section with JSON escaping.
const maxReportBody = 512 << 10

func (s *Server) handleReviseThreadReport(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ReportReviseInput
	if !decodeStrict(w, r, &in, maxReportBody) {
		return
	}
	r = reportCtx(r)
	v, changed, err := s.orch.ReviseReport(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("report"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	status := http.StatusOK
	if changed {
		status = http.StatusCreated
	}
	s.writeJSON(w, status, v)
}
