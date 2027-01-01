package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Delta Agent selects a Claude account by putting CLAUDE_CONFIG_DIR in the
// workspace env, but herdr types `claude ...` into an interactive shell, where
// a shell function or alias named claude can drop or replace that variable.
// The agent then runs on another account and writes its log under that
// account's directory, where Delta Agent never looks. The helpers below find such
// a log, say so on the task, and tail it anyway.

// claudeOwnerWatch bounds how long the owner check waits for the log's
// session-owner record, which Claude writes with its first turn.
var claudeOwnerWatch = 2 * time.Minute

// claudeOwnerPoll is the pace of that wait.
var claudeOwnerPoll = 2 * time.Second

// selectedClaudeDir is the config directory a Claude run was told to use.
func selectedClaudeDir(ref transcript.RunRef) string {
	if dir := strings.TrimSpace(ref.ConfigDir); dir != "" {
		return filepath.Clean(dir)
	}
	return filepath.Clean(defaultClaudeConfigDir())
}

// claudeAccountForDir names the known account that owns dir, or a synthetic
// account labelled with the directory when none does.
func (o *Orchestrator) claudeAccountForDir(ctx context.Context, dir string) model.ClaudeAccount {
	dir = filepath.Clean(dir)
	if accounts, err := o.ClaudeAccountConfigs(ctx); err == nil {
		for _, a := range accounts {
			if strings.TrimSpace(a.ConfigDir) == "" {
				continue
			}
			if filepath.Clean(a.ConfigDir) == dir {
				return a
			}
		}
	}
	return model.ClaudeAccount{Label: dir, ConfigDir: dir}
}

// findClaudeLogElsewhere looks for the run's session log under every known
// Claude account other than the selected one. It reports the account whose
// directory holds it.
func (o *Orchestrator) findClaudeLogElsewhere(ctx context.Context, ref transcript.RunRef) (model.ClaudeAccount, string, bool) {
	if ref.AgentKind != transcript.AgentClaude || strings.TrimSpace(ref.AgentSessionID) == "" {
		return model.ClaudeAccount{}, "", false
	}
	selected := selectedClaudeDir(ref)
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		o.log.Debug("list claude accounts for log probe", "err", err)
		return model.ClaudeAccount{}, "", false
	}
	for _, a := range accounts {
		dir := strings.TrimSpace(a.ConfigDir)
		if dir == "" || filepath.Clean(dir) == selected {
			continue
		}
		if path, err := transcript.DetectClaudeLogIn(dir, ref.RepoPath, ref.AgentSessionID); err == nil {
			return a, path, true
		}
	}
	// The server's own CLAUDE_CONFIG_DIR, when it is not an added account:
	// a pane whose shell Delta Agent could not clear inherits it.
	if own := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); own != "" {
		dir := filepath.Clean(config.Expand(own))
		known := dir == selected
		for _, a := range accounts {
			known = known || filepath.Clean(a.ConfigDir) == dir
		}
		if !known {
			if path, err := transcript.DetectClaudeLogIn(dir, ref.RepoPath, ref.AgentSessionID); err == nil {
				return model.ClaudeAccount{Label: dir, ConfigDir: dir}, path, true
			}
		}
	}
	return model.ClaudeAccount{}, "", false
}

// claudeDirFromLog returns the config directory a Claude log lives in:
// <config>/projects/<slug>/<session>.jsonl.
func claudeDirFromLog(path string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(path)))
}

// loggedClaudeDirElsewhere reports the config directory of a Claude run's
// recorded log when it is not the selected one: the run was found on another
// account before a restart.
func loggedClaudeDirElsewhere(ref transcript.RunRef, run model.Run) (string, bool) {
	path := strings.TrimSpace(run.TranscriptPath)
	if ref.AgentKind != transcript.AgentClaude || path == "" || ref.AgentSessionID == "" ||
		filepath.Base(path) != ref.AgentSessionID+".jsonl" {
		return "", false
	}
	dir := claudeDirFromLog(path)
	if filepath.Clean(dir) == selectedClaudeDir(ref) {
		return "", false
	}
	if info, err := homefs.Stat(path); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return dir, true
}

// warnClaudeAccountMismatch records that a run ran on another Claude account
// than the one selected: a timeline event and a notice in the conversation,
// which the task's timeline rail also shows.
func (o *Orchestrator) warnClaudeAccountMismatch(ctx context.Context, taskID, runID string, selected, actual model.ClaudeAccount, path, reason string) {
	o.log.Warn("claude run is on a different account than selected",
		"task", taskID, "run", runID, "selected", selected.ConfigDir, "actual", actual.ConfigDir, "reason", reason, "log", path)
	o.timeline(ctx, taskID, runID, "claude.account_mismatch", map[string]any{
		"selected_account": selected.ID, "selected_label": selected.Label, "selected_dir": selected.ConfigDir,
		"actual_account": actual.ID, "actual_label": actual.Label, "actual_dir": actual.ConfigDir,
		"reason": reason, "transcript": path,
	})
	o.appendStatusLine(ctx, taskID, runID, claudeAccountMismatchNotice(selected, actual, reason))
}

var (
	msgClaudeAccountOwner = i18n.Define("server.status.claudeAccountOwner",
		`Warning: this run ran on Claude account "{actual}", not the selected "{selected}". `+
			"Claude recorded this session as a different account than the one signed in under {selectedDir}, "+
			"so its usage went to that account's plan. A credential in the pane's shell environment, "+
			"such as CLAUDE_CODE_OAUTH_TOKEN, can cause this.",
		"Status line in a task's conversation. {actual} and {selected} are Claude account labels; {selectedDir} is a folder; CLAUDE_CODE_OAUTH_TOKEN is an environment variable.")
	msgClaudeAccountLog = i18n.Define("server.status.claudeAccountLog",
		`Warning: this run ran on Claude account "{actual}", not the selected "{selected}". `+
			"Claude wrote its conversation log under {actualDir}, not {selectedDir}, so its usage went to that account's plan; "+
			"Delta Agent shows the conversation from that log. Usually a `claude` shell function or alias in the pane's shell "+
			"drops or overrides CLAUDE_CONFIG_DIR; `delta-agent doctor` checks for one.",
		"Status line in a task's conversation. {actual} and {selected} are Claude account labels; {actualDir} and {selectedDir} are folders; the text in backticks is a command, CLAUDE_CONFIG_DIR an environment variable.")
)

// claudeAccountMismatchNotice is the conversation line for a mismatch. reason
// is "log" (found under another account's directory) or "owner" (the log's
// session-owner record names another account).
func claudeAccountMismatchNotice(selected, actual model.ClaudeAccount, reason string) statusLine {
	args := i18n.Args{
		"actual": actual.Label, "selected": selected.Label,
		"actualDir": actual.ConfigDir, "selectedDir": selected.ConfigDir,
	}
	if reason == "owner" {
		return sayStatus(msgClaudeAccountOwner, args)
	}
	return sayStatus(msgClaudeAccountLog, args)
}

// claudeOAuthAccountUUID reads the signed-in account id from a Claude config
// directory's .claude.json. The default account keeps that file at
// ~/.claude.json, next to ~/.claude rather than inside it.
func claudeOAuthAccountUUID(dir string) string {
	return claudeAccountIdentity(dir).AccountUUID
}

// taskHasHeldClaudeLogin reports whether task's Claude account runs on a
// sign-in Delta Agent holds. Then the config directory no longer decides
// which account's plan a run spends, so a log or owner record under another
// directory is not evidence of a mismatch.
func (o *Orchestrator) taskHasHeldClaudeLogin(ctx context.Context, task model.Task) bool {
	if o.st == nil {
		return false
	}
	account := claudeAccountID(task)
	if account == "" && task.ID != "" {
		if stored, err := o.st.GetTask(ctx, task.ID); err == nil {
			account = claudeAccountID(*stored)
		}
	}
	if account == "" {
		return false
	}
	_, err := o.st.GetAgentLogin(ctx, transcript.AgentClaude, account)
	return err == nil
}

// watchClaudeOwner compares the session-owner record of a log found in the
// selected directory with the account signed in there. Claude writes the
// record with its first turn, so it polls for a bounded time. Anything it
// cannot read is silently skipped: this is a hint, never a failure.
func (o *Orchestrator) watchClaudeOwner(ctx context.Context, taskID, runID string, ref transcript.RunRef, path string) {
	if o.taskHasHeldClaudeLogin(ctx, model.Task{ID: taskID}) {
		return
	}
	dir := selectedClaudeDir(ref)
	want := claudeOAuthAccountUUID(dir)
	if want == "" {
		return
	}
	deadline := time.Now().Add(claudeOwnerWatch)
	for {
		got, err := transcript.ClaudeSessionOwner(path)
		if err == nil && got != "" {
			if got != want {
				selected := o.claudeAccountForDir(ctx, dir)
				actual := o.claudeAccountForUUID(ctx, got, dir)
				o.warnClaudeAccountMismatch(ctx, taskID, runID, selected, actual, path, "owner")
			}
			return
		}
		if time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(claudeOwnerPoll):
		}
	}
}

// claudeAccountForUUID names the known account signed in as uuid, skipping
// the directory that was selected, or a synthetic one naming the uuid.
func (o *Orchestrator) claudeAccountForUUID(ctx context.Context, uuid, skipDir string) model.ClaudeAccount {
	if accounts, err := o.ClaudeAccountConfigs(ctx); err == nil {
		for _, a := range accounts {
			if strings.TrimSpace(a.ConfigDir) == "" {
				continue
			}
			if skipDir != "" && filepath.Clean(a.ConfigDir) == filepath.Clean(skipDir) {
				continue
			}
			if claudeOAuthAccountUUID(a.ConfigDir) == uuid {
				return a
			}
		}
	}
	return model.ClaudeAccount{Label: "account " + uuid}
}
