package api

import (
	"net/http"
	"strconv"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func (s *Server) handleListThreads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if v := q.Get("archived"); v != "" && v != "true" && v != "false" {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "archived must be true or false")
		return
	}
	in := orchestrator.ThreadQuery{Q: q.Get("q"), Archived: q.Get("archived") == "true", Agent: q.Get("agent"), Cursor: q.Get("cursor")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "limit must be a positive number")
			return
		}
		in.Limit = n
	}
	list, err := s.orch.ListThreads(r.Context(), callerOf(r).threadOwner(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, list)
}

// handleHandleThread answers POST /api/threads/{id}/handled: the owner is done
// with one reply or failure the thread waits for, without acting on it.
func (s *Server) handleHandleThread(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Handle string `json:"handle"`
	}
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.HandleThread(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), in.Handle)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleReadThread answers POST /api/threads/{id}/read: the owner has the
// thread open in a visible window.
func (s *Server) handleReadThread(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Seq    int64 `json:"seq"`
		Opened bool  `json:"opened"`
	}
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.ReadThread(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), in.Seq, in.Opened)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleUnreadThread answers POST /api/threads/{id}/unread.
func (s *Server) handleUnreadThread(w http.ResponseWriter, r *http.Request) {
	t, err := s.orch.UnreadThread(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleGetThread(w http.ResponseWriter, r *http.Request) {
	view, err := s.orch.GetThread(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"))
	if err == nil {
		err = s.orch.DescribeThreadSources(r.Context(), callerOf(r).threadOwner(), view, sourceReader(r))
	}
	if err == nil {
		err = s.orch.DescribeThreadActions(r.Context(), callerOf(r).threadOwner(), view, sourceReader(r))
	}
	if err == nil {
		err = s.orch.DescribeThreadPlans(r.Context(), callerOf(r).threadOwner(), view, sourceReader(r))
	}
	if err == nil {
		err = s.orch.DescribeThreadFollowUps(r.Context(), callerOf(r).threadOwner(), view)
	}
	if err == nil {
		err = s.orch.DescribeThreadNotes(r.Context(), callerOf(r).threadOwner(), view, sourceReader(r))
	}
	if err == nil {
		err = s.orch.DescribeThreadAdvice(r.Context(), callerOf(r).threadOwner(), view, sourceReader(r))
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleCreateThread(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title   string `json:"title"`
		AgentID string `json:"agent_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.CreateThreadFor(r.Context(), callerOf(r).threadOwner(), in.Title, in.AgentID, sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handleUpdateThread(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadPatch
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.UpdateThread(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleDeleteThread answers DELETE /api/threads/{id}; notes=true also deletes
// the notes that were made in it.
func (s *Server) handleDeleteThread(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	notes := r.URL.Query().Get("notes")
	if notes != "" && notes != "true" && notes != "false" {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "notes must be true or false")
		return
	}
	if err := s.orch.DeleteThread(r.Context(), callerOf(r).threadOwner(), id, notes == "true"); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": id, "deleted": true})
}

func (s *Server) handleStartThreadTurn(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClientID     string `json:"client_id"`
		Content      string `json:"content"`
		ContinueTurn int64  `json:"continue_turn"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx := orchestrator.WithSourceReader(r.Context(), sourceReader(r))
	m, err := s.orch.StartThreadTurn(ctx, callerOf(r).threadOwner(), r.PathValue("id"), in.ClientID, in.Content, in.ContinueTurn)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleStopThreadTurn(w http.ResponseWriter, r *http.Request) {
	turn, err := strconv.ParseInt(r.PathValue("turn"), 10, 64)
	if err != nil || turn < 1 {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "turn must be a positive sequence number")
		return
	}
	var in struct {
		State   string `json:"state"`
		Content string `json:"content"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.State != "cancelled" || in.Content != "" {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "only cancellation is allowed")
		return
	}
	m, err := s.orch.StopThreadTurn(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), turn)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, m)
}

// maxProposalBody fits a full batch of proposals with JSON escaping.
const maxProposalBody = 2 << 20

// threadProposalResult is the outcome of one proposal of a batch: created
// or replayed with the issue as it is now, or failed with the error the
// route would answer for it alone.
type threadProposalResult struct {
	Key     string                `json:"key"`
	Outcome string                `json:"outcome"`
	Issue   *model.IssueRef       `json:"issue,omitempty"`
	Error   *threadProposalFailed `json:"error,omitempty"`
}

type threadProposalFailed struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// handleFileThreadProposals files the owner's selected briefs into one
// project's triage. Only the listed fields are accepted, so a status,
// source, assignee or transcript in the body is refused, not ignored. The
// caller's membership and role in the target are checked on every request,
// replays included.
func (s *Server) handleFileThreadProposals(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadProposalsInput
	if !decodeStrict(w, r, &in, maxProposalBody) {
		return
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	outcomes, err := s.orch.FileThreadProposals(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	results := make([]threadProposalResult, len(outcomes))
	for i, o := range outcomes {
		res := threadProposalResult{Key: o.Key, Outcome: "replayed"}
		switch {
		case o.Err != nil:
			code, _ := errorStatus(o.Err)
			res.Outcome, res.Error = "failed", &threadProposalFailed{Code: code, Message: o.Err.Error()}
		case o.Created:
			res.Outcome = "created"
		}
		if o.Err == nil && o.Issue != nil {
			res.Issue = &model.IssueRef{
				ID: o.Issue.ID, Identifier: o.Issue.Identifier, Title: o.Issue.Title,
				Status: o.Issue.Status, Priority: o.Issue.Priority,
			}
		}
		results[i] = res
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"project_id": in.ProjectID, "results": results})
}
