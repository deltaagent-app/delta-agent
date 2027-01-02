package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/userauth"
)

// Roles. Once user accounts exist every human request carries a
// role: the signed-in user's, or admin for the shared operator token. With
// no account the caller is the operator, as before, and holds every role.
//
//   - viewer reads what the UI shows and changes nothing but its own
//     account (its password, sessions and personal tokens). It never starts
//     an agent, types into one, or reads a secret value.
//   - operator does everything a task needs: create, start, steer and stop
//     tasks, answer dialogs, merge, open pull requests, mark work done, keep
//     the backlog and the library.
//   - admin also changes what holds for everyone: settings, users,
//     projects, checks, auto-answer rules, connections, secrets, registry
//     and agent sign-ins, spend policy, backups.
//
// Every route an admin alone may call that changes something is also a
// human gate (humanGateRoutes), so an operator cannot reach it through an
// agent's run token; TestAdminRoutesAreHumanGates keeps that true.

// adminRoutes are the routes only an admin may call. "*" matches one path
// segment; a trailing "**" one or more. A method of "" matches any.
var adminRoutes = []struct{ method, pattern string }{
	// Users and backups.
	{http.MethodGet, "/api/users"},
	{http.MethodPost, "/api/users"},
	{http.MethodPatch, "/api/users/*"},
	{http.MethodDelete, "/api/users/*"},
	{"", "/api/admin/**"},
	{http.MethodDelete, "/api/admin/backups/*"},
	// Settings, health fixes and the server's file system. A manual release
	// check makes an outbound request, which an admin's opt-in controls.
	{http.MethodPatch, "/api/settings"},
	{http.MethodPost, "/api/settings/reset"},
	{http.MethodPost, "/api/updates/check"},
	{http.MethodPost, "/api/health/fix"},
	{http.MethodPost, "/api/webhooks/test"},
	{http.MethodGet, "/api/fs"},
	// Remote runners: other machines that run agents, and their tokens.
	{http.MethodPost, "/api/runners"},
	{http.MethodPatch, "/api/runners/*"},
	{http.MethodDelete, "/api/runners/*"},
	{http.MethodPost, "/api/runners/*/token"},
	// Projects: where agents work, what they may spend.
	{http.MethodPost, "/api/projects"},
	{http.MethodPost, "/api/projects/clone"},
	{"", "/api/projects/clone/**"},
	{http.MethodPost, "/api/projects/sample"},
	{http.MethodGet, "/api/projects/places"},
	{http.MethodPatch, "/api/projects/*"},
	{http.MethodDelete, "/api/projects/*"},
	{http.MethodDelete, "/api/projects/*/sample"},
	{http.MethodPost, "/api/projects/*/import"},
	{http.MethodPut, "/api/projects/*/cost-policy"},
	{http.MethodPut, "/api/projects/*/sandbox"},
	{http.MethodPut, "/api/projects/*/sandbox/personal"},
	{"", "/api/projects/*/sandbox/move"},
	{http.MethodGet, "/api/projects/*/sandbox/moves"},
	{http.MethodPut, "/api/spend-policy"},
	// Commands the server runs, and standing answers given in a person's
	// name.
	{http.MethodPost, "/api/checks"},
	{http.MethodPatch, "/api/checks/*"},
	{http.MethodDelete, "/api/checks/*"},
	{http.MethodPost, "/api/dialog-rules"},
	{http.MethodPatch, "/api/dialog-rules/*"},
	{http.MethodDelete, "/api/dialog-rules/*"},
	// Third-party text in every task's context.
	{http.MethodPost, "/api/skill-sources"},
	{http.MethodPost, "/api/skill-sources/*/pull"},
	{http.MethodPost, "/api/packs/import"},
	// Credentials: secrets and their consent, connections, registry and
	// agent sign-ins, billing, the issue tracker's configuration.
	{http.MethodGet, "/api/tasks/*/secrets/*"},
	{http.MethodGet, "/api/tasks/*/connections/*/values/*"},
	{http.MethodPost, "/api/secrets"},
	{http.MethodPatch, "/api/secrets/*"},
	{http.MethodDelete, "/api/secrets/*"},
	{http.MethodPost, "/api/secret-requests/**"},
	{http.MethodPost, "/api/connections"},
	{http.MethodPost, "/api/connections/catalog/*"},
	{http.MethodPatch, "/api/connections/*"},
	{http.MethodDelete, "/api/connections/*"},
	{http.MethodPatch, "/api/projects/*/connections/*"},
	{http.MethodPut, "/api/projects/*/connections/*/tools"},
	{http.MethodPost, "/api/projects/*/connections/*/tools/refresh"},
	{http.MethodPost, "/api/registry-logins"},
	{http.MethodPatch, "/api/registry-logins/*"},
	{http.MethodDelete, "/api/registry-logins/*"},
	// Remote runners: machines that run agents, and the tokens that admit
	// them.
	{http.MethodPost, "/api/runners"},
	{http.MethodPatch, "/api/runners/*"},
	{http.MethodDelete, "/api/runners/*"},
	{http.MethodPost, "/api/runners/*/token"},
	{http.MethodPost, "/api/claude/accounts"},
	{http.MethodPut, "/api/claude/accounts/*/folder"},
	{http.MethodDelete, "/api/claude/accounts/*"},
	{http.MethodPut, "/api/agent-accounts"},
	{http.MethodPut, "/api/agent-billing"},
	{http.MethodPut, "/api/agent-logins"},
	{http.MethodDelete, "/api/agent-logins"},
	{http.MethodPut, "/api/agent-notices/*"},
	{http.MethodPut, "/api/issues/tracker"},
	{http.MethodDelete, "/api/issues/tracker"},
	{http.MethodPatch, "/api/issues/settings"},
}

// operatorReads are the reads a viewer may not make: a full diagnostic
// dump of the server.
var operatorReads = []struct{ method, pattern string }{
	{http.MethodGet, "/api/health/diagnostics"},
	// Report a problem: versions, the checks, the configuration and the end
	// of the server's logs.
	{http.MethodGet, "/api/support/report"},
	{http.MethodGet, "/api/support/bundle"},
}

// selfRoutes change only the caller's own account; every role may call
// them. A push device belongs to the person who registered it, and watching
// a task changes only whose alerts it reaches: the orchestrator
// lets a person change only their own (a shared device is an admin's).
var selfRoutes = []struct{ method, pattern string }{
	{"", "/api/me"},
	{"", "/api/me/**"},
	{http.MethodPost, "/api/push/devices"},
	{http.MethodPatch, "/api/push/devices/*"},
	{http.MethodDelete, "/api/push/devices/*"},
	{http.MethodPost, "/api/push/devices/*/test"},
	{http.MethodPut, "/api/tasks/*/watch"},
	{http.MethodDelete, "/api/tasks/*/watch"},
	// What they have read in their notification tray.
	{http.MethodPost, "/api/notifications/read"},
}

// routeIn reports whether method and the canonical path p match an entry.
func routeIn(routes []struct{ method, pattern string }, method, p string) bool {
	seg := pathSegments(p)
	for _, g := range routes {
		if g.method != "" && g.method != method && (g.method != http.MethodGet || method != http.MethodHead) {
			continue
		}
		if segmentsMatch(pathSegments(g.pattern), seg) {
			return true
		}
	}
	return false
}

// Private Agent threads follow the ordinary viewer-read/operator-write
// split, including for accounts limited to some projects. Ownership is
// independent of role. They are intentionally outside selfRoutes.
//
// requiredRole is the least role that may call method on p.
func requiredRole(method, p string) string {
	switch {
	case routeIn(selfRoutes, method, p):
		return userauth.RoleViewer
	case routeIn(adminRoutes, method, p):
		return userauth.RoleAdmin
	case routeIn(operatorReads, method, p), isMutatingMethod(method):
		return userauth.RoleOperator
	default:
		return userauth.RoleViewer
	}
}

// roleAllows reports whether role may call method on p.
func roleAllows(role, method, p string) bool {
	return userauth.RoleRank(role) >= userauth.RoleRank(requiredRole(method, p))
}

// roleRefusal is the message of a 403 role_forbidden.
func roleRefusal(role, method, p string) string {
	switch requiredRole(method, p) {
	case userauth.RoleAdmin:
		return "only an admin can do this; your role is " + role
	default:
		return "a viewer can look but not change anything; ask an admin for the operator role"
	}
}
