package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

// caller is who sent a request, as far as the API can tell. The zero value is
// the human (or, with auth off, anyone who presented no run token).
type caller struct {
	// task is set when the request carried a run token, valid or not. Such a
	// caller is an agent and never passes a human gate.
	task bool
	// taskID is the task the run token was issued for; empty when the token
	// is unknown or its run has ended.
	taskID string
	// project is that task's project, the only one the agent reaches
	// (membership.go); empty for an unfiled task and without taskID.
	project string
	// operator is set when the request presented the operator's token, or a
	// session a browser got for it.
	operator bool
	// operatorToken is that token: as presented, or as the session carries
	// it ("" for a session of `delta-agent token url`). It opens the secrets key
	// (orchestrator.UnlockSecrets) and is never logged.
	operatorToken string
	// user is the signed-in person: a session cookie's or a personal API
	// token's user. Nil for the operator token and with sign-in off.
	user *model.User
	// session is the session token the request carried, when user came from
	// one, so a sign-out or a password change knows which browser asked.
	session string
	// signedIn is set when a person's own signed-in session sent the request:
	// the session cookie of an account, or the one a browser got for the
	// operator token. A token in a header never sets it. With sign-in off there
	// is no session to ask for, so it is set for anyone but an agent.
	signedIn bool
	// accounts is set when user accounts exist: the timeline then names
	// even the operator token's actions.
	accounts bool
}

// role is the human caller's role: the user's, else admin, which the
// operator token and an instance without sign-in both hold.
func (c caller) role() string {
	if c.user != nil {
		return c.user.Role
	}
	return userauth.RoleAdmin
}

// threadOwner is stable across changes of username, role and membership.
// An agent has no personal identity, even with sign-in off.
func (c caller) threadOwner() string {
	if c.task {
		return ""
	}
	if c.user != nil {
		return c.user.ID
	}
	if c.operator || !c.accounts {
		return model.ActorOperator
	}
	return ""
}

// actor is who the timeline names for c's request: the user, or the
// operator token once accounts exist. An agent and an instance without
// accounts name nobody, so the timeline stays as it was before accounts.
func (c caller) actor() (model.Actor, bool) {
	switch {
	case c.task || !c.accounts:
		return model.Actor{}, false
	case c.user != nil:
		return model.Actor{ID: c.user.ID, Name: c.user.Name()}, true
	case c.operator:
		return model.Actor{ID: model.ActorOperator, Name: model.OperatorActorName}, true
	}
	return model.Actor{}, false
}

// callerKey keys the caller in a request context.
type callerKey struct{}

func withCaller(ctx context.Context, c caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// callerOf is the caller the guard put on r; the zero caller when the guard
// did not run (a public path).
func callerOf(r *http.Request) caller {
	c, _ := r.Context().Value(callerKey{}).(caller)
	return c
}

// requestCaller is the orchestrator's view of who sent r: an agent for a run
// token, a limited account for a person an admin limited to some projects,
// else the unrestricted human.
func requestCaller(r *http.Request) orchestrator.Caller {
	c, ok := r.Context().Value(callerKey{}).(caller)
	if !ok {
		return orchestrator.Human
	}
	if c.task {
		return orchestrator.AgentCaller(c.taskID)
	}
	if u := c.limitedUser(); u != nil {
		return orchestrator.AccountCaller(*u)
	}
	return orchestrator.Human
}

// identify classifies the request's credentials and reports whether they
// satisfy the sign-in gate. A run token marks the caller as an agent even
// when another credential is presented beside it, so adding a credential can
// never widen what an agent may do. Otherwise a session cookie, else a
// personal API token, names the person; the operator token is accepted
// beside or instead of them, as itself or as the session a browser got for
// it. With sign-in off (no operator token, no account) every request is
// accepted, but a run token still marks it as an agent's.
//
// Wrong operator tokens are counted per client address; past the limit no
// more are compared, and a request with no other credential gets a
// *throttledError.
func (s *Server) identify(r *http.Request) (caller, bool, error) {
	accounts, required, err := s.signInRequired(r)
	if err != nil {
		return caller{}, false, err
	}
	var (
		runToken, operatorToken, apiToken string
		operator, operatorSession         bool
		throttled                         error
	)
	for _, candidate := range presentedTokens(r) {
		switch {
		case strings.HasPrefix(candidate, orchestrator.TurnTokenPrefix):
			// An Agent turn's credential opens its tools only
			// (turnToolsRequest), also where sign-in is off.
			return caller{}, false, nil
		case orchestrator.IsRunToken(candidate):
			if runToken == "" {
				runToken = candidate
			}
		case userauth.IsAPIToken(candidate):
			if apiToken == "" {
				apiToken = candidate
			}
		case operator || !s.authRequired():
		case userauth.IsOperatorSession(candidate):
			token, err := s.orch.ResolveOperatorSession(r.Context(), candidate, s.operatorSHA())
			switch {
			case err == nil:
				operator, operatorToken = true, token
				// Only from its cookie: a header is how a script sends it.
				cookie, err := r.Cookie(authCookieName)
				operatorSession = err == nil && cookie.Value == candidate
			case !errors.Is(err, orchestrator.ErrUnauthorized):
				return caller{}, false, err
			}
		default:
			ok, err := s.checkOperatorToken(r, candidate)
			if err != nil {
				throttled = err
			} else if ok {
				operator, operatorToken = true, candidate
			}
		}
	}
	if runToken != "" {
		taskID, valid, err := s.orch.RunTokenTask(r.Context(), runToken)
		if err != nil {
			return caller{task: true}, false, err
		}
		c := caller{task: true, taskID: taskID}
		if valid {
			// Read on every request, so a task that changes project takes
			// its agent's reach along.
			if c.project, err = s.orch.RowProject(r.Context(), orchestrator.RowTask, taskID); err != nil {
				return caller{task: true}, false, err
			}
		}
		return c, valid || !required, nil
	}
	c := caller{operator: operator, operatorToken: operatorToken, accounts: accounts}
	if accounts {
		// A person's own sign-in names them even beside the operator
		// token (a browser that once presented it keeps its cookie), so the
		// timeline and the role are theirs; the token still opens the
		// secrets key.
		if session := sessionCookie(r); session != "" {
			u, err := s.orch.ResolveSession(r.Context(), session)
			switch {
			case err == nil:
				c.user, c.session = u, session
			case !errors.Is(err, orchestrator.ErrUnauthorized):
				return caller{}, false, err
			}
		}
		if c.user == nil && apiToken != "" {
			u, err := s.orch.ResolveAPIToken(r.Context(), apiToken)
			switch {
			case err == nil:
				c.user = u
			case !errors.Is(err, orchestrator.ErrUnauthorized):
				return caller{}, false, err
			}
		}
	}
	switch {
	case c.user != nil:
		c.signedIn = c.session != ""
	case c.operator:
		c.signedIn = operatorSession
	default:
		c.signedIn = !required
	}
	if c.user != nil || c.operator || !required {
		return c, true, nil
	}
	return c, false, throttled
}

// sessionCookie is the sign-in session token the request carries, if any.
func sessionCookie(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && userauth.IsSessionToken(c.Value) {
		return c.Value
	}
	return ""
}

// taskCallerAllowed applies the agent's limits on what it may do: no human
// gate, and the task-scoped secret routes only for its own task. Which
// project it may do the rest in is limitProjects' check. It returns the error
// code and message for a refusal, or ok.
func taskCallerAllowed(c caller, method, p string) (code, message string, ok bool) {
	if humanGate(method, p) {
		return "human_gate", "this action is the human's decision; an agent's token cannot perform it", false
	}
	if id, ok := taskSecretRoute(p); ok && (c.taskID == "" || id != c.taskID) {
		return "task_scope", "an agent's token reaches only its own task's secrets", false
	}
	if seg := pathSegments(p); len(seg) == 4 && seg[1] == "tasks" && seg[3] == "push-request" && (c.taskID == "" || seg[2] != c.taskID) {
		return "task_scope", "an agent asks for a push of its own task only", false
	}
	if id, ok := taskConnectionRoute(p); ok && (c.taskID == "" || id != c.taskID) {
		return "task_scope", "an agent's token uses the connections of its own task only", false
	}
	return "", "", true
}

// questionMayCall keeps the agent of a question about the code to reading
// (orchestrator/task_question.go), and so the agent of a run whose sandbox
// recipe only reads (orchestrator/sandbox_recipe.go): its credential changes
// nothing in Work and opens no secret. It has written the refusal when it
// returns false.
func (s *Server) questionMayCall(w http.ResponseWriter, r *http.Request, c caller, p string) bool {
	_, secret := taskSecretRoute(p)
	reads := r.Method == http.MethodGet || r.Method == http.MethodHead
	if reads && !secret || c.taskID == "" || s.orch == nil {
		return true
	}
	question, err := s.orch.IsQuestion(r.Context(), c.taskID)
	sandbox := false
	// A call of a connection's tool has rules of its own, for Read only too.
	seg := pathSegments(p)
	tool := r.Method == http.MethodPost && len(seg) == 5 && seg[3] == "mcp" && seg[2] == c.taskID
	if err == nil && !question && !tool {
		sandbox, err = s.orch.SandboxReadsOnly(r.Context(), c.taskID)
	}
	switch {
	case err != nil:
		s.log.Warn("look up the task of a credential", "err", err)
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
	case question:
		s.writeErrorCode(w, http.StatusForbidden, "question_reads_only", "this task only answers a question about the code: its token reads, and opens no secrets")
	case sandbox:
		s.writeErrorCode(w, http.StatusForbidden, "sandbox_reads_only", "this task runs in Read only: its token reads, and opens no secrets")
	default:
		return true
	}
	return false
}

// taskSecretRoute reports whether p is one of the task-scoped secret routes
// (GET /api/tasks/{id}/secrets, GET …/secrets/{name}, POST …/secrets/{name}/request)
// and returns the task id in it.
func taskSecretRoute(p string) (string, bool) {
	seg := pathSegments(p)
	if len(seg) >= 4 && seg[0] == "api" && seg[1] == "tasks" && seg[3] == "secrets" {
		return seg[2], true
	}
	return "", false
}

// taskConnectionRoute reports whether p is one of the routes through which a
// sandboxed task uses its connections (connection_tools.go), and returns the
// task id in it.
func taskConnectionRoute(p string) (string, bool) {
	seg := pathSegments(p)
	if len(seg) >= 4 && seg[0] == "api" && seg[1] == "tasks" && (seg[3] == "mcp" || seg[3] == "connections") {
		return seg[2], true
	}
	return "", false
}

// humanGateRoutes are the routes only the human may call: deciding,
// completing, merging, publishing outside Delta Agent, consenting to secrets,
// writing credentials and operator configuration. "*" matches one path
// segment; a trailing "**" matches one or more. A method of "" matches any.
//
// Keep this list in step with the "Human gates" section of the
// delta-agent-automation-protocol skill. Gates that depend on the request body or
// on who created a row (an issue status of done, stopping another task) are
// not here: the handler passes requestCaller to the orchestrator, which
// refuses them with ErrHumanGate (see orchestrator/caller.go).
var humanGateRoutes = []struct{ method, pattern string }{
	// Completing, deciding and publishing a task's work.
	{http.MethodPost, "/api/tasks/*/done"},
	{http.MethodPut, "/api/tasks/*/keep-open"},
	{http.MethodPost, "/api/tasks/*/rubric"},
	{http.MethodPost, "/api/tasks/*/answer"},
	{http.MethodPost, "/api/tasks/*/keys"},
	{http.MethodPost, "/api/tasks/*/merge"},
	{http.MethodPost, "/api/tasks/*/cleanup"},
	// An agent's rewritten history goes on its branch only by a person's hand.
	{http.MethodPost, "/api/tasks/*/kept-commits/*"},
	{http.MethodPost, "/api/tasks/*/pr"},
	{http.MethodPost, "/api/tasks/*/handback"},
	// Moving a task carries its branch to another machine and removes its
	// checkout there.
	{http.MethodPost, "/api/tasks/*/move"},
	// Switching a task to another subscription restarts it under another
	// account; only the human picks it.
	{http.MethodPost, "/api/tasks/*/switch"},
	{http.MethodPost, "/api/branches/merge"},
	{http.MethodPost, "/api/branches/pr"},
	{http.MethodPost, "/api/branches/cleanup"},
	{http.MethodPost, "/api/branches/cleanup-merged"},
	{http.MethodPost, "/api/bake-offs/*/keep"},
	// A pane's size is the human's view of it, and the built-in host reads
	// agent status off that screen; no agent needs to change any task's.
	{http.MethodPost, "/api/tasks/*/terminal/size"},
	{http.MethodPost, "/api/learnings/*/accept"},
	{http.MethodPost, "/api/learnings/*/dismiss"},
	// Triage and backlog administration.
	{http.MethodPost, "/api/issues/*/accept"},
	{http.MethodPost, "/api/issues/*/dismiss"},
	{http.MethodDelete, "/api/issues/*"},
	{http.MethodPatch, "/api/issues/settings"},
	// The external tracker: its configuration names a credential, and a
	// sync or push publishes outside Delta Agent.
	{http.MethodPut, "/api/issues/tracker"},
	{http.MethodDelete, "/api/issues/tracker"},
	{http.MethodPost, "/api/issues/tracker/**"},
	{http.MethodPost, "/api/issues/*/external"},
	// A comment on a linked issue is posted to the tracker under the
	// operator's token.
	{http.MethodPost, "/api/issues/*/comments"},
	{http.MethodDelete, "/api/issue-views/*"},
	// Checks are commands the server runs as the operator.
	{http.MethodPost, "/api/checks"},
	{http.MethodPatch, "/api/checks/*"},
	{http.MethodDelete, "/api/checks/*"},
	// An auto-answer rule approves an agent's requests in the human's name.
	{http.MethodPost, "/api/dialog-rules"},
	{http.MethodPatch, "/api/dialog-rules/*"},
	{http.MethodDelete, "/api/dialog-rules/*"},
	// Consent, secrets, connections and a project's connection opt-outs.
	{http.MethodPost, "/api/secret-requests/**"},
	// What a sandboxed task asks: a new host, a push.
	{http.MethodPost, "/api/sandbox-questions/**"},
	{http.MethodPost, "/api/secrets"},
	{http.MethodPatch, "/api/secrets/*"},
	{http.MethodDelete, "/api/secrets/*"},
	{http.MethodPost, "/api/connections"},
	{http.MethodPost, "/api/connections/catalog/*"},
	{http.MethodPatch, "/api/connections/*"},
	{http.MethodDelete, "/api/connections/*"},
	{http.MethodPatch, "/api/projects/*/connections/*"},
	{http.MethodPut, "/api/projects/*/connections/*/tools"},
	{http.MethodPost, "/api/projects/*/connections/*/tools/refresh"},
	// A registry login is a credential the server sends to a registry.
	{http.MethodPost, "/api/registry-logins"},
	{http.MethodPatch, "/api/registry-logins/*"},
	{http.MethodDelete, "/api/registry-logins/*"},
	// Operator surfaces.
	{"", "/api/admin/**"},
	{http.MethodDelete, "/api/admin/backups/*"},
	// A runner is a machine that runs agents, and its token admits it.
	{http.MethodPost, "/api/runners"},
	{http.MethodPatch, "/api/runners/*"},
	{http.MethodDelete, "/api/runners/*"},
	{http.MethodPost, "/api/runners/*/token"},
	// People's accounts: an agent neither manages users nor holds an
	// account of its own.
	{"", "/api/users"},
	{"", "/api/users/**"},
	{"", "/api/thread-agents"},
	{"", "/api/thread-agents/**"},
	{"", "/api/thread-agent-groups"},
	{"", "/api/thread-agent-groups/**"},
	{"", "/api/thread-agent-setups/**"},
	{"", "/api/threads"},
	{"", "/api/threads/**"},
	// Dictation is a person speaking to their own Agent chat.
	{"", "/api/voice"},
	{"", "/api/voice/**"},
	{"", "/api/me"},
	{"", "/api/me/**"},
	// A health fix changes files on the server as the operator.
	{http.MethodPost, "/api/health/fix"},
	// A manual release check makes an outbound request as the operator.
	{http.MethodPost, "/api/updates/check"},
	{http.MethodPost, "/api/claude/accounts"},
	{http.MethodPut, "/api/claude/accounts/*/folder"},
	{http.MethodDelete, "/api/claude/accounts/*"},
	// An account's default platform decides what new tasks of that account
	// run on, so an agent cannot change it on its own.
	{http.MethodPut, "/api/agent-accounts"},
	// A billing mode decides what spend limits count: an agent marking its
	// own account as a subscription would step around the budget.
	{http.MethodPut, "/api/agent-billing"},
	// A held sign-in is a credential every run of its account receives:
	// an agent storing one would choose whose account later tasks spend.
	{http.MethodPut, "/api/agent-logins"},
	{http.MethodDelete, "/api/agent-logins"},
	// A warning about skipping permission checks is for a person to read.
	{http.MethodPut, "/api/agent-notices/*"},
	{http.MethodPatch, "/api/settings"},
	{http.MethodPost, "/api/settings/reset"},
	// The pause is the human's brake: an agent neither applies nor lifts it,
	// and never stops every task.
	{http.MethodPost, "/api/pause"},
	{http.MethodPost, "/api/resume"},
	{http.MethodPost, "/api/stop-all"},
	{http.MethodPost, "/api/webhooks/test"},
	// Where notifications go is the human's choice: a push device receives
	// them on a phone, and releasing held ones sends them now.
	{"", "/api/push/**"},
	{http.MethodPost, "/api/notifications/held/release"},
	// The tray spans every project and remembers what a person has read. An
	// agent reads what waits in its own project with GET /api/waiting.
	{http.MethodGet, "/api/notifications"},
	{http.MethodPost, "/api/notifications/read"},
	// Watching is a person's own subscription; an agent has no account.
	{http.MethodPut, "/api/tasks/*/watch"},
	{http.MethodDelete, "/api/tasks/*/watch"},
	{http.MethodPost, "/api/projects"},
	// A clone writes a folder anywhere the operator can, as the operator,
	// and may sign in with a connection's token.
	{http.MethodPost, "/api/projects/clone"},
	{"", "/api/projects/clone/**"},
	// A sample project is a project too, written into the data directory.
	{http.MethodPost, "/api/projects/sample"},
	// What a person should know before they choose sandbox or host for one.
	{http.MethodGet, "/api/projects/places"},
	{http.MethodPatch, "/api/projects/*"},
	{http.MethodPut, "/api/projects/*/cost-policy"},
	// What holds the project's agents is not theirs to loosen.
	{http.MethodPut, "/api/projects/*/sandbox"},
	{http.MethodPut, "/api/projects/*/sandbox/personal"},
	{"", "/api/projects/*/sandbox/move"},
	{http.MethodGet, "/api/projects/*/sandbox/moves"},
	{http.MethodPut, "/api/spend-policy"},
	{http.MethodDelete, "/api/projects/*"},
	// Deleting a sample removes its folder, its worktrees and its tasks.
	{http.MethodDelete, "/api/projects/*/sample"},
	{http.MethodPost, "/api/projects/*/import"},
	// Skills loaded from GitHub and imported packs put third-party text into every task's context.
	{http.MethodPost, "/api/skill-sources"},
	{http.MethodPost, "/api/skill-sources/*/pull"},
	{http.MethodPost, "/api/packs/import"},
	{http.MethodPost, "/api/projects/*/checkout"},
	{http.MethodPost, "/api/projects/*/pull"},
	{http.MethodPost, "/api/projects/*/fetch"},
}

// humanGate reports whether method and the canonical path p name a route only
// the human may call.
func humanGate(method, p string) bool {
	seg := pathSegments(p)
	for _, g := range humanGateRoutes {
		if g.method != "" && g.method != method {
			continue
		}
		if segmentsMatch(pathSegments(g.pattern), seg) {
			return true
		}
	}
	return false
}

func pathSegments(p string) []string {
	return strings.Split(strings.Trim(p, "/"), "/")
}

func segmentsMatch(pattern, seg []string) bool {
	for i, want := range pattern {
		if want == "**" {
			return i == len(pattern)-1 && len(seg) > i
		}
		if i >= len(seg) {
			return false
		}
		if want != "*" && want != seg[i] {
			return false
		}
		if want == "*" && seg[i] == "" {
			return false
		}
	}
	return len(pattern) == len(seg)
}
