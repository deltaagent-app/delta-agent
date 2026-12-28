package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// taskFilterFromQuery builds the shared task list/counts filter from the
// request's query string and selected project. List and counts read the same
// fields, so a segment count always matches the rows a list would return.
func taskFilterFromQuery(r *http.Request, statuses []model.TaskStatus) store.TaskFilter {
	q := r.URL.Query()
	return store.TaskFilter{
		Statuses:  statuses,
		ProjectID: projectID(r),
		RepoPath:  q.Get("repo"),
		ProfileID: q.Get("profile_id"),
		AgentKind: q.Get("agent_kind"),
		Query:     q.Get("q"),
		Oldest:    q.Get("sort") == "asc",
		Question:  q.Get("question") == "true",
	}
}

// taskListFilter adds paging and ordering to the shared filter. A limit past
// 500 falls back to the default of 100, as the list endpoint always has.
func taskListFilter(r *http.Request, statuses []model.TaskStatus) store.TaskFilter {
	f := taskFilterFromQuery(r, statuses)
	// "In review" lists what a person has to review. The answer to a question
	// is not that; the filter for questions lists it in any status.
	f.ToReview = len(statuses) > 0 && !f.Question
	limit := queryInt(r, "limit", 100)
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	f.Limit = limit
	f.Offset = queryInt(r, "offset", 0)
	return f
}
