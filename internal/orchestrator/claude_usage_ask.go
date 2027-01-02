package orchestrator

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Some Claude runs report no plan usage through the status line: with
// disableAllHooks or a status line only the organization may set, Claude Code
// skips it; on Windows it gets none; and OpenCode's Claude Agent runs Claude
// Code without a terminal. For those, Claude Code is asked itself once the run
// rests: its /usage command in --print mode answers from the account without a
// model call (limits.ParseClaudeUsageReport). It runs where the run does, as
// the same user and on the same sign-in, with the person's hooks, plugins and
// MCP servers off (--safe-mode), at most once per claudeUsageAskEvery for each
// account on a machine.
//
// It also runs for an account whose older reading holds queued tasks, since
// the person may have used a usage reset in Claude meanwhile.
//
// A run in its project's sandbox is not asked for: its sign-in is in the home
// it has there, and only its status line reports.
//
// A held token cannot answer: Anthropic gives plan usage to a session with
// user:profile, and `claude setup-token` makes one without. A Claude Code
// without --safe-mode refuses the option, and nothing is asked.

const (
	claudeUsageAskEvery = 15 * time.Minute
	// claudeUsageAskQuiet is how long a run must have been quiet.
	claudeUsageAskQuiet = 30 * time.Second
	// A container has to start first.
	claudeUsageAskTimeout          = 30 * time.Second
	claudeUsageAskContainerTimeout = 60 * time.Second
)

var claudeUsageAskArgs = []string{
	"-p", "/usage", "--safe-mode", "--no-session-persistence", "--tools", "",
	"--output-format", "stream-json", "--verbose",
}

// claudeUsageWait is a run that reported no plan usage yet: the account it
// drew on, and since when a reading of it is wanted.
type claudeUsageWait struct {
	key   claudeUsageKey
	since time.Time
	// rests is set once the run settled or is gone.
	rests bool
}

// askClaudeUsage has Claude Code asked, beside the caller, for the accounts
// whose usage no run reported.
func (o *Orchestrator) askClaudeUsage(ctx context.Context) {
	if o.Offline() || !o.usage.enabled() {
		return
	}
	now := time.Now()
	asks := o.claudeUsageAsks(ctx, now)
	if len(asks) == 0 {
		return
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	o.claudeUsageWG.Add(1)
	o.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	// Close cancels schedCtx and waits for the answer.
	stop := context.AfterFunc(o.schedCtx, cancel)
	go func() {
		defer o.claudeUsageWG.Done()
		defer cancel()
		defer stop()
		for _, key := range asks {
			if err := o.readClaudeUsage(ctx, key); err != nil && ctx.Err() == nil {
				o.log.Debug("ask claude code for its plan usage", "account", key.account, "runner", key.runner, "err", err)
			}
		}
	}()
}

// claudeUsageAsks are the accounts to ask for now, and notes that they are.
func (o *Orchestrator) claudeUsageAsks(ctx context.Context, now time.Time) []claudeUsageKey {
	held := o.heldClaudeMethods(ctx)
	stored, err := o.st.ListClaudeRunUsage(ctx)
	if err != nil {
		return nil
	}
	queued, err := o.st.QueuedTasks(ctx)
	if err != nil {
		return nil
	}
	read := map[claudeUsageKey]time.Time{}
	for _, u := range stored {
		if key := (claudeUsageKey{u.RunnerID, u.Account}); u.SignIn != claudeTokenSignIn && u.ReadAt.After(read[key]) {
			read[key] = u.ReadAt
		}
	}
	live := map[string]claudeUsageWait{}
	o.mu.Lock()
	for _, ar := range o.active {
		if _, custom := o.conf().CustomAgent(ar.task.AgentKind); custom || !runsOnClaudeAccount(ar.task.AgentKind, ar.task.AgentModel) {
			continue
		}
		if ar.run.Sandbox != nil {
			// It is signed in where its home is, not where this would ask.
			continue
		}
		live[ar.run.ID] = claudeUsageWait{
			key:   claudeUsageKey{ar.run.RunnerID, claudeAccountID(ar.task)},
			since: ar.run.LastActivityAt, rests: ar.task.Status.Settled(),
		}
	}
	o.mu.Unlock()

	u := &o.runUsage
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.waiting == nil {
		u.waiting, u.asked = map[string]claudeUsageWait{}, map[claudeUsageKey]time.Time{}
	}
	for id, w := range u.waiting {
		w.rests = true
		u.waiting[id] = w
	}
	maps.Copy(u.waiting, live)
	want := map[claudeUsageKey]bool{}
	for id, w := range u.waiting {
		// Claude Code was asked, or reported, since; or it cannot be asked.
		if u.runs[id].reported || held[w.key.account] != "" || !read[w.key].Before(w.since) || u.asked[w.key].After(w.since) {
			delete(u.waiting, id)
			continue
		}
		// Its status line may still be on its way.
		if w.rests && now.Sub(w.since) >= claudeUsageAskQuiet {
			want[w.key] = true
		}
	}
	for _, t := range queued {
		if t.QueueHold == nil || t.QueueHold.Kind != transcript.AgentClaude {
			continue
		}
		key := claudeUsageKey{t.RunnerID, claudeAccountID(t)}
		if held[key.account] == "" && now.Sub(read[key]) > usageStaleAfter {
			want[key] = true
		}
	}
	var out []claudeUsageKey
	for key := range want {
		if now.Sub(u.asked[key]) >= claudeUsageAskEvery {
			u.asked[key] = now
			out = append(out, key)
		}
	}
	return out
}

// readClaudeUsage asks Claude Code for an account's plan usage on a machine
// and keeps the answer.
func (o *Orchestrator) readClaudeUsage(ctx context.Context, key claudeUsageKey) error {
	account, err := o.claudeAccount(ctx, key.account)
	if err != nil {
		return err
	}
	h := o.localHost()
	if key.runner != "" {
		rc, err := o.runnerFor(key.runner)
		if err != nil {
			return err
		}
		if rc.facts == nil || !o.runnerHasAgentKind(rc, transcript.AgentClaude) {
			return nil
		}
		h = &host{o: o, rc: rc}
	}
	at := time.Now()
	out, err := o.runClaudeUsage(ctx, h, account)
	if err != nil {
		return err
	}
	if windows, ok := limits.ParseClaudeUsageReport(out); ok {
		o.saveClaudeUsage(ctx, h, account.ID, false, at, at, windows)
	}
	return nil
}

// runClaudeUsage runs /usage on h the way the account's runs start there: in
// a container, as the agent user, or as the server's own.
func (o *Orchestrator) runClaudeUsage(ctx context.Context, h *host, account model.ClaudeAccount) ([]byte, error) {
	if o.claudeUsageCommand != nil {
		return o.claudeUsageCommand(ctx, h.runnerID(), account.ID)
	}
	binary := o.agentBinary(transcript.AgentClaude)
	task, run := claudeOwnTask(account)
	// An added account's folder in a container's or the agent user's home. One
	// that may not use the home's sign-in is not asked about it either.
	own, err := o.claudeHomeAccountEnv(ctx, h, task, run, false)
	if err != nil {
		return nil, err
	}
	var env []string
	if own != "" {
		env = []string{"env", claudeConfigDirEnvName + "=" + own}
	}
	if o.containerEnabled() {
		ctx, cancel := context.WithTimeout(ctx, claudeUsageAskContainerTimeout)
		defer cancel()
		argv := slices.Concat(env, []string{filepath.Base(binary)}, claudeUsageAskArgs)
		if h.remote() {
			return o.runInRunnerContainer(ctx, h, "", argv...)
		}
		return o.runInContainer(ctx, "", argv...)
	}
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return nil, err
	}
	cmd := hostCmd{argv: append([]string{binary}, claudeUsageAskArgs...), timeout: claudeUsageAskTimeout}
	if id != nil {
		cmd.dir = "/"
		cmd.argv = slices.Concat([]string{id.Sudo, "-n", "-u", id.Name, "-H", "--", "/bin/sh", "-lc", `cd && exec "$0" "$@"`},
			env, []string{agentBinaryName(binary)}, claudeUsageAskArgs)
	} else {
		if cmd.dir, err = o.agentHomeOn(ctx, h); err != nil {
			return nil, err
		}
		dir := claudeConfigDirEnv(task, run)
		if h.remote() {
			if dir, err = o.runnerClaudeConfigDir(ctx, h, task, run); err != nil {
				return nil, err
			}
		}
		if dir != "" {
			cmd.env = append(cmd.env, claudeConfigDirEnvName+"="+dir)
		}
	}
	stdout, _, err := h.run(ctx, cmd)
	return stdout, err
}
