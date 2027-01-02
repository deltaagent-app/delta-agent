package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
)

// Auto-answer rules answer an approval dialog without a person.
// The parser reads the request a permission dialog asks for (a command,
// edits to files, a web fetch or an MCP tool; prompt.request) only when the
// agent draws it in a shape it knows exactly. A command drawn on several
// lines, and an MCP tool OpenCode names "<server>_<tool>", are named only by
// the agent's own log (dialog_confirm.go), or for a direct
// OpenCode tool by the MCP servers the run has configured, and the
// tool of Claude's MCP approval only by the record Delta Agent's hook makes of
// the call.
// When an enabled rule of the task's project matches all of the request,
// the dialog is answered with its allow-once option through the same
// verified path a person's answer takes (answerClaimed), and recorded as the
// rule's: on the timeline (dialog.answer with by "rule") and in the
// conversation. Nobody is notified of a question a rule answers; one the
// rule fails to answer is notified then, and left to a person.
//
// Only a person decides about rules: the API refuses an agent's run token on
// every write route (humanGateRoutes), and what an Agent-mode agent proposes
// waits for an admin at every level (thread_dialog_rule_action.go).

const (
	// maxRulePattern caps a rule's pattern.
	maxRulePattern = 500
	// maxRuleNote caps a rule's note.
	maxRuleNote = 300
	// ruleAnswerTimeout bounds one rule's answer, the wait for an answer in
	// flight included.
	ruleAnswerTimeout = 30 * time.Second
	// ruleClaimWait is how long a rule's answer waits for one already in
	// flight on the task (a person's, or the rule's answer to the dialog
	// before) to finish.
	ruleClaimWait = 8 * time.Second
	// ruleLookupTimeout bounds reading a project's rules.
	ruleLookupTimeout = 2 * time.Second
)

// commandOperators are the characters a prefix rule refuses after its
// pattern: they chain, substitute, redirect or escape, so the command would
// run more than the pattern names.
const commandOperators = ";&|`$<>()\\\n\r"

// DialogRuleInput creates or changes a rule. Nil fields are left as they
// are on an update.
type DialogRuleInput struct {
	Kind    *string `json:"kind"`
	Match   *string `json:"match"`
	Pattern *string `json:"pattern"`
	Note    *string `json:"note"`
	Enabled *bool   `json:"enabled"`
}

// ListDialogRules returns one project's rules in creation order.
func (o *Orchestrator) ListDialogRules(ctx context.Context, projectID string) ([]model.DialogRule, error) {
	if strings.TrimSpace(projectID) == "" {
		return []model.DialogRule{}, nil
	}
	return o.st.ListDialogRules(ctx, store.DialogRuleFilter{ProjectID: projectID})
}

// GetDialogRule returns one rule.
func (o *Orchestrator) GetDialogRule(ctx context.Context, id string) (*model.DialogRule, error) {
	r, err := o.st.GetDialogRule(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: dialog rule %s", ErrNotFound, id)
		}
		return nil, err
	}
	return r, nil
}

// CreateDialogRule validates and stores a rule of projectID. A new rule is
// enabled unless the input says otherwise; a command rule matches exactly
// unless it asks for a prefix.
func (o *Orchestrator) CreateDialogRule(ctx context.Context, projectID string, in DialogRuleInput) (*model.DialogRule, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, fmt.Errorf("%w: a dialog rule belongs to a project; send X-Platform-Project", ErrInvalid)
	}
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	r := model.DialogRule{ProjectID: projectID, Enabled: true}
	applyDialogRuleInput(&r, in)
	if err := normalizeDialogRule(&r); err != nil {
		return nil, err
	}
	created, err := o.st.CreateDialogRule(ctx, r)
	if err != nil {
		return nil, err
	}
	if created.Enabled {
		o.answerWaitingByRules(created.ProjectID)
	}
	return created, nil
}

// UpdateDialogRule applies a partial update. Answers the rule already gave
// stay on the timeline as they were.
func (o *Orchestrator) UpdateDialogRule(ctx context.Context, id string, in DialogRuleInput) (*model.DialogRule, error) {
	r, err := o.GetDialogRule(ctx, id)
	if err != nil {
		return nil, err
	}
	kind := r.Kind
	applyDialogRuleInput(r, in)
	if r.Kind != kind && in.Match == nil {
		// A rule turned into the other kind takes that kind's default match.
		r.Match = ""
	}
	if err := normalizeDialogRule(r); err != nil {
		return nil, err
	}
	r.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateDialogRule(ctx, *r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: dialog rule %s", ErrNotFound, id)
		}
		return nil, err
	}
	if updated.Enabled {
		o.answerWaitingByRules(updated.ProjectID)
	}
	return updated, nil
}

// answerWaitingByRules offers the dialog each live task of projectID waits
// on to the project's rules, as setPending does when it reads one. A rule a
// person makes or turns on while a task waits on a request it allows (the
// approval bar's "Always allow in this project") answers it now,
// not at the sweep's next re-read of the screen, up to 20 s later. A dialog
// a rule already failed to answer stays with the person (ruleCandidateLocked).
func (o *Orchestrator) answerWaitingByRules(projectID string) {
	if projectID == "" {
		return
	}
	type waiting struct {
		taskID, runID string
		d             *model.Dialog
	}
	var list []waiting
	o.mu.Lock()
	for id, ar := range o.active {
		if ar.task.ProjectID == projectID && ruleCandidateLocked(ar, ar.dialog, false) {
			list = append(list, waiting{taskID: id, runID: ar.run.ID, d: ar.dialog})
		}
	}
	o.mu.Unlock()
	for _, w := range list {
		if claim, outcome := o.claimRule(w.taskID, w.runID, projectID, w.d, claimOffer); outcome == ruleClaimed {
			o.startRuleAnswer(w.taskID, w.runID, claim)
		}
	}
}

// DeleteDialogRule removes a rule.
func (o *Orchestrator) DeleteDialogRule(ctx context.Context, id string) error {
	if err := o.st.DeleteDialogRule(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: dialog rule %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

func applyDialogRuleInput(r *model.DialogRule, in DialogRuleInput) {
	if in.Kind != nil {
		r.Kind = strings.TrimSpace(*in.Kind)
	}
	if in.Match != nil {
		r.Match = strings.TrimSpace(*in.Match)
	}
	if in.Pattern != nil {
		r.Pattern = strings.TrimSpace(*in.Pattern)
	}
	if in.Note != nil {
		r.Note = strings.TrimSpace(*in.Note)
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
}

// normalizeDialogRule fills the default match, tidies the pattern and
// refuses a rule that could not mean what it says.
func normalizeDialogRule(r *model.DialogRule) error {
	switch r.Kind {
	case model.DialogRuleCommand:
		if r.Match == "" {
			r.Match = model.DialogMatchExact
		}
		if r.Match != model.DialogMatchExact && r.Match != model.DialogMatchPrefix {
			return fmt.Errorf("%w: a command rule matches exact or prefix", ErrInvalid)
		}
	case model.DialogRuleEdit:
		if r.Match == "" {
			r.Match = model.DialogMatchPath
		}
		if r.Match != model.DialogMatchPath {
			return fmt.Errorf("%w: an edit rule matches path", ErrInvalid)
		}
	case model.DialogRuleFetch:
		if r.Match == "" {
			r.Match = model.DialogMatchDomain
		}
		if r.Match != model.DialogMatchDomain {
			return fmt.Errorf("%w: a fetch rule matches domain", ErrInvalid)
		}
	case model.DialogRuleTool:
		if r.Match == "" {
			r.Match = model.DialogMatchServer
		}
		if r.Match != model.DialogMatchServer {
			return fmt.Errorf("%w: a tool rule matches server", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: kind must be command, edit, fetch or tool", ErrInvalid)
	}
	if len([]rune(r.Note)) > maxRuleNote {
		return fmt.Errorf("%w: note is longer than %d characters", ErrInvalid, maxRuleNote)
	}
	if r.Pattern == "" {
		return fmt.Errorf("%w: pattern is required", ErrInvalid)
	}
	if len([]rune(r.Pattern)) > maxRulePattern {
		return fmt.Errorf("%w: pattern is longer than %d characters", ErrInvalid, maxRulePattern)
	}
	if strings.ContainsAny(r.Pattern, "\n\r") {
		// No rule allows a command that spans several lines (commandAllowed).
		return fmt.Errorf("%w: a rule is one line: a command that spans several lines always waits for a person; put a script the agent runs often in a file and allow the command that runs it", ErrInvalid)
	}
	if strings.ContainsFunc(r.Pattern, unicode.IsControl) {
		return fmt.Errorf("%w: pattern cannot hold a control character", ErrInvalid)
	}
	switch r.Match {
	case model.DialogMatchPrefix:
		// "go test *" and Claude's "go test:*" both mean "go test".
		for _, star := range []string{":*", " *"} {
			r.Pattern = strings.TrimSpace(strings.TrimSuffix(r.Pattern, star))
		}
		if r.Pattern == "" || r.Pattern == "*" {
			return fmt.Errorf("%w: a prefix rule names the start of a command", ErrInvalid)
		}
		if strings.ContainsAny(r.Pattern, commandOperators) {
			return fmt.Errorf("%w: a prefix rule cannot hold shell operators (; & | ` $ < > ( ) \\); use an exact rule for that command", ErrInvalid)
		}
	case model.DialogMatchPath:
		p := strings.ReplaceAll(r.Pattern, "\\", "/")
		if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
			return fmt.Errorf("%w: a path rule is relative to the task's working directory", ErrInvalid)
		}
		p = strings.TrimPrefix(p, "./")
		for _, seg := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
			switch seg {
			case "":
				return fmt.Errorf("%w: a path rule has an empty segment", ErrInvalid)
			case ".", "..":
				return fmt.Errorf("%w: a path rule cannot step out of the working directory", ErrInvalid)
			case ".git":
				return fmt.Errorf("%w: edits under .git are never answered by a rule", ErrInvalid)
			case "**":
				continue
			}
			if _, err := path.Match(seg, ""); err != nil {
				return fmt.Errorf("%w: %q is not a valid glob", ErrInvalid, seg)
			}
		}
		r.Pattern = p
	case model.DialogMatchDomain:
		host := strings.ToLower(strings.TrimSuffix(r.Pattern, "."))
		if !validHostName(strings.TrimPrefix(host, "*.")) {
			return fmt.Errorf("%w: a fetch rule names a host (docs.example.org) or every host under a domain (*.example.org)", ErrInvalid)
		}
		r.Pattern = host
	case model.DialogMatchServer:
		server, tool, scoped := strings.Cut(r.Pattern, "/")
		if !mcpNameRE.MatchString(server) {
			return fmt.Errorf("%w: a tool rule names an MCP server, or a server and its tools (server/tool, server/read_*)", ErrInvalid)
		}
		if scoped {
			if tool == "" || strings.Contains(tool, "/") {
				return fmt.Errorf("%w: a tool rule names one server and a tool pattern after it", ErrInvalid)
			}
			if _, err := path.Match(tool, ""); err != nil {
				return fmt.Errorf("%w: %q is not a valid glob", ErrInvalid, tool)
			}
		}
	}
	return nil
}

// mcpNameRE is an MCP server name a tool rule can name: the names agents
// accept in their configuration, which the parser reads off the screen.
var mcpNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validHostName reports whether s is a DNS host name of two labels or more
// (letters, digits and inner hyphens) under a top-level label that is not
// all digits: no address, port or path.
func validHostName(s string) bool {
	labels := strings.Split(s, ".")
	if len(s) > 253 || len(labels) < 2 || !strings.ContainsFunc(labels[len(labels)-1], unicode.IsLetter) {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// matchDialogRules returns the first enabled rule that allows all of req for
// a task working in workdir, or nil.
func matchDialogRules(rules []model.DialogRule, req *model.DialogRequest, workdir string) *model.DialogRule {
	if req == nil {
		return nil
	}
	for i := range rules {
		r := &rules[i]
		if r.Enabled && ruleAllows(*r, req, workdir) {
			return r
		}
	}
	return nil
}

// ruleAllows reports whether r covers all of req.
func ruleAllows(r model.DialogRule, req *model.DialogRequest, workdir string) bool {
	switch {
	case r.Kind == model.DialogRuleCommand && req.Kind == model.DialogRequestCommand:
		return commandAllowed(r.Match, r.Pattern, req.Command)
	case r.Kind == model.DialogRuleEdit && req.Kind == model.DialogRequestEdit:
		if len(req.Paths) == 0 {
			return false
		}
		for _, p := range req.Paths {
			rel, ok := workdirPath(workdir, p)
			if !ok || !globMatch(r.Pattern, rel) {
				return false
			}
		}
		return true
	case r.Kind == model.DialogRuleFetch && req.Kind == model.DialogRequestFetch:
		return domainAllowed(r.Pattern, prompt.FetchHost(req.URL))
	case r.Kind == model.DialogRuleTool && req.Kind == model.DialogRequestTool:
		return toolAllowed(r.Pattern, req.Server, req.Tool)
	}
	return false
}

// domainAllowed matches a fetched URL's host against a fetch rule: the host
// itself, or with "*." any host under the domain but not the domain itself.
func domainAllowed(pattern, host string) bool {
	if host == "" || pattern == "" {
		return false
	}
	if domain, ok := strings.CutPrefix(pattern, "*."); ok {
		return strings.HasSuffix(host, "."+domain)
	}
	return host == pattern
}

// toolAllowed matches an MCP tool approval against a tool rule: "server"
// allows every tool of the server, "server/glob" the tools the glob
// matches. A dialog that names no tool (Claude's, until the run's record of
// the call named it) is allowed only by a rule for the whole server, and
// one that names no server (OpenCode's, until the agent's log split it) by
// none.
func toolAllowed(pattern, server, tool string) bool {
	want, glob, scoped := strings.Cut(pattern, "/")
	if server == "" || want != server {
		return false
	}
	if !scoped {
		return true
	}
	if tool == "" {
		return false
	}
	ok, err := path.Match(glob, tool)
	return err == nil && ok
}

// commandAllowed matches a command against a rule's pattern. A prefix rule
// takes the pattern alone or followed by a space and arguments with no shell
// operator in them, so "go test" never allows "go test ./... && curl … | sh".
//
// No rule allows a command that spans several lines: a script the
// agent's log names (a heredoc, inline Python, a loop) always waits for a
// person. Such scripts are seldom run twice alike, a person could not copy
// one exactly from a dialog that cannot tell a wrap from a newline, and a
// rule would no longer read on one line. A script run often belongs in a
// file, and a rule allows the command that runs it.
func commandAllowed(match, pattern, command string) bool {
	command = strings.TrimSpace(command)
	if command == "" || pattern == "" || strings.ContainsAny(command, "\n\r") {
		return false
	}
	switch match {
	case model.DialogMatchExact:
		return command == pattern
	case model.DialogMatchPrefix:
		if command == pattern {
			return true
		}
		rest, ok := strings.CutPrefix(command, pattern+" ")
		return ok && !strings.ContainsAny(rest, commandOperators)
	}
	return false
}

// workdirPath returns p relative to workdir, slash-separated, when it names
// a file inside it: not the directory itself, nothing under .git, and no
// symlink on the way that leads out of it. A dialog names a file relative to
// the agent's working directory or absolutely.
func workdirPath(workdir, p string) (string, bool) {
	if workdir == "" || p == "" || strings.HasPrefix(p, "~") {
		return "", false
	}
	root := filepath.Clean(workdir)
	full := filepath.FromSlash(p)
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, full)
	}
	full = filepath.Clean(full)
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".git" {
			return "", false
		}
	}
	if !resolvesInside(root, full) {
		return "", false
	}
	return rel, true
}

// resolvesInside reports whether full, with every symlink on its existing
// part resolved, is still under root (resolved too). The part that does not
// exist yet cannot be a link; a part that exists but cannot be resolved
// (a link into a folder the server may not read) is not taken to be inside.
func resolvesInside(root, full string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	for cur := full; ; {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			rel, err := filepath.Rel(realRoot, real)
			return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		}
		if _, lerr := os.Lstat(cur); !errors.Is(lerr, fs.ErrNotExist) {
			return false
		}
		next := filepath.Dir(cur)
		if next == cur || len(next) < len(root) {
			return false
		}
		cur = next
	}
}

// globMatch matches a slash-separated relative path against a rule's glob:
// path.Match per segment, "**" for any number of segments, and a trailing
// "/" for everything under a directory.
func globMatch(pattern, p string) bool {
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return len(segs) > 0
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], segs[0]); err != nil || !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

// ruleCandidateLocked reports whether d, read for the blocked task of ar,
// is a request a rule might answer. parking is set while a start caches the
// dialog of an agent found blocked, before it moves the task to
// needs_input. Called with o.mu held.
func ruleCandidateLocked(ar *activeRun, d *model.Dialog, parking bool) bool {
	if d == nil || (!parking && ar.task.Status != model.TaskNeedsInput) ||
		ar.task.ProjectID == "" || ar.spend.paused || ar.ruleFailed == d.ID {
		return false
	}
	return d.Request != nil || folderTrustDialog(ar.run, d) != nil
}

// ruleOutcome is what claimRule found for a dialog.
type ruleOutcome int

const (
	// ruleNone: no rule answers the dialog; a person does.
	ruleNone ruleOutcome = iota
	// ruleClaimed: a rule answers it, and its notices are claimed.
	ruleClaimed
	// ruleBusy: a rule is answering it already, or waits for the agent's
	// log to name its request.
	ruleBusy
	// ruleConfirming: the dialog shows a request the agent's log has to
	// name (needsLog) and does not hold yet. Its notices are held while
	// confirmLater reads the log again.
	ruleConfirming
)

// claimMode says who offers a dialog to the rules.
type claimMode int

const (
	// claimFresh: a dialog just read off the screen. A request the agent's
	// log has to name and does not hold yet is held for confirmLater, its
	// notices with it.
	claimFresh claimMode = iota
	// claimRetry: confirmLater reading the agent's log again.
	claimRetry
	// claimOffer: a rule just made or turned on, offered the dialog a task
	// already waits on (answerWaitingByRules). A person was told of it
	// already, so nothing is held; a call the log does not hold yet is left
	// to the sweep's next read.
	claimOffer
)

// ruleClaim is a dialog a rule or remembered folder trust answers.
type ruleClaim struct {
	rule model.DialogRule
	// folderTrust is set when remembered project folder trust answers the
	// dialog instead of a dialog rule (folder_trust.go).
	folderTrust *prompt.FolderTrust
	// dialog is the dialog with the request the rule allowed: for a
	// request the agent's log has to name, with what the log named.
	dialog *model.Dialog
	// logged is set when the agent's log named the request, and call is
	// the tool call of the log that did; the log is read again right
	// before the answer goes out.
	logged bool
	call   string
}

// claimRule looks for a rule of the task's project that allows the request
// of d. When one does, it marks the dialog as the rule's and claims its
// notifications, so nobody is told about a question that is answered for
// them, and returns the claim; startRuleAnswer then sends the answer. A
// request the screen cannot name alone is named by the agent's log first
// (confirmRequest), every time: what the log named before, which the cached
// dialog shows, is never matched again unread.
func (o *Orchestrator) claimRule(taskID, runID, projectID string, d *model.Dialog, mode claimMode) (*ruleClaim, ruleOutcome) {
	if o.st == nil || d == nil {
		return nil, ruleNone
	}
	if d.Request == nil {
		return o.claimFolderTrust(taskID, runID, projectID, d)
	}
	if o.inSandbox(taskID, runID) {
		// The project's rules stopped when it moved: what such an agent may do
		// is settled by its sandbox, and a question it still shows is a person's.
		return nil, ruleNone
	}
	ctx, cancel := context.WithTimeout(o.schedCtx, ruleLookupTimeout)
	rules, err := o.st.ListDialogRules(ctx, store.DialogRuleFilter{ProjectID: projectID, EnabledOnly: true})
	cancel()
	if err != nil {
		o.log.Warn("dialog rules: read", "task", taskID, "project", projectID, "err", err)
		return nil, ruleNone
	}
	req := asShown(d.Request)
	logged := needsLog(req)
	// A rule's kind is the kind of request it allows: without one of this
	// kind the log is not read.
	ofKind := slices.ContainsFunc(rules, func(r model.DialogRule) bool { return r.Kind == req.Kind })
	if len(rules) == 0 || logged && !ofKind {
		return nil, ruleNone
	}
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || o.closed {
		o.mu.Unlock()
		return nil, ruleNone
	}
	if ar.ruleAnswering == d.ID || mode != claimRetry && ar.ruleConfirming == d.ID {
		o.mu.Unlock()
		return nil, ruleBusy
	}
	src := o.runLogOf(ar.run)
	answered := maps.Clone(ar.ruleCalls)
	workdir := workspaceCwd(ar.task, ar.run)
	runnerID := ar.run.RunnerID
	o.mu.Unlock()

	if !logged && toolByLog(req) && matchDialogRules(rules, req, workdir) == nil && scopedToolRule(rules, req.Server) {
		// Only a rule for some of the server's tools may answer it: the
		// run's record of the call names the tool.
		logged = true
	}

	if logged && runnerID != "" && !o.runnerReadsLogs(runnerID) {
		// The agent's log is on its runner, which reads it for this check;
		// one of an older build, or one away, cannot: a request
		// only the log can name is left to the human.
		return nil, ruleNone
	}
	var call string
	if logged {
		named, id, _, err := o.confirmRequest(src, req, answered)
		switch {
		case err == nil:
			req, call = named, id
		case errors.Is(err, errNotLogged):
			switch {
			case mode == claimOffer:
				return nil, ruleNone
			case mode == claimFresh && !o.holdForLog(taskID, runID, d):
				return nil, ruleNone
			}
			return nil, ruleConfirming
		default:
			o.log.Info("dialog: request not named by the agent's log", "task", taskID, "dialog", d.ID, "reason", err)
			return nil, ruleNone
		}
	}
	rule := matchDialogRules(rules, req, workdir)
	if rule == nil {
		return nil, ruleNone
	}
	o.mu.Lock()
	ar, ok = o.active[taskID]
	switch {
	case !ok || ar.run.ID != runID || o.closed:
		o.mu.Unlock()
		return nil, ruleNone
	case ar.ruleAnswering == d.ID:
		o.mu.Unlock()
		return nil, ruleBusy
	}
	ar.ruleAnswering = d.ID
	o.mu.Unlock()

	// Taken now, the needs_input notice of a transition waiting for this
	// dialog finds it sent and sends nothing (awaitNoticeDialog).
	o.claimNotice(dialogNoticeKey(noticeChannels, taskID, runID, d), dialogNoticeTTL)
	o.claimNotice(dialogNoticeKey(noticeDesktop, taskID, runID, d), dialogNoticeTTL)
	return &ruleClaim{rule: *rule, dialog: withRequest(d, req), logged: logged, call: call}, ruleClaimed
}

// inSandbox reports whether the task's live run has a sandbox recipe.
func (o *Orchestrator) inSandbox(taskID, runID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.run.ID == runID && ar.run.Sandbox != nil
}

// scopedToolRule reports whether rules hold one for some of server's tools
// ("server/glob").
func scopedToolRule(rules []model.DialogRule, server string) bool {
	return slices.ContainsFunc(rules, func(r model.DialogRule) bool {
		s, _, scoped := strings.Cut(r.Pattern, "/")
		return r.Kind == model.DialogRuleTool && scoped && s == server
	})
}

// startRuleAnswer sends the answer claimRule claimed a dialog for.
func (o *Orchestrator) startRuleAnswer(taskID, runID string, claim *ruleClaim) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || o.closed {
		o.mu.Unlock()
		return
	}
	// Set once the task waits on the dialog, so a needs_input notice of
	// that wait knows a rule took the question up (awaitNoticeDialog).
	ar.ruleAnsweredAt = time.Now()
	o.ruleAnswerWG.Add(1)
	o.mu.Unlock()
	if claim.folderTrust != nil {
		o.log.Info("dialog: answering folder trust", "task", taskID, "dialog", claim.dialog.ID, "folder", claim.folderTrust.Path)
	} else {
		o.log.Info("dialog: answering by rule", "task", taskID, "dialog", claim.dialog.ID, "rule", claim.rule.ID, "call", claim.call)
	}
	go func() {
		defer o.ruleAnswerWG.Done()
		o.runRuleAnswer(taskID, runID, claim)
	}()
}

// runRuleAnswer answers the claimed dialog with its allow-once option on
// behalf of the rule. A failure leaves the dialog to a person, who is
// notified of it then.
func (o *Orchestrator) runRuleAnswer(taskID, runID string, claim *ruleClaim) {
	d, rule := claim.dialog, claim.rule
	ctx, cancel := context.WithTimeout(o.schedCtx, ruleAnswerTimeout)
	defer cancel()
	answer := o.answerAsRule
	if claim.folderTrust != nil {
		answer = o.answerFolderTrust
	}
	err := answer(ctx, taskID, runID, claim)

	var title string
	var current *model.Dialog
	o.mu.Lock()
	ar, live := o.active[taskID]
	live = live && ar.run.ID == runID
	if live {
		if ar.ruleAnswering == d.ID {
			ar.ruleAnswering = ""
		}
		if err != nil && !errors.Is(err, errRuleDialogGone) {
			ar.ruleFailed = d.ID
		}
		title, current = ar.task.Title, ar.dialog
	}
	o.mu.Unlock()
	switch {
	case err == nil && claim.folderTrust != nil:
	case err == nil:
		if mErr := o.st.MarkDialogRuleUsed(context.WithoutCancel(ctx), rule.ID, time.Now().UTC()); mErr != nil {
			o.log.Warn("dialog rules: count use", "rule", rule.ID, "err", mErr)
		}
	case errors.Is(err, errRuleDialogGone):
		o.log.Info("dialog: rule answer dropped", "task", taskID, "dialog", d.ID, "rule", rule.ID, "reason", err)
	default:
		o.log.Warn("dialog: rule answer failed", "task", taskID, "dialog", d.ID, "rule", rule.ID, "err", err)
		if live && current != nil && current.ID == d.ID {
			// A person answers it after all: tell them.
			o.forgetDialogNotice(taskID, runID, d)
			failPayload := map[string]any{"dialog": d.ID, "error": err.Error()}
			if claim.folderTrust != nil {
				failPayload["by"] = "folder_trust"
			} else {
				failPayload["rule"] = rule.ID
			}
			o.timeline(context.WithoutCancel(ctx), taskID, runID, "dialog.rule_failed", failPayload)
			o.notifyNewDialog(taskID, runID, title, d)
		}
	}
}

// errRuleDialogGone reports that the dialog a rule was to answer left the
// screen, or the task stopped waiting on it, before the answer could start:
// nothing was sent, and nothing is left to answer.
var errRuleDialogGone = errors.New("the dialog is no longer shown")

// answerAsRule claims the task's answer once any answer in flight is done,
// then answers the claimed dialog as its rule. A request the agent's log
// named is checked against the log once more right before the keys go out
// (recheckRequest).
func (o *Orchestrator) answerAsRule(ctx context.Context, taskID, runID string, claim *ruleClaim) error {
	if o.client() == nil {
		return ErrUnavailable
	}
	d := claim.dialog
	deadline := time.Now().Add(ruleClaimWait)
	for {
		la, err := o.claimRuleAnswer(taskID, runID, d.ID)
		if err == nil {
			defer o.releaseAnswer(la)
			if claim.folderTrust != nil {
				la.folderTrust = claim.folderTrust
				allow := claim.folderTrust.Allow
				return o.answerClaimed(ctx, la, DialogAnswer{DialogID: d.ID, Option: &allow})
			}
			la.rule, la.request = &claim.rule, d.Request
			if claim.logged {
				call, err := o.recheckRequest(taskID, runID, d.Request)
				if err != nil {
					return err
				}
				la.call = call
			}
			allow := d.Request.Allow
			return o.answerClaimed(ctx, la, DialogAnswer{DialogID: d.ID, Option: &allow})
		}
		if !errors.Is(err, errAnswerInFlight) {
			return err
		}
		if time.Now().After(deadline) {
			return conflict("another answer to this task was still being sent")
		}
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return err
		}
	}
}

// errAnswerInFlight reports that another answer holds the task's claim.
var errAnswerInFlight = errors.New("an answer is in flight")

// claimRuleAnswer is claimAnswer for a rule: it claims only while the task
// still shows dialog id from run runID, and says when another answer holds
// the claim, which the rule then waits for.
func (o *Orchestrator) claimRuleAnswer(taskID, runID, id string) (liveAgent, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	switch {
	case !ok || ar.run.ID != runID || o.closed:
		return liveAgent{}, errRuleDialogGone
	case ar.answering:
		return liveAgent{}, errAnswerInFlight
	case ar.dialog == nil || ar.dialog.ID != id || ar.task.Status != model.TaskNeedsInput:
		return liveAgent{}, errRuleDialogGone
	case ar.spend.paused:
		return liveAgent{}, conflict("the task is paused at its spend limit")
	}
	ar.answering = true
	target := ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	return liveAgent{
		taskID: taskID, runID: ar.run.ID, target: target,
		paneID: ar.run.PaneID, kind: ar.run.AgentKind, unreported: ar.unreported,
	}, nil
}

// forgetDialogNotice drops what was claimed for dialog d of a run, so its
// notification can go out.
func (o *Orchestrator) forgetDialogNotice(taskID, runID string, d *model.Dialog) {
	o.webhookMu.Lock()
	defer o.webhookMu.Unlock()
	delete(o.webhookSeen, dialogNoticeKey(noticeChannels, taskID, runID, d))
	delete(o.webhookSeen, dialogNoticeKey(noticeDesktop, taskID, runID, d))
}

// ruleArgs are the values msgAnsweredByRule names for the rule that
// answered: rule is its kind, with the values that kind shows, each cut at
// max runes.
func ruleArgs(r model.DialogRule, max int) i18n.Args {
	cut := func(s string) string { return truncateRunes(s, max) }
	switch {
	case r.Kind == model.DialogRuleEdit:
		return i18n.Args{"rule": "edit", "pattern": cut(r.Pattern)}
	case r.Kind == model.DialogRuleFetch:
		return i18n.Args{"rule": "fetch", "pattern": cut(r.Pattern)}
	case r.Kind == model.DialogRuleTool:
		if server, tool, ok := strings.Cut(r.Pattern, "/"); ok {
			return i18n.Args{"rule": "tool", "ruleTool": cut(tool), "ruleServer": cut(server)}
		}
		return i18n.Args{"rule": "serverTools", "pattern": cut(r.Pattern)}
	case r.Match == model.DialogMatchPrefix:
		return i18n.Args{"rule": "prefix", "pattern": cut(r.Pattern)}
	default:
		return i18n.Args{"rule": "command", "pattern": cut(r.Pattern)}
	}
}
