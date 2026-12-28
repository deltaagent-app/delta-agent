package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- worktrees -------------------------------------------------------------

func (s *Server) handleTaskDiff(w http.ResponseWriter, r *http.Request) {
	diff, err := s.orch.TaskDiff(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, diff)
}

func (s *Server) handleMerge(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.MergeInput
	// An empty body merges into the task's own base; decode tolerates EOF.
	if !decode(w, r, &in) {
		return
	}
	res, err := s.orch.MergeTaskInto(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCleanup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Force bool `json:"force"`
	}
	// An empty body is a normal cleanup request; decode tolerates EOF.
	if !decode(w, r, &body) {
		return
	}
	res, err := s.orch.CleanupTask(r.Context(), r.PathValue("id"), body.Force)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handlePullRequestTarget reports the remote, the detected provider and the
// installed CLIs for a worktree task's request. Read-only: nothing is pushed.
func (s *Server) handlePullRequestTarget(w http.ResponseWriter, r *http.Request) {
	target, err := s.orch.PullRequestTarget(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, target)
}

// handlePullRequest pushes a worktree task's branch and opens a GitHub pull
// request (gh), a GitLab merge request (glab) or an Azure DevOps pull request
// (az). It is a human gate; agents are told never to call it.
func (s *Server) handlePullRequest(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PullRequestInput
	if !decode(w, r, &in) {
		return
	}
	pr, err := s.orch.OpenPullRequest(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleFollowup(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.FollowupInput
	if !decode(w, r, &in) {
		return
	}
	view, err := s.orch.FollowUpAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, view)
}

// --- templates -------------------------------------------------------------

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	templates, err := s.orch.ListTemplates(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"templates": templates})
}

func (s *Server) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.orch.GetTemplate(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.TemplateInput
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.CreateTemplateAs(r.Context(), requestCaller(r), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.TemplateInput
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.UpdateTemplateAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteTemplateAs(r.Context(), requestCaller(r), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// --- search and queue ------------------------------------------------------

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	res, err := s.orch.Search(r.Context(), projectID(r), r.URL.Query().Get("q"), queryInt(r, "limit", 20))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleQueueOrder reorders queued tasks within their priority band and
// answers with the queue in its new admission order.
func (s *Server) handleQueueOrder(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.QueueOrderInput
	if !decode(w, r, &in) {
		return
	}
	tasks, err := s.orch.ReorderQueue(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if tasks == nil {
		tasks = []model.TaskSummary{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.orch.Queue(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if tasks == nil {
		tasks = []model.TaskSummary{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}
