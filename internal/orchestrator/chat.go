package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
)

// Conversation returns normalized messages after a sequence number.
func (o *Orchestrator) Conversation(ctx context.Context, taskID string, afterSeq int64, limit int) ([]model.Message, int64, error) {
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return nil, afterSeq, err
	}
	if run == nil {
		return []model.Message{}, afterSeq, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	msgs, cursor, err := o.st.ListMessages(ctx, run.ID, afterSeq, limit)
	if err != nil {
		return nil, afterSeq, err
	}
	if msgs == nil {
		msgs = []model.Message{}
	}
	return msgs, cursor, nil
}

// LastReply is the newest finished reply of the task's agent in its latest
// run, as Conversation returns messages: none before it replied.
func (o *Orchestrator) LastReply(ctx context.Context, taskID string) ([]model.Message, int64, error) {
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil || run == nil {
		return []model.Message{}, 0, err
	}
	msg, err := o.st.LastAssistantText(ctx, run.ID)
	if err != nil || msg == nil {
		return []model.Message{}, 0, err
	}
	return []model.Message{*msg}, msg.Seq, nil
}

// SendMessage delivers a follow-up prompt to a live agent. Skills named with
// /name are rewritten for the agent and listed after the text (see
// applySlashSkills). Referenced artifacts are exported to the run's working
// directory and listed after that, so the agent can read them or publish an
// update by id. Attached images are written there too and listed last; a
// message may be images alone.
func (o *Orchestrator) SendMessage(ctx context.Context, taskID, text string, artifactIDs, imageIDs []string) (int64, error) {
	return o.SendMessageAs(ctx, Human, taskID, text, artifactIDs, imageIDs)
}

// SendMessageAs is SendMessage on behalf of c. An agent cannot message its
// own task: that would pass its own words off as the human's next turn. Nor
// can it message a task running in a more permissive mode than its own,
// which would carry out its words with autonomy it was not given. An agent
// of Agent mode names no skills either: a path in its words is not a person
// asking for one.
func (o *Orchestrator) SendMessageAs(ctx context.Context, c Caller, taskID, text string, artifactIDs, imageIDs []string) (int64, error) {
	if err := o.authorizeTaskAction(ctx, c, taskID, taskActionMessage); err != nil {
		return 0, err
	}
	return o.sendMessage(ctx, taskID, text, artifactIDs, imageIDs, !c.thread, !c.Agent)
}

// sendMessage is SendMessage. slash false delivers the text without resolving
// /name skills: a handback carries another agent's reply, and a path or
// command in it is not the human asking for a skill. person marks a person's
// reply, which gives a task paused at its spend limit one more limit.
func (o *Orchestrator) sendMessage(ctx context.Context, taskID, text string, artifactIDs, imageIDs []string, slash, person bool) (int64, error) {
	text = strings.TrimSpace(text)
	imageIDs = dedupeIDs(imageIDs)
	if text == "" && len(imageIDs) == 0 {
		return 0, fmt.Errorf("%w: message text is required", ErrInvalid)
	}
	o.mu.Lock()
	ar, ok := o.active[taskID]
	var task model.Task
	var run model.Run
	if ok {
		task, run = ar.task, ar.run
	}
	o.mu.Unlock()
	if !ok {
		return 0, conflict("task %s has no live agent", taskID)
	}
	var skills []requestedSkill
	if slash {
		var err error
		text, skills, err = o.applySlashSkills(ctx, task, run, text)
		if err != nil {
			return 0, err
		}
	}
	refs, err := o.resolveArtifactRefs(ctx, task.ProjectID, artifactIDs)
	if err != nil {
		return 0, err
	}
	images, err := o.resolveImageRefs(ctx, task.ProjectID, imageIDs)
	if err != nil {
		return 0, err
	}
	if len(refs) > 0 || len(images) > 0 {
		// deliverPrompt refuses a busy agent too, but only after this point:
		// check first so an export never overwrites a file the agent is
		// editing mid-turn.
		if err := o.ensureAgentAcceptsInput(ctx, run); err != nil {
			return 0, err
		}
	}
	cwd := workspaceCwd(task, run)
	// On a runner the files are staged here and copied there in one call.
	if err := o.writeWorkdir(ctx, run.RunnerID, cwd, func(dir string) error {
		if len(refs) > 0 {
			if err := exportArtifacts(dir, refs); err != nil {
				return err
			}
		}
		if len(images) > 0 {
			return o.exportImages(ctx, dir, imageIDsOf(images))
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if len(refs) > 0 {
		for _, a := range refs {
			o.timeline(ctx, taskID, run.ID, "artifact.referenced", map[string]any{
				"artifact": a.ID, "title": a.Title, "version": a.Version,
			})
		}
		text = withArtifactRefs(text, artifactRefsOf(refs))
	}
	if len(images) > 0 {
		text = withImageRefs(text, imageRefsOf(images))
	}
	seq, err := o.deliverPrompt(ctx, taskID, text, person)
	if err != nil {
		return 0, err
	}
	if len(skills) > 0 {
		o.timeline(ctx, taskID, run.ID, "skill.requested", map[string]any{"skills": skillNames(skills)})
	}
	if len(images) > 0 {
		if err := o.st.LinkImages(ctx, taskID, imageIDsOf(images)); err != nil {
			o.log.Warn("link message images", "task", taskID, "err", err)
		}
		o.timeline(ctx, taskID, run.ID, "image.attached", map[string]any{"images": imageIDsOf(images)})
	}
	return seq, nil
}

// ensureAgentAcceptsInput reports a conflict while the agent is mid-turn or
// in a dialog, matching the status check deliverPromptAs makes. It does not
// read the screen for a question herdr reports idle: an agent waiting on one
// is not editing files, and deliverPromptAs refuses the message on it.
func (o *Orchestrator) ensureAgentAcceptsInput(ctx context.Context, run model.Run) error {
	if o.client() == nil {
		return nil
	}
	if o.unreportedFor(run.TaskID) {
		return conflict("the agent is waiting for an answer to its dialog; answer it first")
	}
	target := run.AgentName
	if target == "" {
		target = run.PaneID
	}
	a, err := o.client().AgentGet(ctx, target)
	if err != nil {
		return nil
	}
	switch o.statusOf(ctx, run.AgentKind, target, a.AgentStatus) {
	case "blocked":
		return conflict("the agent is waiting for an answer to its dialog; answer it first")
	case "working":
		return conflict("agent is still working; wait for the turn to finish")
	}
	return nil
}

// keepNeedsInput best-effort returns a task to needs_input after an answer
// that could not be confirmed, or that led to the agent's next question. A failed transition usually means the run ended
// concurrently, which is fine.
func (o *Orchestrator) keepNeedsInput(taskID, reason string) {
	if err := o.transition(taskID, model.TaskNeedsInput, model.RunNeedsInput, ""); err != nil {
		o.log.Debug("dialog: keep needs_input", "task", taskID, "reason", reason, "err", err)
	}
}

// clearPending drops the cached dialog after a confirmed answer, or once the
// agent left it; a question asked again later is notified again.
func (o *Orchestrator) clearPending(taskID string) {
	var runID string
	o.mu.Lock()
	if cur, ok := o.active[taskID]; ok {
		cur.pending = ""
		cur.dialog = nil
		cur.askedLocked()
		cur.unreported = false
		// The same request asked again later is a rule's to answer again.
		cur.ruleFailed = ""
		runID = cur.run.ID
	}
	o.mu.Unlock()
	o.forgetDialogNotices(taskID, runID, false)
}

// SendKeys passes literal key presses through to the agent.
func (o *Orchestrator) SendKeys(ctx context.Context, taskID string, keys []string) error {
	if len(keys) == 0 {
		return fmt.Errorf("%w: keys is required", ErrInvalid)
	}
	o.mu.Lock()
	ar, ok := o.active[taskID]
	var target, runID, kind, transport string
	if ok {
		target = ar.run.AgentName
		if target == "" {
			target = ar.run.PaneID
		}
		runID, kind, transport = ar.run.ID, ar.run.AgentKind, ar.run.Transport
	}
	o.mu.Unlock()
	if !ok {
		return conflict("task %s has no live agent", taskID)
	}
	if transport != "" {
		// The one key that means something without a terminal app.
		if slices.ContainsFunc(keys, func(k string) bool { return k != "esc" }) {
			return errNoScreen
		}
		if err := o.routeOf(transport).interrupt(ctx, target, kind); err != nil {
			return err
		}
	} else if err := o.client().AgentSendKeys(ctx, target, keys); err != nil {
		return err
	}
	// The keys can have answered what it asked: the same again is a new request.
	o.askedAnew(taskID, runID)
	o.personActsIn(ctx, taskID)
	o.timeline(ctx, taskID, runID, "keys.sent", map[string]any{"keys": keys})
	return nil
}

// Terminal returns the raw pane text, used by the debug drawer and as a
// fallback when a transcript is unavailable.
func (o *Orchestrator) Terminal(ctx context.Context, taskID string, lines int) (string, string, error) {
	if o.client() == nil {
		return "", "", ErrUnavailable
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return "", "", err
	}
	if run == nil || run.PaneID == "" {
		return "", "", fmt.Errorf("%w: task has no pane", ErrNotFound)
	}
	if !o.runOnCurrentRuntime(*run) {
		return "", "", o.foreignRunError(*run)
	}
	if lines <= 0 || lines > 2000 {
		lines = 200
	}
	r, err := o.client().readPane(ctx, herdr.AgentReadParams{
		Target: run.PaneID, Source: "recent_unwrapped", Lines: lines,
	})
	if herdr.IsCode(err, "agent_not_idle") {
		// A blocked full-screen agent's history cannot be scrolled; the
		// screen itself, with the dialog on it, still can be read.
		r, err = o.client().readPane(ctx, herdr.AgentReadParams{
			Target: run.PaneID, Source: "visible",
		})
	}
	if err != nil {
		return "", "", err
	}
	projectID := ""
	if task, err := o.st.GetTask(ctx, taskID); err == nil && task != nil {
		projectID = task.ProjectID
	}
	if o.maskBlocked(ctx, projectID) {
		return "", "", fmt.Errorf("%w: the screen cannot be masked before it opens", ErrSecretsLocked)
	}
	return o.maskerFor(ctx, projectID).Mask(r.Text), r.Source, nil
}

// RepoView is a repo with its live task count.
type RepoView struct {
	model.Repo
	Running int `json:"running"`
}

// Repos lists remembered working directories.
func (o *Orchestrator) Repos(ctx context.Context) ([]RepoView, error) {
	repos, err := o.st.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := o.st.CountActiveRunsByRepo(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RepoView, 0, len(repos))
	for _, r := range repos {
		out = append(out, RepoView{Repo: r, Running: counts[r.Path]})
	}
	return out, nil
}

// Agents reports which supported kinds are installed on this machine and what
// each one can do. Native transcript support and structured capabilities come
// from the transcript registry; resume and approvals come from agentSpecs.
// Custom kinds are merged after the configured built-ins and carry custom:true.
func (o *Orchestrator) Agents() []model.AgentDescriptor {
	kinds := o.conf().AgentKinds()
	out := make([]model.AgentDescriptor, 0, len(kinds))
	for _, kind := range kinds {
		label := kind
		customKind := false
		if custom, ok := o.conf().CustomAgent(kind); ok {
			customKind = true
			if custom.Label != "" {
				label = custom.Label
			}
		} else if spec, ok := agentSpecFor(kind); ok {
			label = spec.Label
		}
		transcripts, caps := o.agentCapabilities(kind)
		out = append(out, model.AgentDescriptor{
			Kind:         kind,
			Label:        label,
			Installed:    o.agentInstalled(kind),
			Transcripts:  transcripts,
			Capabilities: caps,
			Custom:       customKind,
		})
	}
	return out
}

// Settings exposes the configuration the UI displays. The flat fields are the
// effective values: config.toml with the runtime overrides applied. Editable,
// WebhookSettings and History describe the live-editable layer.
type Settings struct {
	HerdrSession string `json:"herdr_session"`
	// RuntimeBackend is "herdr" or "direct"; HostSocket is the built-in
	// terminal host's socket under direct.
	RuntimeBackend string   `json:"runtime_backend"`
	HostSocket     string   `json:"host_socket,omitempty"`
	DefaultAgent   string   `json:"default_agent"`
	AllowedAgents  []string `json:"allowed_agents"`
	// PlatformCore is [agents] platform_core: new tasks run with the Delta Agent
	// core unless they, or the settings a schedule or trigger keeps, say
	// otherwise.
	PlatformCore bool `json:"platform_core"`
	// AutocompactTokens is [agents] autocompact_tokens: the compaction window
	// a task that names none runs under.
	AutocompactTokens  int64  `json:"autocompact_tokens"`
	ConcurrencyWarning int    `json:"concurrency_warning"`
	MaxConcurrent      int    `json:"max_concurrent"`
	MaxPerRepo         int    `json:"max_per_repo"`
	WorktreesEnabled   bool   `json:"worktrees_enabled"`
	WorktreeRoot       string `json:"worktree_root,omitempty"`
	Notifications      bool   `json:"notifications"`
	// WebhookURL, WebhookEvents, WebhookFormat and WebhookEnabled report
	// config.toml's [notifications] keys. WebhookURL is redacted to scheme
	// and host like a destination endpoint (empty when unset): the path is
	// the credential. Deprecated in favour of WebhookDestinations. A runtime
	// override of the "default" destination shows in WebhookDestinations
	// and WebhookSettings instead.
	WebhookURL     string   `json:"webhook_url"`
	WebhookEvents  []string `json:"webhook_events"`
	WebhookFormat  string   `json:"webhook_format"`
	WebhookEnabled bool     `json:"webhook_enabled"`
	// WebhookDestinations lists every destination, the legacy webhook_url
	// ("default") first, with its endpoint reduced to scheme and host.
	WebhookDestinations []WebhookDestinationView `json:"webhook_destinations"`
	ScheduleCount       int                      `json:"schedule_count"`
	DataDir             string                   `json:"data_dir"`
	DBPath              string                   `json:"db_path"`
	Addr                string                   `json:"addr"`
	// PublicURL is [server] public_url, the address other devices use; ""
	// when Delta Agent is reached on this machine only.
	PublicURL string `json:"public_url"`
	// TLS is [server] tls: "" (Delta Agent serves plain HTTP), "acme" or
	// "files". HTTPSAddr is where Delta Agent's own HTTPS listens.
	TLS           string `json:"tls"`
	HTTPSAddr     string `json:"https_addr,omitempty"`
	UptimeSeconds int    `json:"uptime_seconds"`
	// Editable are the settings PATCH /api/settings changes without a
	// restart, each with its config.toml value and its source.
	Editable EditableSettings `json:"editable"`
	// WebhookSettings are the destinations as the settings page edits them,
	// including config.toml destinations an override removed.
	WebhookSettings []WebhookSettingView `json:"webhook_settings"`
	// RestartRequired are the config.toml keys read only at start-up.
	RestartRequired []string `json:"restart_required"`
	// History is the most recent settings changes, newest first
	// (settings.changed timeline events).
	History []model.TimelineEvent `json:"history"`
	// Modules is the catalogue of optional modules in display order, for
	// the settings page and the first-run setup. Which are on globally is
	// Editable["modules.enabled"]; a project's effective set comes with the
	// project (enabled_modules).
	Modules []modules.Module `json:"modules"`
	// Updates is the release-check status and cached latest release.
	Updates model.UpdateStatus `json:"updates"`
}

// httpsAddr is the HTTPS listener while Delta Agent serves TLS, else "".
func httpsAddr(s config.ServerConfig) string {
	if !s.ServesTLS() {
		return ""
	}
	return s.HTTPSAddr
}

// redactLegacyWebhookURL reduces config.toml's webhook_url to scheme and
// host for settings.webhook_url, keeping empty as "unset".
func redactLegacyWebhookURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return config.RedactWebhookURL(raw)
}

// Settings returns the current configuration for the settings page.
func (o *Orchestrator) Settings(ctx context.Context) Settings {
	live := o.settingsSnapshot()
	cfg := o.conf()
	file := live.file
	dataDir := cfg.Storage.DataDir
	if dataDir == "" {
		dataDir, _ = config.DataDir()
	}
	scheduleCount, err := o.st.CountSchedules(ctx)
	if err != nil {
		o.log.Debug("settings: count schedules", "err", err)
	}
	events := append([]string(nil), file.Notifications.WebhookEvents...)
	hostSocket := ""
	if cfg.Runtime.Direct() {
		hostSocket = cfg.Runtime.HostSocket
	}
	return Settings{
		DataDir:             dataDir,
		HerdrSession:        cfg.Herdr.Session,
		RuntimeBackend:      cfg.Runtime.Backend,
		HostSocket:          hostSocket,
		DefaultAgent:        cfg.DefaultAgentKind(),
		AllowedAgents:       cfg.AgentKinds(),
		PlatformCore:        cfg.Agents.PlatformCore,
		AutocompactTokens:   cfg.Agents.CompactionWindow(),
		ConcurrencyWarning:  cfg.UI.ConcurrencyWarning,
		MaxConcurrent:       cfg.Queue.MaxConcurrent,
		MaxPerRepo:          cfg.Queue.MaxPerRepo,
		WorktreesEnabled:    cfg.Git.Worktrees,
		WorktreeRoot:        cfg.Git.WorktreeRoot,
		Notifications:       cfg.UI.Notifications,
		WebhookURL:          redactLegacyWebhookURL(file.Notifications.WebhookURL),
		WebhookEvents:       events,
		WebhookFormat:       file.Notifications.WebhookFormat,
		WebhookEnabled:      file.Notifications.WebhookEnabled(),
		WebhookDestinations: destinationViews(cfg.Notifications.WebhookDestinations()),
		ScheduleCount:       scheduleCount,
		DBPath:              cfg.Server.DB,
		Addr:                cfg.Server.Addr,
		PublicURL:           cfg.Server.PublicURL,
		TLS:                 cfg.Server.TLS,
		HTTPSAddr:           httpsAddr(cfg.Server),
		UptimeSeconds:       int(time.Since(o.start).Seconds()),
		Editable:            live.editable(cfg),
		WebhookSettings:     live.webhookSettings(cfg),
		RestartRequired:     config.RestartSettings(),
		History:             o.settingsHistory(ctx),
		Modules:             modules.Catalog(),
		Updates:             o.UpdateStatus(),
	}
}
