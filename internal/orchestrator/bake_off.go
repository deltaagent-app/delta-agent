package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// A bake-off sends one brief to two or three contenders, each an ordinary
// task that always runs in its own git worktree, so a human can compare their
// diffs, cost and duration side by side and keep one or close without a winner.
//
// Queue: contenders are admitted independently, through the normal queue. Each
// counts against max_concurrent and against max_per_repo of the shared
// repository, and the limit-aware queue may hold one while the other runs.
// Durations are measured per contender from its own first run start, so a
// contender that waited in the queue is not penalised.
//
// Keep is the only decision endpoint, and only a human makes it: it either
// merges the chosen contender's branch (or leaves its worktree for later), then
// stops the other contenders and removes their worktrees, or closes the bake-off
// without a winner and does that for every contender. Nobody is marked done.
const (
	minBakeOffContenders = 2
	maxBakeOffContenders = 3
	// bakeOffDiffTimeout bounds each contender's diff in the comparison.
	bakeOffDiffTimeout = 10 * time.Second
	// maxBakeOffReplyBytes caps each contender's final reply in the view.
	maxBakeOffReplyBytes = 8 * 1024

	eventBakeOffKept      = "bake_off.kept"
	eventBakeOffDiscarded = "bake_off.discarded"
	eventBakeOffClosed    = "bake_off.closed"
	// eventBakeOffContenderDeleted is written on the remaining contenders.
	eventBakeOffContenderDeleted = "bake_off.contender_deleted"
)

// BakeOffContenderInput is one agent configuration of a bake-off. Absent
// model and effort inherit the project's choice for that kind, as at task
// creation; "" is the CLI's own default.
type BakeOffContenderInput struct {
	AgentKind    string  `json:"agent_kind"`
	AgentModel   *string `json:"agent_model"`
	AgentEffort  *string `json:"agent_effort"`
	AgentAccount *string `json:"agent_account"`
	// PlatformCore and AutocompactTokens are the contender's context
	// settings, as at task creation: absent takes [agents]' default. They let
	// one agent configuration run against itself with the Delta Agent core or
	// another compaction window.
	PlatformCore      *bool  `json:"platform_core"`
	AutocompactTokens *int64 `json:"autocompact_tokens"`
}

// CreateBakeOffInput is the POST /api/bake-offs payload. Everything but the
// contenders is shared: every contender gets the same brief and context.
type CreateBakeOffInput struct {
	Title     string `json:"title"`
	Prompt    string `json:"prompt"`
	ProjectID string `json:"project_id"`
	RepoPath  string `json:"repo_path"`
	// ProfileID named a named agent. They were archived: a value is refused.
	ProfileID   string   `json:"profile_id"`
	SkillIDs    []string `json:"skill_ids"`
	MemoryIDs   []string `json:"memory_ids"`
	RubricID    string   `json:"rubric_id"`
	ArtifactIDs []string `json:"artifact_ids"`
	ImageIDs    []string `json:"image_ids"`
	IssueID     string   `json:"issue_id"`
	DependsOn   string   `json:"depends_on"`
	Autostart   *bool    `json:"autostart"`
	// PermissionMode is every contender's permission mode; absent inherits
	// as at task creation, so contenders compare under the same rules.
	PermissionMode *string `json:"permission_mode"`
	// Sandbox holds for every contender, as at task creation.
	Sandbox    *SandboxInput           `json:"sandbox"`
	Contenders []BakeOffContenderInput `json:"contenders"`
	// id is the bake-off's, for a create_bake_off action, whose own id says
	// which one it made. Never decoded.
	id string
}

// KeepBakeOffInput is the POST /api/bake-offs/{id}/keep payload. A keep requires
// TaskID; closing without a contender requires Close to be explicitly true.
// Merge folds the kept contender's branch into the base checkout through the
// task merge path; without it the worktree and branch stay for a later merge or
// pull request. TaskID and Merge are invalid on a close.
type KeepBakeOffInput struct {
	TaskID string `json:"task_id"`
	Merge  bool   `json:"merge"`
	Close  bool   `json:"close"`
}

// CreateBakeOff validates every contender as a task, refuses a repository
// that is not a git checkout with a commit, and stores the bake-off and its
// contenders in one transaction. The contenders then queue like any task.
func (o *Orchestrator) CreateBakeOff(ctx context.Context, in CreateBakeOffInput) (*model.BakeOffView, error) {
	return o.CreateBakeOffAs(ctx, Human, in)
}

// CreateBakeOffAs is CreateBakeOff on behalf of c. Contenders an agent
// creates record its task, as any task it creates does, so it may stop,
// retry or delete them.
func (o *Orchestrator) CreateBakeOffAs(ctx context.Context, c Caller, in CreateBakeOffInput) (*model.BakeOffView, error) {
	by := c
	n := len(in.Contenders)
	if n < minBakeOffContenders || n > maxBakeOffContenders {
		return nil, fmt.Errorf("%w: a bake-off needs %d or %d contenders, got %d",
			ErrInvalid, minBakeOffContenders, maxBakeOffContenders, n)
	}
	if o.wt == nil {
		return nil, conflict("a bake-off runs each contender in its own git worktree, and this server has no worktree root ([git] worktree_root)")
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("%w: prompt is required", ErrInvalid)
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = deriveTitle(prompt)
	}

	id := nonEmpty(in.id, newID("bko_"))
	yes := true
	prepared := make([]*preparedTask, 0, n)
	seen := make(map[string]int, n)
	for i, c := range in.Contenders {
		p, err := o.prepareTask(ctx, CreateTaskInput{
			Title:             title,
			Prompt:            prompt,
			ProjectID:         in.ProjectID,
			RepoPath:          in.RepoPath,
			AgentKind:         c.AgentKind,
			AgentModel:        c.AgentModel,
			AgentEffort:       c.AgentEffort,
			AgentAccount:      c.AgentAccount,
			PlatformCore:      c.PlatformCore,
			AutocompactTokens: c.AutocompactTokens,
			PermissionMode:    in.PermissionMode,
			Sandbox:           in.Sandbox,
			Autostart:         in.Autostart,
			Worktree:          &yes,
			ProfileID:         in.ProfileID,
			SkillIDs:          in.SkillIDs,
			MemoryIDs:         in.MemoryIDs,
			RubricID:          in.RubricID,
			ArtifactIDs:       in.ArtifactIDs,
			IssueID:           in.IssueID,
			DependsOn:         in.DependsOn,
			noSubIssues:       true,
			caller:            by,
		})
		if err != nil {
			return nil, fmt.Errorf("contender %d: %w", i+1, err)
		}
		key := contenderKey(p.task)
		if prev, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w: contenders %d and %d have the same agent configuration (%s); vary the account, platform, model, effort, Delta Agent core or compaction window",
				ErrInvalid, prev+1, i+1, contenderLabel(p.task, ""))
		}
		seen[key] = i
		// The worktree is forced on whatever [git] worktrees says.
		p.task.Worktree = true
		p.task.BakeOffID = id
		p.task.Title = truncate(title+" · "+contenderLabel(p.task, o.accountLabel(ctx, p.task)), 120)
		prepared = append(prepared, p)
	}
	imageCopies, err := o.prepareBakeOffImages(ctx, prepared[0].task.ProjectID, in.ImageIDs, prepared)
	if err != nil {
		return nil, err
	}
	repo := prepared[0].task.RepoPath
	gctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	_, err = worktree.HeadCommit(gctx, repo)
	cancel()
	switch {
	case errors.Is(err, worktree.ErrNotRepository):
		return nil, fmt.Errorf("%w: a bake-off runs each contender in its own git worktree, and %s is not inside a git repository",
			worktree.ErrNotRepository, repo)
	case errors.Is(err, worktree.ErrNoCommit):
		return nil, fmt.Errorf("%w: %s has no commit yet; a bake-off branches each contender's worktree from HEAD", ErrInvalid, repo)
	case err != nil:
		return nil, err
	}

	now := time.Now().UTC()
	b := model.BakeOff{
		ID:        id,
		ProjectID: prepared[0].task.ProjectID,
		Title:     title,
		Prompt:    prompt,
		RepoPath:  repo,
		IssueID:   prepared[0].task.IssueID,
		CreatedAt: now,
		UpdatedAt: now,
	}
	tasks := make([]model.Task, 0, n)
	for i, p := range prepared {
		// Distinct creation times keep the contenders in their order in task
		// lists, which sort by time.
		p.task.CreatedAt = now.Add(time.Duration(i) * time.Millisecond)
		p.task.UpdatedAt = p.task.CreatedAt
		b.TaskIDs = append(b.TaskIDs, p.task.ID)
		tasks = append(tasks, p.task)
	}
	if err := o.st.CreateBakeOff(ctx, b, tasks, imageCopies); err != nil {
		return nil, err
	}
	for _, p := range prepared {
		o.announceTask(ctx, p, false)
	}
	o.log.Info("bake-off created", "bake_off", id, "contenders", b.TaskIDs)
	return o.GetBakeOff(ctx, id)
}

// contenderKey identifies an agent configuration: kind, model, effort,
// Claude account, and whether it runs with the Delta Agent core and under which
// compaction window.
func contenderKey(t model.Task) string {
	return strings.Join([]string{t.AgentKind, t.AgentModel, t.AgentEffort, t.AgentAccount,
		fmt.Sprint(t.PlatformCore != ""), fmt.Sprint(t.AutocompactTokens)}, "\x00")
}

// msgContenderLabel names a contender's configuration in the comparison.
// Only "default model", "Delta Agent core" and "compaction window" are words; the rest
// are values.
var msgContenderLabel = i18n.Define("server.bakeOff.contender.label",
	"{kind}{model, select, none { · default model} other { · {model}}}"+
		"{effort, select, none {} other { · {effort}}}{account, select, none {} other { · {account}}}"+
		"{core, select, none {} other { · Delta Agent core}}{compact, select, none {} other { · compaction window {compact}}}",
	"A bake-off contender’s name: agent kind, model, effort, Claude account and context settings, joined by ·. "+
		"Translate only “default model”, shown when the contender takes its agent’s default model, "+
		"“Delta Agent core”, shown when its instructions go in the agent’s system prompt, and "+
		"“compaction window”, followed by a token count such as 200k: the context size the agent compacts below.")

var (
	msgContenderDeleted = i18n.Define("server.bakeOff.contender.deleted",
		"deleted", "Name of a bake-off contender whose task was deleted.")
	msgDiffNotStarted = i18n.Define("server.bakeOff.diff.notStarted",
		"Not started yet.", "A bake-off contender’s changes column, before its task started.")
	msgDiffNone = i18n.Define("server.bakeOff.diff.none",
		"No diff.", "A bake-off contender’s changes column, when there are no changes to show.")
)

// contenderLabel names a configuration for titles and the comparison:
// "claude · opus · high · Work account".
func contenderLabel(t model.Task, accountLabel string) string {
	return msgContenderLabel.Text(contenderArgs(t, accountLabel))
}

// contenderArgs are msgContenderLabel's values; "none" marks a part the
// configuration leaves to its default.
func contenderArgs(t model.Task, accountLabel string) i18n.Args {
	args := i18n.Args{"kind": t.AgentKind, "model": "none", "effort": "none", "account": "none",
		"core": "none", "compact": "none"}
	if t.PlatformCore != "" {
		args["core"] = "on"
	}
	if t.AutocompactTokens > 0 {
		args["compact"] = fmt.Sprintf("%dk", t.AutocompactTokens/1000)
	}
	if t.AgentModel != "" {
		args["model"] = modelcatalog.ChoiceLabel(t.AgentModel)
	}
	if t.AgentEffort != "" {
		args["effort"] = t.AgentEffort
	}
	if t.AgentAccount != "" {
		if accountLabel == "" {
			accountLabel = t.AgentAccount
		}
		args["account"] = accountLabel
	}
	return args
}

// accountLabel is the Claude account's label, or "" for the default account
// or one that no longer exists.
func (o *Orchestrator) accountLabel(ctx context.Context, t model.Task) string {
	if t.AgentAccount == "" {
		return ""
	}
	account, err := o.st.GetClaudeAccount(ctx, t.AgentAccount)
	if err != nil || account == nil {
		return ""
	}
	return strings.TrimSpace(account.Label)
}

// ListBakeOffs returns a project's bake-offs, newest first, each with where
// it stands and its contenders' statuses, but without the comparison columns.
func (o *Orchestrator) ListBakeOffs(ctx context.Context, projectID string, limit int) ([]model.BakeOffListItem, error) {
	list, err := o.st.ListBakeOffs(ctx, projectID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]model.BakeOffListItem, 0, len(list))
	if len(list) == 0 {
		return out, nil
	}
	tasks, accounts, err := o.bakeOffTasks(ctx, list)
	if err != nil {
		return nil, err
	}
	for _, b := range list {
		out = append(out, model.BakeOffListItem{
			BakeOff: b, BakeOffProgress: bakeOffProgress(b, tasks[b.ID], accounts),
		})
	}
	return out, nil
}

// GetBakeOff returns the bake-off with one comparison column per contender:
// its task view, diff stats, usage, durations and final reply.
func (o *Orchestrator) GetBakeOff(ctx context.Context, id string) (*model.BakeOffView, error) {
	b, err := o.st.GetBakeOff(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: bake-off %s", ErrNotFound, id)
		}
		return nil, err
	}
	now := time.Now().UTC()
	waits, err := o.st.TaskWaitSpans(ctx, b.TaskIDs, now)
	if err != nil {
		o.log.Debug("bake-off: wait spans", "bake_off", id, "err", err)
		waits = nil
	}
	view := &model.BakeOffView{BakeOff: *b, Contenders: make([]model.BakeOffContender, 0, len(b.TaskIDs))}
	for _, taskID := range b.TaskIDs {
		view.Contenders = append(view.Contenders, o.bakeOffContender(ctx, taskID, waits[taskID], now))
	}
	return view, nil
}

// bakeOffContender assembles one comparison column. A contender whose task
// was deleted keeps its column, marked deleted.
func (o *Orchestrator) bakeOffContender(ctx context.Context, taskID string, waits []store.WaitSpan, now time.Time) model.BakeOffContender {
	c := model.BakeOffContender{TaskID: taskID}
	tv, err := o.GetTask(ctx, taskID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, store.ErrNotFound) {
			o.log.Debug("bake-off: contender", "task", taskID, "err", err)
		}
		c.Deleted = true
		c.Label, c.LabelMsg = msgContenderDeleted.Say(nil)
		return c
	}
	c.Task = tv
	c.Label, c.LabelMsg = msgContenderLabel.Say(contenderArgs(tv.Task, o.accountLabel(ctx, tv.Task)))
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		o.log.Debug("bake-off: contender runs", "task", taskID, "err", err)
	}
	c.Usage = contenderUsage(runs)
	c.Durations = contenderDurations(tv.Task, runs, waits, now)
	if len(runs) == 0 {
		c.DiffError, c.DiffErrorMsg = msgDiffNotStarted.Say(nil)
		return c
	}
	dctx, cancel := context.WithTimeout(ctx, bakeOffDiffTimeout)
	diff, err := o.TaskDiff(dctx, taskID)
	cancel()
	if err != nil {
		c.DiffError, c.DiffErrorMsg = diffErrorText(err)
	} else {
		stats := &model.BakeOffDiffStats{
			Mode:       diff.Mode,
			Branch:     diff.Branch,
			BaseCommit: diff.BaseCommit,
			Files:      diff.Files,
		}
		if stats.Files == nil {
			stats.Files = []model.DiffFile{}
		}
		for _, f := range diff.Files {
			stats.Additions += f.Additions
			stats.Deletions += f.Deletions
		}
		c.Diff = stats
	}
	if msg, err := o.st.LastAssistantText(ctx, runs[len(runs)-1].ID); err == nil && msg != nil {
		c.FinalReply = capReply(strings.TrimSpace(msg.Content), maxBakeOffReplyBytes)
	}
	return c
}

// diffErrorText turns a TaskDiff error into a sentence for the comparison.
func diffErrorText(err error) (string, *i18n.Msg) {
	msg := err.Error()
	for _, sentinel := range []error{ErrNotFound, ErrConflict} {
		msg = strings.TrimPrefix(msg, sentinel.Error()+": ")
	}
	if msg == "" {
		return msgDiffNone.Say(nil)
	}
	// The error's own words stay English: it is a raw error.
	return strings.ToUpper(msg[:1]) + msg[1:], nil
}

// capReply cuts s to at most limit bytes on a rune boundary.
func capReply(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && cut < len(s) && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + "\n\n[reply truncated; the full reply is in the task's conversation]"
}

// contenderUsage sums usage over a contender's runs. A resumed run reports
// the session's cumulative totals and is seeded from the previous attempt, so
// it counts only its increase, as the insights page does.
func contenderUsage(runs []model.Run) model.BakeOffUsage {
	var u model.BakeOffUsage
	u.Runs = len(runs)
	var prev model.Usage
	for _, r := range runs {
		cur := model.Usage{}
		if r.Usage != nil {
			cur = *r.Usage
			u.Reported = true
		}
		base := model.Usage{}
		if r.Resumed {
			base = prev
		}
		u.CostUSD += max(cur.CostUSD-base.CostUSD, 0)
		u.Input += max(cur.Input-base.Input, 0)
		u.Output += max(cur.Output-base.Output, 0)
		u.Reasoning += max(cur.Reasoning-base.Reasoning, 0)
		u.CacheRead += max(cur.CacheRead-base.CacheRead, 0)
		u.CacheWrite += max(cur.CacheWrite-base.CacheWrite, 0)
		prev = cur
		addRunContext(&u.Context, r.Context)
	}
	return u
}

// addRunContext adds a run's context figures to a contender's: the first
// run with figures gives the start, the largest peak is the peak, and the
// rest add up. A run's figures are its own already, resumed or not.
func addRunContext(dst **model.RunContext, rc *model.RunContext) {
	if rc == nil {
		return
	}
	if *dst == nil {
		*dst = &model.RunContext{StartTokens: rc.StartTokens, StartCachedTokens: rc.StartCachedTokens}
	}
	d := *dst
	d.Calls += rc.Calls
	d.PeakTokens = max(d.PeakTokens, rc.PeakTokens)
	d.Compactions += rc.Compactions
	d.CacheRewrites += rc.CacheRewrites
	d.CacheRewriteTokens += rc.CacheRewriteTokens
}

// contenderDurations derives a contender's queue wait, wall-clock time and
// active time (wall-clock minus waiting on the human).
func contenderDurations(t model.Task, runs []model.Run, waits []store.WaitSpan, now time.Time) model.BakeOffDurations {
	var d model.BakeOffDurations
	if len(runs) == 0 {
		end := now
		if t.Status != model.TaskQueued {
			end = t.UpdatedAt
			if t.FinishedAt != nil {
				end = *t.FinishedAt
			}
		}
		d.QueuedSeconds = seconds(end.Sub(t.CreatedAt))
		return d
	}
	start := runs[0].StartedAt
	d.QueuedSeconds = seconds(start.Sub(t.CreatedAt))
	latest := runs[len(runs)-1]
	end := now
	switch {
	case latest.EndedAt != nil && !latest.EndedAt.IsZero():
		end = *latest.EndedAt
	case t.Status.Settled() || t.Status.Terminal():
		end = latest.LastActivityAt
		if t.FinishedAt != nil && t.FinishedAt.After(end) {
			end = *t.FinishedAt
		}
	}
	if end.Before(start) {
		end = start
	}
	d.WallSeconds = seconds(end.Sub(start))
	var waited time.Duration
	for _, w := range waits {
		lo, hi := w.Start, w.End
		if lo.Before(start) {
			lo = start
		}
		if hi.After(end) {
			hi = end
		}
		if hi.After(lo) {
			waited += hi.Sub(lo)
		}
	}
	d.WaitingSeconds = seconds(waited)
	d.ActiveSeconds = max(d.WallSeconds-d.WaitingSeconds, 0)
	return d
}

func seconds(d time.Duration) int64 {
	if d < 0 {
		return 0
	}
	return int64(d / time.Second)
}

// KeepBakeOff records the human's choice, or closes the bake-off when Close is
// explicitly true. With merge, the kept contender's branch is merged into the
// base checkout first, through the task merge path with the rivals' live runs
// ignored (they run in their own worktrees); a refused merge changes nothing.
// Then every non-terminal contender not kept is stopped and its worktree folder
// removed with its uncommitted changes (the branch is kept). A close applies that
// cleanup to every remaining contender. A failed stop or removal is recorded on
// the decision and does not undo it. The decision is written once, on the bake-off
// and on every remaining contender's timeline. No task is marked done.
func (o *Orchestrator) KeepBakeOff(ctx context.Context, id string, in KeepBakeOffInput) (*model.BakeOffView, error) {
	keepID := strings.TrimSpace(in.TaskID)
	closing := in.Close
	if closing {
		if in.TaskID != "" || in.Merge {
			return nil, fmt.Errorf("%w: a close cannot name a contender or merge", ErrInvalid)
		}
	} else if keepID == "" {
		return nil, fmt.Errorf("%w: task_id is required unless close is true", ErrInvalid)
	}

	// One decision per bake-off at a time. The flag is taken and released under
	// o.mu, never held across git or herdr. Re-read after taking it so a request
	// that waited behind another decision cannot act on a stale bake-off.
	o.mu.Lock()
	if o.bakeOffDecisions == nil {
		o.bakeOffDecisions = make(map[string]bool)
	}
	if o.bakeOffDecisions[id] {
		o.mu.Unlock()
		return nil, conflict("a decision for bake-off %s is already in progress", id)
	}
	o.bakeOffDecisions[id] = true
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.bakeOffDecisions, id)
		o.mu.Unlock()
		// A decision that failed after stopping a rival leaves the bake-off
		// open; the ready loop skipped it meanwhile.
		o.kickBakeOffs()
	}()

	b, err := o.st.GetBakeOff(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: bake-off %s", ErrNotFound, id)
		}
		return nil, err
	}
	if b.Decision != nil || b.KeptTaskID != "" {
		if b.KeptTaskID != "" {
			return nil, conflict("bake-off %s already kept task %s", id, b.KeptTaskID)
		}
		return nil, conflict("bake-off %s is already closed", id)
	}

	decision := model.BakeOffDecision{Closed: closing, Discarded: []model.BakeOffDiscard{}}
	var rivals []string
	if closing {
		rivals = append(rivals, b.TaskIDs...)
	} else {
		member := false
		for _, tid := range b.TaskIDs {
			if tid == keepID {
				member = true
			} else {
				rivals = append(rivals, tid)
			}
		}
		if !member {
			return nil, fmt.Errorf("%w: task %s is not a contender of bake-off %s", ErrInvalid, keepID, id)
		}
		kept, err := o.st.GetTask(ctx, keepID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: contender %s was deleted", ErrInvalid, keepID)
			}
			return nil, err
		}
		if kept.Status == model.TaskQueued {
			return nil, conflict("contender %s has not started, so there is nothing to keep", keepID)
		}
		decision.TaskID = keepID
		if in.Merge {
			res, err := o.mergeTask(ctx, keepID, "", rivals)
			if err != nil {
				return nil, err
			}
			decision.Merged = true
			decision.Branch = res.Branch
			decision.BaseBranch = res.BaseBranch
		} else if run, err := o.st.LatestRun(ctx, keepID); err == nil && run != nil {
			decision.Branch = run.Branch
			decision.BaseBranch = run.BaseBranch
		}
	}

	for _, rival := range rivals {
		if d, ok := o.discardContender(ctx, rival); ok {
			decision.Discarded = append(decision.Discarded, d)
		}
	}

	now := time.Now().UTC()
	applied, err := o.st.SetBakeOffDecision(ctx, id, decision, now)
	if err != nil {
		return nil, err
	}
	if !applied {
		return nil, conflict("bake-off %s was decided or deleted while deciding", id)
	}
	discardedIDs := make([]string, 0, len(decision.Discarded))
	for _, d := range decision.Discarded {
		discardedIDs = append(discardedIDs, d.TaskID)
	}
	if closing {
		for _, d := range decision.Discarded {
			payload := map[string]any{
				"bake_off": id, "closed": true, "prior_status": string(d.PriorStatus),
				"stopped": d.Stopped, "worktree_removed": d.WorktreeRemoved,
			}
			if d.WorktreePath != "" {
				payload["worktree_path"] = d.WorktreePath
			}
			if d.Branch != "" {
				payload["branch"] = d.Branch
			}
			if d.Error != "" {
				payload["error"] = d.Error
			}
			o.timeline(ctx, d.TaskID, "", eventBakeOffClosed, payload)
			o.publish(events.TaskUpdated, d.TaskID, "", 0)
		}
		o.log.Info("bake-off closed", "bake_off", id, "discarded", discardedIDs)
	} else {
		keptEvent := map[string]any{"bake_off": id, "merged": decision.Merged, "discarded": discardedIDs}
		if decision.Branch != "" {
			keptEvent["branch"] = decision.Branch
		}
		if decision.BaseBranch != "" {
			keptEvent["base_branch"] = decision.BaseBranch
		}
		o.timeline(ctx, keepID, "", eventBakeOffKept, keptEvent)
		o.publish(events.TaskUpdated, keepID, "", 0)
		for _, d := range decision.Discarded {
			payload := map[string]any{
				"bake_off": id, "kept": keepID, "prior_status": string(d.PriorStatus),
				"stopped": d.Stopped, "worktree_removed": d.WorktreeRemoved,
			}
			if d.WorktreePath != "" {
				payload["worktree_path"] = d.WorktreePath
			}
			if d.Branch != "" {
				payload["branch"] = d.Branch
			}
			if d.Error != "" {
				payload["error"] = d.Error
			}
			o.timeline(ctx, d.TaskID, "", eventBakeOffDiscarded, payload)
			o.publish(events.TaskUpdated, d.TaskID, "", 0)
		}
		o.log.Info("bake-off kept", "bake_off", id, "task", keepID, "merged", decision.Merged, "discarded", discardedIDs)
	}
	return o.GetBakeOff(ctx, id)
}

// discardContender stops a contender the decision did not keep and removes
// its worktree folder, keeping the branch. ok is false when the task no
// longer exists. Errors are recorded, not returned: the decision stands and
// the task page can finish the cleanup.
func (o *Orchestrator) discardContender(ctx context.Context, taskID string) (model.BakeOffDiscard, bool) {
	d := model.BakeOffDiscard{TaskID: taskID}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return d, false
	}
	d.PriorStatus = task.Status
	var errs []string
	// A finished contender (done, failed, stopped) keeps its status: stop
	// would rewrite a human's done.
	if !task.Status.Terminal() {
		if _, err := o.StopTask(ctx, taskID); err != nil {
			errs = append(errs, "stop: "+err.Error())
		} else {
			d.Stopped = true
		}
	}
	if run, err := o.st.LatestRun(ctx, taskID); err == nil && run != nil && run.WorktreePath != "" {
		d.WorktreePath = run.WorktreePath
		d.Branch = run.Branch
		// CleanupTask also removes a stale registration for a confirmed-missing
		// checkout, so discard must not skip it merely because the folder is gone.
		if res, err := o.CleanupTask(ctx, taskID, true); err != nil {
			errs = append(errs, "remove worktree: "+err.Error())
		} else {
			d.WorktreeRemoved = res.Removed
		}
	} else if err != nil {
		errs = append(errs, "read run: "+err.Error())
	}
	d.Error = strings.Join(errs, "; ")
	return d, true
}

// withBakeOffRivals returns task followed by the other contenders of its
// bake-off that still exist; just task when it is not a contender.
func (o *Orchestrator) withBakeOffRivals(ctx context.Context, task model.Task) []model.Task {
	out := []model.Task{task}
	if task.BakeOffID == "" {
		return out
	}
	b, err := o.st.GetBakeOff(ctx, task.BakeOffID)
	if err != nil {
		o.log.Debug("bake-off: rivals", "task", task.ID, "err", err)
		return out
	}
	for _, id := range b.TaskIDs {
		if id == task.ID {
			continue
		}
		if t, err := o.st.GetTask(ctx, id); err == nil && t != nil {
			out = append(out, *t)
		}
	}
	return out
}

// setBakeOffIssue keeps the bake-off's issue in step with its contenders'.
func (o *Orchestrator) setBakeOffIssue(ctx context.Context, task model.Task, issueID string) {
	if task.BakeOffID == "" {
		return
	}
	if err := o.st.SetBakeOffIssue(ctx, task.BakeOffID, issueID); err != nil {
		o.log.Warn("bake-off: set issue", "bake_off", task.BakeOffID, "err", err)
	}
}

// noteContenderDeleted writes a timeline row on each remaining contender of
// a deleted contender's bake-off.
func (o *Orchestrator) noteContenderDeleted(ctx context.Context, deleted model.Task) {
	b, err := o.st.GetBakeOff(ctx, deleted.BakeOffID)
	if err != nil {
		// Deleted with its last contender.
		return
	}
	for _, id := range b.TaskIDs {
		if id == deleted.ID {
			continue
		}
		if t, err := o.st.GetTask(ctx, id); err != nil || t == nil {
			continue
		}
		o.timeline(ctx, id, "", eventBakeOffContenderDeleted, map[string]any{
			"bake_off": b.ID, "task": deleted.ID, "title": deleted.Title,
		})
		o.publish(events.TaskUpdated, id, "", 0)
	}
}
