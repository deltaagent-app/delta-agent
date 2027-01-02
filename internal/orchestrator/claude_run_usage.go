package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Delta Agent never asks Anthropic for a Claude account's plan usage
// (docs/notes/claude-sign-in-policy.md); it takes what Claude Code reports.
// Anthropic sends the account's 5-hour and weekly usage with every answer, and
// Claude Code passes it to its status line command (rate_limits), on a
// subscription's own sign-in and on a token from `claude setup-token` alike.
// A Claude run therefore gets a status line command of its own (--settings)
// that saves its input in the run's folder (claude_tool_hook.go) and then runs
// the status line the user configured, so the terminal looks as before. The
// sweep reads the file and keeps the newest reading per machine and sign-in in
// the store; ClaudeUsageRows shows it. It costs no model call and no request.
//
// Agent chat reports from its reply's stream (chatUsageTap), a run over
// structured messages from its events (claudeBridged.noted), and a run whose
// status line says nothing has Claude Code asked once it rests
// (claude_usage_ask.go).
//
// The file is written by the agent's side, so it is read like any agent
// output: a regular file of bounded size, of which only the percentages and
// reset times of the run's own account are kept.

const (
	// statusLineScript and statusLineRecord are the command and the input it
	// saves, in the run's folder. The record of a run on the machine's own
	// sign-in has another name than that of a run on a held token.
	statusLineScript    = "statusline.sh"
	statusLineRecord    = "statusline.json"
	statusLineOwnRecord = "statusline-own.json"
	// statusLineRecordMax bounds the input that is read; it takes about 2 KiB.
	statusLineRecordMax = 256 << 10
	// claudeSettingsMax bounds a Claude Code settings file that is read.
	claudeSettingsMax = 1 << 20
	// claudeGlobalConfigMax bounds the .claude.json that is read: it holds the
	// history of every project and grows to megabytes.
	claudeGlobalConfigMax = 32 << 20
	// runnerIdentityTTL is how long the account a runner's config directory is
	// signed in to is taken as read.
	runnerIdentityTTL = 10 * time.Minute

	// claudeTokenSignIn is store.ClaudeRunUsage.SignIn for a held OAuth token.
	claudeTokenSignIn = "token"
)

// claudeRunUsage remembers what was last read of each live run, so an
// unchanged file is not read again and an idle session's redrawn status line
// does not make its old reading look new.
type claudeRunUsage struct {
	mu   sync.Mutex
	runs map[string]claudeRunUsageSeen
	// identities are the accounts runners' config directories are signed in
	// to, by runner and account.
	identities map[claudeUsageKey]claudeIdentityRead
	// waiting are runs that reported nothing yet, and asked is when Claude
	// Code was last asked itself (claude_usage_ask.go).
	waiting map[string]claudeUsageWait
	asked   map[claudeUsageKey]time.Time
}

type claudeRunUsageSeen struct {
	modTime time.Time
	apiMS   float64
	// reported is set once the run gave a reading.
	reported bool
}

// claudeUsageKey is a Claude account ("default" or its id) on a machine.
type claudeUsageKey struct{ runner, account string }

type claudeIdentityRead struct {
	id claudeIdentity
	at time.Time
}

// claudeStatusLineSetting prepares the status line command of a Claude run and
// returns its statusLine setting, or nil for a run that gets none: another
// agent, an API key (no plan, so no plan usage), or Windows, where Claude Code
// may run the command in PowerShell. A folder that cannot be prepared leaves
// the run without it; it never fails the start.
func (o *Orchestrator) claudeStatusLineSetting(ctx context.Context, h *host, task model.Task, run model.Run, login *runLogin) map[string]any {
	if run.AgentKind != transcript.AgentClaude || h.goos() == "windows" || (login != nil && login.method != model.LoginOAuthToken) {
		return nil
	}
	record := statusLineRecord
	if login == nil {
		record = statusLineOwnRecord
	}
	if _, custom := o.conf().CustomAgent(run.AgentKind); custom {
		return nil
	}
	dir, err := o.toolCallsDirOn(h, run.ID)
	if err != nil {
		o.log.Warn("claude status line: prepare", "run", run.ID, "err", err)
		return nil
	}
	// --settings outranks the user's and the project's files, so the status
	// line they set is kept, with its options, and run by the script.
	setting := o.claudeOwnStatusLine(ctx, h, task, run)
	own, _ := setting["command"].(string)
	agentDir := o.agentSidePathOn(ctx, h, dir)
	script := []byte(statusLineShell(run.ID, filepath.Join(agentDir, record), own))
	if err := h.writeFile(ctx, filepath.Join(dir, statusLineScript), script, 0o600); err != nil {
		o.log.Warn("claude status line: prepare", "run", run.ID, "err", err)
		return nil
	}
	if setting == nil {
		setting = map[string]any{}
	}
	setting["type"] = "command"
	setting["command"] = "/bin/sh " + shellQuote(filepath.Join(agentDir, statusLineScript))
	return setting
}

// statusLineShell is the status line command: it saves its input to record,
// whole or not at all, and hands it to own, the user's command, if any.
// Saving never changes what the status line shows.
func statusLineShell(runID, record, own string) string {
	sh := "#!/bin/sh\n" +
		"# Generated by Delta Agent for run " + runID + ". Do not edit; the run's end removes it.\n" +
		"# Claude Code's status line input carries the account's plan usage, which\n" +
		"# Delta Agent shows; the status line itself is the one you configured.\n" +
		"in=$(cat)\n" +
		"f=" + shellQuote(record) + "\n" +
		"(umask 077; printf '%s' \"$in\" > \"$f.$$\" && mv -f \"$f.$$\" \"$f\" || rm -f \"$f.$$\") >/dev/null 2>&1\n"
	if own != "" {
		sh += "printf '%s' \"$in\" | /bin/sh -c " + shellQuote(own) + "\n"
	}
	return sh
}

// claudeOwnStatusLine is the statusLine setting the run would have without
// Delta Agent's, from the first of Claude Code's settings files that has one:
// the project's local file, the project's, then the user's. nil is none.
func (o *Orchestrator) claudeOwnStatusLine(ctx context.Context, h *host, task model.Task, run model.Run) map[string]any {
	project := filepath.Join(workspaceCwd(task, run), ".claude")
	files := []string{
		filepath.Join(project, "settings.local.json"),
		filepath.Join(project, "settings.json"),
	}
	if dir := o.claudeSettingsDir(ctx, h, task, run); dir != "" {
		files = append(files, filepath.Join(dir, "settings.json"))
	}
	for _, path := range files {
		// Only a regular file: opening a pipe would wait for its writer.
		if st, err := h.stat(ctx, path); err != nil || !st.isRegular() {
			continue
		}
		raw, err := h.readFile(ctx, path, claudeSettingsMax)
		if err != nil {
			continue
		}
		var doc struct {
			StatusLine map[string]any `json:"statusLine"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.StatusLine == nil {
			continue
		}
		if cmd, _ := doc.StatusLine["command"].(string); strings.TrimSpace(cmd) == "" {
			return nil
		}
		return maps.Clone(doc.StatusLine)
	}
	return nil
}

// claudeSettingsDir is the Claude config directory a run uses on the machine
// h, as the server reads it: the agent user's or container's own, the
// account's, else ~/.claude. "" when it is not known.
func (o *Orchestrator) claudeSettingsDir(ctx context.Context, h *host, task model.Task, run model.Run) string {
	if h.readHome() != "" {
		return o.claudeHomeDirOn(ctx, h, claudeAccountID(task))
	}
	if !h.remote() {
		return firstNonEmpty(claudeConfigDirEnv(task, run), defaultClaudeConfigDir())
	}
	if dir, err := o.runnerClaudeConfigDir(ctx, h, task, run); err == nil && dir != "" {
		return dir
	}
	home, err := h.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// collectClaudeRunUsage stores the plan usage run last reported in its folder
// dir on the machine h, if it is newer than what is stored for its account.
func (o *Orchestrator) collectClaudeRunUsage(ctx context.Context, h *host, dir string, run model.Run) {
	if run.AgentKind != transcript.AgentClaude {
		return
	}
	entries, err := h.readDir(ctx, dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if (e.name != statusLineRecord && e.name != statusLineOwnRecord) || !e.regular {
			continue
		}
		o.runUsage.mu.Lock()
		last, seen := o.runUsage.runs[run.ID]
		o.runUsage.mu.Unlock()
		if seen && e.modTime.Equal(last.modTime) {
			return
		}
		raw, err := h.readFile(ctx, filepath.Join(dir, e.name), statusLineRecordMax)
		if err != nil {
			return
		}
		windows, apiMS, ok := limits.ParseClaudeStatusLine(raw)
		if ok && (!seen || apiMS != last.apiMS) {
			if !o.saveClaudeUsage(ctx, h, firstNonEmpty(run.AgentAccount, DefaultClaudeAccountID), e.name == statusLineRecord, run.StartedAt, e.modTime, windows) {
				return
			}
		}
		o.runUsage.mu.Lock()
		if o.runUsage.runs == nil {
			o.runUsage.runs = map[string]claudeRunUsageSeen{}
		}
		o.runUsage.runs[run.ID] = claudeRunUsageSeen{modTime: e.modTime, apiMS: apiMS, reported: ok || last.reported}
		o.runUsage.mu.Unlock()
		return
	}
}

// claudeRunReported notes that a run without a status line gave a reading, so
// Claude Code is not asked for it (claude_usage_ask.go).
func (o *Orchestrator) claudeRunReported(runID string) {
	o.runUsage.mu.Lock()
	defer o.runUsage.mu.Unlock()
	if o.runUsage.runs == nil {
		o.runUsage.runs = map[string]claudeRunUsageSeen{}
	}
	o.runUsage.runs[runID] = claudeRunUsageSeen{reported: true}
}

// saveClaudeUsage stores what Claude Code reported on h for account: with the
// OAuth token Delta Agent holds (token), else with the machine's own sign-in.
// started is when the run or call that reported it began. It is false when
// the reading could not be kept.
func (o *Orchestrator) saveClaudeUsage(ctx context.Context, h *host, account string, token bool, started, at time.Time, windows []limits.Window) bool {
	u := store.ClaudeRunUsage{Account: account, SignIn: claudeTokenSignIn, RunStartedAt: started}
	if !token {
		acct, err := o.claudeAccount(ctx, account)
		if err != nil {
			return false
		}
		u.RunnerID, u.SignIn = h.runnerID(), o.claudeOwnIdentity(ctx, h, acct, true).signIn()
	}
	// A runner's clock may be ahead of the server's.
	if now := time.Now(); at.After(now) {
		at = now
	}
	data, err := json.Marshal(windows)
	if err != nil {
		return false
	}
	u.ReadAt, u.Windows = at.UTC(), string(data)
	if err := o.st.SaveClaudeRunUsage(ctx, u); err != nil {
		o.log.Warn("store claude plan usage", "account", account, "err", err)
		return false
	}
	return true
}

// signIn names a config directory's own sign-in in the store: a hash of the
// account and organization it is signed in to, as far as they are known.
func (id claudeIdentity) signIn() string {
	sum := sha256.Sum256([]byte(strings.ToLower(firstNonEmpty(id.AccountUUID, id.Email) + "\n" + id.OrgUUID)))
	return "own:" + hex.EncodeToString(sum[:8])
}

// claudeOwnTask is a Claude task on account, for the code that finds the
// config directory of one.
func claudeOwnTask(account model.ClaudeAccount) (model.Task, model.Run) {
	return model.Task{AgentKind: transcript.AgentClaude, AgentAccount: normalizeAgentAccountID(account.ID), AgentConfigDir: account.ConfigDir},
		model.Run{AgentKind: transcript.AgentClaude}
}

// claudeOwnIdentity is the Claude account that runs of account are signed in
// to on h by Claude Code itself, as its .claude.json names it. fresh reads a
// runner's again; otherwise a recent answer does.
func (o *Orchestrator) claudeOwnIdentity(ctx context.Context, h *host, account model.ClaudeAccount, fresh bool) claudeIdentity {
	key := claudeUsageKey{h.runnerID(), account.ID}
	// A home of the sandbox can be signed in to another account than the
	// machine's own, which is the one remembered.
	remember := h.remote() && h.home == ""
	if remember && !fresh {
		o.runUsage.mu.Lock()
		last, ok := o.runUsage.identities[key]
		o.runUsage.mu.Unlock()
		if ok && time.Since(last.at) < runnerIdentityTTL {
			return last.id
		}
	}
	task, run := claudeOwnTask(account)
	dir := o.claudeSettingsDir(ctx, h, task, run)
	if dir == "" {
		return claudeIdentity{}
	}
	paths := []string{filepath.Join(dir, claudeGlobalConfigName)}
	// The default directory's file is beside it, in the home.
	if account.ID == DefaultClaudeAccountID || h.readHome() != "" || filepath.Base(dir) == ".claude" {
		paths = append([]string{filepath.Join(filepath.Dir(dir), claudeGlobalConfigName)}, paths...)
	}
	var id claudeIdentity
	for _, path := range paths {
		if st, err := h.stat(ctx, path); err != nil || !st.isRegular() {
			continue
		}
		raw, err := h.readFile(ctx, path, claudeGlobalConfigMax)
		if err != nil {
			continue
		}
		if id = parseClaudeIdentity(raw); id.known() {
			break
		}
	}
	if remember {
		o.runUsage.mu.Lock()
		if o.runUsage.identities == nil {
			o.runUsage.identities = map[claudeUsageKey]claudeIdentityRead{}
		}
		o.runUsage.identities[key] = claudeIdentityRead{id: id, at: time.Now()}
		o.runUsage.mu.Unlock()
	}
	return id
}

// forgetClaudeRunUsage drops what is remembered of runs that are not live.
func (o *Orchestrator) forgetClaudeRunUsage(live map[string]model.Run) {
	o.runUsage.mu.Lock()
	defer o.runUsage.mu.Unlock()
	maps.DeleteFunc(o.runUsage.runs, func(id string, _ claudeRunUsageSeen) bool {
		_, ok := live[id]
		return !ok
	})
}

// ClaudeUsageRows are the plan usage rows of the Claude accounts as runs on
// this machine use them (limits.Options.Claude).
func (o *Orchestrator) ClaudeUsageRows(ctx context.Context) []limits.Provider {
	return o.claudeUsageRows(ctx, o.localHost())
}

// claudeUsageRows are the rows for machine h: what Claude Code last reported
// for the sign-in each account's runs use there. A reading made with another
// sign-in is not shown: with a held token that was replaced since, or from
// before the config directory was signed in to another account. On a runner,
// an added account it knows nothing of has no row.
func (o *Orchestrator) claudeUsageRows(ctx context.Context, h *host) []limits.Provider {
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		o.log.Warn("read claude plan usage: accounts", "err", err)
		return nil
	}
	logins, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		o.log.Warn("read claude plan usage: sign-ins", "err", err)
		return nil
	}
	stored, err := o.st.ListClaudeRunUsage(ctx)
	if err != nil {
		o.log.Warn("read claude plan usage", "err", err)
		return nil
	}
	type login struct {
		method string
		since  time.Time
	}
	held := map[string]login{}
	for _, l := range logins {
		if l.Kind == transcript.AgentClaude {
			held[l.Account] = login{l.Method, l.UpdatedAt}
		}
	}
	rows := make([]limits.ClaudeAccount, 0, len(accounts))
	for _, a := range accounts {
		row := limits.ClaudeAccount{ID: a.ID, Label: a.Label}
		l, isHeld := held[a.ID]
		runner, signIn, known := "", claudeTokenSignIn, isHeld || a.Default || !h.remote()
		if !isHeld {
			runner = h.runnerID()
			if !known && !slices.ContainsFunc(stored, func(u store.ClaudeRunUsage) bool { return u.RunnerID == runner && u.Account == a.ID }) {
				continue
			}
			var id claudeIdentity
			own, _ := o.claudeHomeAccount(ctx, h, a.ID)
			if a.Default || a.ConfigDir != "" || own != "" {
				id = o.claudeOwnIdentity(ctx, h, a, false)
			}
			signIn, row.Plan = id.signIn(), id.Plan
		}
		row.APIKey = l.method == model.LoginAPIKey
		for _, u := range stored {
			if u.RunnerID != runner || u.Account != a.ID || u.SignIn != signIn || u.RunStartedAt.Before(l.since) {
				continue
			}
			var windows []limits.Window
			if json.Unmarshal([]byte(u.Windows), &windows) == nil {
				row.Report = &limits.ClaudeReport{Windows: windows, At: u.ReadAt}
			}
		}
		rows = append(rows, row)
	}
	return limits.ClaudeRows(rows, time.Now())
}

// chatUsageTap copies a --print stream of Agent chat and keeps the plan usage
// Claude Code reports in it.
type chatUsageTap struct {
	line    []byte
	skip    bool
	windows []limits.Window
}

// chatUsageLineMax is the longest stream line looked at; the event is short.
const chatUsageLineMax = 64 << 10

func (t *chatUsageTap) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		part, after, ended := bytes.Cut(rest, []byte{'\n'})
		rest = after
		if t.skip = t.skip || len(t.line)+len(part) > chatUsageLineMax; !t.skip {
			t.line = append(t.line, part...)
		}
		if ended {
			if !t.skip && bytes.Contains(t.line, []byte("rate_limit_event")) {
				if windows, ok := limits.ParseClaudeRateLimitEvent(t.line); ok {
					t.windows = windows
				}
			}
			t.line, t.skip = t.line[:0], false
		}
	}
	return len(p), nil
}
