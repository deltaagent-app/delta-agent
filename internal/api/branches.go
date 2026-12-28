package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// handleListBranches reports the project's local branches and worktrees
// compared with a base branch (?base=, the repository default when empty).
func (s *Server) handleListBranches(w http.ResponseWriter, r *http.Request) {
	report, err := s.orch.ProjectBranches(r.Context(), projectID(r), strings.TrimSpace(r.URL.Query().Get("base")))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, report)
}

// handleMergeBranch merges a project branch into its base. A human gate.
func (s *Server) handleMergeBranch(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.BranchMergeInput
	if !decode(w, r, &in) {
		return
	}
	if in.ProjectID == "" {
		in.ProjectID = projectID(r)
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	res, err := s.orch.MergeBranch(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleBranchPullRequestTarget reports the remote, detected provider and
// installed CLIs (on the repository's machine: ?runner_id= names a remote
// runner) for a project branch's request. Read-only.
func (s *Server) handleBranchPullRequestTarget(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	target, err := s.orch.BranchPullRequestTarget(r.Context(), projectID(r),
		q.Get("runner_id"), q.Get("repo"), q.Get("branch"), q.Get("base"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, target)
}

// handleBranchPullRequest pushes a project branch and opens a pull or merge
// request. A human gate.
func (s *Server) handleBranchPullRequest(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.BranchPullRequestInput
	if !decode(w, r, &in) {
		return
	}
	if in.ProjectID == "" {
		in.ProjectID = projectID(r)
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	pr, err := s.orch.OpenBranchPullRequest(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, pr)
}

// handleCleanupBranch removes a branch's worktree and/or deletes the branch.
// A human gate.
func (s *Server) handleCleanupBranch(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.BranchCleanupInput
	if !decode(w, r, &in) {
		return
	}
	if in.ProjectID == "" {
		in.ProjectID = projectID(r)
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	res, err := s.orch.CleanupBranch(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleCleanupMergedBranches cleans up the merged branches and worktrees the
// human picked, skipping any a task still works on. A human gate.
func (s *Server) handleCleanupMergedBranches(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.BranchCleanupMergedInput
	if !decode(w, r, &in) {
		return
	}
	if in.ProjectID == "" {
		in.ProjectID = projectID(r)
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	res, err := s.orch.CleanupMergedBranches(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleTaskBranch reports the branch a task worked on and its merge state.
func (s *Server) handleTaskBranch(w http.ResponseWriter, r *http.Request) {
	res, err := s.orch.TaskBranch(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}
