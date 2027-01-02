package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Model and effort selection.
//
// A task may name the model and reasoning effort its agent runs with. Both are
// optional: empty means "whatever the CLI would pick on its own" (its config
// file or built-in default). Each built-in kind applies them differently:
//
//	claude    --model <m> --effort <e>
//	codex     -m <m> -c model_reasoning_effort="<e>"
//	agy       --model <m> --effort <e>
//	opencode  the TUI has no model flag, so a session is created through the
//	          opencode server API with {model, variant} and the TUI is opened
//	          on it with --session <id>. Only OpenCode Go models
//	          (opencode-go/<model>) and those of a provider Delta Agent can
//	          hold a key for (mistral/<model>, google/<model>,
//	          opencode_providers.go), OpenCode signs in to itself
//	          (openai/<model>) or Claude Agent runs in Claude Code
//	          (claude-agent/<model>) may be chosen.
//
// Custom agents have no descriptor, so they cannot take a model or effort.
//
// The model may also be a family whose newest version is wanted
// (modelcatalog.Choice, "claude-opus,newest"). It is stored as chosen and
// becomes an exact id when a run starts (model_choice.go); nothing here
// passes one to a CLI.

const (
	// opencodeAPITimeout bounds one `opencode api` call. The first call may
	// start opencode's background service.
	opencodeAPITimeout = 30 * time.Second
	// opencodeContainerAPITimeout is the same bound when OpenCode runs in a
	// container, which has to start first.
	opencodeContainerAPITimeout = 60 * time.Second
	// opencodeLoadWait is how long OpenCode gets to load a folder, asked
	// again every opencodeLoadPoll (waitOpenCodeLocation).
	opencodeLoadWait = 5 * time.Second
	opencodeLoadPoll = 100 * time.Millisecond
	// agyModelsTimeout bounds one `agy models` call; a container has to start
	// first for the longer one.
	agyModelsTimeout          = 30 * time.Second
	agyModelsContainerTimeout = 60 * time.Second
	// agentModelsTTL caches discovered model lists; discovery reads files or
	// shells out, and the New Task dialog asks every time the agent changes.
	agentModelsTTL = 5 * time.Minute
	// opencodeModelProvider is OpenCode Go, OpenCode's own provider. A task
	// may pick a model from it or from a provider Delta Agent can hold a key
	// for (opencodeModelProviders).
	opencodeModelProvider = "opencode-go"
)

// agentModelRE bounds what may be passed as a model id. herdr shell-quotes
// agent arguments, so this is about rejecting nonsense early, not escaping.
// Brackets cover Claude's context suffix (opus[1m]); slashes cover opencode's
// provider/model ids.
var agentModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+=\[\]-]{0,159}$`)

// agentEffortRE is the shape of an effort level or opencode variant id.
var agentEffortRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// claudeEfforts are the levels `claude --effort` accepts.
var claudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// agyEfforts are the levels `agy --effort` accepts.
var agyEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

// effortOrder sorts discovered effort levels from least to most reasoning.
// Unknown levels (opencode variants are free-form) sort after these by name.
var effortOrder = map[string]int{
	"none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5,
	"max": 6, "ultra": 7,
}

// supportsModelSelection reports whether kind can take a model and effort.
func supportsModelSelection(kind string) bool {
	switch kind {
	case transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy:
		return true
	}
	return false
}

// normalizeAgentModel trims and validates a model/effort pair for kind. The
// kind must already be resolved: an empty kind with a model is rejected by the
// caller, since a model id is meaningless without its agent.
func normalizeAgentModel(kind, mdl, effort string) (string, string, error) {
	return normalizeBuiltinModel(kind, mdl, effort)
}

func normalizeBuiltinModel(kind, mdl, effort string) (string, string, error) {
	mdl = strings.TrimSpace(mdl)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if mdl == "" && effort == "" {
		return "", "", nil
	}
	if !supportsModelSelection(kind) {
		return "", "", fmt.Errorf("%w: agent kind %q does not support model or effort selection", ErrInvalid, kind)
	}
	if mdl != "" && !agentModelRE.MatchString(mdl) {
		choice, ok := modelcatalog.ParseChoice(mdl)
		if !ok {
			return "", "", fmt.Errorf("%w: agent_model %q is not a valid model id", ErrInvalid, mdl)
		}
		if err := checkFamilyChoice(kind, choice); err != nil {
			return "", "", err
		}
	}
	if mdl != "" && kind == transcript.AgentOpenCode {
		provider, _, ok := splitOpenCodeModel(mdl)
		if !ok {
			return "", "", fmt.Errorf("%w: opencode models are written provider/model, got %q", ErrInvalid, mdl)
		}
		if !slices.Contains(opencodeModelProviders(), provider) {
			return "", "", fmt.Errorf("%w: opencode models are limited to OpenCode Go (%s/<model>), %s; got %q",
				ErrInvalid, opencodeModelProvider, opencodeProviderModelForms(), mdl)
		}
	}
	if effort != "" {
		if !agentEffortRE.MatchString(effort) {
			return "", "", fmt.Errorf("%w: agent_effort %q is not a valid effort level", ErrInvalid, effort)
		}
		if kind == transcript.AgentClaude && !contains(claudeEfforts, effort) {
			return "", "", fmt.Errorf("%w: claude effort must be one of %s, got %q",
				ErrInvalid, strings.Join(claudeEfforts, ", "), effort)
		}
		if kind == transcript.AgentAgy && !contains(agyEfforts, effort) {
			return "", "", fmt.Errorf("%w: agy effort must be one of %s, got %q",
				ErrInvalid, strings.Join(agyEfforts, ", "), effort)
		}
		if opencodeOnClaudeAgent(kind, mdl) && !contains(claudeEfforts, effort) {
			// Claude Agent's variants are Claude Code's effort levels;
			// OpenCode refuses any other.
			return "", "", fmt.Errorf("%w: %s effort must be one of %s, got %q",
				ErrInvalid, opencodeClaudeAgent.Label, strings.Join(claudeEfforts, ", "), effort)
		}
	}
	return mdl, effort, nil
}

// validateDefaultAgentModel checks the model/effort stored on a template,
// profile or schedule. Those are defaults for a specific agent, so they need
// one.
func validateDefaultAgentModel(kind, mdl, effort string) (string, string, error) {
	if strings.TrimSpace(kind) == "" && (strings.TrimSpace(mdl) != "" || strings.TrimSpace(effort) != "") {
		return "", "", fmt.Errorf("%w: agent_model and agent_effort require agent_kind", ErrInvalid)
	}
	return normalizeAgentModel(kind, mdl, effort)
}

// dropStaleAgentModel clears a stored model/effort when an update switches
// the agent kind without naming new ones: a model id belongs to one agent.
func dropStaleAgentModel(oldKind, newKind string, inModel, inEffort *string, mdl, effort *string) {
	if strings.TrimSpace(oldKind) == strings.TrimSpace(newKind) {
		return
	}
	if inModel == nil {
		*mdl = ""
	}
	if inEffort == nil {
		*effort = ""
	}
}

// agentModelLayer is a stored default (template, profile) for one agent kind.
type agentModelLayer struct {
	kind, model, effort string
}

// resolveAgentModel picks the model and effort for kind. An explicit request
// value wins, and an explicit "" means "the CLI's own default". An absent one
// (nil) inherits from the first layer whose kind is the resolved kind and
// which names a value. Model and effort resolve independently, so a request
// that only sets the effort keeps the template's model.
func resolveAgentModel(kind string, reqModel, reqEffort *string, layers ...agentModelLayer) (mdl, effort string) {
	modelSet, effortSet := reqModel != nil, reqEffort != nil
	if modelSet {
		mdl = strings.TrimSpace(*reqModel)
	}
	if effortSet {
		effort = strings.TrimSpace(*reqEffort)
	}
	for _, l := range layers {
		if strings.TrimSpace(l.kind) != kind {
			continue
		}
		if !modelSet && mdl == "" {
			mdl = strings.TrimSpace(l.model)
		}
		if !effortSet && effort == "" {
			effort = strings.TrimSpace(l.effort)
		}
	}
	return mdl, effort
}

// modelArgs are the agent.start arguments selecting the model and effort for
// a CLI that takes them as flags. opencode is handled by session creation.
// A provider's model (opencode-go/<model>) goes by the provider's own id;
// Codex also gets the provider defined (agent_providers.go), while Claude
// Code takes its provider from the environment.
func modelArgs(kind, mdl, effort string) []string {
	return builtinModelArgs(kind, mdl, effort)
}

func builtinModelArgs(kind, mdl, effort string) []string {
	var args []string
	p, id, onProvider := agentProviderModel(kind, mdl)
	if onProvider {
		mdl = id
	}
	switch kind {
	case transcript.AgentClaude:
		if mdl != "" {
			args = append(args, "--model", mdl)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
	case transcript.AgentCodex:
		if onProvider {
			args = append(args, codexProviderArgs(p)...)
		}
		if mdl != "" {
			args = append(args, "-m", mdl)
		}
		if effort != "" {
			// codex parses -c values as TOML; quoting makes it a string
			// whatever the level is called.
			args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
		}
	case transcript.AgentAgy:
		if mdl != "" {
			args = append(args, "--model", mdl)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
	}
	return args
}

// launchArgs returns the agent.start arguments for a run, delegated to its
// AgentAdapter.
func (o *Orchestrator) launchArgs(ctx context.Context, task model.Task, run *model.Run) ([]string, error) {
	if err := refuseUnresolvedModel(task.AgentModel); err != nil {
		return nil, err
	}
	if a, ok := o.adapterFor(run.AgentKind); ok {
		return a.LaunchArgs(ctx, o, task, run)
	}
	return o.agentStartArgs(*run), nil
}

func (o *Orchestrator) builtinLaunchArgs(ctx context.Context, task model.Task, run *model.Run) ([]string, error) {
	if err := refuseUnresolvedModel(task.AgentModel); err != nil {
		return nil, err
	}
	args := o.agentStartArgs(*run)
	if run.AgentKind == transcript.AgentClaude && !run.Resumed {
		// Choose the session id ourselves instead of waiting for herdr to
		// report it. herdr learns Claude's id from a SessionStart hook in the
		// default ~/.claude settings only, so a run under another
		// CLAUDE_CONFIG_DIR never got one and fell back to scraping the
		// terminal. With a known id the tailer finds the native JSONL log
		// directly, and retry can resume the session.
		run.AgentSessionID = newSessionUUID()
		args = append(args, "--session-id", run.AgentSessionID)
	}
	if run.AgentKind == transcript.AgentOpenCode {
		// OpenCode normally talks to one background service, which neither
		// sees this workspace's environment (OPENCODE_CONFIG_CONTENT with the
		// compaction window and the mode's rules, DELTA_AGENT_*) nor runs the
		// tools' shell commands inside the task's scope: they are children of
		// that service's PTY daemon, not of this pane. --standalone runs a
		// private server (and its PTY daemon) under the TUI.
		args = append([]string{opencodeStandaloneFlag}, args...)
		if run.Resumed {
			// The session already carries the model it was created with.
			return args, nil
		}
		// The session is made on the machine the agent runs on, in the home
		// it runs with.
		h, legacy, err := o.launchHost(task)
		if err != nil {
			return nil, err
		}
		if legacy {
			// A runner of an older build cannot make it. Without a model
			// choice (refused there) it is only for the transcript, which
			// the runner finds by the brief.
			return args, nil
		}
		h = h.forRun(*run)
		// Create the session first so its id is known: herdr does not report
		// OpenCode session ids, and the tailer needs one to read the log.
		id, err := o.createOpenCodeSession(ctx, h, workspaceCwd(task, *run), task.AgentModel, task.AgentEffort)
		if err != nil {
			if old := o.openCodeTooOld(ctx, h, task, workspaceCwd(task, *run)); old != nil {
				return nil, old
			}
			if task.AgentModel != "" || task.AgentEffort != "" {
				return nil, err
			}
			// Without a model choice the session is only for the transcript;
			// start anyway and let the tailer find the session by its brief.
			o.log.Warn("create opencode session", "task", task.ID, "err", err)
			return args, nil
		}
		run.AgentSessionID = id
		return append(args, "--session", id), nil
	}
	if run.AgentKind == transcript.AgentCodex && o.codexNoDaemonFor(ctx, run.RunnerID) {
		// Keep the session in the pane so herdr's SessionStart hook sees the
		// pane's HERDR_* environment and reports the session id. `codex
		// resume` takes the flag after the session id as well.
		args = append(args, codexNoDaemonFlag)
	}
	if run.AgentKind == transcript.AgentAgy {
		// Start every Antigravity CLI run in auto mode, fresh or resumed.
		// Permission flags are appended later (runPermissionLaunch drops a
		// duplicate --mode auto).
		args = append(args, agyModeFlag, agyAutoMode)
	}
	if coreInSystemPrompt(task, *run) {
		switch run.AgentKind {
		case transcript.AgentClaude:
			// prepareCore wrote the file before the agent is typed.
			args = append(args, coreArgs(workspaceCwd(task, *run))...)
		case transcript.AgentCodex:
			args = append(args, codexCoreArgs(task.PlatformCore)...)
		}
		// OpenCode takes the core through instructions in
		// OPENCODE_CONFIG_CONTENT (run.go).
	}
	args = append(args, autocompactArgs(run.AgentKind, o.compactionWindow(task, *run))...)
	if task.AgentModel == "" && task.AgentEffort == "" {
		return args, nil
	}
	args = append(args, modelArgs(run.AgentKind, task.AgentModel, task.AgentEffort)...)
	if p, id, ok := agentProviderModel(run.AgentKind, task.AgentModel); ok && run.AgentKind == transcript.AgentCodex {
		// Codex has no metadata for the model and would assume a window.
		if w := o.providerModelWindow(ctx, p, id); w > 0 {
			args = append(args, "-c", fmt.Sprintf("model_context_window=%d", w))
		}
	}
	return args, nil
}

// splitOpenCodeModel splits "provider/model". Model ids may contain further
// slashes (openrouter/anthropic/claude-…), so only the first one separates.
func splitOpenCodeModel(s string) (provider, id string, ok bool) {
	provider, id, ok = strings.Cut(strings.TrimSpace(s), "/")
	if !ok || provider == "" || id == "" {
		return "", "", false
	}
	return provider, id, true
}

// opencodeAPIFunc runs `opencode api <args>` in dir and returns stdout.
type opencodeAPIFunc func(ctx context.Context, dir string, args ...string) ([]byte, error)

// agyModelsFunc runs `agy models` in the agents' environment and returns
// stdout.
type agyModelsFunc func(ctx context.Context) ([]byte, error)

// runOpenCodeAPI is the production opencodeAPIFunc.
func (o *Orchestrator) runOpenCodeAPI(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return o.runOpenCodeAPIOn(ctx, o.localHost(), dir, args...)
}

// runOpenCodeAPIOn is runOpenCodeAPI on the machine h the agent runs on: a
// runner's own OpenCode, as its user, agent user or container.
func (o *Orchestrator) runOpenCodeAPIOn(ctx context.Context, h *host, dir string, args ...string) ([]byte, error) {
	if o.opencodeAPI != nil {
		return o.opencodeAPI(ctx, dir, args...)
	}
	return o.runOpenCodeCommandOn(ctx, h, dir, nil, append([]string{"api"}, args...)...)
}

// runOpenCodeCommandOn runs `opencode <args>` as runOpenCodeAPIOn runs
// `opencode api`, and returns its stdout. env (NAME=value) is set for OpenCode
// through env(1), whose arguments are on the command line: env never carries
// a credential.
func (o *Orchestrator) runOpenCodeCommandOn(ctx context.Context, h *host, dir string, env []string, args ...string) ([]byte, error) {
	return o.runWithOpenCodeOn(ctx, h, dir, env, strings.Join(args, " "), func(bin string) []string {
		return append([]string{bin}, args...)
	})
}

// runWithOpenCodeOn runs the command that command makes of the OpenCode
// binary's name, where runOpenCodeCommandOn runs OpenCode, and returns its
// stdout. what names the command in an error.
func (o *Orchestrator) runWithOpenCodeOn(ctx context.Context, h *host, dir string, env []string, what string, command func(bin string) []string) ([]byte, error) {
	// withEnv puts env(1) and env before the command.
	withEnv := func(bin string) []string {
		if len(env) == 0 {
			return command(bin)
		}
		return append(append([]string{"env"}, env...), command(bin)...)
	}
	if o.containerEnabled() || h.box != nil {
		release, err := o.takeOpenCodeHome(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("opencode %s: waiting for another start in the same home: %w", what, err)
		}
		defer release()
	}
	if o.containerEnabled() {
		// The session and model list belong to the container's OpenCode
		// (its data lives in the container home), so ask it there. A
		// container has to start first.
		ctx, cancel := context.WithTimeout(ctx, opencodeContainerAPITimeout)
		defer cancel()
		argv := withEnv(filepath.Base(o.agentBinary(transcript.AgentOpenCode)))
		var (
			out []byte
			err error
		)
		switch {
		case h.sandboxed != nil:
			out, err = o.runInRunSandbox(ctx, h, *h.sandboxed, dir, argv...)
		case h.remote():
			out, err = o.runInRunnerContainer(ctx, h, dir, argv...)
		default:
			out, err = o.runContainerOnce(ctx, h.home, dir, nil, argv...)
		}
		if err != nil {
			return nil, fmt.Errorf("opencode %s (container): %w", what, err)
		}
		return out, nil
	}
	if h.box != nil {
		// As in a container: the sandbox's home has an OpenCode of its own.
		ctx, cancel := context.WithTimeout(ctx, opencodeContainerAPITimeout)
		defer cancel()
		out, err := o.runInBox(ctx, *h.box, dir, o.agentBinary(transcript.AgentOpenCode), env, command)
		if err != nil {
			return nil, fmt.Errorf("opencode %s (sandbox): %w", what, err)
		}
		return out, nil
	}
	argv := withEnv(o.agentBinary(transcript.AgentOpenCode))
	runDir := dir
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return nil, err
	}
	if id != nil {
		// The session and model list belong to the agent user's own
		// OpenCode, so ask it as that user. dir is a granted workspace, or
		// "" for the agent's home.
		argv = append([]string{id.Sudo, "-n", "-u", id.Name, "-H", "--", "/bin/sh", "-lc", `exec "$0" "$@"`},
			withEnv(agentBinaryName(o.agentBinary(transcript.AgentOpenCode)))...)
		if dir == "" {
			argv[8] = `cd && exec "$0" "$@"`
			runDir = "/"
		}
	}
	stdout, stderr, err := h.run(ctx, hostCmd{argv: argv, dir: runDir, timeout: opencodeAPITimeout})
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(stdout))
		}
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		if msg != "" {
			return nil, fmt.Errorf("opencode %s: %w: %s", what, err, msg)
		}
		return nil, fmt.Errorf("opencode %s: %w", what, err)
	}
	return stdout, nil
}

// opencodePrivateScript asks OpenCode ($0) the operation $2 for the folder $1
// in a private server that stays up until the folder is loaded, as
// waitOpenCodeLocation waits for the background service, for at most $3
// seconds. `opencode api --standalone` cannot wait: its server lives for one
// call.
//
// The server ends when its standard input closes (--stdio), so also when this
// shell is killed: only the shell holds the other end of that pipe. Its
// password is made here, which keeps it out of argv. A release that cannot
// serve this way is asked with one call; the releases before 2.7 answer that
// only once the folder is loaded.
const opencodePrivateScript = `
at="location[directory]=$1"
d=$(mktemp -d) && mkfifo "$d/in" "$d/out" || exit 1
OPENCODE_SERVER_PASSWORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
export OPENCODE_SERVER_PASSWORD
"$0" serve --stdio --port 0 <"$d/in" >"$d/out" 2>/dev/null &
trap 'kill $! 2>/dev/null' EXIT
exec 4>"$d/in" 3<"$d/out"
rm -rf "$d"
read -r url <&3
url=${url#*'"url":"'}
url=${url%%'"'*}
case $url in
http://*) ;;
*)
	unset OPENCODE_SERVER_PASSWORD
	"$0" api "$2" --standalone --param "$at" 3<&- 4>&-
	exit
	;;
esac
ask() { "$0" api "$1" --server "$url" --param "$at" 3<&- 4>&-; }
end=$(($(date +%s) + $3))
while out=$(ask plugin.list 2>/dev/null); do
	case $out in *'"data":[]'*) ;; *) break ;; esac
	[ "$(date +%s)" -lt "$end" ] || break
	sleep 0.1
done
ask "$2"
`

// opencodePrivateAPIOn runs an `opencode api` operation that answers for a
// location in a private server on the machine h, once that server has loaded
// the location. env is as for runOpenCodeCommandOn, runDir as for
// runOpenCodeAPI.
func (o *Orchestrator) opencodePrivateAPIOn(ctx context.Context, h *host, runDir, location string, env []string, op string) ([]byte, error) {
	if o.opencodeAPI != nil {
		return o.opencodeAPI(ctx, runDir, op, opencodeStandaloneFlag, "--param", "location[directory]="+location)
	}
	wait := strconv.Itoa(int(opencodeLoadWait.Seconds()))
	return o.runWithOpenCodeOn(ctx, h, runDir, env, "api "+op, func(bin string) []string {
		return []string{"/bin/sh", "-c", opencodePrivateScript, bin, location, op, wait}
	})
}

// opencodeLoadedAPIAtOn is opencodeAPIAtOn once OpenCode has loaded location.
// In a container or sandbox every command has a background service of its own, so one
// private server there does both the waiting and the answering. It has the
// variables of the providers Delta Agent holds a key for set to a
// placeholder, as a run has them set to the key: a default model of such a
// provider counts.
func (o *Orchestrator) opencodeLoadedAPIAtOn(ctx context.Context, h *host, runDir, location, op string) ([]byte, error) {
	if !o.containerEnabled() && h.box == nil {
		o.waitOpenCodeLocation(ctx, h, runDir, location)
		return o.opencodeAPIAtOn(ctx, h, runDir, location, op)
	}
	var env []string
	for _, p := range o.heldOpenCodeProviders(ctx) {
		env = append(env, p.Env+"="+opencodeModelListPlaceholder)
	}
	out, err := o.opencodePrivateAPIOn(ctx, h, runDir, location, env, op)
	if err != nil {
		return nil, err
	}
	return checkOpenCodeAnswer(op, location, out)
}

// opencodeAPIAtOn runs an `opencode api` operation that answers for a
// location (model.default, model.list) on the machine h, names location as
// that location and checks that the answer is for it. runDir is where the
// command runs, as for runOpenCodeAPI.
//
// `opencode api` (2.3) ignores its working directory: an operation that names
// no location is answered for the background service's default location,
// where the service happened to start, so a project's opencode.json would not
// count. The location goes as the query parameter, which reaches the service
// as given; the x-opencode-directory header is URL-decoded, so a "%20" in a
// path would arrive as a space.
func (o *Orchestrator) opencodeAPIAtOn(ctx context.Context, h *host, runDir, location, op string) ([]byte, error) {
	out, err := o.runOpenCodeAPIOn(ctx, h, runDir, op, "--param", "location[directory]="+location)
	if err != nil {
		return nil, err
	}
	return checkOpenCodeAnswer(op, location, out)
}

// checkOpenCodeAnswer returns out, OpenCode's answer to op, when it is for
// location.
func checkOpenCodeAnswer(op, location string, out []byte) ([]byte, error) {
	var res struct {
		Location struct {
			Directory *string `json:"directory"`
		} `json:"location"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("opencode api %s: unexpected response %q", op, truncate(string(out), 200))
	}
	if err := checkOpenCodeLocation(res.Location.Directory, location); err != nil {
		return nil, fmt.Errorf("opencode api %s %w", op, err)
	}
	return out, nil
}

// waitOpenCodeLocation waits until OpenCode's background service has loaded
// location. OpenCode 2.7 answers model.default and model.list for a folder it
// has not opened before with what it has so far: nothing, or the default of
// whichever provider loaded first. Every task worktree is such a folder.
// Like `opencode models`, it takes a folder as loaded once plugin.list names a
// plugin. Older releases answer only when the folder is loaded; a release
// without plugin.list, a failure and the end of the wait all let the caller's
// own call go ahead, whose answer is checked. Where every call has a service
// of its own, in a container, opencodePrivateScript waits instead.
func (o *Orchestrator) waitOpenCodeLocation(ctx context.Context, h *host, runDir, location string) {
	// The wait starts after the first answer: that call may have had to start
	// the service.
	var deadline time.Time
	for {
		out, err := o.opencodeAPIAtOn(ctx, h, runDir, location, "plugin.list")
		if err != nil {
			return
		}
		var res struct {
			Data []json.RawMessage `json:"data"`
		}
		if json.Unmarshal(out, &res) != nil || len(res.Data) > 0 {
			return
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(opencodeLoadWait)
		} else if time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(opencodeLoadPoll):
		}
	}
}

// checkOpenCodeLocation checks the location.directory of an OpenCode answer
// against the directory the request named. OpenCode drops a trailing slash.
func checkOpenCodeLocation(got *string, want string) error {
	if got == nil || *got == "" {
		return fmt.Errorf("named no location, want %q", want)
	}
	if filepath.Clean(*got) != filepath.Clean(want) {
		return fmt.Errorf("answered for %q, not %q", *got, want)
	}
	return nil
}

// opencodeHome is the home of whoever runs the agents (the container's, the
// agent user's or the server's own). Model discovery lists suggestions there.
func (o *Orchestrator) opencodeHome() (string, error) {
	if o.containerEnabled() {
		return o.conf().Container.Home, nil
	}
	id, err := o.agentUser()
	if err != nil {
		return "", err
	}
	if id != nil {
		return id.Home, nil
	}
	return os.UserHomeDir()
}

// agentHomeOn is opencodeHome on the machine h.
func (o *Orchestrator) agentHomeOn(ctx context.Context, h *host) (string, error) {
	if h.box != nil || h.home != "" {
		return h.readHome(), nil
	}
	if !h.remote() {
		return o.opencodeHome()
	}
	if o.containerEnabled() {
		return h.rebase(o.conf().Container.Home), nil
	}
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return "", err
	}
	if id != nil {
		return id.Home, nil
	}
	return h.homeDir()
}

type opencodeModelRef struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant,omitempty"`
}

// opencodeDefaultModelOn is OpenCode's default model for location on the
// machine h.
func (o *Orchestrator) opencodeDefaultModelOn(ctx context.Context, h *host, dir, location string) (opencodeModelRef, error) {
	out, err := o.opencodeLoadedAPIAtOn(ctx, h, dir, location, "model.default")
	if err != nil {
		return opencodeModelRef{}, fmt.Errorf("opencode default model: %w", err)
	}
	var res struct {
		Data struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil || res.Data.ID == "" || res.Data.ProviderID == "" {
		return opencodeModelRef{}, fmt.Errorf("opencode default model: unexpected response %q", truncate(string(out), 200))
	}
	return opencodeModelRef{ID: res.Data.ID, ProviderID: res.Data.ProviderID}, nil
}

// createOpenCodeSession creates an opencode session in dir that runs mdl at
// effort (an opencode variant). An empty model uses opencode's default model
// for dir (the project's opencode.json, else the user's), with that variant.
func (o *Orchestrator) createOpenCodeSession(ctx context.Context, h *host, dir, mdl, effort string) (string, error) {
	if err := refuseUnresolvedModel(mdl); err != nil {
		return "", err
	}
	ref := opencodeModelRef{Variant: effort}
	if mdl != "" {
		provider, id, ok := splitOpenCodeModel(mdl)
		if !ok {
			return "", fmt.Errorf("opencode model %q is not provider/model", mdl)
		}
		ref.ProviderID, ref.ID = provider, id
	} else {
		def, err := o.opencodeDefaultModelOn(ctx, h, dir, dir)
		if err != nil {
			return "", err
		}
		ref.ProviderID, ref.ID = def.ProviderID, def.ID
	}
	body, err := json.Marshal(map[string]any{
		"model":    ref,
		"location": map[string]string{"directory": dir},
	})
	if err != nil {
		return "", err
	}
	out, err := o.runOpenCodeAPIOn(ctx, h, dir, "session.create", "-d", string(body))
	if err != nil {
		return "", fmt.Errorf("opencode session: %w", err)
	}
	var res struct {
		Data struct {
			ID       string `json:"id"`
			Location struct {
				Directory *string `json:"directory"`
			} `json:"location"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil || !strings.HasPrefix(res.Data.ID, "ses") {
		return "", fmt.Errorf("opencode session: unexpected response %q", truncate(string(out), 200))
	}
	if err := checkOpenCodeLocation(res.Data.Location.Directory, dir); err != nil {
		return "", fmt.Errorf("opencode session %s %w", res.Data.ID, err)
	}
	return res.Data.ID, nil
}

func contains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// AgentModelOption is one suggested model for an agent kind.
type AgentModelOption struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	// Efforts are the levels this model supports, when the source says so.
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	// Family and Version place the model in its family
	// (modelcatalog.Model). Both are empty for a model of unknown family,
	// which can only be chosen by its id.
	Family  string `json:"family,omitempty"`
	Version string `json:"version,omitempty"`
	// Key is the version as a block names it, the same on every platform
	// (modelcatalog.Reading.ID). Empty for an alias, which names none.
	Key string `json:"key,omitempty"`
	// Blocked is the block of AgentModelsQuery.Owner that covers the model.
	Blocked *PreferenceBlock `json:"blocked,omitempty"`
	// Plan names the subscription that pays when it is not the agent's own
	// (OpenCode Go for a model of its in Claude Code).
	Plan string `json:"plan,omitempty"`
}

// AgentModelFamily is a family a task may choose instead of one version,
// with the version that choice means now.
type AgentModelFamily struct {
	// Choice is the value to store as agent_model ("claude-opus,newest").
	Choice string `json:"choice"`
	// Label names the family ("Opus").
	Label string `json:"label"`
	// Model is the id of the listed model the family means now, and Version
	// its version.
	Model   string `json:"model"`
	Version string `json:"version"`
	// Blocked is the block of AgentModelsQuery.Owner that covers the family
	// or the version it means now.
	Blocked *PreferenceBlock `json:"blocked,omitempty"`
	// Plan is the plan of its models (AgentModelOption.Plan).
	Plan string `json:"plan,omitempty"`
}

// AgentModels is the model/effort menu for one agent kind. Models are
// suggestions: the id is free text, since local lists go stale.
type AgentModels struct {
	Kind   string             `json:"kind"`
	Models []AgentModelOption `json:"models"`
	// Families are the families among Models, in their order.
	Families []AgentModelFamily `json:"families"`
	// Efforts are the levels to offer when no listed model is selected.
	Efforts []string `json:"efforts"`
	// DefaultModel and DefaultEffort are what the CLI uses when the task
	// leaves them empty, when that can be read from its config.
	DefaultModel  string `json:"default_model,omitempty"`
	DefaultEffort string `json:"default_effort,omitempty"`
	// ModelEfforts are default levels the CLI config sets per full model id
	// (claude's modelSettings). They apply when the task names no effort and
	// the model resolves to that id; other models use their built-in default.
	ModelEfforts map[string]string `json:"model_efforts,omitempty"`
	// Blocked is the asking person's block of the subscription the menu runs
	// on. A model that another subscription pays for names that one's block.
	Blocked *PreferenceBlock `json:"blocked,omitempty"`
	// Error is a soft discovery failure. The lists may then be empty, but a
	// typed model still works.
	Error string `json:"error,omitempty"`
}

type agentModelsCache struct {
	mu      sync.Mutex
	entries map[string]agentModelsEntry
	// providers caches the model lists of the providers Claude Code and
	// Codex can run (agent_providers.go).
	providers map[string]providerModelsEntry
}

type providerModelsEntry struct {
	at     time.Time
	models []providerModel
}

type agentModelsEntry struct {
	at  time.Time
	val AgentModels
}

// AgentModelsQuery names the menu AgentModelsFor answers.
type AgentModelsQuery struct {
	Kind string
	// Account is the Claude account a claude task would run under; empty is
	// the default account. Its config directory decides the defaults and
	// which models it allows, exactly as it does at launch, where every
	// claude run gets that account's CLAUDE_CONFIG_DIR.
	Account string
	// ProjectID names the project whose directory sets OpenCode's default
	// model and whose settings may limit Claude's; empty uses the agents'
	// home.
	ProjectID string
	// RunnerID is the machine the task would run on; empty is this one.
	RunnerID string
	// Owner is the person whose blocked models are marked, for work in
	// ProjectID; empty marks nothing. The menu stays whole: a person may
	// still pick a blocked model.
	Owner string
}

// AgentModels returns the model and effort menu for kind on this machine.
func (o *Orchestrator) AgentModels(ctx context.Context, kind, account, projectID string) (*AgentModels, error) {
	return o.AgentModelsFor(ctx, AgentModelsQuery{Kind: kind, Account: account, ProjectID: projectID})
}

// AgentModelsFor returns a model and effort menu. Results are cached for a
// few minutes. Discovery failures go in Error so the UI can still offer free
// text. A runner that cannot be asked gets this machine's menu, and Error
// says so.
func (o *Orchestrator) AgentModelsFor(ctx context.Context, q AgentModelsQuery) (*AgentModels, error) {
	kind := strings.TrimSpace(q.Kind)
	if !o.conf().AllowedAgent(kind) {
		return nil, fmt.Errorf("%w: agent kind %q", ErrNotFound, kind)
	}
	if !supportsModelSelection(kind) {
		return nil, fmt.Errorf("%w: agent kind %q does not support model or effort selection", ErrInvalid, kind)
	}
	runnerID := strings.TrimSpace(q.RunnerID)
	h, hostErr := o.hostFor(runnerID)
	if hostErr != nil {
		h = o.localHost()
	}
	p := modelPlace{h: h, kind: kind}
	// OpenCode loads the plugins of a folder it is asked about, which a task
	// working in that folder may have written. So nothing outside a run's
	// sandbox asks it about a switched project: the menu then names no default,
	// and a start reads it in the sandbox.
	unnamed := false
	if kind == transcript.AgentClaude {
		acct, err := o.claudeAccount(ctx, q.Account)
		if err != nil {
			return nil, err
		}
		p.claudeDir = o.claudeSettingsDirOn(ctx, h, acct.ID, acct.ConfigDir)
	}
	if projectID := strings.TrimSpace(q.ProjectID); projectID != "" &&
		(kind == transcript.AgentClaude || kind == transcript.AgentOpenCode) {
		project, err := o.getProject(ctx, projectID)
		switch {
		case err == nil:
			if unnamed = kind == transcript.AgentOpenCode && project.Sandbox; !unnamed && project.RunnerID == h.runnerID() {
				p.dir = filepath.Clean(project.Path)
			}
		case kind == transcript.AgentClaude && errors.Is(err, ErrNotFound):
			// Claude's menu does not need the project.
		default:
			return nil, err
		}
	}
	out := o.modelMenu(ctx, p, false)
	if unnamed {
		out.DefaultModel = ""
	}
	if hostErr != nil {
		out.Error = fmt.Sprintf("%s cannot be asked which models it offers (%v); this server's are listed",
			o.machineName(ctx, runnerID), hostErr)
	}
	if q.Owner != "" {
		if err := o.markBlocked(ctx, q.Owner, strings.TrimSpace(q.ProjectID), q.Account, &out); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

// modelPlace is where a model would run: everything that decides which
// models an agent's CLI offers.
type modelPlace struct {
	h    *host
	kind string
	// claudeDir is the Claude account's config directory on h.
	claudeDir string
	// dir is the working directory on h, or empty.
	dir string
}

func (p modelPlace) key() string {
	home := ""
	if p.h.box != nil {
		home = "sandbox"
	}
	return strings.Join([]string{p.kind, p.h.runnerID(), home, p.claudeDir, p.dir}, "\x00")
}

// modelMenu lists the models kind offers at p. fresh reads files again
// instead of answering from the cache; a list that takes a CLI call
// (OpenCode, Antigravity) or a provider's server is still up to
// agentModelsTTL old.
func (o *Orchestrator) modelMenu(ctx context.Context, p modelPlace, fresh bool) AgentModels {
	key := p.key()
	other := runsProviderModels(p.kind) && o.conf().OffersOtherModels(p.kind)
	if other {
		// Part of the key, so the switch counts from the next menu on.
		key += "\x00other"
	}
	cached := !fresh || (p.kind != transcript.AgentClaude && p.kind != transcript.AgentCodex)
	if cached {
		o.models.mu.Lock()
		e, ok := o.models.entries[key]
		o.models.mu.Unlock()
		if ok && time.Since(e.at) < agentModelsTTL {
			return e.val
		}
	}

	var out AgentModels
	switch p.kind {
	case transcript.AgentClaude:
		out = o.claudeModelsOn(ctx, p)
	case transcript.AgentCodex:
		out = o.codexModelsOn(ctx, p.h)
	case transcript.AgentOpenCode:
		out = o.opencodeModels(ctx, p.h, p.dir)
	case transcript.AgentAgy:
		out = o.discoverAgyModels(ctx, p.h)
	}
	if other {
		// Another subscription's models, while Delta Agent holds its key.
		o.addProviderModels(ctx, p.kind, &out)
	}
	out.Kind = p.kind
	if out.Models == nil {
		out.Models = []AgentModelOption{}
	}
	if out.Efforts == nil {
		out.Efforts = []string{}
	}
	for i, m := range out.Models {
		out.Models[i].Key = o.catalog().Read(m.ID).ID
	}
	out.Families = modelFamilies(out.Models)
	// Do not cache a failure: the next dialog open retries discovery.
	if cached && out.Error == "" {
		o.models.mu.Lock()
		if o.models.entries == nil {
			o.models.entries = make(map[string]agentModelsEntry)
		}
		o.models.entries[key] = agentModelsEntry{at: time.Now(), val: out}
		o.models.mu.Unlock()
	}
	return out
}

// forgetAgentModels drops the cached model lists of kind.
func (o *Orchestrator) forgetAgentModels(kind string) {
	o.models.mu.Lock()
	defer o.models.mu.Unlock()
	for key := range o.models.entries {
		if k, _, _ := strings.Cut(key, "\x00"); k == kind {
			delete(o.models.entries, key)
		}
	}
}

// claudeModelsOn lists Claude's model versions by full id, so a task runs the
// version picked rather than whatever an alias (opus, sonnet) means that day.
// Claude Code has no command that lists them: they come from the catalogue
// (internal/modelcatalog, where a release is added), less those the
// settings Claude Code reads at p do not allow (claude_allowed_models.go).
// All of them have a 1M window without the [1m] suffix. Aliases and other
// ids still work where already stored or typed. Defaults come from
// settings.json in the account's CLAUDE_CONFIG_DIR.
//
// No single default effort is reported. Claude Code (measured on 2.1.325)
// ignores the top-level effortLevel: without --effort it uses
// modelSettings[<full model id>].effortLevel, else the model's built-in
// default, which differs per model (sonnet and fable: medium). Labelling the
// "Default" choice with effortLevel made a task look like it ran at that
// level while it ran at another, so only the per-model levels are reported.
func (o *Orchestrator) claudeModelsOn(ctx context.Context, p modelPlace) AgentModels {
	out := AgentModels{Efforts: append([]string(nil), claudeEfforts...)}
	rules := o.claudeModelRules(ctx, p)
	for _, m := range o.catalog().Claude() {
		if rules.allow(m) {
			out.Models = append(out.Models, AgentModelOption{ID: m.ID, Label: m.Label, Family: m.Family, Version: m.Version})
		}
	}
	if p.claudeDir == "" {
		return out
	}
	raw, err := p.h.readFile(ctx, filepath.Join(p.claudeDir, "settings.json"), claudeSettingsMax)
	if err != nil {
		return out
	}
	var s struct {
		Model         string `json:"model"`
		ModelSettings map[string]struct {
			EffortLevel string `json:"effortLevel"`
		} `json:"modelSettings"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return out
	}
	out.DefaultModel = strings.TrimSpace(s.Model)
	for id, ms := range s.ModelSettings {
		level := strings.ToLower(strings.TrimSpace(ms.EffortLevel))
		if strings.TrimSpace(id) == "" || !contains(claudeEfforts, level) {
			continue
		}
		if out.ModelEfforts == nil {
			out.ModelEfforts = make(map[string]string)
		}
		out.ModelEfforts[strings.TrimSpace(id)] = level
	}
	return out
}

// discoverAgyModels lists Antigravity CLI's models from `agy models`, grouped
// by base model id with each model's supported effort levels so the picker
// shows models and efforts separately rather than one row per variant. The
// default model comes from settings.json
// (~/.gemini/antigravity-cli/settings.json); a variant id or display label
// resolves to its base model id, and an unknown value stays as it is.
//
// Claude's versions there are known to the catalogue. Gemini's have no family:
// agy names lines (Neon, Carbon) but does not say which version follows which.
func (o *Orchestrator) discoverAgyModels(ctx context.Context, h *host) AgentModels {
	out := AgentModels{Efforts: append([]string(nil), agyEfforts...)}
	home, err := o.agentHomeOn(ctx, h)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	rawDefault := ""
	if raw, err := h.readFile(ctx, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), claudeSettingsMax); err == nil {
		var s struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(raw, &s) == nil {
			rawDefault = strings.TrimSpace(s.Model)
		}
	}
	raw, err := o.runAgyModels(ctx, h)
	if err != nil {
		out.Error = err.Error()
		out.DefaultModel = rawDefault
		return out
	}
	models, variants, err := parseAgyModels(raw)
	if err != nil {
		out.Error = err.Error()
		out.DefaultModel = rawDefault
		return out
	}
	for i := range models {
		if m, ok := o.catalog().Identify(models[i].ID); ok {
			models[i].Family, models[i].Version = m.Family, m.Version
		}
	}
	out.Models = models
	if rawDefault != "" {
		out.DefaultModel = resolveAgyDefaultModel(rawDefault, models, variants)
	}
	return out
}

// agyModelVariant keeps one raw `agy models` row so settings.json defaults
// written as a variant id or label still resolve to the grouped base model id.
type agyModelVariant struct {
	id     string
	label  string
	baseID string
}

// splitAgyModelEffort splits an `agy models` variant such as
// ("gemini-4-neon-high", "Gemini Neon (High)") into its base model id,
// display label without the effort suffix, and effort level. Both the id and
// the label must end with the same agy effort level so non-effort suffixes
// such as ("gemini-pro-orchestrator-neon", "Orchestrator (Neon)") stay intact.
func splitAgyModelEffort(id, label string) (baseID, baseLabel, effort string, ok bool) {
	for _, level := range agyEfforts {
		idSuffix := "-" + level
		if !strings.HasSuffix(id, idSuffix) {
			continue
		}
		baseID = strings.TrimSuffix(id, idSuffix)
		if baseID == "" || !agentModelRE.MatchString(baseID) {
			return "", "", "", false
		}
		open := strings.LastIndex(label, "(")
		if open <= 0 || !strings.HasSuffix(label, ")") {
			return "", "", "", false
		}
		paren := strings.TrimSpace(label[open+1 : len(label)-1])
		if !strings.EqualFold(paren, level) {
			return "", "", "", false
		}
		baseLabel = strings.TrimSpace(label[:open])
		if baseLabel == "" {
			return "", "", "", false
		}
		return baseID, baseLabel, level, true
	}
	return "", "", "", false
}

// resolveAgyDefaultModel maps a raw settings.json model string (a variant
// label or id, or a base label or id) to its grouped model id, falling back
// to rawDefault when it is not listed.
func resolveAgyDefaultModel(rawDefault string, models []AgentModelOption, variants []agyModelVariant) string {
	for _, v := range variants {
		if strings.EqualFold(v.label, rawDefault) || strings.EqualFold(v.id, rawDefault) {
			return v.baseID
		}
	}
	for _, m := range models {
		if strings.EqualFold(strings.TrimSpace(m.Label), rawDefault) || strings.EqualFold(m.ID, rawDefault) {
			return m.ID
		}
	}
	return rawDefault
}

// parseAgyModels reads the tab-separated `id<TAB>label` lines `agy models`
// prints and groups effort variants by base model id, collecting each model's
// efforts in reasoning order. Lines without a tab (such as its progress notice
// if that reaches stdout) and repeated ids are ignored.
func parseAgyModels(raw []byte) ([]AgentModelOption, []agyModelVariant, error) {
	var (
		models   []AgentModelOption
		variants []agyModelVariant
		efforts  = map[string]map[string]bool{}
		index    = map[string]int{}
		seenRaw  = map[string]bool{}
	)
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		id, label, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		id, label = strings.TrimSpace(id), strings.TrimSpace(label)
		if id == "" || seenRaw[id] || !agentModelRE.MatchString(id) {
			continue
		}
		if label == "" {
			label = id
		}
		seenRaw[id] = true
		baseID, baseLabel, effort := id, label, ""
		if bid, blabel, eff, split := splitAgyModelEffort(id, label); split {
			baseID, baseLabel, effort = bid, blabel, eff
		}
		variants = append(variants, agyModelVariant{id: id, label: label, baseID: baseID})
		if i, exists := index[baseID]; exists {
			if models[i].Label == models[i].ID && baseLabel != baseID {
				models[i].Label = baseLabel
			}
		} else {
			index[baseID] = len(models)
			models = append(models, AgentModelOption{ID: baseID, Label: baseLabel})
		}
		if effort != "" {
			if efforts[baseID] == nil {
				efforts[baseID] = map[string]bool{}
			}
			efforts[baseID][effort] = true
		}
	}
	if len(models) == 0 {
		return nil, nil, errors.New("agy models listed no models")
	}
	for i := range models {
		if set := efforts[models[i].ID]; len(set) > 0 {
			models[i].Efforts = sortedEfforts(set)
		}
	}
	return models, variants, nil
}

// runAgyModels is the production agyModelsFunc: `agy models` on the machine h
// the agents run on, as the agent user or inside the container.
func (o *Orchestrator) runAgyModels(ctx context.Context, h *host) ([]byte, error) {
	if o.agyModelsCommand != nil {
		return o.agyModelsCommand(ctx)
	}
	home, err := o.agentHomeOn(ctx, h)
	if err != nil {
		return nil, err
	}
	dir := home
	if h.readHome() != "" {
		dir = ""
	}
	if o.containerEnabled() {
		ctx, cancel := context.WithTimeout(ctx, agyModelsContainerTimeout)
		defer cancel()
		argv := []string{filepath.Base(o.agentBinary(transcript.AgentAgy)), "models"}
		var out []byte
		if h.remote() {
			out, err = o.runInRunnerContainer(ctx, h, dir, argv...)
		} else {
			out, err = o.runInContainer(ctx, dir, argv...)
		}
		if err != nil {
			return nil, fmt.Errorf("agy models (container): %w", err)
		}
		return out, nil
	}
	binary := o.agentBinary(transcript.AgentAgy)
	if h.box != nil {
		out, err := o.runInBox(ctx, *h.box, dir, binary, []string{"NO_COLOR=1", "TERM=dumb"}, func(bin string) []string {
			return []string{bin, "models"}
		})
		if err != nil {
			return nil, fmt.Errorf("agy models (sandbox): %w", err)
		}
		return out, nil
	}
	argv := []string{binary, "models"}
	runDir := dir
	env := []string{"NO_COLOR=1", "TERM=dumb"}
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return nil, err
	}
	if id != nil {
		script := `exec "$0" "$@"`
		runDir = dir
		if dir == "" {
			script = `cd && exec "$0" "$@"`
			runDir = "/"
		}
		argv = []string{id.Sudo, "-n", "-u", id.Name, "-H", "--", "/bin/sh", "-lc", script,
			agentBinaryName(binary), "models"}
		env = nil
	}
	stdout, stderr, err := h.run(ctx, hostCmd{argv: argv, dir: runDir, env: env, timeout: agyModelsTimeout})
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(stdout))
		}
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		if msg != "" {
			return nil, fmt.Errorf("agy models: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("agy models: %w", err)
	}
	return stdout, nil
}

// codexHome is CODEX_HOME or ~/.codex.
func codexHome() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// codexHomeOn is codexHome on the machine h.
func codexHomeOn(h *host) string {
	if !h.remote() {
		return codexHome()
	}
	if d := h.getenv("CODEX_HOME"); d != "" {
		return d
	}
	home, err := h.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// codexModelsOn is the model list of the Codex that runs tasks on h. Agents in
// a container or under their own user have their own Codex home. While that
// has no list yet, the operator's is offered by id only: it may be another
// account's, so no family is resolved from it.
func (o *Orchestrator) codexModelsOn(ctx context.Context, h *host) AgentModels {
	own := codexHomeOn(h)
	readHome := h.readHome()
	if readHome == "" {
		return o.codexModelsIn(ctx, h, own)
	}
	out := o.codexModelsIn(ctx, h, filepath.Join(readHome, ".codex"))
	if out.Error == "" {
		return out
	}
	operator := o.codexModelsIn(ctx, h, own)
	for i := range operator.Models {
		operator.Models[i].Family, operator.Models[i].Version = "", ""
	}
	return operator
}

// codexListMax bounds Codex's config and cached model list, which carries
// each model's instructions.
const codexListMax = 16 << 20

// codexModelsIn reads the model list codex caches from its backend in the
// Codex home, with each model's supported reasoning levels, and the defaults
// from config.toml.
func (o *Orchestrator) codexModelsIn(ctx context.Context, h *host, home string) AgentModels {
	var out AgentModels
	if home == "" {
		out.Error = "codex home directory not found"
		return out
	}
	var cfg struct {
		Model                string `toml:"model"`
		ModelReasoningEffort string `toml:"model_reasoning_effort"`
	}
	if data, err := h.readFile(ctx, filepath.Join(home, "config.toml"), codexListMax); err == nil {
		if _, err := toml.Decode(string(data), &cfg); err == nil {
			out.DefaultModel = cfg.Model
			out.DefaultEffort = cfg.ModelReasoningEffort
		}
	}
	raw, err := h.readFile(ctx, filepath.Join(home, "models_cache.json"), codexListMax)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			out.Error = "codex has not cached its model list yet; start codex once or type a model id"
		} else {
			out.Error = "read codex model cache: " + err.Error()
		}
		out.Efforts = []string{"minimal", "low", "medium", "high", "xhigh"}
		return out
	}
	var cache struct {
		Models []struct {
			Slug                     string `json:"slug"`
			DisplayName              string `json:"display_name"`
			Visibility               string `json:"visibility"`
			DefaultReasoningLevel    string `json:"default_reasoning_level"`
			SupportedReasoningLevels []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &cache); err != nil {
		out.Error = "parse codex model cache: " + err.Error()
		return out
	}
	all := map[string]bool{}
	for _, m := range cache.Models {
		if m.Slug == "" || (m.Visibility != "" && m.Visibility != "list") {
			continue
		}
		opt := AgentModelOption{ID: m.Slug, Label: m.DisplayName, DefaultEffort: m.DefaultReasoningLevel}
		if known, ok := o.catalog().Identify(m.Slug); ok {
			opt.Family, opt.Version = known.Family, known.Version
		}
		for _, level := range m.SupportedReasoningLevels {
			if level.Effort != "" {
				opt.Efforts = append(opt.Efforts, level.Effort)
				all[level.Effort] = true
			}
		}
		out.Models = append(out.Models, opt)
	}
	out.Efforts = sortedEfforts(all)
	return out
}

// opencodeModels asks the opencode server for its enabled OpenCode Go models
// and those of the providers Delta Agent can hold a key for; each model's
// variants are its effort levels. Suggestions come from the agents' home and
// the default comes from the requested location.
//
// OpenCode's background service lists a provider's models only while it is
// signed in there, and a key Delta Agent holds reaches runs, not the service.
// A provider Delta Agent holds a key for and the service lists nothing of is
// therefore asked of a private server that has the provider's variable set to
// a placeholder.
func (o *Orchestrator) opencodeModels(ctx context.Context, h *host, location string) AgentModels {
	var out AgentModels
	home, err := o.agentHomeOn(ctx, h)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	dir := home
	if h.readHome() != "" {
		dir = "" // run in the agent user's or the container's home
	}
	raw, err := o.opencodeLoadedAPIAtOn(ctx, h, dir, home, "model.list")
	if err != nil {
		out.Error = err.Error()
		return out
	}
	listed, err := parseOpenCodeModelList(raw)
	if err == nil && len(listed) == 0 {
		listed, err = o.opencodeModelIDs(ctx, h, dir, nil)
	}
	if err != nil {
		out.Error = err.Error()
		return out
	}
	seen := map[string]bool{}
	for _, m := range listed {
		seen[m.ProviderID] = true
	}
	var missing []string
	for _, p := range o.heldOpenCodeProviders(ctx) {
		if !seen[p.ID] {
			missing = append(missing, p.Env+"="+opencodeModelListPlaceholder)
		}
	}
	if len(missing) > 0 {
		more, err := o.opencodeProviderModelList(ctx, h, dir, home, missing)
		if err != nil {
			out.Error = err.Error()
		}
		for _, m := range more {
			if !seen[m.ProviderID] {
				listed = append(listed, m)
			}
		}
	}
	allowed := opencodeModelProviders()
	all := map[string]bool{}
	for _, m := range listed {
		if m.ID == "" || !slices.Contains(allowed, m.ProviderID) || (m.Enabled != nil && !*m.Enabled) || m.Status == "deprecated" {
			continue
		}
		opt := AgentModelOption{ID: m.ProviderID + "/" + m.ID, Label: m.Name}
		if known, ok := o.catalog().Derive(modelcatalog.Listed{ID: m.ID, Name: m.Name, Family: m.Family, Status: m.Status}); ok {
			opt.Family, opt.Version = known.Family, known.Version
		}
		for _, v := range m.Variants {
			if v.ID != "" {
				opt.Efforts = append(opt.Efforts, v.ID)
				all[v.ID] = true
			}
		}
		out.Models = append(out.Models, opt)
	}
	sort.SliceStable(out.Models, func(i, j int) bool { return out.Models[i].ID < out.Models[j].ID })
	out.Efforts = sortedEfforts(all)
	defaultDir := location
	if location == "" {
		defaultDir, location = dir, home
	}
	if def, err := o.opencodeDefaultModelOn(ctx, h, defaultDir, location); err == nil {
		out.DefaultModel = def.ProviderID + "/" + def.ID
	} else if out.Error == "" {
		out.Error = err.Error()
	}
	return out
}

// opencodeListedModel is one model of OpenCode's model.list.
type opencodeListedModel struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
	Family     string `json:"family"`
	Enabled    *bool  `json:"enabled"`
	Status     string `json:"status"`
	Variants   []struct {
		ID string `json:"id"`
	} `json:"variants"`
}

// parseOpenCodeModelList reads OpenCode's model.list answer.
func parseOpenCodeModelList(raw []byte) ([]opencodeListedModel, error) {
	var res struct {
		Data []opencodeListedModel `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("parse opencode model list: %w", err)
	}
	return res.Data, nil
}

// opencodeProviderModelList lists OpenCode's models in a private server
// whose environment holds env, placeholders for the providers' keys, at
// location; runDir is as for runOpenCodeAPI. When the server lists nothing,
// `opencode models` is asked, which prints ids only: those models have no
// effort levels.
func (o *Orchestrator) opencodeProviderModelList(ctx context.Context, h *host, runDir, location string, env []string) ([]opencodeListedModel, error) {
	raw, err := o.opencodePrivateAPIOn(ctx, h, runDir, location, env, "model.list")
	if err != nil {
		return nil, err
	}
	listed, err := parseOpenCodeModelList(raw)
	if err != nil || len(listed) > 0 {
		return listed, err
	}
	return o.opencodeModelIDs(ctx, h, runDir, env)
}

// opencodeModelIDs lists the models `opencode models` prints in dir, from a
// private server whose environment holds env.
func (o *Orchestrator) opencodeModelIDs(ctx context.Context, h *host, dir string, env []string) ([]opencodeListedModel, error) {
	run := o.opencodeAPI
	if run == nil {
		run = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			return o.runOpenCodeCommandOn(ctx, h, dir, env, args...)
		}
	}
	raw, err := run(ctx, dir, "models", opencodeStandaloneFlag)
	if err != nil {
		return nil, err
	}
	return parseOpenCodeModelIDs(raw), nil
}

// parseOpenCodeModelIDs reads the provider/model lines `opencode models`
// prints.
func parseOpenCodeModelIDs(raw []byte) []opencodeListedModel {
	var out []opencodeListedModel
	for line := range strings.Lines(string(raw)) {
		if provider, id, ok := splitOpenCodeModel(line); ok && !strings.ContainsAny(id, " \t") {
			out = append(out, opencodeListedModel{ID: id, ProviderID: provider, Name: id})
		}
	}
	return out
}

// sortedEfforts orders a set of effort levels from least to most reasoning.
func sortedEfforts(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for level := range set {
		out = append(out, level)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, iok := effortOrder[out[i]]
		rj, jok := effortOrder[out[j]]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		}
		return out[i] < out[j]
	})
	return out
}
