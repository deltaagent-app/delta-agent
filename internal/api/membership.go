package api

import (
	"errors"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Project membership. An admin can limit an operator or viewer to
// some projects, each with its own role (never above the account's). Such a
// person reaches the work of those projects only: their tasks and
// conversations, files, issues, artifacts, library and automations. What
// holds no project's work (agents, settings, runners, the names of
// connections) stays readable as the account's role allows, and what reads
// or acts across every project is refused.
//
// An agent is limited the same way, always and to one project: its run
// token reaches its own task's. Without that, a person limited to
// Atlas could start an agent there and read Borealis through its token.
//
// The guard finds the project of every request a limited caller sends
// through projectScopes, then applies the role held there. A route the
// table does not name is refused, so a new route stays closed to them
// until it is classified; TestProjectScopesCoverEveryRoute keeps every
// route that is not an admin's, or that an agent may call, in the table.

// scopeKind says where a route finds the project it reads or acts in.
type scopeKind int

const (
	// scopeNone: the route holds no project's work. The account's role
	// applies, as for a person with every project. These are the only
	// routes an agent reads outside its task's project, so a route that
	// returns a project's rows never belongs here.
	scopeNone scopeKind = iota + 1
	// scopeEvery: the route reads or acts across every project; a person
	// limited to some, and every agent, is refused.
	scopeEvery
	// scopeRequest: the request's project, ?project_id= or the
	// X-Platform-Project header. A limited person must name one they reach;
	// an agent that names none means its task's.
	scopeRequest
	// scopePath: the project id in /api/projects/{id}/….
	scopePath
	// scopeRow: the project of the row the path's third segment names, a
	// task in /api/tasks/{id}/…; row is its kind.
	scopeRow
	// scopeIssue: the issue the path names, an id or an identifier read in
	// the request's project.
	scopeIssue
	// scopeFiltered: the handler answers with the projects the caller
	// reaches only.
	scopeFiltered
	// scopeBody: the handler checks the project the body names, else the
	// request's (projectAllowed).
	scopeBody
)

// scopeRoute is one entry of projectScopes. "*" matches one path segment,
// a trailing "**" one or more; a method of "" matches any. The first entry
// that matches wins, so a static path goes before its wildcard sibling.
type scopeRoute struct {
	method, pattern string
	kind            scopeKind
	row             string
}

var projectScopes = []scopeRoute{
	// Filing from a private thread acts in the project the body names.
	{http.MethodPost, "/api/threads/*/proposals", scopeBody, ""},
	// What became of them: live details only from projects the caller reaches.
	{http.MethodGet, "/api/threads/*/proposals", scopeFiltered, ""},
	// Work sources: the handler checks each project the body names, and a
	// thread and its turns carry only the projects the caller reaches now.
	{http.MethodPut, "/api/threads/*/sources", scopeBody, ""},
	{http.MethodGet, "/api/threads/*", scopeFiltered, ""},
	// What a thread waits for names tasks, of projects the caller reaches now.
	{http.MethodGet, "/api/threads", scopeFiltered, ""},
	{http.MethodPatch, "/api/threads/*", scopeFiltered, ""},
	{http.MethodPost, "/api/threads/*/handled", scopeFiltered, ""},
	{http.MethodPost, "/api/threads/*/read", scopeFiltered, ""},
	{http.MethodPost, "/api/threads/*/unread", scopeFiltered, ""},
	{http.MethodPost, "/api/threads/*/messages", scopeFiltered, ""},
	// Accepting an Agent's change checks its project again there.
	{http.MethodPost, "/api/threads/*/actions/*", scopeFiltered, ""},
	{http.MethodPost, "/api/threads/*/actions/*/undo", scopeFiltered, ""},
	// So does approving a plan, and starting its work.
	{"", "/api/threads/*/plans/**", scopeFiltered, ""},
	// An agent of Agent mode is linked to projects the body names, each
	// checked by the handler, and shows their names only while the caller
	// reaches them.
	{http.MethodPost, "/api/thread-agents", scopeBody, ""},
	{http.MethodPatch, "/api/thread-agents/*", scopeBody, ""},
	// A note the agent keeps for the caller may name a project, which the
	// handler checks.
	{http.MethodPatch, "/api/thread-agents/*/notes/*", scopeBody, ""},
	{"", "/api/thread-agents", scopeFiltered, ""},
	{"", "/api/thread-agents/**", scopeFiltered, ""},
	// Setting up agents for the project the path names, which the handler
	// checks on every request.
	{"", "/api/thread-agent-setups/**", scopeBody, ""},
	// A report's basis carries the Work records re-checked for the caller now.
	{http.MethodGet, "/api/threads/*/reports/*", scopeFiltered, ""},
	{http.MethodPost, "/api/threads/*/reports", scopeFiltered, ""},
	{"", "/api/threads/*/reports/*/**", scopeFiltered, ""},
	// Model preferences may be set for one project, which the handler checks;
	// the list leaves out the projects the caller cannot open.
	{http.MethodPut, "/api/me/model-preferences", scopeBody, ""},
	{http.MethodGet, "/api/me/model-preferences", scopeFiltered, ""},
	{http.MethodGet, "/api/me/model-preferences/effective", scopeFiltered, ""},
	// The person's own account, and what holds no project's work.
	{"", "/api/thread-agent-groups", scopeNone, ""},
	{"", "/api/thread-agent-groups/**", scopeNone, ""},
	{"", "/api/threads", scopeNone, ""},
	{"", "/api/threads/**", scopeNone, ""},
	{"", "/api/voice", scopeNone, ""},
	{"", "/api/voice/**", scopeNone, ""},
	{"", "/api/me", scopeNone, ""},
	{"", "/api/me/**", scopeNone, ""},
	{http.MethodGet, "/api/users/directory", scopeNone, ""},
	{http.MethodGet, "/api/health/checks", scopeNone, ""},
	{http.MethodGet, "/api/limits", scopeNone, ""},
	{http.MethodGet, "/api/agents", scopeNone, ""},
	{http.MethodGet, "/api/agents/*/models", scopeNone, ""},
	{http.MethodGet, "/api/permission-modes", scopeNone, ""},
	{http.MethodGet, "/api/claude/accounts", scopeNone, ""},
	{http.MethodGet, "/api/agent-accounts", scopeNone, ""},
	{http.MethodGet, "/api/agent-billing", scopeNone, ""},
	{http.MethodGet, "/api/agent-logins", scopeNone, ""},
	{http.MethodGet, "/api/agent-notices", scopeNone, ""},
	{http.MethodGet, "/api/packs/starters", scopeNone, ""},
	{http.MethodGet, "/api/setup", scopeNone, ""},
	{http.MethodGet, "/api/settings", scopeNone, ""},
	{http.MethodGet, "/api/updates", scopeNone, ""},
	{http.MethodPost, "/api/updates/check", scopeNone, ""},
	{http.MethodGet, "/api/updates/whats-new", scopeNone, ""},
	{http.MethodPost, "/api/updates/whats-new/seen", scopeNone, ""},
	{http.MethodGet, "/api/connections", scopeNone, ""},
	{http.MethodGet, "/api/connections/catalog", scopeNone, ""},
	{http.MethodGet, "/api/connections/*", scopeNone, ""},
	{http.MethodGet, "/api/secrets-key", scopeNone, ""},
	{http.MethodGet, "/api/runners", scopeNone, ""},
	{http.MethodGet, "/api/runners/*", scopeNone, ""},
	{http.MethodGet, "/api/runners/*/limits", scopeNone, ""},
	{http.MethodGet, "/api/runners/*/agent-versions", scopeNone, ""},
	{http.MethodGet, "/api/registry-logins", scopeNone, ""},
	{http.MethodGet, "/api/webhooks/destinations", scopeNone, ""},
	{http.MethodPost, "/api/schedules/preview", scopeNone, ""},
	// Notifications are the person's own; what reaches them is already
	// limited to their projects (orchestrator audience).
	{http.MethodGet, "/api/push", scopeNone, ""},
	{"", "/api/push/devices", scopeNone, ""},
	{"", "/api/push/devices/**", scopeNone, ""},
	{http.MethodGet, "/api/notifications", scopeNone, ""},
	{http.MethodPost, "/api/notifications/read", scopeNone, ""},
	{http.MethodGet, "/api/notifications/held", scopeNone, ""},
	{http.MethodPost, "/api/notifications/held/release", scopeNone, ""},
	{http.MethodGet, "/api/notifications/desktop", scopeNone, ""},
	// The stream carries ids and types only; every read behind them is
	// checked.
	{http.MethodGet, "/api/events/stream", scopeNone, ""},

	// Across every project.
	{http.MethodGet, "/api/health/diagnostics", scopeEvery, ""},
	{http.MethodGet, "/api/support/report", scopeEvery, ""},
	// The configuration and logs of every project, and a task whatever its
	// project.
	{http.MethodGet, "/api/support/bundle", scopeEvery, ""},
	{http.MethodPost, "/api/limits/reset", scopeEvery, ""},
	{http.MethodGet, "/api/projects/insights", scopeEvery, ""},
	{http.MethodGet, "/api/projects/*/importable", scopeEvery, ""},
	{http.MethodGet, "/api/spend-policy", scopeEvery, ""},
	{http.MethodGet, "/api/webhooks/deliveries", scopeEvery, ""},
	{http.MethodPost, "/api/webhooks/deliveries/*/redeliver", scopeEvery, ""},
	// The server's folders, whatever project they belong to. Only an admin
	// opens it, and no human gate covers the read, so an agent is stopped
	// here.
	{http.MethodGet, "/api/fs", scopeEvery, ""},
	// Backups hold every project's data and are server-wide admin state.
	{http.MethodDelete, "/api/admin/backups/*", scopeEvery, ""},

	// Lists the handler narrows to the caller's projects.
	{http.MethodGet, "/api/projects", scopeFiltered, ""},
	{http.MethodGet, "/api/repos", scopeFiltered, ""},
	{http.MethodGet, "/api/waiting", scopeFiltered, ""},
	{http.MethodGet, "/api/pause", scopeFiltered, ""},

	// A project named in the body (or, without one, the request's).
	{http.MethodPost, "/api/pause", scopeBody, ""},
	{http.MethodPost, "/api/resume", scopeBody, ""},
	{http.MethodGet, "/api/stop-all", scopeBody, ""},
	{http.MethodPost, "/api/stop-all", scopeBody, ""},
	{http.MethodPost, "/api/tasks", scopeBody, ""},
	{http.MethodPost, "/api/issues", scopeBody, ""},
	{http.MethodPost, "/api/issue-views", scopeBody, ""},
	{http.MethodPost, "/api/bake-offs", scopeBody, ""},
	{http.MethodPost, "/api/branches/merge", scopeBody, ""},
	{http.MethodPost, "/api/branches/pr", scopeBody, ""},
	{http.MethodPost, "/api/branches/cleanup", scopeBody, ""},
	{http.MethodPost, "/api/branches/cleanup-merged", scopeBody, ""},

	// The project in the path.
	{"", "/api/projects/*", scopePath, ""},
	{"", "/api/projects/*/**", scopePath, ""},

	// The request's project.
	{http.MethodGet, "/api/dashboard", scopeRequest, ""},
	{http.MethodGet, "/api/tasks", scopeRequest, ""},
	{http.MethodGet, "/api/tasks/counts", scopeRequest, ""},
	{http.MethodGet, "/api/tasks/titles", scopeRequest, ""},
	{"", "/api/templates", scopeRequest, ""},
	{http.MethodGet, "/api/bake-offs", scopeRequest, ""},
	{http.MethodGet, "/api/branches", scopeRequest, ""},
	{http.MethodGet, "/api/branches/pr", scopeRequest, ""},
	{http.MethodGet, "/api/pull-requests", scopeRequest, ""},
	{http.MethodGet, "/api/pull-requests/status", scopeRequest, ""},
	{http.MethodGet, "/api/pull-requests/statuses", scopeRequest, ""},
	{http.MethodGet, "/api/search", scopeRequest, ""},
	{"", "/api/queue", scopeRequest, ""},
	{"", "/api/queue/order", scopeRequest, ""},
	{http.MethodGet, "/api/issues", scopeRequest, ""},
	{"", "/api/issues/labels", scopeRequest, ""},
	{"", "/api/issues/settings", scopeRequest, ""},
	{"", "/api/issues/tracker", scopeRequest, ""},
	{"", "/api/issues/tracker/**", scopeRequest, ""},
	{http.MethodGet, "/api/issue-views", scopeRequest, ""},
	{"", "/api/profiles", scopeRequest, ""},
	{http.MethodGet, "/api/archived-agents", scopeRequest, ""},
	{http.MethodGet, "/api/packs/export", scopeRequest, ""},
	{http.MethodPost, "/api/packs/preview", scopeRequest, ""},
	{http.MethodPost, "/api/packs/import", scopeRequest, ""},
	{"", "/api/skills", scopeRequest, ""},
	{"", "/api/skill-sources", scopeRequest, ""},
	{"", "/api/skill-sources/scan", scopeRequest, ""},
	{"", "/api/memories", scopeRequest, ""},
	{"", "/api/schedules", scopeRequest, ""},
	{"", "/api/triggers", scopeRequest, ""},
	{"", "/api/rubrics", scopeRequest, ""},
	{"", "/api/checks", scopeRequest, ""},
	{"", "/api/dialog-rules", scopeRequest, ""},
	{"", "/api/secrets", scopeRequest, ""},
	{http.MethodGet, "/api/learnings", scopeRequest, ""},
	{"", "/api/agent-setups", scopeRequest, ""},
	{"", "/api/agent-setups/current", scopeRequest, ""},
	{"", "/api/artifacts", scopeRequest, ""},
	{"", "/api/images", scopeRequest, ""},

	// The issue the path names.
	{"", "/api/issues/*", scopeIssue, ""},
	{"", "/api/issues/*/**", scopeIssue, ""},

	// The row the path names.
	{"", "/api/tasks/*", scopeRow, orchestrator.RowTask},
	{"", "/api/tasks/*/**", scopeRow, orchestrator.RowTask},
	{"", "/api/templates/*", scopeRow, orchestrator.RowTemplate},
	{"", "/api/bake-offs/*", scopeRow, orchestrator.RowBakeOff},
	{"", "/api/bake-offs/*/**", scopeRow, orchestrator.RowBakeOff},
	{"", "/api/issue-views/*", scopeRow, orchestrator.RowIssueView},
	{"", "/api/profiles/*", scopeRow, orchestrator.RowProfile},
	{"", "/api/profiles/*/**", scopeRow, orchestrator.RowProfile},
	{"", "/api/skills/*", scopeRow, orchestrator.RowSkill},
	{"", "/api/skills/*/**", scopeRow, orchestrator.RowSkill},
	{"", "/api/skill-sources/*/**", scopeRow, orchestrator.RowSkillSource},
	{"", "/api/memories/*", scopeRow, orchestrator.RowMemory},
	{"", "/api/schedules/*", scopeRow, orchestrator.RowSchedule},
	{"", "/api/schedules/*/**", scopeRow, orchestrator.RowSchedule},
	{"", "/api/triggers/*", scopeRow, orchestrator.RowTrigger},
	{"", "/api/triggers/*/**", scopeRow, orchestrator.RowTrigger},
	{"", "/api/rubrics/*", scopeRow, orchestrator.RowRubric},
	{"", "/api/checks/*", scopeRow, orchestrator.RowCheck},
	{"", "/api/dialog-rules/*", scopeRow, orchestrator.RowDialogRule},
	{"", "/api/secrets/*", scopeRow, orchestrator.RowSecret},
	{"", "/api/sandbox-questions/*/**", scopeRow, orchestrator.RowSandboxAsk},
	{"", "/api/learnings/*/**", scopeRow, orchestrator.RowLearning},
	{"", "/api/agent-setups/*", scopeRow, orchestrator.RowAgentSetup},
	{"", "/api/agent-setups/*/**", scopeRow, orchestrator.RowAgentSetup},
	{"", "/api/artifacts/*", scopeRow, orchestrator.RowArtifact},
	{"", "/api/artifacts/*/**", scopeRow, orchestrator.RowArtifact},
	{"", "/api/images/*", scopeRow, orchestrator.RowImage},
}

// projectScopeOf returns the entry of projectScopes that method and the
// canonical path p match.
func projectScopeOf(method, p string) (scopeRoute, bool) {
	seg := pathSegments(p)
	for _, route := range projectScopes {
		if route.method != "" && route.method != method && (route.method != http.MethodGet || method != http.MethodHead) {
			continue
		}
		if segmentsMatch(pathSegments(route.pattern), seg) {
			return route, true
		}
	}
	return scopeRoute{}, false
}

// limited reports whether c reaches some projects only: an agent always,
// and a person an admin limited.
func (c caller) limited() bool { return c.task || c.limitedUser() != nil }

// limitedUser is the person behind c when an admin limited them to some
// projects; nil for everyone else (an agent, the operator token, an admin,
// a person with every project).
func (c caller) limitedUser() *model.User {
	if c.task || c.user == nil || !orchestrator.LimitedAccount(*c.user) {
		return nil
	}
	return c.user
}

// projectRole is the role c holds in project, and whether c reaches it. A
// caller who is not limited holds its own role everywhere. An agent reaches
// its task's project and no unfiled row, and no role narrows it there: the
// human gates already did (taskCallerAllowed).
func (c caller) projectRole(project string) (string, bool) {
	if c.task {
		if project == "" || project != c.project {
			return "", false
		}
		return c.role(), true
	}
	if u := c.limitedUser(); u != nil {
		return orchestrator.AccountProjectRole(*u, project)
	}
	return c.role(), true
}

// reaches reports whether the request's caller may see what belongs to
// project.
func reaches(r *http.Request, project string) bool {
	_, ok := callerOf(r).projectRole(project)
	return ok
}

// Refusals of a caller limited to some projects. An agent gets
// msgAgentProject for all of them: it has no admin to ask and no other
// project to name.
const (
	projectForbiddenCode = "project_forbidden"
	msgNotMember         = "you are not a member of this project; ask an admin to add you"
	msgChooseProject     = "you work in some projects only: name one of them (X-Platform-Project or ?project_id=)"
	msgEveryProject      = "this reaches every project, and you work in some projects only"
	msgRouteClosed       = "you work in some projects only, and this route is not open to you"
	msgAgentProject      = "an agent's token reaches only its own task's project"
)

// refuseProject answers 403 project_forbidden: message for a person, the
// agent's own words for a run token.
func (s *Server) refuseProject(w http.ResponseWriter, c caller, message string) {
	if c.task {
		message = msgAgentProject
	}
	s.writeErrorCode(w, http.StatusForbidden, projectForbiddenCode, message)
}

// limitProjects applies project membership to the request of a limited
// caller, after the role check or an agent's human gates. It reports
// whether the request may go on; when not, it has written the refusal.
func (s *Server) limitProjects(w http.ResponseWriter, r *http.Request, c caller, p string) bool {
	if !c.limited() {
		return true
	}
	route, ok := projectScopeOf(r.Method, p)
	if !ok {
		s.refuseProject(w, c, msgRouteClosed)
		return false
	}
	// An agent has one project, so a request that names none means that
	// one: the handlers list and create there instead of across them all.
	if c.task && c.project != "" && projectID(r) == "" {
		r.Header.Set(projectHeader, c.project)
	}
	seg := pathSegments(p)
	switch route.kind {
	case scopeNone, scopeFiltered, scopeBody:
		return true
	case scopeEvery:
		s.refuseProject(w, c, msgEveryProject)
		return false
	case scopeRequest:
		project := projectID(r)
		if project == "" {
			s.refuseProject(w, c, msgChooseProject)
			return false
		}
		return s.allowIn(w, c, r.Method, p, project, false)
	case scopePath:
		return s.allowIn(w, c, r.Method, p, seg[2], false)
	case scopeIssue:
		scope := projectID(r)
		if scope != "" {
			if _, ok := c.projectRole(scope); !ok {
				s.refuseProject(w, c, msgNotMember)
				return false
			}
		}
		project, err := s.orch.IssueProject(r.Context(), scope, seg[2])
		if err != nil {
			s.writeError(w, err)
			return false
		}
		return s.allowIn(w, c, r.Method, p, project, true)
	case scopeRow:
		// Its own task is an agent's whatever project it is in, so one of
		// an unfiled task still reads its brief and its secrets.
		if c.taskID != "" && route.row == orchestrator.RowTask && seg[2] == c.taskID {
			return true
		}
		project, err := s.orch.RowProject(r.Context(), route.row, seg[2])
		if err != nil {
			s.writeError(w, err)
			return false
		}
		return s.allowIn(w, c, r.Method, p, project, true)
	}
	s.refuseProject(w, c, msgRouteClosed)
	return false
}

// allowIn applies c's role in project to method on p. A row of a project
// c does not reach is answered as missing (hide), so its id says nothing;
// a project c named itself is refused.
func (s *Server) allowIn(w http.ResponseWriter, c caller, method, p, project string, hide bool) bool {
	role, ok := c.projectRole(project)
	switch {
	case !ok && hide:
		s.writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return false
	case !ok:
		s.refuseProject(w, c, msgNotMember)
		return false
	case !roleAllows(role, method, p):
		s.writeErrorCode(w, http.StatusForbidden, "role_forbidden", roleRefusal(role, method, p)+" in this project")
		return false
	}
	return true
}

// projectAllowed checks the project a scopeBody handler acts in (its body's,
// else the request's) for a caller limited to some projects: "" means every
// project, which they may not reach. It writes the refusal.
func (s *Server) projectAllowed(w http.ResponseWriter, r *http.Request, project string) bool {
	c := callerOf(r)
	if !c.limited() {
		return true
	}
	if strings.TrimSpace(project) == "" {
		s.refuseProject(w, c, msgEveryProject)
		return false
	}
	return s.allowIn(w, c, r.Method, r.URL.Path, strings.TrimSpace(project), false)
}

// --- filtered lists -----------------------------------------------------------

// reachableProjects keeps the projects the request's caller reaches.
func reachableProjects(r *http.Request, projects []model.Project) []model.Project {
	if !callerOf(r).limited() {
		return projects
	}
	out := make([]model.Project, 0, len(projects))
	for _, p := range projects {
		if reaches(r, p.ID) {
			out = append(out, p)
		}
	}
	return out
}

// reachablePauses keeps the global pause and the project pauses the
// request's caller reaches.
func reachablePauses(r *http.Request, state model.PauseState) model.PauseState {
	if !callerOf(r).limited() {
		return state
	}
	kept := make([]model.Pause, 0, len(state.Projects))
	for _, p := range state.Projects {
		if reaches(r, p.ProjectID) {
			kept = append(kept, p)
		}
	}
	state.Projects = kept
	return state
}

// reachableRepos keeps the repositories inside a folder of a project the
// request's caller reaches.
func (s *Server) reachableRepos(r *http.Request, repos []orchestrator.RepoView) ([]orchestrator.RepoView, error) {
	if !callerOf(r).limited() {
		return repos, nil
	}
	projects, err := s.orch.ListProjects(r.Context(), true)
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, p := range reachableProjects(r, projects) {
		if p.Path != "" {
			roots = append(roots, strings.TrimRight(p.Path, "/"))
		}
	}
	out := make([]orchestrator.RepoView, 0, len(repos))
	for _, repo := range repos {
		for _, root := range roots {
			if repo.Path == root || strings.HasPrefix(repo.Path, root+"/") {
				out = append(out, repo)
				break
			}
		}
	}
	return out, nil
}

// --- the file pane ------------------------------------------------------------

// errSecretFile refuses a viewer a file whose name says it may hold a
// secret.
var errSecretFile = errors.New("this file may hold secrets: a viewer cannot open it")

// hidesSecretFiles reports whether the file pane keeps secret-looking files
// from the request's caller in project: a viewer there sees neither their
// names nor their content. An operator starts agents that can read them
// anyway.
func hidesSecretFiles(r *http.Request, project string) bool {
	role, ok := callerOf(r).projectRole(project)
	return !ok || userauth.RoleRank(role) < userauth.RoleRank(userauth.RoleOperator)
}
