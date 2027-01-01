package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

// What a sandboxed task asks a person (orchestrator/sandbox_questions.go).

// handleAnswerSandboxQuestion carries out a person's answer. Who works on the
// project answers for a task; its list of hosts is an admin's.
func (s *Server) handleAnswerSandboxQuestion(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SandboxAnswerInput
	if !decode(w, r, &in) {
		return
	}
	in.Admin = callerOf(r).role() == userauth.RoleAdmin
	out, err := s.orch.AnswerSandboxQuestion(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleRequestTaskPush asks for a push of the calling task's own branch.
func (s *Server) handleRequestTaskPush(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.orch.RequestTaskPush(r.Context(), r.PathValue("id"), in.Reason)
	if err != nil {
		s.writeError(w, err)
		return
	}
	status := http.StatusOK
	if out.Status == orchestrator.PushAsked {
		status = http.StatusAccepted
	}
	s.writeJSON(w, status, out)
}
