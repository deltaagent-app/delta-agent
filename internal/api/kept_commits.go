package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The commits of a sandboxed task that were kept apart from its branch
// (orchestrator/kept_commits.go).

func (s *Server) handleKeptCommits(w http.ResponseWriter, r *http.Request) {
	out, err := s.orch.KeptCommits(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleKeptCommitDiff(w http.ResponseWriter, r *http.Request) {
	out, err := s.orch.KeptCommitDiff(r.Context(), r.PathValue("id"), r.PathValue("commit"), r.URL.Query().Get("tip"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleSettleKeptCommit carries out a person's choice: use it, or drop it.
func (s *Server) handleSettleKeptCommit(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.KeptCommitInput
	if !decode(w, r, &in) {
		return
	}
	out, err := s.orch.SettleKeptCommit(r.Context(), requestCaller(r), r.PathValue("id"), r.PathValue("commit"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}
