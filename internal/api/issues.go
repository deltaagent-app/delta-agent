package api

import (
	"net/http"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// --- issues ----------------------------------------------------------------

// issueBody is the create/update payload: the issue fields plus an optional
// project_id that wins over the header.
type issueBody struct {
	orchestrator.IssueInput
	ProjectID string `json:"project_id"`
}

func bodyProject(r *http.Request, fromBody string) string {
	if v := strings.TrimSpace(fromBody); v != "" {
		return v
	}
	return projectID(r)
}

// queryList splits a comma-separated query parameter, dropping empty items.
func queryList(r *http.Request, key string) []string {
	var out []string
	for _, v := range strings.Split(r.URL.Query().Get(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) handleListIssues(w http.ResponseWriter, r *http.Request) {
	f := store.IssueFilter{ProjectID: projectID(r), Labels: queryList(r, "label"), Query: r.URL.Query().Get("q")}
	for _, v := range queryList(r, "status") {
		f.Statuses = append(f.Statuses, model.IssueStatus(v))
	}
	for _, v := range queryList(r, "priority") {
		n, err := strconv.Atoi(v)
		if err != nil {
			s.writeCodedError(w, http.StatusBadRequest, "invalid_input", "priority must be 0-4")
			return
		}
		f.Priorities = append(f.Priorities, n)
	}
	for _, v := range queryList(r, "assignee") {
		if v == "none" {
			v = model.AssigneeNone
		}
		f.Assignees = append(f.Assignees, v)
	}
	switch parent := strings.TrimSpace(r.URL.Query().Get("parent_id")); parent {
	case "":
	case "none":
		f.TopLevel = true
	default:
		f.ParentID = parent
	}
	list, err := s.orch.ListIssues(r.Context(), f)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateIssue(w http.ResponseWriter, r *http.Request) {
	var in issueBody
	if !decode(w, r, &in) {
		return
	}
	project := bodyProject(r, in.ProjectID)
	if !s.projectAllowed(w, r, project) {
		return
	}
	issue, err := s.orch.CreateIssueAs(r.Context(), requestCaller(r), project, in.IssueInput)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, issue)
}

func (s *Server) handleGetIssue(w http.ResponseWriter, r *http.Request) {
	issue, err := s.orch.GetIssue(r.Context(), projectID(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleUpdateIssue(w http.ResponseWriter, r *http.Request) {
	var in issueBody
	if !decode(w, r, &in) {
		return
	}
	// The guard checked the issue the path names, read in the request's
	// project; a body that reads it in another project is checked too.
	project := bodyProject(r, in.ProjectID)
	if strings.TrimSpace(in.ProjectID) != "" && !s.projectAllowed(w, r, project) {
		return
	}
	issue, err := s.orch.UpdateIssueAs(r.Context(), requestCaller(r), project, r.PathValue("id"), in.IssueInput)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleDeleteIssue(w http.ResponseWriter, r *http.Request) {
	id, err := s.orch.DeleteIssue(r.Context(), projectID(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleMoveIssue(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.IssueMoveInput
	if !decode(w, r, &in) {
		return
	}
	issue, err := s.orch.MoveIssueAs(r.Context(), requestCaller(r), projectID(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleStartIssue(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CreateTaskInput
	if !decode(w, r, &in) {
		return
	}
	result, err := s.orch.StartIssueAs(r.Context(), requestCaller(r), projectID(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, result)
}

func (s *Server) handleAcceptIssue(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Status model.IssueStatus `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	issue, err := s.orch.AcceptIssue(r.Context(), projectID(r), r.PathValue("id"), in.Status)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleDismissIssue(w http.ResponseWriter, r *http.Request) {
	issue, err := s.orch.DismissIssue(r.Context(), projectID(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleLinkIssueTask(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TaskID string `json:"task_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	issue, err := s.orch.LinkIssueTaskAs(r.Context(), requestCaller(r), projectID(r), r.PathValue("id"), in.TaskID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleUnlinkIssueTask(w http.ResponseWriter, r *http.Request) {
	issue, err := s.orch.UnlinkIssueTask(r.Context(), projectID(r), r.PathValue("id"), r.PathValue("task_id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}

func (s *Server) handleIssueLabels(w http.ResponseWriter, r *http.Request) {
	labels, err := s.orch.IssueLabels(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"labels": labels})
}

func (s *Server) handleGetIssueSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.orch.IssueSettings(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleUpdateIssueSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Prefix string `json:"prefix"`
	}
	if !decode(w, r, &in) {
		return
	}
	settings, err := s.orch.SetIssueSettings(r.Context(), projectID(r), in.Prefix)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}

// --- saved views -------------------------------------------------------------

func (s *Server) handleListIssueViews(w http.ResponseWriter, r *http.Request) {
	views, err := s.orch.ListIssueViews(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"views": views})
}

func (s *Server) handleCreateIssueView(w http.ResponseWriter, r *http.Request) {
	var in struct {
		orchestrator.IssueViewInput
		ProjectID string `json:"project_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	project := bodyProject(r, in.ProjectID)
	if !s.projectAllowed(w, r, project) {
		return
	}
	view, err := s.orch.CreateIssueView(r.Context(), project, in.IssueViewInput)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleUpdateIssueView(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.IssueViewInput
	if !decode(w, r, &in) {
		return
	}
	view, err := s.orch.UpdateIssueView(r.Context(), projectID(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteIssueView(w http.ResponseWriter, r *http.Request) {
	if err := s.orch.DeleteIssueView(r.Context(), projectID(r), r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": r.PathValue("id")})
}

// --- external tracker ----------------------------------------------------------

func (s *Server) handleGetIssueTracker(w http.ResponseWriter, r *http.Request) {
	view, err := s.orch.GetIssueTracker(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handlePutIssueTracker(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.IssueTrackerInput
	if !decode(w, r, &in) {
		return
	}
	view, err := s.orch.SetIssueTracker(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteIssueTracker(w http.ResponseWriter, r *http.Request) {
	if err := s.orch.DeleteIssueTracker(r.Context(), projectID(r)); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleTestIssueTracker(w http.ResponseWriter, r *http.Request) {
	check, err := s.orch.TestIssueTracker(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, check)
}

func (s *Server) handleSyncIssueTracker(w http.ResponseWriter, r *http.Request) {
	res, err := s.orch.SyncIssueTracker(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddIssueComment(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.IssueCommentInput
	if !decode(w, r, &in) {
		return
	}
	issue, err := s.orch.AddIssueComment(r.Context(), projectID(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, issue)
}

func (s *Server) handleIssueExternal(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.IssueExternalInput
	if !decode(w, r, &in) {
		return
	}
	issue, err := s.orch.IssueExternalAction(r.Context(), projectID(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, issue)
}
