package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A container, the agent user and the sandbox's Claude tasks have one home,
// whose ~/.claude is one Claude sign-in. An added account signs in beside it,
// in a folder of its own: <home>/.claude-accounts/<account id>, which
// `delta-agent container login claude --account` (with --sandbox for the
// sandbox) and `delta-agent agent-user login --account` make. A run of the
// account gets it as CLAUDE_CONFIG_DIR. A task with a home of its own has no
// such folder: Delta Agent holds its sign-in.
//
// The folder's projects is a link to ~/.claude/projects, so every conversation
// stays in one place: a session started before the account had a folder can be
// resumed, and the server reads transcripts where it always did.
//
// An account without such a folder uses the home's sign-in, as before, unless
// Delta Agent deleted the token it held for it: falling back then would move
// its runs to another account.
const claudeHomeAccountsName = taskhome.ClaudeAccountsName

// ClaudeHomeLoginScript signs Claude Code in for the account $1 in the home it
// runs in, in the account's own folder. Claude Code starts so that it can show
// its first-run screens once, here rather than in a task.
const ClaudeHomeLoginScript = `d="$HOME/` + claudeHomeAccountsName + `/$1"
mkdir -p "$d" "$HOME/.claude/projects" && chmod 700 "$HOME/` + claudeHomeAccountsName + `" "$d" || exit 1
[ -e "$d/projects" ] || ln -s ../../.claude/projects "$d/projects" || exit 1
cd || exit 1
CLAUDE_CONFIG_DIR="$d" exec claude`

// claudeHomeAccountDir is the folder of an added account in home, "" for the
// default account or an id that is no folder name.
func claudeHomeAccountDir(home, account string) string {
	if home == "" || account == "" || account == DefaultClaudeAccountID || !safePathPartRE.MatchString(account) {
		return ""
	}
	return filepath.Join(home, claudeHomeAccountsName, account)
}

// claudeHomeAccount is account's folder in the home its runs have on h, as the
// server reads it: "" when agents run with the operator's home, for the
// default account, and when the account has no folder there.
func (o *Orchestrator) claudeHomeAccount(ctx context.Context, h *host, account string) (string, error) {
	if h == nil {
		return "", nil
	}
	dir := claudeHomeAccountDir(h.readHome(), account)
	if dir == "" {
		return "", nil
	}
	st, err := h.stat(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("Claude account folder %s: %w", dir, err)
	}
	if !st.isDir() {
		return "", nil
	}
	return dir, nil
}

// claudeHomeDirOn is the Claude folder a run of account uses in the home that
// runs have on h (host.readHome), as the server reads it.
func (o *Orchestrator) claudeHomeDirOn(ctx context.Context, h *host, account string) string {
	if dir, err := o.claudeHomeAccount(ctx, h, account); err == nil && dir != "" {
		return dir
	}
	return filepath.Join(h.readHome(), ".claude")
}

// claudeHomeAccountEnv is the CLAUDE_CONFIG_DIR of a run in a container, in the
// sandbox or as the agent user, as the agent sees it: the account's folder there, or "" for
// the home's own ~/.claude. It fails for an account whose stored token was
// deleted and that has neither a folder nor another held sign-in.
func (o *Orchestrator) claudeHomeAccountEnv(ctx context.Context, h *host, task model.Task, run model.Run, held bool) (string, error) {
	account := claudeAccountID(task)
	if h == nil || h.readHome() == "" || account == DefaultClaudeAccountID || !runsOnClaudeAccount(run.AgentKind, task.AgentModel) {
		return "", nil
	}
	dir, err := o.claudeHomeAccount(ctx, h, account)
	if err != nil {
		return "", err
	}
	if dir != "" && h.home != "" {
		// The sandbox's homes are at the same path inside.
		return dir, nil
	}
	if dir != "" {
		return o.agentSidePathOn(ctx, h, dir), nil
	}
	if held {
		return "", nil
	}
	removed, err := o.claudeTokenRemoved(ctx, account)
	if err != nil {
		return "", fmt.Errorf("read the sign-in of Claude account %s: %w", account, err)
	}
	if removed {
		return "", fmt.Errorf("Delta Agent no longer stores a token for Claude account %s, and the account is not signed in where this task runs: "+
			"run `%s` there, or store an API key under Settings › Subscriptions › Advanced",
			account, o.claudeLoginCommandOn(h, account, task.AgentConfigDir))
	}
	return "", nil
}

// inClaudeHomeAccounts reports whether dir is an account's folder in a
// container's or the agent user's home.
func inClaudeHomeAccounts(dir string) bool {
	return dir != "" && filepath.Base(filepath.Dir(filepath.Clean(dir))) == claudeHomeAccountsName
}

// claudeEnvDirOn is the CLAUDE_CONFIG_DIR dir of a run on h as the server
// reads it: the agent user's home is read through its view.
func (o *Orchestrator) claudeEnvDirOn(h *host, dir string) string {
	if h == nil {
		h = o.localHost()
	}
	home := h.readHome()
	if home == "" || !inClaudeHomeAccounts(dir) {
		return dir
	}
	return filepath.Join(home, claudeHomeAccountsName, filepath.Base(dir))
}

// claudeLoginCommand signs Claude Code in for an account where new runs start,
// run in a terminal there. configDir is the account's folder on the host.
func claudeLoginCommand(cfg config.Config, account, configDir string) string {
	return claudeLoginCommandIn(cfg, claudeActiveRuntime(cfg), account, configDir)
}

// claudeLoginCommandOn is claudeLoginCommand for the home that runs have on h:
// one of the sandbox signs in with a command of its own.
func (o *Orchestrator) claudeLoginCommandOn(h *host, account, configDir string) string {
	if h == nil || h.home == "" {
		return claudeLoginCommand(*o.conf(), account, configDir)
	}
	signedOut := taskhome.NoSignInError{Agent: transcript.AgentClaude, Account: account}
	if h.remote() {
		signedOut.DataDir = h.dataDir()
	}
	return signedOut.Command()
}

// claudeActiveRuntime is the runtime new runs start in.
func claudeActiveRuntime(cfg config.Config) string {
	switch {
	case cfg.AgentUser.Enabled():
		return model.LoginRuntimeAgentUser
	case cfg.Container.Enabled:
		return model.LoginRuntimeContainer
	}
	return model.LoginRuntimeHost
}

// claudeLoginCommandIn is claudeLoginCommand for one runtime. It is "" for an
// account without a folder on the host, which needs one first.
func claudeLoginCommandIn(cfg config.Config, runtime, account, configDir string) string {
	added := account != "" && account != DefaultClaudeAccountID
	suffix := ""
	if added {
		suffix = " --account " + shellWord(account)
	}
	switch runtime {
	case model.LoginRuntimeContainer:
		return "delta-agent container login claude" + suffix
	case model.LoginRuntimeAgentUser:
		return "delta-agent agent-user login" + suffix
	}
	login := agentcheck.LoginCommand(agentcheck.Claude)
	if !added {
		return login
	}
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	return claudeConfigDirEnvName + "=" + shellWord(configDir) + " " + login
}

// adoptClaudeFolder gives a task made while its Claude account had no config
// directory the folder the account has now, and brings its conversations along
// so that it can go on where it was. Those are in ~/.claude, which such an
// account ran on.
func (o *Orchestrator) adoptClaudeFolder(ctx context.Context, task *model.Task, runs []model.Run) error {
	account := strings.TrimSpace(task.AgentAccount)
	if account == "" || account == DefaultClaudeAccountID || strings.TrimSpace(task.AgentConfigDir) != "" ||
		!runsOnClaudeAccount(task.AgentKind, task.AgentModel) {
		return nil
	}
	acct, err := o.claudeAccount(ctx, account)
	if errors.Is(err, ErrInvalid) {
		// The account was removed: the start says so where it signs in.
		return nil
	}
	if err != nil || acct.ConfigDir == "" {
		return err
	}
	if err := o.st.SetTaskClaudeFolder(ctx, task.ID, account, acct.ConfigDir); err != nil {
		return err
	}
	task.AgentConfigDir = acct.ConfigDir
	if task.RunnerID != "" || o.agentReadHome() != "" {
		return nil
	}
	for _, run := range runs {
		if run.AgentKind != transcript.AgentClaude || run.AgentSessionID == "" || run.Sandbox != nil {
			// The sandbox keeps its conversations in its own home.
			continue
		}
		if run.AgentAccount != "" && run.AgentAccount != account {
			// Another account's session goes along only when the person keeps
			// it in a switch (task_switch_session.go).
			continue
		}
		if err := carryClaudeSession(defaultClaudeConfigDir(), acct.ConfigDir, workspaceCwd(*task, run), run.AgentSessionID); err != nil {
			o.log.Warn("bring a conversation along to the account's folder", "task", task.ID, "run", run.ID, "err", err)
		}
	}
	return nil
}

// carryClaudeSession copies a session's log, and the folder of its subagents
// and tool results, from one Claude folder to another. What is there already
// stays; a session that from does not have is nothing to carry.
func carryClaudeSession(from, to, repo, session string) error {
	src, err := transcript.DetectClaudeLogIn(from, repo, session)
	if errors.Is(err, transcript.ErrNoTranscript) {
		return nil
	}
	if err != nil {
		return err
	}
	dir := filepath.Join(to, "projects", filepath.Base(filepath.Dir(src)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if extra := strings.TrimSuffix(src, ".jsonl"); isDir(extra) {
		if err := os.CopyFS(filepath.Join(dir, session), os.DirFS(extra)); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return copyNewFile(src, filepath.Join(dir, session+".jsonl"))
}

// copyNewFile copies src to dst, owner-only, and leaves a dst that exists. A
// copy that fails leaves no half file to resume from.
func copyNewFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".platform-copy-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
