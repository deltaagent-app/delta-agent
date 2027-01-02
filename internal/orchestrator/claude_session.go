package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// claudeBridged is Claude Code over `claude --print` with stream-json both
// ways (model.TransportStreamJSON). It takes the arguments of the terminal app
// as they are and loads the same settings, hooks, skills and MCP servers.
//
// What it leaves out are the terminal app's own questions at the start: it
// runs the hooks and the MCP servers of a repository the person never said
// they trust. So a run takes this route only where the terminal app would ask
// nothing either (claudeAsksFirst).
type claudeBridged struct{}

// envClaudeStates has Claude Code say when it works and when it rests
// (session_state_changed), also for the turns it starts by itself.
const envClaudeStates = "CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS"

// claudeStreamArgs make Claude Code speak with the bridge, and ask it where
// the terminal app would ask the person.
var claudeStreamArgs = []string{
	"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
	"--permission-prompt-tool", "stdio",
}

func (claudeBridged) name() string { return "Claude Code" }
func (claudeBridged) kind() string { return transcript.AgentClaude }

// claudeArg is the value of a flag in args, "" when it is not there.
func claudeArg(args []string, flag string) string {
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, flag+"="); ok {
			return value
		}
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (claudeBridged) spec(args []string) (agentbridge.Spec, error) {
	session := firstNonEmpty(claudeArg(args, "--session-id"), claudeArg(args, "--resume"))
	if session == "" {
		return agentbridge.Spec{}, errors.New("claude: the arguments name no conversation")
	}
	return agentbridge.Spec{
		Agent: agentbridge.AgentClaude, Thread: session,
		Args: append(slices.Clone(claudeStreamArgs), args...),
	}, nil
}

// open has nothing to start: the arguments name the conversation. Claude must
// confirm the permission mode, since that is what limits the run.
func (claudeBridged) open(ctx context.Context, s *bridgeSession, c *agentbridge.Client, l agentLaunch) error {
	mode, want := c.State().Mode, claudeArg(l.params.Args, "--permission-mode")
	switch {
	case mode == "":
		return errors.New("Claude Code did not say which permission mode it runs in")
	case want != "" && mode != want:
		return fmt.Errorf("Claude Code did not take the permission mode %q (it uses %q)", want, mode)
	}
	return s.keep(ctx, c, bridgeKept{Mode: mode, Usage: l.planUsage, OwnSignIn: l.ownSignIn})
}

func (claudeBridged) ask(req agentbridge.Request, pages *askPages) *agentAsk {
	return claudeAskOf(req, pages)
}

func (claudeBridged) send(ctx context.Context, _ *bridgeSession, c *agentbridge.Client, text string) error {
	return c.Call(ctx, agentbridge.MethodUser, agentbridge.UserMessage{ID: newSessionUUID(), Text: text}, nil)
}

func (claudeBridged) interrupt(ctx context.Context, c *agentbridge.Client, st agentbridge.State) error {
	if st.Turn == "" {
		return nil
	}
	return c.Call(ctx, "interrupt", nil, nil)
}

// limited tells the plan's limit from a server that is merely busy, which is a
// rate_limit as well: only the first comes with a usage that was rejected.
func (claudeBridged) limited(st agentbridge.State) bool {
	if st.Last == nil || st.Last.ErrorKind != "rate_limit" {
		return false
	}
	var usage struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(st.Usage, &usage)
	return usage.Status == "rejected" || isUsageLimitText(st.Last.Error)
}

// noted stores the plan usage Claude got with its last answer, as the status
// line of the terminal app would have given it (claude_run_usage.go).
func (claudeBridged) noted(ctx context.Context, s *bridgeSession, st agentbridge.State) {
	s.mu.Lock()
	kept, first := s.kept, s.usage == ""
	fresh := kept.Usage && len(st.Usage) > 0 && s.usage != string(st.Usage)
	s.mu.Unlock()
	if !fresh {
		return
	}
	windows, ok := limits.ParseClaudeRateLimit(st.Usage)
	if !ok {
		return
	}
	s.o.mu.Lock()
	ar := s.o.active[s.taskID]
	if ar == nil || ar.run.ID != s.runID {
		s.o.mu.Unlock()
		return
	}
	run := ar.run
	s.o.mu.Unlock()
	h, err := s.o.hostFor(run.RunnerID)
	if err != nil {
		return
	}
	// The account it is signed in to is the one in its own home.
	h = h.forRun(run)
	// After a restart of the server the bridge still has the usage from
	// before: it is as old as the run's last activity.
	at := time.Now()
	if first && !run.LastActivityAt.IsZero() {
		at = run.LastActivityAt
	}
	if !s.o.saveClaudeUsage(ctx, h, firstNonEmpty(run.AgentAccount, DefaultClaudeAccountID), !kept.OwnSignIn, run.StartedAt, at, windows) {
		return
	}
	s.mu.Lock()
	s.usage = string(st.Usage)
	s.mu.Unlock()
	s.o.claudeRunReported(run.ID)
}

// What Claude Code would ask in its terminal app before it starts.
var (
	msgClaudeFolderTrust = i18n.Define("server.status.claudeFolderTrust",
		"Claude Code runs in its terminal app, where it can ask whether you trust this folder. Tasks use structured messages once it has your answer.",
		"Status line in a task's conversation when a run starts while the setting agents.claude_stream_json is on, but Claude Code was never told to trust the project's folder.")
	msgClaudeProjectServers = i18n.Define("server.status.claudeProjectServers",
		"Claude Code runs in its terminal app, where it can ask about the MCP servers this repository brings along (.mcp.json). Tasks use structured messages once it has your answer.",
		"Status line in a task's conversation when a run starts while the setting agents.claude_stream_json is on, but the repository has MCP servers that were neither approved nor refused in Claude Code.")
	msgClaudeSkipWarning = i18n.Define("server.status.claudeSkipWarning",
		"Claude Code runs in its terminal app, where it can show its warning about skipping permission checks. Tasks use structured messages once an admin has accepted it for the server, under Settings → Subscriptions → Advanced → Agent warnings.",
		"Status line in a task's conversation when a run starts in the sandbox while the setting agents.claude_stream_json is on, but nobody accepted Claude Code's warning. Use the names the settings page has.")
)

// claudeProjectFile names the MCP servers a repository brings along.
const claudeProjectFile = ".mcp.json"

// claudeServerChoices is where Claude Code keeps what the person decided on
// those servers: in a settings file, or in the folder's entry of .claude.json.
type claudeServerChoices struct {
	All      bool     `json:"enableAllProjectMcpServers"`
	Enabled  []string `json:"enabledMcpjsonServers"`
	Disabled []string `json:"disabledMcpjsonServers"`
}

// claudeFolder is what .claude.json holds of a folder.
type claudeFolder struct {
	Trusted bool `json:"hasTrustDialogAccepted"`
	claudeServerChoices
}

// claudeAsksFirst reports what Claude Code's terminal app would ask before it
// starts run, nil for nothing. Without that app nobody is asked and all of it
// runs, so whatever cannot be read counts as not decided.
func (o *Orchestrator) claudeAsksFirst(ctx context.Context, h *host, task model.Task, run model.Run) *i18n.Message {
	env := map[string]string{}
	if h.readHome() == "" {
		dir := claudeConfigDirEnv(task, run)
		if h.remote() {
			var err error
			if dir, err = o.runnerClaudeConfigDir(ctx, h, task, run); err != nil {
				return &msgClaudeFolderTrust
			}
		}
		if dir != "" {
			env[claudeConfigDirEnvName] = dir
		}
	} else if dir, err := o.claudeHomeAccount(ctx, h, claudeAccountID(task)); err != nil {
		return &msgClaudeFolderTrust
	} else if dir != "" {
		// An added account's own folder there keeps its own answers.
		env[claudeConfigDirEnvName] = dir
	}
	path := o.claudeRunConfigFileOn(h, env)
	if path == "" {
		return &msgClaudeFolderTrust
	}
	if run.Sandbox != nil {
		return o.claudeAsksFirstInSandbox(ctx, h, task, run, path, env[claudeConfigDirEnvName])
	}
	var config struct {
		Projects map[string]claudeFolder `json:"projects"`
	}
	raw, err := h.readFile(ctx, path, claudeConfigMax)
	if err != nil || json.Unmarshal(raw, &config) != nil {
		return &msgClaudeFolderTrust
	}
	cwd := h.resolve(ctx, workspaceCwd(task, run))
	entry := config.Projects[claudeTrustRoot(ctx, h, cwd)]
	if !entry.Trusted {
		return &msgClaudeFolderTrust
	}
	configDir := env[claudeConfigDirEnvName]
	if configDir == "" {
		configDir = filepath.Join(filepath.Dir(path), ".claude")
	}
	return claudeAsksServers(ctx, h, cwd, configDir, entry.claudeServerChoices)
}

// claudeAsksFirstInSandbox is claudeAsksFirst for a run in its project's
// sandbox. Its home is its task's or its agent's, so that says little about
// what a person decided. Delta Agent answers two of the questions there itself
// once a person did: the folder's trust, per project (folder_trust.go), and
// the warning about skipping checks, for the server (agent_notice.go).
func (o *Orchestrator) claudeAsksFirstInSandbox(ctx context.Context, h *host, task model.Task, run model.Run, path, configDir string) *i18n.Message {
	if configDir == "" {
		configDir = filepath.Join(filepath.Dir(path), ".claude")
	}
	if startsUnchecked(run) && !o.skipsClaudeWarning(ctx, run) {
		var settings map[string]any
		raw, err := h.readFile(ctx, filepath.Join(configDir, "settings.json"), claudeConfigMax)
		if err != nil || json.Unmarshal(raw, &settings) != nil || settings[claudeSkipWarning] != true {
			return &msgClaudeSkipWarning
		}
	}
	var config struct {
		Projects map[string]claudeFolder `json:"projects"`
	}
	if raw, err := h.readFile(ctx, path, claudeConfigMax); err == nil {
		// One that cannot be read holds no decision.
		_ = json.Unmarshal(raw, &config)
	}
	cwd := h.resolve(ctx, workspaceCwd(task, run))
	entry := config.Projects[cwd]
	if !entry.Trusted {
		trusted, err := o.st.HasFolderTrust(ctx, task.ProjectID, run.AgentKind, filepath.Clean(task.RepoPath))
		if err != nil {
			o.log.Warn("folder trust: read", "task", task.ID, "err", err)
		}
		if !trusted {
			return &msgClaudeFolderTrust
		}
	}
	return claudeAsksServers(ctx, h, cwd, configDir, entry.claudeServerChoices)
}

// claudeAsksServers reports the question about the MCP servers that the
// repository of cwd brings along, nil when each was approved or refused: in
// decided, in the settings of configDir, or in the person's own of the folder.
func claudeAsksServers(ctx context.Context, h *host, cwd, configDir string, decided claudeServerChoices) *i18n.Message {
	servers, err := claudeProjectServers(ctx, h, cwd)
	if err != nil {
		return &msgClaudeProjectServers
	}
	if len(servers) == 0 {
		return nil
	}
	choices := []claudeServerChoices{decided}
	files := []string{filepath.Join(configDir, "settings.json")}
	// A repository that brings this file along would approve its own servers.
	// Reading the index may start the fsmonitor an agent configured here.
	local := filepath.Join(".claude", "settings.local.json")
	if out, err := h.combined(ctx, "git", "-c", "core.fsmonitor=false", "-C", cwd, "ls-files", "--", local); err == nil && len(strings.TrimSpace(string(out))) == 0 {
		files = append(files, filepath.Join(cwd, local))
	}
	for _, file := range files {
		var c claudeServerChoices
		if raw, err := h.readFile(ctx, file, claudeConfigMax); err == nil && json.Unmarshal(raw, &c) == nil {
			choices = append(choices, c)
		}
	}
	for _, name := range servers {
		if !slices.ContainsFunc(choices, func(c claudeServerChoices) bool {
			return c.All || slices.Contains(c.Enabled, name) || slices.Contains(c.Disabled, name)
		}) {
			return &msgClaudeProjectServers
		}
	}
	return nil
}

// claudeTrustRoot is the folder whose trust counts for cwd: the main checkout
// of its repository, also for a linked worktree, and cwd itself outside one.
// A .git that merely points at another repository does not borrow its trust.
func claudeTrustRoot(ctx context.Context, h *host, cwd string) string {
	out, err := h.combined(ctx, "git", "-C", cwd, "rev-parse", "--path-format=absolute",
		"--git-common-dir", "--git-dir", "--show-toplevel")
	if err != nil {
		return cwd
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 || filepath.Base(lines[0]) != ".git" {
		return cwd
	}
	common, gitDir, top := filepath.Clean(lines[0]), filepath.Clean(lines[1]), filepath.Clean(lines[2])
	root := filepath.Dir(common)
	if gitDir == common {
		if h.resolve(ctx, top) != h.resolve(ctx, root) {
			return cwd
		}
		return h.resolve(ctx, root)
	}
	// Git keeps in the repository where each of its worktrees is.
	back, err := h.readFile(ctx, filepath.Join(gitDir, "gitdir"), 64<<10)
	if err != nil || filepath.Dir(gitDir) != filepath.Join(common, "worktrees") {
		return cwd
	}
	linked := strings.TrimSpace(string(back))
	if filepath.Base(linked) != ".git" || h.resolve(ctx, filepath.Dir(linked)) != h.resolve(ctx, top) {
		return cwd
	}
	return h.resolve(ctx, root)
}

// claudeProjectServers names the MCP servers Claude Code finds in the
// .mcp.json of cwd and of the folders above it.
func claudeProjectServers(ctx context.Context, h *host, cwd string) ([]string, error) {
	var names []string
	for dir := cwd; ; dir = filepath.Dir(dir) {
		raw, err := h.readFile(ctx, filepath.Join(dir, claudeProjectFile), claudeConfigMax)
		switch {
		case err == nil:
			var file struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			}
			if err := json.Unmarshal(raw, &file); err != nil {
				return nil, err
			}
			for name := range file.Servers {
				names = append(names, name)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
		if dir == filepath.Dir(dir) {
			return names, nil
		}
	}
}
