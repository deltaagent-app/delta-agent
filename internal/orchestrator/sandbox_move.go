package orchestrator

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Moving a project into the sandbox, back, or outside it as an exception.
//
// planSandboxMove says what a move changes. The preview shows its answer, and
// the move stores it: it makes the plan again from what it reads in its own
// transaction and is refused when that is no longer the plan somebody saw
// (SandboxPlan.Revision). Only an admin moves a project: the routes are human
// gates, and every method here refuses an agent by itself as well.

// maxExceptionReason bounds the reason for an exception, in characters.
const maxExceptionReason = 500

// maxSandboxMoves is how many moves the history shows.
const maxSandboxMoves = 20

// SandboxMoveInput is the POST /api/projects/{id}/sandbox/move payload.
type SandboxMoveInput struct {
	// To is model.SandboxStateOn, model.SandboxStateOutside or
	// model.SandboxBack.
	To string `json:"to"`
	// Revision is the one of the plan the admin saw.
	Revision string `json:"revision"`
	// Choices answer every change with Choose set.
	Choices []SandboxChoice `json:"choices"`
	// Reason is why the project runs outside the sandbox.
	Reason string `json:"reason"`
	// AcceptClaudeWarning accepts Claude Code's warning for the server, and
	// Trust names the agents to trust the project's folder for.
	AcceptClaudeWarning bool     `json:"accept_claude_warning"`
	Trust               []string `json:"trust"`
}

// SandboxChoice is the mode an admin chose for one row.
type SandboxChoice struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Mode string `json:"mode"`
}

// SandboxPreview is a plan with whether the sandbox can start.
type SandboxPreview struct {
	model.SandboxPlan
	// Engine is the finding of what carries the sandbox out, for a move into
	// it. Blocked is set when it stops the move.
	Engine  *health.Check `json:"engine,omitempty"`
	Blocked bool          `json:"blocked"`
}

// sandboxMoveServer is what a plan depends on besides the stored facts.
type sandboxMoveServer struct {
	// custom reports whether a person added the kind of agent.
	custom func(kind string) bool
	// agents are the kinds the server runs.
	agents []string
	// servers are the ids of the MCP connections that reach the project, by
	// the name agents and approval rules know them by.
	servers map[string]string
}

func (o *Orchestrator) sandboxMoveServer(ctx context.Context, projectID string) (sandboxMoveServer, error) {
	cfg := o.conf()
	srv := sandboxMoveServer{
		custom:  func(kind string) bool { _, ok := cfg.CustomAgent(strings.TrimSpace(kind)); return ok },
		agents:  cfg.AgentKinds(),
		servers: map[string]string{},
	}
	conns, err := o.projectConnections(ctx, projectID)
	for _, c := range conns {
		if c.Kind == model.ConnectionMCP {
			srv.servers[c.Name] = c.ID
		}
	}
	return srv, err
}

// planSandboxMove is the move of a project to to. It only reads f.
func planSandboxMove(srv sandboxMoveServer, f *store.SandboxFacts, to string) (*model.SandboxPlan, error) {
	p := &f.Project
	plan := &model.SandboxPlan{
		ProjectID: p.ID, From: p.SandboxState(), To: to, Exception: p.SandboxException,
		Changes: []model.SandboxChange{}, Hosts: append([]string{}, p.SandboxSettings.Hosts...),
		Queued: f.Queued, Live: f.Live,
	}
	switch to {
	case model.SandboxStateOn:
		if plan.From == to {
			return nil, conflict("project %q runs its tasks in the sandbox already", p.Name)
		}
		planIntoSandbox(srv, f, plan)
	case model.SandboxStateOutside:
		if plan.From == to {
			return nil, conflict("project %q runs its tasks outside the sandbox already", p.Name)
		}
		if plan.From == model.SandboxStateOn {
			planOutOfSandbox(srv, f, plan)
		}
	case model.SandboxBack:
		if err := planSandboxBack(srv, f, plan); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: to must be %s, %s or %s, not %q", ErrInvalid,
			model.SandboxStateOn, model.SandboxStateOutside, model.SandboxBack, to)
	}
	plan.Revision = sandboxPlanRevision(*plan)
	return plan, nil
}

// planSandboxBack plans undoing the last move.
func planSandboxBack(srv sandboxMoveServer, f *store.SandboxFacts, plan *model.SandboxPlan) error {
	plan.Back = true
	switch {
	case plan.From == model.SandboxStateOff:
		return conflict("project %q has not moved, so there is nothing to go back to", f.Project.Name)
	case f.Last != nil && f.Last.From == model.SandboxStateOn:
		return conflict("before its exception project %q ran its tasks in the sandbox: move it there", f.Project.Name)
	case f.Last != nil:
		plan.To, plan.Restores = f.Last.From, f.Last.Exception
	case f.Born:
		return conflict("project %q started in the sandbox, so there is nothing to go back to; an admin can make it an exception outside it", f.Project.Name)
	case plan.From == model.SandboxStateOutside:
		return conflict("project %q left the sandbox for this exception: move it back into the sandbox", f.Project.Name)
	default:
		plan.To = model.SandboxStateOff
	}
	if plan.From == model.SandboxStateOn {
		planOutOfSandbox(srv, f, plan)
	}
	plan.Undoes = f.Last
	return nil
}

// sandboxRows are the project's defaults and every row with a mode.
func sandboxRows(f *store.SandboxFacts) []store.SandboxRow {
	p := &f.Project
	return append([]store.SandboxRow{
		{Kind: model.SandboxChangeDefault, ID: p.ID, Mode: p.PermissionMode},
		{Kind: model.SandboxChangeUnattended, ID: p.ID, Mode: p.UnattendedPermissionMode},
	}, f.Rows...)
}

// planIntoSandbox plans the modes, the approval rules, and what would
// otherwise stop each task.
func planIntoSandbox(srv sandboxMoveServer, f *store.SandboxFacts, plan *model.SandboxPlan) {
	for _, r := range sandboxRows(f) {
		c := model.SandboxChange{Kind: r.Kind, ID: r.ID, Name: r.Name, Agent: r.Agent, Off: r.Off, From: r.Mode}
		c.To, c.Effect, c.Choose = modeIntoSandbox(r.Kind, r.Mode)
		plan.Changes = append(plan.Changes, c)
	}
	tools := slices.Clone(f.Tools)
	for _, r := range f.Rules {
		c := model.SandboxChange{Kind: model.SandboxChangeRule, ID: r.ID, Name: r.Pattern, RuleKind: r.Kind, RuleMatch: r.Match}
		switch {
		case !r.Enabled:
			c.Off, c.Effect = true, model.SandboxEffectRuleOff
		case r.Kind == model.DialogRuleFetch:
			c.Host, c.Effect = hostOfRule(r.Pattern, plan.Hosts)
			if c.Effect == model.SandboxEffectHostAdded {
				plan.Hosts = append(plan.Hosts, c.Host)
			}
		case r.Kind == model.DialogRuleTool:
			c.Tools, c.Effect = toolsOfRule(r.Pattern, srv.servers, tools)
		default:
			c.Effect = model.SandboxEffectRuleStops
		}
		plan.Changes = append(plan.Changes, c)
	}
	if path := sandboxTrustPath(&f.Project); path != "" {
		for _, kind := range srv.agents {
			if asksFolderTrust(kind) {
				plan.Trust = append(plan.Trust, model.SandboxTrustAsk{Agent: kind, Path: path,
					Trusted: f.Trusts(store.SandboxTrust{Agent: kind, Path: path})})
			}
		}
	}
	if slices.Contains(srv.agents, transcript.AgentClaude) {
		n := f.Notices[model.NoticeClaudeSkipPermissions]
		n.ID, n.Agent = model.NoticeClaudeSkipPermissions, transcript.AgentClaude
		plan.ClaudeWarning = &n
	}
}

// modeIntoSandbox is what a stored mode becomes. What starts by itself on the
// agent's own settings has no mode that means the same: an admin chooses.
func modeIntoSandbox(kind, mode string) (to, effect string, choose bool) {
	unattended := false
	switch kind {
	case model.SandboxChangeSchedule, model.SandboxChangeTrigger:
		unattended = true
		mode = cmp.Or(mode, model.PermissionCLI)
	case model.SandboxChangeUnattended:
		unattended = true
		mode = cmp.Or(mode, model.PermissionSandbox)
	case model.SandboxChangeDefault:
		mode = cmp.Or(mode, model.PermissionCLI)
	}
	switch mode {
	case "":
		return "", model.SandboxEffectInherits, false
	case model.PermissionCLI:
		if unattended {
			return "", model.SandboxEffectOwnRules, true
		}
		return model.PermissionAsk, model.SandboxEffectOwnRules, false
	case model.PermissionReadOnly:
		return mode, model.SandboxEffectCommands, false
	case model.PermissionSandbox:
		return mode, model.SandboxEffectUnattended, false
	case model.PermissionFull:
		return mode, model.SandboxEffectNoMachine, false
	}
	return model.PermissionAsk, model.SandboxEffectNoQuestions, false
}

// toolsOfRule is what becomes of an approval rule for the tools of an MCP
// server: it allows those of tools that it covers and nobody decided about,
// each in the form its server last described. A tool that is not known yet
// waits for a person, which a rule for a whole server did not say. What it
// allows counts as decided for the rules after it.
func toolsOfRule(pattern string, servers map[string]string, tools []model.ConnectionTool) (allow []model.SandboxTool, effect string) {
	server, _, _ := strings.Cut(pattern, "/")
	id, ok := servers[server]
	if !ok {
		return nil, model.SandboxEffectToolStops
	}
	effect = model.SandboxEffectToolUnknown
	for i, t := range tools {
		if t.ConnectionID != id || t.Tool == "" || t.Seen == "" || !toolAllowed(pattern, server, t.Tool) {
			continue
		}
		if t.Setting != model.ToolUnset || t.Reads {
			if effect == model.SandboxEffectToolUnknown {
				effect = model.SandboxEffectToolDecided
			}
			continue
		}
		allow, effect = append(allow, model.SandboxTool{ConnectionID: id, Tool: t.Tool, Fingerprint: t.Seen}), model.SandboxEffectToolAllowed
		tools[i].Setting = model.ToolAllow
	}
	return allow, effect
}

// stillAllowed are those of allowed whose setting is as a move left it.
func stillAllowed(allowed []model.SandboxTool, tools []model.ConnectionTool) []model.SandboxTool {
	var out []model.SandboxTool
	for _, a := range allowed {
		if slices.ContainsFunc(tools, func(t model.ConnectionTool) bool {
			return t.ConnectionID == a.ConnectionID && t.Tool == a.Tool && t.Setting == model.ToolAllow && !t.Reads && t.Decided == a.Fingerprint
		}) {
			out = append(out, a)
		}
	}
	return out
}

// hostOfRule is the host an approval rule for a web address puts on the
// project's list, and what happens to it.
func hostOfRule(pattern string, hosts []string) (host, effect string) {
	rule, err := egress.ParseRule(pattern)
	if err != nil {
		return "", model.SandboxEffectHostInvalid
	}
	host = rule.String()
	switch {
	case coveringHost(hosts, host) != "":
		return host, model.SandboxEffectHostListed
	case namesPrivateHost(rule.Host):
		return host, model.SandboxEffectHostPrivate
	case len(hosts) >= maxSandboxHosts:
		return host, model.SandboxEffectHostFull
	}
	return host, model.SandboxEffectHostAdded
}

// namesPrivateHost reports whether host, as egress.ParseRule writes it, names
// this machine or a private network. A rule let an agent's fetch tool open
// such a page; on the list it opens the host to every command of every task,
// so an admin puts it there by hand.
func namesPrivateHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return !addr.IsGlobalUnicast() || addr.IsPrivate()
	}
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".intranet"} {
		if strings.HasSuffix("."+host, suffix) {
			return true
		}
	}
	return false
}

// planOutOfSandbox plans restoring what the last move into the sandbox
// changed. A value somebody changed since is theirs and stays; so does a row
// made since. Only the sandbox holds an agent a person added to a mode, so
// outside it such a row gets the agent's own settings.
func planOutOfSandbox(srv sandboxMoveServer, f *store.SandboxFacts, plan *model.SandboxPlan) {
	var before []model.SandboxChange
	if f.Last != nil {
		before, plan.Undoes = f.Last.Changes, f.Last
	}
	for _, r := range sandboxRows(f) {
		c := model.SandboxChange{Kind: r.Kind, ID: r.ID, Name: r.Name, Agent: r.Agent, Off: r.Off, From: r.Mode, To: r.Mode}
		i := slices.IndexFunc(before, func(b model.SandboxChange) bool { return b.Kind == r.Kind && b.ID == r.ID })
		switch {
		case i < 0 && f.Last == nil:
			// Nobody recorded what was there before.
		case i < 0:
			c.Effect = model.SandboxEffectMadeSince
		case before[i].To != r.Mode:
			c.Effect = model.SandboxEffectEdited
		case before[i].From != r.Mode:
			c.To, c.Effect = before[i].From, model.SandboxEffectRestored
		}
		if srv.custom(r.Agent) && c.To != "" && c.To != model.PermissionCLI {
			c.To, c.Effect = model.PermissionCLI, model.SandboxEffectCustomAgent
		}
		if c.Effect != "" {
			plan.Changes = append(plan.Changes, c)
		}
	}
	for _, r := range f.Rules {
		if r.Enabled {
			plan.Changes = append(plan.Changes, model.SandboxChange{Kind: model.SandboxChangeRule, ID: r.ID, Name: r.Pattern,
				RuleKind: r.Kind, RuleMatch: r.Match, Effect: model.SandboxEffectRuleWorks})
		}
	}
	for _, b := range before {
		c := model.SandboxChange{Kind: b.Kind, ID: b.ID, Name: b.Name, Agent: b.Agent}
		switch b.Effect {
		case model.SandboxEffectHostAdded:
			at := slices.Index(plan.Hosts, b.Host)
			if at < 0 {
				continue
			}
			plan.Hosts = slices.Delete(plan.Hosts, at, at+1)
			c.RuleKind, c.RuleMatch, c.Host, c.Effect = b.RuleKind, b.RuleMatch, b.Host, model.SandboxEffectHostRemoved
		case model.SandboxEffectToolAllowed:
			if c.Tools = stillAllowed(b.Tools, f.Tools); len(c.Tools) == 0 {
				continue
			}
			c.RuleKind, c.RuleMatch, c.Effect = b.RuleKind, b.RuleMatch, model.SandboxEffectToolUnset
		case model.SandboxEffectTrusted:
			if !f.Trusts(store.SandboxTrust{Agent: b.Agent, Path: b.Name}) {
				continue
			}
			c.Effect = model.SandboxEffectTrustRemoved
		case model.SandboxEffectAccepted:
			if f.Notices[b.ID].AcceptedAt == nil {
				continue
			}
			c.Effect = model.SandboxEffectStays
		default:
			continue
		}
		plan.Changes = append(plan.Changes, c)
	}
}

// sandboxPlanRevision names what a plan shows, apart from the tasks it counts:
// those come and go and a move does not touch them.
func sandboxPlanRevision(plan model.SandboxPlan) string {
	plan.Revision, plan.Queued, plan.Live = "", 0, 0
	raw, _ := json.Marshal(plan)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// asksFolderTrust reports whether kind asks if it may trust a folder before it
// works in a new sandbox home.
func asksFolderTrust(kind string) bool {
	return kind == transcript.AgentClaude || kind == transcript.AgentCodex || kind == transcript.AgentAgy
}

// sandboxTrustPath is the folder that trust is remembered for, as a task of
// the project will name it (model.Task.RepoPath); "" when that is known only
// once a runner takes the task.
func sandboxTrustPath(p *model.Project) string {
	path := p.Path
	if p.RunnerPool {
		return ""
	}
	if p.RunnerID != "" {
		path = cmp.Or(p.RunnerPath, p.Path)
	}
	if path == "" || strings.HasPrefix(path, "~") {
		return ""
	}
	return filepath.Clean(path)
}

// settleSandboxMove puts an admin's answers into plan and says what to store.
func settleSandboxMove(f *store.SandboxFacts, plan *model.SandboxPlan, in SandboxMoveInput, who model.Actor, now time.Time) (*store.SandboxWrite, error) {
	w := &store.SandboxWrite{Sandbox: plan.To == model.SandboxStateOn, Settings: f.Project.SandboxSettings}
	w.Settings.Hosts = plan.Hosts

	reason := strings.TrimSpace(in.Reason)
	switch {
	case plan.To != model.SandboxStateOutside || plan.Back:
		if reason != "" {
			return nil, fmt.Errorf("%w: a reason goes with an exception outside the sandbox only", ErrInvalid)
		}
		w.Exception = plan.Restores
	case reason == "":
		return nil, fmt.Errorf("%w: say why project %q runs outside the sandbox: reason is required", ErrInvalid, f.Project.Name)
	case utf8.RuneCountInString(reason) > maxExceptionReason:
		return nil, fmt.Errorf("%w: a reason takes at most %d characters", ErrInvalid, maxExceptionReason)
	default:
		w.Exception = &model.SandboxException{Reason: reason, ByID: who.ID, By: who.Name, At: now}
	}

	if err := chooseSandboxModes(plan, in.Choices); err != nil {
		return nil, err
	}
	if in.AcceptClaudeWarning {
		if plan.ClaudeWarning == nil {
			return nil, fmt.Errorf("%w: this move has no warning of Claude Code to accept", ErrInvalid)
		}
		if plan.ClaudeWarning.AcceptedAt == nil {
			w.Accept = []model.AgentNotice{{ID: plan.ClaudeWarning.ID, AcceptedByID: who.ID, AcceptedBy: who.Name}}
			plan.Changes = append(plan.Changes, model.SandboxChange{Kind: model.SandboxChangeNotice, ID: plan.ClaudeWarning.ID,
				Agent: plan.ClaudeWarning.Agent, Effect: model.SandboxEffectAccepted})
		}
	}
	for i, kind := range in.Trust {
		at := slices.IndexFunc(plan.Trust, func(t model.SandboxTrustAsk) bool { return t.Agent == kind })
		if at < 0 {
			return nil, fmt.Errorf("%w: agent %q does not ask about this project's folder", ErrInvalid, kind)
		}
		if t := plan.Trust[at]; !t.Trusted && !slices.Contains(in.Trust[:i], kind) {
			w.Trust = append(w.Trust, store.SandboxTrust{Agent: kind, Path: t.Path})
			plan.Changes = append(plan.Changes, model.SandboxChange{Kind: model.SandboxChangeTrust, Agent: kind, Name: t.Path,
				Effect: model.SandboxEffectTrusted})
		}
	}
	for _, c := range plan.Changes {
		switch c.Effect {
		case model.SandboxEffectTrustRemoved:
			w.Untrust = append(w.Untrust, store.SandboxTrust{Agent: c.Agent, Path: c.Name})
		case model.SandboxEffectToolAllowed:
			w.Allow = append(w.Allow, c.Tools...)
		case model.SandboxEffectToolUnset:
			w.Unset = append(w.Unset, c.Tools...)
		}
	}
	w.Changes = plan.Changes
	w.Move = model.SandboxMove{
		ProjectID: plan.ProjectID, From: plan.From, To: plan.To, Reason: reason,
		Exception: plan.Exception, Changes: plan.Changes, ByID: who.ID, By: who.Name, At: now,
	}
	if plan.Undoes != nil {
		w.Undo, w.Move.Undoes = plan.Undoes.ID, plan.Undoes.ID
	}
	w.Event = model.TimelineEvent{Type: "project.sandbox_moved", ActorID: who.ID, ActorName: who.Name, Payload: map[string]any{
		"project_id": plan.ProjectID, "project": f.Project.Name, "from": plan.From, "to": plan.To, "reason": reason,
	}}
	return w, nil
}

// chooseSandboxModes puts an admin's choices into plan: one of the four modes
// for each row that needs one, and for no other.
func chooseSandboxModes(plan *model.SandboxPlan, choices []SandboxChoice) error {
	for _, ch := range choices {
		at := slices.IndexFunc(plan.Changes, func(c model.SandboxChange) bool { return c.Choose && c.Kind == ch.Kind && c.ID == ch.ID })
		if at < 0 {
			return fmt.Errorf("%w: there is nothing to choose for %s %s", ErrInvalid, ch.Kind, ch.ID)
		}
		if !slices.Contains(sandboxModes, ch.Mode) {
			return fmt.Errorf("%w: mode must be one of %s, got %q", ErrInvalid, strings.Join(sandboxModes, ", "), ch.Mode)
		}
		plan.Changes[at].To = ch.Mode
	}
	for _, c := range plan.Changes {
		if c.Choose && c.To == "" {
			return fmt.Errorf("%w: choose a permission mode for %s %q: it follows the agent's own settings, which the sandbox does not use",
				ErrInvalid, strings.ReplaceAll(c.Kind, "_", " "), c.Name)
		}
	}
	return nil
}

// sandboxModes are the modes of a project in the sandbox, in display order.
var sandboxModes = []string{model.PermissionReadOnly, model.PermissionAsk, model.PermissionSandbox, model.PermissionFull}

// errSandboxMoveGate refuses an agent, whatever its token may do otherwise.
func errSandboxMoveGate(c Caller) error {
	if c.Agent {
		return humanGate("only an admin moves a project into the sandbox, back or outside it; an agent can do neither")
	}
	return nil
}

// PreviewSandboxMove is everything that changes when the project moves to to.
func (o *Orchestrator) PreviewSandboxMove(ctx context.Context, c Caller, id, to string) (*SandboxPreview, error) {
	if err := errSandboxMoveGate(c); err != nil {
		return nil, err
	}
	f, err := o.sandboxFacts(ctx, id)
	if err != nil {
		return nil, err
	}
	srv, err := o.sandboxMoveServer(ctx, id)
	if err != nil {
		return nil, err
	}
	plan, err := planSandboxMove(srv, f, to)
	if err != nil {
		return nil, err
	}
	out := &SandboxPreview{SandboxPlan: *plan}
	if plan.To == model.SandboxStateOn {
		check := o.sandboxEngineCheck(ctx, &f.Project)
		out.Engine, out.Blocked = &check, check.Status == health.Fail
	}
	return out, nil
}

func (o *Orchestrator) sandboxFacts(ctx context.Context, id string) (*store.SandboxFacts, error) {
	f, err := o.st.SandboxFacts(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	return f, err
}

// MoveProjectSandbox makes the move an admin saw in a preview. Runs that are
// going finish the way they started; a queued task follows the project when it
// starts.
func (o *Orchestrator) MoveProjectSandbox(ctx context.Context, c Caller, id string, in SandboxMoveInput) (*model.Project, error) {
	if err := errSandboxMoveGate(c); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Revision) == "" {
		return nil, fmt.Errorf("%w: revision is required: ask for the preview first", ErrInvalid)
	}
	if in.To == model.SandboxStateOn {
		// Looked at before the move and outside its transaction: it starts
		// programs.
		p, err := o.getProject(ctx, id)
		if err != nil {
			return nil, err
		}
		if check := o.sandboxEngineCheck(ctx, p); check.Status == health.Fail {
			return nil, sandboxEngineRefusal(check)
		}
	}
	who, _ := model.ActorFrom(ctx)
	who.ID, who.Name = cmp.Or(who.ID, model.ActorOperator), cmp.Or(who.Name, model.OperatorActorName)
	srv, err := o.sandboxMoveServer(ctx, id)
	if err != nil {
		return nil, err
	}

	// An edit of the project writes its whole row (writeProject).
	o.protectedBranches.Lock()
	defer o.protectedBranches.Unlock()
	move, err := o.st.MoveProjectSandbox(ctx, id, func(f *store.SandboxFacts) (*store.SandboxWrite, error) {
		plan, err := planSandboxMove(srv, f, in.To)
		if err != nil {
			return nil, err
		}
		if plan.Revision != in.Revision {
			return nil, conflict("something in project %q changed since this preview, so nothing was moved: look at the new preview", f.Project.Name)
		}
		return settleSandboxMove(f, plan, in, who, time.Now().UTC())
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	o.log.Info("project sandbox moved", "project", id, "from", move.From, "to", move.To, "by", move.ByID, "changes", len(move.Changes))
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	// Every queued task of the project now shows another state: lists and open
	// task pages read again on this one.
	o.publish(events.QueueUpdated, "", "", 0)
	return o.GetProject(ctx, id)
}

// SandboxHistory is the moves a project made, newest first, and where going
// back leads now; empty when it cannot.
type SandboxHistory struct {
	Moves []model.SandboxMove `json:"moves"`
	Back  string              `json:"back,omitempty"`
}

// SandboxMoves is the history of a project's moves.
func (o *Orchestrator) SandboxMoves(ctx context.Context, c Caller, id string) (*SandboxHistory, error) {
	if err := errSandboxMoveGate(c); err != nil {
		return nil, err
	}
	f, err := o.sandboxFacts(ctx, id)
	if err != nil {
		return nil, err
	}
	h := &SandboxHistory{}
	// Whether it can go back hangs on the project alone, not on the server.
	if back, err := planSandboxMove(sandboxMoveServer{custom: func(string) bool { return false }}, f, model.SandboxBack); err == nil {
		h.Back = back.To
	}
	h.Moves, err = o.st.SandboxMoves(ctx, id, maxSandboxMoves)
	return h, err
}

// newProjectsInSandbox makes every new project start in the sandbox, whoever
// creates it. It is off until the agent CLIs have passed there with a person's
// own sign-ins: so far they ran against a stand-in for a model. Setting it to
// true is all that turns it on.
var newProjectsInSandbox = false

// startInSandbox has a new project run its tasks in the sandbox. A mode the
// sandbox does not have becomes the one it stands for there.
func startInSandbox(p *model.Project) {
	p.Sandbox = true
	for _, mode := range []*string{&p.PermissionMode, &p.UnattendedPermissionMode} {
		if column, err := sandboxMode(*mode); err == nil {
			*mode = column
		}
	}
}
