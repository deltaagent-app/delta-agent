package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/events"
	issuespkg "deltaagent.app/delta-agent/internal/issues"
	"deltaagent.app/delta-agent/internal/learnings"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/subtasks"
	"deltaagent.app/delta-agent/internal/transcript"
)

// maxRecoveryReads bounds the reads that drain a recovered log.
const maxRecoveryReads = 100000

// recoveredTranscript is an agent log found for a run that stored terminal
// capture or never learned its session id, already imported into the run's
// conversation.
type recoveredTranscript struct {
	src     transcript.Source
	cur     transcript.Cursor
	session string
	path    string
}

// recoverTranscript rebuilds the conversation of a Claude, Codex, OpenCode or
// Agy run that stored terminal capture instead of its log. Before Delta Agent
// chose session ids itself, herdr reported Claude's only through a hook in
// ~/.claude and OpenCode's not at all; and the old fallback gave up on a log
// that appeared late. A built-in-host Codex or Agy run has no SessionStart
// hook at all. The log is still on disk: find it by session id, or by the
// brief it starts with, read it whole, and replace the capture with it
// (store.ReplaceTerminalCapture). An ended run imports only what was written
// by its ended_at: a later attempt that resumed the session wrote the rest.
// A resumed run imports only what was written from its started_at: the
// attempt before it wrote the start of the log.
// Artifact and learning blocks are stripped but not captured again; the run
// already acted on them when it ran. The caller owns the returned source and
// records the session id and path on the run.
func (o *Orchestrator) recoverTranscript(ctx context.Context, task model.Task, run model.Run, until time.Time) (*recoveredTranscript, error) {
	if o.maskBlocked(ctx, task.ProjectID) {
		return nil, fmt.Errorf("recover transcript: %w", ErrSecretsLocked)
	}
	var (
		src           transcript.Source
		session, path string
		err           error
	)
	if run.RunnerID != "" {
		src, session, path, err = o.openRunnerRecovery(ctx, task, run, until)
	} else {
		src, session, path, err = o.openLocalRecovery(task, run, until)
	}
	if err != nil {
		return nil, err
	}
	return o.importRecovered(ctx, task, run, src, session, path)
}

// openLocalRecovery finds and opens an ended run's log on this machine: by
// its session id, or by the brief it starts with up to until.
func (o *Orchestrator) openLocalRecovery(task model.Task, run model.Run, until time.Time) (transcript.Source, string, string, error) {
	repo := task.RepoPath
	if run.WorktreePath != "" {
		repo = run.WorktreePath
	}
	dir := ""
	session, path := run.AgentSessionID, ""
	var err error
	switch run.AgentKind {
	case transcript.AgentClaude:
		dir = o.claudeReadConfigDir(task.AgentConfigDir)
		if session != "" {
			path, err = transcript.DetectClaudeLogIn(dir, repo, session)
		} else {
			session, path, err = transcript.FindClaudeSessionByPrompt(dir, repo, task.Prompt, run.StartedAt, until)
		}
	case transcript.AgentCodex:
		home := o.agentReadHome()
		if session != "" {
			path, err = transcript.DetectCodexLog(home, repo, session)
		} else {
			session, path, err = transcript.FindCodexSessionByPrompt(home, repo, task.Prompt, run.StartedAt, until)
		}
	case transcript.AgentOpenCode:
		if session == "" {
			session, err = transcript.FindOpenCodeSessionByPrompt(o.agentReadHome(), repo, task.Prompt, run.StartedAt, until)
		}
		if err == nil {
			path, err = transcript.DetectOpenCodeDB(o.agentReadHome(), repo, session)
		}
	case transcript.AgentAgy:
		home := o.agentReadHome()
		if session != "" {
			path, err = transcript.DetectAgyLog(home, repo, session)
		} else {
			session, path, err = transcript.FindAgySessionByPrompt(home, repo, task.Prompt, run.StartedAt, until)
		}
	default:
		if o.tr != nil && (o.tr.Native(run.AgentKind) || run.Transport == model.TransportACP) {
			ref := transcript.RunRef{
				AgentKind:      run.AgentKind,
				AgentSessionID: session,
				RepoPath:       repo,
				Cwd:            repo,
				PaneID:         run.PaneID,
				ConfigDir:      dir,
				ACPLogDir:      acpLogDir(o.localHost(), run),
			}
			if session != "" {
				var ok bool
				if path, ok = o.tr.DetectLog(ref); !ok {
					err = fmt.Errorf("%w: %s log not found", transcript.ErrNoTranscript, run.AgentKind)
				}
			} else {
				session, path, err = o.tr.FindSessionByPrompt(ref, task.Prompt, run.StartedAt, until)
			}
			break
		}
		return nil, "", "", fmt.Errorf("%w: %s transcripts are not recovered", transcript.ErrNoTranscript, run.AgentKind)
	}
	if err != nil {
		return nil, "", "", err
	}
	src, err := o.tr.For(transcript.RunRef{
		AgentKind: run.AgentKind, AgentSessionID: session,
		RepoPath: repo, Cwd: repo, PaneID: run.PaneID, ConfigDir: dir,
		Since: contextSince(run), ContextUntil: run.EndedAt,
		PricingProvider: pricingProviderForTaskRun(task, run),
		ACPLogDir:       acpLogDir(o.localHost(), run),
	})
	if err != nil {
		return nil, "", "", err
	}
	return src, session, path, nil
}

// importRecovered reads an ended run's log (src, found as session at path)
// whole and puts it in the place of the run's terminal capture. It closes
// src when it fails.
func (o *Orchestrator) importRecovered(ctx context.Context, task model.Task, run model.Run, src transcript.Source, session, path string) (*recoveredTranscript, error) {
	var all []model.Message
	var cur transcript.Cursor
	for i := 0; ; i++ {
		if i == maxRecoveryReads {
			_ = src.Close()
			return nil, fmt.Errorf("recover transcript: %s did not drain", path)
		}
		msgs, next, err := src.Read(ctx, cur)
		if err != nil {
			_ = src.Close()
			return nil, fmt.Errorf("recover transcript: read %s: %w", path, err)
		}
		cur = next
		if len(msgs) == 0 {
			break
		}
		all = append(all, msgs...)
	}
	if run.Resumed {
		all = messagesSince(all, run.StartedAt)
	}
	if run.EndedAt != nil {
		all = messagesUntil(all, *run.EndedAt)
	}
	if run.AgentKind == transcript.AgentCodex {
		all = withoutCodexInstructions(all)
	}

	masker := o.maskerFor(ctx, task.ProjectID)
	masker.MaskMessages(all)
	// The brief is matched against the masked log, so it is masked too.
	n, err := o.st.ReplaceTerminalCapture(ctx, run.ID, recoveredMessages(all, masker.Mask(task.Prompt)))
	if err != nil {
		_ = src.Close()
		return nil, err
	}
	if n == 0 {
		// Already imported, or the agent never replied: nothing to announce.
		o.log.Debug("transcript has nothing to recover", "task", task.ID, "run", run.ID, "session", session)
		return &recoveredTranscript{src: src, cur: cur, session: session, path: path}, nil
	}
	o.log.Info("recovered transcript", "task", task.ID, "agent", run.AgentKind, "run", run.ID, "session", session, "messages", n)
	o.timeline(ctx, task.ID, run.ID, "transcript.recovered", map[string]any{
		"session": session, "path": path, "messages": n,
	})
	o.publish(events.MessageAppended, task.ID, run.ID, 0)
	return &recoveredTranscript{src: src, cur: cur, session: session, path: path}, nil
}

// messagesUntil keeps the messages written at or before until. A resumed
// attempt appends to the session log of the attempt before it, so an ended
// run's import stops at its own ended_at, the cutoff its usage recount uses.
// A message without a time is kept; a zero until keeps everything.
func messagesUntil(msgs []model.Message, until time.Time) []model.Message {
	if until.IsZero() {
		return msgs
	}
	out := make([]model.Message, 0, len(msgs))
	for _, m := range msgs {
		if !m.CreatedAt.IsZero() && m.CreatedAt.After(until) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// messagesSince keeps the messages written at or after since. A resumed
// attempt shares the session log with the attempt before it, and the log is
// read from its start, so the earlier attempt's messages must not reach the
// resumed run's conversation or its artifact, learning, subtask and issue
// capture a second time. A message without a time is kept; a zero since keeps
// everything.
func messagesSince(msgs []model.Message, since time.Time) []model.Message {
	if since.IsZero() {
		return msgs
	}
	out := make([]model.Message, 0, len(msgs))
	for _, m := range msgs {
		if !m.CreatedAt.IsZero() && m.CreatedAt.Before(since) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// withoutCodexInstructions drops the user messages Codex injects into a
// rollout: the checkout's AGENTS.md instructions and the environment context
// around them. The live tailer drops every user echo (Delta Agent recorded the
// typed ones itself), so they have never been part of the conversation.
func withoutCodexInstructions(msgs []model.Message) []model.Message {
	out := make([]model.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == model.RoleUser && m.Kind == model.KindText && codexInjectedInstruction(m.Content) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// codexInjectedInstruction reports whether a Codex user message is context
// Codex prepends to the first typed prompt rather than something a person
// wrote.
func codexInjectedInstruction(content string) bool {
	trimmed := strings.TrimSpace(content)
	return strings.HasPrefix(trimmed, "# AGENTS.md instructions for ") ||
		strings.HasPrefix(trimmed, "<environment_context>")
}

// recoveredMessages prepares a whole agent log for import. The typed message
// that carries the brief is the delivery (context plus brief), which Delta Agent
// already shows as the run's first message, so it is dropped; a run whose log
// no longer holds the brief (a resumed attempt, whose slice starts at its own
// follow-up) drops its first typed message instead, whose Delta Agent copy the
// store keeps the same way. Later typed messages are kept: they replace
// Delta Agent's own copies so follow-ups and replies stay in order. Artifact,
// learning, subtask and issue blocks are stripped from replies.
func recoveredMessages(native []model.Message, brief string) []model.Message {
	drop := -1
	brief = strings.TrimSpace(brief)
	if brief != "" {
		for i, m := range native {
			if m.Role == model.RoleUser && m.Kind == model.KindText && strings.Contains(m.Content, brief) {
				drop = i
				break
			}
		}
	}
	if drop < 0 {
		for i, m := range native {
			if m.Role == model.RoleUser && m.Kind == model.KindText {
				drop = i
				break
			}
		}
	}
	out := make([]model.Message, 0, len(native))
	for i, m := range native {
		if i == drop {
			continue
		}
		if m.Role == model.RoleUser && m.Kind == model.KindText {
			out = append(out, m)
			continue
		}
		if m.Role == model.RoleAssistant && !m.Partial {
			if artifacts.Complete(m.Content) {
				m.Content, _ = artifacts.Extract(m.Content)
			}
			if learnings.Complete(m.Content) {
				m.Content, _ = learnings.Extract(m.Content)
			}
			if subtasks.Complete(m.Content) {
				m.Content, _ = subtasks.Extract(m.Content)
			}
			if issuespkg.Complete(m.Content) {
				m.Content, _ = issuespkg.Extract(m.Content)
			}
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

// recoverEndedTranscripts rebuilds the conversations of ended Claude, Codex,
// OpenCode, Agy and ACP runs whose session id was never recorded, or whose log
// appeared only after the old terminal fallback had taken over. It runs once
// at boot; a run whose log cannot be found is left as it is and tried again on
// the next boot.
func (o *Orchestrator) recoverEndedTranscripts(ctx context.Context) {
	if o.tr == nil {
		return
	}
	runs, err := o.recoverableEndedRuns(ctx)
	if err != nil {
		o.log.Warn("list runs to recover", "err", err)
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if run.RunnerID != "" {
			// A runner's logs are on its own machine: recovered when it
			// connects (recoverRunnerTranscripts).
			continue
		}
		o.recoverEndedRun(ctx, run)
	}
}

// recoverableEndedRuns lists the ended runs whose conversation may be recovered
// from the agent's own log (store.RecoverableEndedRuns), of every agent
// kind that keeps one.
func (o *Orchestrator) recoverableEndedRuns(ctx context.Context) ([]model.Run, error) {
	kinds := []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy}
	for _, ca := range o.conf().Agents.Custom {
		if ca.AdapterSpec().IsACP() {
			kinds = append(kinds, ca.Kind)
		}
	}
	var runs []model.Run
	for _, kind := range kinds {
		list, err := o.st.RecoverableEndedRuns(ctx, kind)
		if err != nil {
			return nil, fmt.Errorf("list %s runs to recover: %w", kind, err)
		}
		runs = append(runs, list...)
	}
	return runs, nil
}

// recoverEndedRun recovers one ended run's conversation and usage from its
// log, on this machine or its runner, and records the session and log it
// was found as.
func (o *Orchestrator) recoverEndedRun(ctx context.Context, run model.Run) {
	task, err := o.st.GetTask(ctx, run.TaskID)
	if err != nil || task == nil {
		return
	}
	until := run.LastActivityAt
	if run.EndedAt != nil {
		until = *run.EndedAt
	}
	rec, err := o.recoverTranscript(ctx, *task, run, until.Add(time.Minute))
	if err != nil {
		o.log.Info("transcript not recovered", "task", run.TaskID, "run", run.ID, "runner", run.RunnerID, "err", err)
		return
	}
	o.recordRecoveredUsage(ctx, *task, run, rec)
	_ = rec.src.Close()
	if run.AgentSessionID == rec.session && run.TranscriptPath == rec.path {
		return
	}
	run.AgentSessionID, run.TranscriptPath = rec.session, rec.path
	if err := o.st.UpdateRun(ctx, run); err != nil {
		o.log.Warn("save recovered session", "run", run.ID, "err", err)
	}
	o.publish(events.RunUpdated, run.TaskID, run.ID, 0)
}

// recordRecoveredUsage stores the usage of an ended run whose log was just
// recovered. A Claude run is counted up to its own end, as the usage backfill
// counts it: a resumed attempt shares the log with the attempt before it, and
// the whole log would give the earlier attempt the later one's spend. The
// recount is not written when it is below what is stored, so a boot never
// undoes `delta-agent doctor --fix-usage` or the count the run kept while live.
// Other agents store what their source reports.
func (o *Orchestrator) recordRecoveredUsage(ctx context.Context, task model.Task, run model.Run, rec *recoveredTranscript) {
	if run.AgentKind != transcript.AgentClaude {
		var last usageReport
		var have bool
		var at time.Time
		o.recordUsage(ctx, run.TaskID, run.ID, rec.src, &last, &have, &at)
		return
	}
	run.TranscriptPath = rec.path
	o.storeClaudeRecount(ctx, run, pricingProviderForTaskRun(task, run))
}

// storeClaudeRecount recounts an ended Claude run's log up to the run's end,
// as the usage backfill does, cost-state record included, and stores the
// result unless it would lower a stored counter. A run without a recorded
// log, or whose log is gone, keeps what it has. pricingProvider is the
// task's models.dev provider when the agent ran another provider's model
// (opencode-go for Go models), else empty.
func (o *Orchestrator) storeClaudeRecount(ctx context.Context, run model.Run, pricingProvider string) {
	var (
		item UsageBackfillItem
		err  error
	)
	if run.RunnerID == "" {
		item, err = recountClaudeRun(ctx, run, pricingProvider, o.tr.Prices())
	} else {
		// The log is on the runner, which counts it.
		count, ok := o.runnerClaudeLogCount(run.RunnerID, pricingProvider)
		if !ok {
			o.log.Debug("recount claude usage: the runner is away or of an older build", "task", run.TaskID, "run", run.ID, "runner", run.RunnerID)
			return
		}
		item, err = recountClaudeRunWith(ctx, run, count)
	}
	if err != nil {
		o.log.Debug("recount claude usage", "task", run.TaskID, "run", run.ID, "err", err)
		return
	}
	switch {
	case item.Action == UsageBackfillUpdate:
		o.storeUsage(ctx, run.TaskID, run.ID, usageReport{usage: item.Next, context: item.Context})
	case item.Action == UsageBackfillUnchanged && item.Context != nil && (run.Context == nil || !run.Context.Equal(*item.Context)):
		// The usage stands; its context figures are new, or differ.
		o.storeUsage(ctx, run.TaskID, run.ID, usageReport{usage: item.Stored, context: item.Context})
	case item.Action == UsageBackfillSkip:
		o.log.Debug("claude usage recount not stored", "task", run.TaskID, "run", run.ID, "reason", item.Reason)
	}
}
