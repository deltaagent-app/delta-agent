package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// An agent account signs in where its runs run: on the host with the
// operator's own sign-in (~/.claude, or an added account's CLAUDE_CONFIG_DIR),
// in a container with the container home's (`delta-agent container login`), as
// the agent user with that account's (`delta-agent agent-user login`). In the
// last two an added Claude account has a folder of its own
// (claude_home_accounts.go).
//
// The credential files cannot be shared between those. Claude Code (2.1.346)
// replaces <config dir>/.credentials.json with a new file on every token
// refresh, and refresh tokens rotate: a bind-mounted copy goes stale after a
// refresh on the host, a refresh in the container cannot replace the
// mounted file, and either side can sign the other out. Mounting the whole
// config directory hands the container every project's transcripts. Codex
// replaces ~/.codex/auth.json the same way and refuses a refresh token that
// was used once ("your refresh token was already used").
//
// So for one sign-in everywhere Delta Agent can store, per account, an API
// key, which does not rotate. It is sealed with the secrets key and write-only
// like a secret. Every run of the account gets it by name in the workspace
// environment (herdr's workspace.create env, never typed into the pane); a
// container receives it through DELTA_AGENT_AGENT_ENV (`--env NAME`, never a
// value in argv), the agent user through sudo's keep list. It is masked from
// what Delta Agent stores from a task (redact.go).
//
//   - A token from `claude setup-token` is no longer taken. One stored before
//     goes in CLAUDE_CODE_OAUTH_TOKEN, which Claude Code uses before any
//     credential file, until it is deleted (claude_token_retirement.go).
//   - An API key does not go in ANTHROPIC_API_KEY: interactive Claude Code
//     then asks once whether to use "a custom API key", showing the key's
//     end on screen. It goes in DELTA_AGENT_CLAUDE_API_KEY instead, and an
//     apiKeyHelper in the run's --settings prints it; the command names
//     only the variable. The Claude Code that OpenCode's Claude Agent starts
//     gets no --settings and asks nothing, so there it is ANTHROPIC_API_KEY.
//   - A home that never ran Claude Code starts with the theme picker. A run
//     with a held sign-in gets hasCompletedOnboarding in the .claude.json it
//     reads when that file lacks it; folder trust stays a dialog for the
//     human.
//
// Codex keeps its own sign-in per runtime: its TUI ignores OPENAI_API_KEY
// and CODEX_API_KEY. So does OpenCode for its own account (OpenCode Go);
// for a model provider such as Mistral or Google, Delta Agent can hold its API
// key, which reaches the run's private OpenCode server (--standalone, a
// child of the TUI) in the provider's variable (opencode_providers.go).
// It can also hold OpenCode Go's API key for Claude Code and Codex, whose
// runs on OpenCode Go's models sign in with it and nothing else
// (agent_providers.go).

const maxAgentLoginValue = 8 << 10

// Variables a held sign-in reaches a run through. Only their names ever
// appear in argv, a wrapper or a --settings value.
const (
	envClaudeOAuthToken = "CLAUDE_CODE_OAUTH_TOKEN"
	envClaudeAPIKey     = "DELTA_AGENT_CLAUDE_API_KEY"
)

// claudeAPIKeyHelper is the apiKeyHelper of a run whose account Delta Agent
// signs in with an API key. Claude Code runs it with /bin/sh; printf is a
// shell builtin, so it needs nothing from a container image.
const claudeAPIKeyHelper = `printf '%s' "$` + envClaudeAPIKey + `"`

// claudeGlobalConfigName is Claude Code's global config file: in HOME, or
// in CLAUDE_CONFIG_DIR when that is set.
const claudeGlobalConfigName = ".claude.json"

// agentLoginMethods are the sign-ins Delta Agent can hold for an account of
// kind: a Claude account's API key, an OpenCode provider's API key,
// OpenCode Go's API key for Claude Code and Codex.
func agentLoginMethods(kind, account string) []string {
	switch kind {
	case transcript.AgentClaude:
		return []string{model.LoginAPIKey}
	case transcript.AgentOpenCode:
		if _, ok := opencodeProviderFor(account); ok {
			return []string{model.LoginAPIKey}
		}
		if _, ok := agentProviderKey(kind, account); ok {
			return []string{model.LoginAPIKey}
		}
	}
	return []string{}
}

// AgentLoginInput stores the sign-in of one account. Value is write-only.
type AgentLoginInput struct {
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude, and a
	// provider id (mistral, google, opencode-go) for OpenCode.
	Account string `json:"account"`
	Method  string `json:"method"`
	Value   string `json:"value"`
}

// loginAccount validates kind and account and returns the stored account
// key and its label.
func (o *Orchestrator) loginAccount(ctx context.Context, kind, account string) (string, string, error) {
	kind, account = strings.TrimSpace(kind), strings.TrimSpace(account)
	if !slices.Contains(config.BuiltinAgentKinds(), kind) {
		return "", "", fmt.Errorf("%w: agent kind %q has no sign-in Delta Agent can hold", ErrInvalid, kind)
	}
	if kind == transcript.AgentClaude {
		claude, err := o.claudeAccount(ctx, account)
		if err != nil {
			return "", "", err
		}
		return claude.ID, claude.Label, nil
	}
	if kind == transcript.AgentOpenCode && account != "" {
		if p, ok := agentProviderKey(kind, account); ok {
			return p.ID, p.Label, nil
		}
		p, ok := opencodeProviderFor(account)
		if !ok {
			ids := opencodeProviderIDs()
			for _, p := range agentProviders {
				ids = append(ids, p.ID)
			}
			return "", "", fmt.Errorf("%w: Delta Agent can hold an OpenCode key for %s only, not %q",
				ErrInvalid, strings.Join(ids, ", "), account)
		}
		return p.ID, p.Label, nil
	}
	if account != "" {
		return "", "", fmt.Errorf("%w: %s has one account; leave account empty", ErrInvalid, kind)
	}
	label := kind
	if spec, ok := agentSpecFor(kind); ok {
		label = spec.Label
	}
	return "", label, nil
}

// errClaudeTokenRefused answers an attempt to store a token from
// `claude setup-token`, by its method or its shape.
var errClaudeTokenRefused = fmt.Errorf("%w: Delta Agent no longer stores a token from `claude setup-token`; "+
	"sign Claude Code in with its own login in the account's config directory, or store an Anthropic API key", ErrInvalid)

// agentLoginValue trims a pasted credential and checks it against the
// method, so a token pasted as a key is refused with a reason instead of
// failing every run.
func agentLoginValue(kind, account, method, s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", fmt.Errorf("%w: value is required", ErrInvalid)
	case len(s) > maxAgentLoginValue:
		return "", fmt.Errorf("%w: value is longer than %d bytes", ErrInvalid, maxAgentLoginValue)
	case strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return "", fmt.Errorf("%w: value cannot contain spaces, line breaks or control characters", ErrInvalid)
	}
	if _, ok := agentProviderKey(kind, account); ok {
		// OpenCode's own keys start with sk- too, so only Anthropic's and
		// OpenAI's own shapes are refused.
		if strings.HasPrefix(s, "sk-ant-") || strings.HasPrefix(s, "sk-proj-") || strings.HasPrefix(s, "sk-svcacct-") {
			return "", fmt.Errorf("%w: this looks like an Anthropic or OpenAI key, not the provider's API key", ErrInvalid)
		}
	} else if kind == transcript.AgentOpenCode && strings.HasPrefix(s, "sk-") {
		// Anthropic's and OpenAI's keys start so; Mistral's and Google's
		// do not.
		return "", fmt.Errorf("%w: this looks like an Anthropic or OpenAI key, not the provider's API key", ErrInvalid)
	}
	if kind == transcript.AgentClaude && strings.HasPrefix(s, "sk-ant-oat") {
		return "", errClaudeTokenRefused
	}
	return s, nil
}

// ListAgentLogins lists every account Delta Agent can start work on, as
// ListAgentBilling does, with the sign-in Delta Agent holds for it and where
// its runs sign in in each runtime.
func (o *Orchestrator) ListAgentLogins(ctx context.Context) ([]model.AgentLogin, error) {
	stored, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		return nil, err
	}
	held := make(map[[2]string]store.AgentLoginRecord, len(stored))
	for _, r := range stored {
		held[[2]string{r.Kind, r.Account}] = r
	}
	ends, err := o.st.ListClaudeTokenRetirements(ctx)
	if err != nil {
		return nil, err
	}
	cfg := *o.conf()
	out := make([]model.AgentLogin, 0, 4)
	var probe claudeKeychainProbe
	agySignedIn := false
	if cfg.AllowedAgent(transcript.AgentAgy) {
		agySignedIn = o.agyHostSignedIn(ctx)
	}
	add := func(kind, account, label, configDir string) {
		entry := model.AgentLogin{Kind: kind, Account: account, Label: label, Methods: agentLoginMethods(kind, account)}
		if _, ok := agentProviderKey(kind, account); ok {
			entry.UsedBy = providerKeyUsers(cfg)
		}
		if r, ok := held[[2]string{kind, account}]; ok {
			entry.Method = r.Method
			at := r.UpdatedAt
			entry.UpdatedAt = &at
			entry.Locked, entry.Unreadable = o.agentLoginOpenState(r)
		}
		if kind == transcript.AgentClaude {
			entry.NoFolder = strings.TrimSpace(configDir) == ""
			if end, ok := ends[account]; ok {
				switch {
				case entry.Method == model.LoginOAuthToken:
					entry.TokenRetiresAt = &end.RetiresAt
				case entry.Method == "" && !end.RemovedAt.IsZero():
					entry.TokenRemovedAt = &end.RemovedAt
				}
			}
		}
		entry.Runtimes = loginRuntimes(cfg, entry, configDir, probe, agySignedIn)
		for _, r := range entry.Runtimes {
			if r.Active && r.SignedIn {
				entry.TokenRemovedAt = nil
			}
		}
		out = append(out, entry)
	}
	for _, kind := range config.BuiltinAgentKinds() {
		if !cfg.AllowedAgent(kind) {
			continue
		}
		if kind == transcript.AgentClaude {
			accounts, err := o.ClaudeAccountConfigs(ctx)
			if err != nil {
				return nil, err
			}
			var cancel context.CancelFunc
			probe, cancel = limits.ClaudeKeychainProbe(ctx)
			defer cancel()
			for _, account := range accounts {
				add(kind, account.ID, account.Label, account.ConfigDir)
			}
			continue
		}
		_, label, _ := o.loginAccount(ctx, kind, "")
		add(kind, "", label, "")
		if kind == transcript.AgentOpenCode {
			for _, p := range opencodeProviders {
				add(kind, p.ID, p.Label, "")
			}
		}
	}
	// OpenCode Go's key, while Claude Code or Codex may run, whether OpenCode
	// may or not.
	if len(providerKeyUsers(cfg)) > 0 {
		for _, p := range agentProviders {
			add(transcript.AgentOpenCode, p.ID, p.Label, "")
		}
	}
	return out, nil
}

// providerKeyUsers are the agents this instance may run that use a key held
// for a provider's models (agent_providers.go).
func providerKeyUsers(cfg config.Config) []string {
	var out []string
	for _, kind := range []string{transcript.AgentClaude, transcript.AgentCodex} {
		if cfg.AllowedAgent(kind) {
			out = append(out, kind)
		}
	}
	return out
}

// agentLoginOpenState reports whether a held credential cannot be opened:
// locked (the secrets key opens on the operator's next request) or
// unreadable (another key sealed it).
func (o *Orchestrator) agentLoginOpenState(r store.AgentLoginRecord) (locked, unreadable bool) {
	box, err := o.sealer()
	if errors.Is(err, ErrSecretsLocked) {
		return true, false
	}
	if err != nil {
		return false, true
	}
	if _, err := box.Open(r.Sealed); err != nil {
		return false, true
	}
	return false, false
}

// loginRuntimes says where the account's runs sign in in each runtime this
// instance can run agents in: the host always, and the container or the
// agent user when configured. One is active. agySignedIn is the host's
// answer to `agy login --status`, which is read only on the host: the
// container or agent user has no sign-in file check of its own.
func loginRuntimes(cfg config.Config, l model.AgentLogin, configDir string, probe claudeKeychainProbe, agySignedIn bool) []model.AgentLoginRuntime {
	heldOK := l.Method != "" && !l.Locked && !l.Unreadable
	if _, ok := agentProviderKey(l.Kind, l.Account); ok {
		// No runtime has a sign-in of its own for it: without the held key,
		// the provider's models do not start anywhere.
		if l.Method == "" {
			return []model.AgentLoginRuntime{}
		}
		out := []model.AgentLoginRuntime{{Runtime: model.LoginRuntimeHost, Active: !cfg.Container.Enabled && !cfg.AgentUser.Enabled(),
			Source: model.LoginSourcePlatform, SignedIn: heldOK}}
		if cfg.Container.Enabled {
			out = append(out, model.AgentLoginRuntime{Runtime: model.LoginRuntimeContainer, Active: true,
				Source: model.LoginSourcePlatform, SignedIn: heldOK})
		}
		if cfg.AgentUser.Enabled() {
			out = append(out, model.AgentLoginRuntime{Runtime: model.LoginRuntimeAgentUser, Active: true,
				Source: model.LoginSourcePlatform, SignedIn: heldOK})
		}
		return out
	}
	// An OpenCode provider's key: the runtime's OpenCode may store its own,
	// which it uses before the held one.
	provider, isProvider := opencodeProviderFor(l.Account)
	isProvider = isProvider && l.Kind == transcript.AgentOpenCode
	claude := l.Kind == transcript.AgentClaude
	// An added Claude account without a config directory has nothing on the host
	// to sign in with, so no files there may claim it.
	configLessClaude := claude && strings.TrimSpace(configDir) == ""
	token := claude && l.Method == model.LoginOAuthToken
	at := func(runtime string, active bool, files func() (bool, string), shared bool) model.AgentLoginRuntime {
		r := model.AgentLoginRuntime{Runtime: runtime, Active: active}
		if claude {
			r.LoginCommand = claudeLoginCommandIn(cfg, runtime, l.Account, configDir)
		}
		if l.Method != "" {
			r.Source, r.SignedIn = model.LoginSourcePlatform, heldOK
			if isProvider {
				if own, where := files(); own {
					r.Overridden, r.Where = true, where
				}
			}
			if token && !shared {
				r.OwnSignIn, _ = files()
			}
			return r
		}
		r.Source = model.LoginSourceFiles
		r.SignedIn, r.Where = files()
		r.Shared = shared
		return r
	}
	signedIn := func(home string) bool {
		if isProvider {
			return opencodeProviderSignedIn(home, provider.ID)
		}
		return homeSignedIn(home, l.Kind)
	}
	inContainer := cfg.Container.Enabled
	asAgentUser := cfg.AgentUser.Enabled()
	out := []model.AgentLoginRuntime{at(model.LoginRuntimeHost, !inContainer && !asAgentUser, func() (bool, string) {
		if configLessClaude {
			return false, ""
		}
		if claude {
			return claudeSignedIn(configDir, l.Account == DefaultClaudeAccountID, probe), configDir
		}
		home, _ := os.UserHomeDir()
		if isProvider {
			// OpenCode on the host honours the server's XDG_DATA_HOME.
			return opencodeProviderSignedIn("", provider.ID), home
		}
		if l.Kind == transcript.AgentAgy {
			return agySignedIn, home
		}
		return homeSignedIn(home, l.Kind), home
	}, false)}
	// inHome is a container's or the agent user's home: an added Claude account
	// signs in there in its own folder, else it shares the home's sign-in. One
	// without a folder on the host, or whose token Delta Agent deleted, does not
	// share it: its runs fail until it has a folder there.
	inHome := func(runtime, home string) model.AgentLoginRuntime {
		if dir := claudeHomeAccountDir(home, l.Account); claude && dir != "" {
			if isDir(dir) || l.TokenRemovedAt != nil || configLessClaude {
				return at(runtime, true, func() (bool, string) { return claudeSignedIn(dir, false, nil), dir }, false)
			}
		}
		// Only the default account's own sign-in is the home's.
		shared := claude && (!token || l.Account != DefaultClaudeAccountID)
		return at(runtime, true, func() (bool, string) { return signedIn(home), home }, shared)
	}
	if inContainer {
		out = append(out, inHome(model.LoginRuntimeContainer, cfg.Container.Home))
	}
	if asAgentUser {
		out = append(out, inHome(model.LoginRuntimeAgentUser, cfg.AgentUser.HomeView))
	}
	return out
}

// homeSignedIn reports whether home holds kind's credential file.
func homeSignedIn(home, kind string) bool {
	if strings.TrimSpace(home) == "" {
		return false
	}
	in, _ := container.SignedIn(home, kind)
	return in
}

// agyHostSignedIn asks the host's Antigravity CLI whether it is signed in.
// agy keeps its credential in the OS keyring or its own store rather than a
// file Delta Agent reads, so `agy login --status` is the only answer.
func (o *Orchestrator) agyHostSignedIn(ctx context.Context) bool {
	binary := o.agentBinary(transcript.AgentAgy)
	path, err := exec.LookPath(binary)
	if err != nil {
		return false
	}
	run := o.setupRunner
	if run == nil {
		run = agentcheck.ExecRunner("")
	}
	return agentcheck.CheckSignIn(ctx, run, agentcheck.Agy, path).State == agentcheck.SignedIn
}

// SetAgentLogin stores the sign-in of one account, sealed, replacing the one
// it held. Runs that start from then on use it in every runtime.
func (o *Orchestrator) SetAgentLogin(ctx context.Context, in AgentLoginInput) (model.AgentLogin, error) {
	kind := strings.TrimSpace(in.Kind)
	account, label, err := o.loginAccount(ctx, kind, in.Account)
	if err != nil {
		return model.AgentLogin{}, err
	}
	method := strings.TrimSpace(in.Method)
	if kind == transcript.AgentClaude && method == model.LoginOAuthToken {
		return model.AgentLogin{}, errClaudeTokenRefused
	}
	methods := agentLoginMethods(kind, account)
	if len(methods) == 0 {
		return model.AgentLogin{}, fmt.Errorf("%w: Delta Agent cannot hold %s's sign-in yet; sign it in in each runtime", ErrInvalid, label)
	}
	if !slices.Contains(methods, method) {
		return model.AgentLogin{}, fmt.Errorf("%w: method must be one of %s", ErrInvalid, strings.Join(methods, ", "))
	}
	value, err := agentLoginValue(kind, account, method, in.Value)
	if err != nil {
		return model.AgentLogin{}, err
	}
	box, err := o.sealer()
	if err != nil {
		return model.AgentLogin{}, fmt.Errorf("seal sign-in: %w", err)
	}
	sealed, err := box.Seal(value)
	if err != nil {
		return model.AgentLogin{}, fmt.Errorf("seal sign-in: %w", err)
	}
	r, err := o.st.SetAgentLogin(ctx, store.AgentLoginRecord{
		Kind: kind, Account: account, Method: method, Sealed: sealed, UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		return model.AgentLogin{}, err
	}
	o.forgetClaudeTokenEnd(ctx, kind, account)
	o.agentLoginChanged(ctx, "stored", kind, account, method)
	entry := model.AgentLogin{
		Kind: kind, Account: account, Label: label, Methods: methods, Method: r.Method, UpdatedAt: &r.UpdatedAt,
	}
	if _, ok := agentProviderKey(kind, account); ok {
		entry.UsedBy = providerKeyUsers(*o.conf())
	}
	configDir := ""
	if kind == transcript.AgentClaude {
		if acct, err := o.claudeAccount(ctx, account); err == nil {
			configDir = acct.ConfigDir
		}
		entry.NoFolder = configDir == ""
	}
	// A held sign-in takes precedence in every runtime.
	entry.Runtimes = loginRuntimes(*o.conf(), entry, configDir, nil, false)
	return entry, nil
}

// DeleteAgentLogin removes the sign-in held for one account. Its runs sign
// in as they did before, in each runtime on its own.
func (o *Orchestrator) DeleteAgentLogin(ctx context.Context, kind, account string) error {
	kind = strings.TrimSpace(kind)
	account, label, err := o.loginAccount(ctx, kind, account)
	if err != nil {
		return err
	}
	if err := o.st.DeleteAgentLogin(ctx, kind, account); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: Delta Agent holds no sign-in for %s", ErrNotFound, label)
		}
		return err
	}
	if kind == transcript.AgentClaude {
		if err := o.st.EndClaudeToken(ctx, account, time.Now().UTC()); err != nil {
			o.log.Warn("record the removal of a stored Claude token", "account", account, "err", err)
		}
	}
	o.agentLoginChanged(ctx, "removed", kind, account, "")
	return nil
}

// forgetClaudeTokenEnd drops the record of an account's deleted or ending
// token once another sign-in took its place or the account is gone.
func (o *Orchestrator) forgetClaudeTokenEnd(ctx context.Context, kind, account string) {
	if kind != transcript.AgentClaude {
		return
	}
	if err := o.st.ForgetClaudeTokenRetirement(ctx, account); err != nil {
		o.log.Warn("forget the end of a stored Claude token", "account", account, "err", err)
	}
}

// dropAgentLogin removes the sign-in of a Claude account that is being
// removed; a credential must not outlive the account it was given for.
func (o *Orchestrator) dropAgentLogin(ctx context.Context, kind, account string) {
	o.forgetClaudeTokenEnd(ctx, kind, account)
	err := o.st.DeleteAgentLogin(ctx, kind, account)
	if err == nil {
		o.agentLoginChanged(ctx, "removed", kind, account, "")
		return
	}
	if !errors.Is(err, store.ErrNotFound) {
		o.log.Warn("remove the held sign-in of a removed account", "kind", kind, "account", account, "err", err)
	}
}

// agentLoginChanged records a change on the timeline, by agent, account and
// method only, and tells clients.
func (o *Orchestrator) agentLoginChanged(ctx context.Context, action, kind, account, method string) {
	payload := map[string]any{"action": action, "kind": kind}
	if account != "" {
		payload["account"] = account
	}
	if method != "" {
		payload["method"] = method
	}
	o.timeline(ctx, "", "", "agent_login.changed", payload)
	if kind == transcript.AgentOpenCode {
		// A provider's models are listed while Delta Agent holds its key.
		o.forgetAgentModels(kind)
		if _, ok := agentProviderKey(kind, account); ok {
			o.forgetAgentModels(transcript.AgentClaude)
			o.forgetAgentModels(transcript.AgentCodex)
		}
	}
	o.bus.Publish(events.Event{Type: events.AgentLoginUpdated})
}

// HeldClaudeLogins maps each Claude account ("default" or an id) to the
// sign-in Delta Agent holds for it, for the usage reader. The method is
// always present; the opened value is included when this instance's key can
// open it, and omitted otherwise (the collector then says it cannot be
// opened). A read failure answers none.
func (o *Orchestrator) HeldClaudeLogins() map[string]limits.HeldLogin {
	stored, err := o.st.ListAgentLogins(context.Background())
	if err != nil {
		return nil
	}
	box, boxErr := o.sealer()
	out := map[string]limits.HeldLogin{}
	for _, r := range stored {
		if r.Kind != transcript.AgentClaude {
			continue
		}
		login := limits.HeldLogin{Method: r.Method}
		if boxErr == nil {
			if value, err := box.Open(r.Sealed); err == nil {
				login.Value = value
			}
		}
		out[r.Account] = login
	}
	return out
}

// heldLoginValues opens every held credential for the masker. One that
// cannot be opened is skipped; its shape is still masked (sk-ant-…).
func (o *Orchestrator) heldLoginValues(ctx context.Context) []maskedValue {
	stored, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		o.log.Warn("mask secrets: agent sign-ins", "err", err)
		return nil
	}
	if len(stored) == 0 {
		return nil
	}
	box, err := o.sealer()
	if err != nil {
		return nil
	}
	out := make([]maskedValue, 0, len(stored))
	for _, r := range stored {
		v, err := box.Open(r.Sealed)
		if err != nil {
			continue
		}
		out = append(out, maskedValue{v, "[sign-in " + r.Kind + "]"})
	}
	return out
}

// runLogin is what a held sign-in adds to one run.
type runLogin struct {
	method string
	// providers are the OpenCode providers whose keys the run gets.
	providers []string
	// env is set in the workspace environment, by value; only the names
	// travel further (DELTA_AGENT_AGENT_ENV).
	env map[string]string
	// settings are top-level keys merged into Claude Code's --settings.
	settings map[string]any
	// opencodeOnly is set for an OpenCode run's provider keys when they
	// carry no Claude account's sign-in (runClaudeAgentLogin).
	opencodeOnly bool
}

// signsInAccount reports whether the run's sign-in stands for its agent
// account: any held sign-in except an OpenCode run's provider keys alone.
func (l *runLogin) signsInAccount() bool {
	return l != nil && !l.opencodeOnly
}

// runAgentLogin resolves the sign-in Delta Agent holds for the account task
// runs on, or nil when it holds none (the run signs in as before). A held
// sign-in that cannot be opened fails the start: falling back to the
// runtime's own sign-in would run the task on another account, or on none.
func (o *Orchestrator) runAgentLogin(ctx context.Context, task model.Task, run model.Run) (*runLogin, error) {
	if _, custom := o.conf().CustomAgent(run.AgentKind); custom {
		return nil, nil
	}
	if p, id, ok := agentProviderModel(run.AgentKind, task.AgentModel); ok {
		// Another subscription's model: its key, never the agent's own
		// sign-in (agent_providers.go).
		return o.runProviderLogin(ctx, run.AgentKind, p, id)
	}
	t := task
	t.AgentKind = run.AgentKind
	if run.AgentKind == transcript.AgentOpenCode {
		login, err := o.runOpenCodeLogins(ctx, t)
		if err != nil || !opencodeOnClaudeAgent(t.AgentKind, t.AgentModel) {
			return login, err
		}
		return o.runClaudeAgentLogin(ctx, t, login)
	}
	if run.AgentKind != transcript.AgentClaude {
		return nil, nil
	}
	return o.heldClaudeLogin(ctx, t)
}

// heldClaudeLogin resolves the sign-in Delta Agent holds for the Claude account
// task runs on, or nil when it holds none. An added Claude account without a
// config directory would run on the default ~/.claude files, so without a
// stored sign-in it runs only where it has a folder of its own
// (claude_home_accounts.go).
func (o *Orchestrator) heldClaudeLogin(ctx context.Context, task model.Task) (*runLogin, error) {
	kind, account := transcript.AgentClaude, claudeAccountID(task)
	r, err := o.st.GetAgentLogin(ctx, kind, account)
	if errors.Is(err, store.ErrNotFound) {
		if account != "" && account != DefaultClaudeAccountID && strings.TrimSpace(task.AgentConfigDir) == "" {
			if h, err := o.hostFor(task.RunnerID); err == nil {
				if dir, err := o.claudeHomeAccount(ctx, h, account); err == nil && dir != "" {
					return nil, nil
				}
			}
			if o.agentReadHome() != "" {
				return nil, fmt.Errorf("Claude account %s has no config directory and no stored sign-in: run `%s` where this task runs, "+
					"or store an API key under Settings › Subscriptions › Advanced", account, claudeLoginCommand(*o.conf(), account, ""))
			}
			return nil, fmt.Errorf("Claude account %s has no config directory and no stored sign-in: give it a folder that "+
				"Claude Code is signed in to, or store an API key, under Settings › Subscriptions", account)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the sign-in Delta Agent holds: %w", err)
	}
	if r.Method == model.LoginOAuthToken {
		if err := o.claudeTokenOnRunner(ctx, task.RunnerID, account); err != nil {
			return nil, err
		}
	}
	box, err := o.sealer()
	if errors.Is(err, ErrSecretsLocked) {
		return nil, fmt.Errorf("the sign-in Delta Agent holds for this account cannot be opened: %w; "+
			"open Delta Agent with the operator's token, then start the task again", ErrSecretsLocked)
	}
	if err != nil {
		return nil, fmt.Errorf("the sign-in Delta Agent holds for this account: %w", err)
	}
	value, err := box.Open(r.Sealed)
	if err != nil {
		return nil, errors.New("the sign-in Delta Agent holds for this account cannot be opened with this secrets key: " +
			"enter it again under Settings › Subscriptions › Advanced")
	}
	switch {
	case kind == transcript.AgentClaude && r.Method == model.LoginOAuthToken:
		return &runLogin{method: r.Method, env: map[string]string{envClaudeOAuthToken: value}}, nil
	case kind == transcript.AgentClaude && r.Method == model.LoginAPIKey:
		return &runLogin{
			method:   r.Method,
			env:      map[string]string{envClaudeAPIKey: value},
			settings: map[string]any{"apiKeyHelper": claudeAPIKeyHelper},
		}, nil
	}
	return nil, fmt.Errorf("the sign-in Delta Agent holds for this account has an unknown method %q; enter it again under Settings › Subscriptions › Advanced", r.Method)
}

// runClaudeAgentLogin adds to login, the keys Delta Agent holds for OpenCode's
// providers (nil for none), what an OpenCode run on Claude Agent needs: the
// sign-in Delta Agent holds for the task's Claude account, which the Claude Code
// OpenCode starts takes from the run's environment (opencode_providers.go): an
// API key as ANTHROPIC_API_KEY, which it uses before a sign-in in its config
// directory. Without a held one, Claude Code signs in from the account's config
// directory as a Claude run does; a config-less account has none and fails to
// start. A run whose OpenCode has no Claude Agent connection (checked on this
// machine, and on runners supporting opencode-credential-1) fails: falling back
// would run the task on another sign-in.
func (o *Orchestrator) runClaudeAgentLogin(ctx context.Context, task model.Task, login *runLogin) (*runLogin, error) {
	if where, ok := o.claudeAgentConnected(ctx, task.RunnerID); !ok {
		return nil, fmt.Errorf("OpenCode in %s has no Claude Agent connection, so it offers no %s/<model> model: "+
			"run `opencode auth login` there and choose Claude Agent (in a container, `delta-agent container login opencode`)",
			where, opencodeClaudeAgent.ID)
	}
	held, err := o.heldClaudeLogin(ctx, task)
	if err != nil || held == nil {
		return login, err
	}
	if held.method == model.LoginAPIKey {
		held = &runLogin{method: held.method, env: map[string]string{envAnthropicAPIKey: held.env[envClaudeAPIKey]}}
	}
	if login == nil {
		return held, nil
	}
	// One run, two kinds of held sign-in: the Claude account's names the
	// method, and the providers' keys are listed beside it.
	login.method = held.method
	login.opencodeOnly = false
	for k, v := range held.env {
		login.env[k] = v
	}
	return login, nil
}

// withClaudeSettings merges extra into the run's --settings value, or adds
// one: Delta Agent passes a mode's settings the same way (permissions.go), and
// one JSON object keeps both whatever Claude Code does with a repeated flag.
func withClaudeSettings(args []string, extra map[string]any) ([]string, error) {
	if len(extra) == 0 {
		return args, nil
	}
	out := slices.Clone(args)
	for i := len(out) - 2; i >= 0; i-- {
		if out[i] != "--settings" {
			continue
		}
		var merged map[string]any
		if err := json.Unmarshal([]byte(out[i+1]), &merged); err != nil || merged == nil {
			return nil, fmt.Errorf("the run's --settings is not a JSON object")
		}
		for k, v := range extra {
			merged[k] = v
		}
		raw, err := json.Marshal(merged)
		if err != nil {
			return nil, err
		}
		out[i+1] = string(raw)
		return out, nil
	}
	raw, err := json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	return append(out, "--settings", string(raw)), nil
}

// claudeRunConfigFile is the global config file a Claude run reads: in its
// CLAUDE_CONFIG_DIR, else in the home it runs with (the container home, the
// agent user's home through its view, the server's own home).
func (o *Orchestrator) claudeRunConfigFile(env map[string]string) string {
	if dir := strings.TrimSpace(env[claudeConfigDirEnvName]); dir != "" {
		return filepath.Join(o.claudeEnvDirOn(nil, dir), claudeGlobalConfigName)
	}
	if home := o.agentReadHome(); home != "" {
		return filepath.Join(home, claudeGlobalConfigName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, claudeGlobalConfigName)
}

// seedClaudeOnboarding marks Claude Code's first-run screens (the theme
// picker) as done in path, so a home that never ran Claude Code starts a
// run signed in by Delta Agent without stopping there. It writes only when the
// flag is missing: the file is created owner-only, or rewritten through a
// temporary file with its other keys kept. A file that is not a JSON object
// is left alone.
func seedClaudeOnboarding(path string) error {
	if path == "" {
		return nil
	}
	doc := map[string]any{}
	mode := os.FileMode(0o600)
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
			return fmt.Errorf("%s is not a JSON object; left as it is", path)
		}
		if done, _ := doc["hasCompletedOnboarding"].(bool); done {
			return nil
		}
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode().Perm()
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return err
	}
	doc["hasCompletedOnboarding"] = true
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".claude.json.platform-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// claudeRunConfigFileOn is claudeRunConfigFile on the machine h: on a
// runner, the home a Claude run reads its config from is the runner's
// (its agent user's view or container home under the runner's data
// directory, else the runner's own home).
func (o *Orchestrator) claudeRunConfigFileOn(h *host, env map[string]string) string {
	if h == nil || !h.remote() {
		return o.claudeRunConfigFile(env)
	}
	if dir := strings.TrimSpace(env[claudeConfigDirEnvName]); dir != "" {
		return filepath.Join(o.claudeEnvDirOn(h, dir), claudeGlobalConfigName)
	}
	if home := h.rebase(o.agentReadHome()); home != "" {
		return filepath.Join(home, claudeGlobalConfigName)
	}
	home, err := h.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, claudeGlobalConfigName)
}

// claudeConfigMax bounds the .claude.json read to seed it on a runner.
const claudeConfigMax = 32 << 20

// seedClaudeOnboardingOn is seedClaudeOnboarding on the machine h.
func (o *Orchestrator) seedClaudeOnboardingOn(ctx context.Context, h *host, path string) error {
	if h == nil || !h.remote() {
		return seedClaudeOnboarding(path)
	}
	if path == "" {
		return nil
	}
	doc := map[string]any{}
	mode := os.FileMode(0o600)
	raw, err := h.readFile(ctx, path, claudeConfigMax)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
			return fmt.Errorf("%s is not a JSON object; left as it is", path)
		}
		if done, _ := doc["hasCompletedOnboarding"].(bool); done {
			return nil
		}
		if st, err := h.stat(ctx, path); err == nil && st.exists {
			mode = st.mode.Perm()
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return err
	}
	doc["hasCompletedOnboarding"] = true
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return h.writeFile(ctx, path, append(out, '\n'), mode)
}
