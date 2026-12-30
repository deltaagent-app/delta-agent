package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Claude Code and Codex on another subscription's models.
//
// A task picks an agent and a model, and the model may come from a provider
// other than the agent's own: Claude Code and Codex can run OpenCode Go's
// models, on the Go plan's API key, which Delta Agent holds. OpenCode Go
// (opencode.ai/docs/console/go, read 18 Dec 2026) names Claude Code and
// Codex among the clients it validated, serves every text model through
// Anthropic's Messages API and OpenAI's Responses API (translating where a
// model's own API is another one), and routes by a session header it
// requires, which it takes from both agents' own (X-Claude-Code-Session-Id,
// Codex's session-id). The model is written opencode-go/<model>, as OpenCode
// writes it.
//
// Verified against Claude Code 2.1.353 and Codex 0.178 with a capture
// server:
//
//   - Claude Code takes ANTHROPIC_BASE_URL and sends ANTHROPIC_AUTH_TOKEN as
//     a Bearer token before any Claude sign-in (CLAUDE_CODE_OAUTH_TOKEN, the
//     config directory's .credentials.json), and its TUI asks nothing about
//     it. It also sends an ANTHROPIC_API_KEY from its environment, and the
//     key of an apiKeyHelper in any settings file, as x-api-key beside the
//     token. The run therefore blanks those variables and its --settings
//     sets an empty apiKeyHelper, so no Anthropic credential reaches
//     OpenCode's server. An ANTHROPIC_API_KEY a shell rc file exports in the
//     pane is beyond reach. Claude Code's background and subagent calls ask
//     for its aliases' models; the ANTHROPIC_DEFAULT_*_MODEL variables and
//     CLAUDE_CODE_SUBAGENT_MODEL pin those to the task's model.
//   - Codex takes a provider defined on its command line
//     (-c model_providers.<id>={…}, wire_api "responses"), sends the key from
//     the variable its env_key names, and sends no ChatGPT sign-in to it. Its
//     TUI needs no sign-in of its own then, and Delta Agent's --no-daemon keeps
//     the session in the pane, whose environment holds the key.
//
// A Claude account's sign-in, held or local, never goes to such a run: it
// signs in with the Go key only, and its start fails while Delta Agent holds
// none. The key is an agent_login of kind opencode whose account is
// opencode-go. OpenCode's own runs keep their own sign-in, since OpenCode
// uses a credential it stores before any variable (opencode_providers.go).
// The work counts against the Go plan: its billing and its queue holds are
// OpenCode's (planAccount).
//
// Each app's menu offers its own models only, until a person switches the
// others on for it ([agents] other_models, OffersOtherModels). The switch
// decides what menus and the automatic choice offer; work that already names
// such a model keeps running while the key is held.
//
// Plans do not travel the other way. Anthropic permits a Claude plan's
// sign-in in Claude Code itself only (code.claude.com/docs/en/
// legal-and-compliance), and OpenAI names no client but its own for a
// ChatGPT plan, beside the ChatGPT sign-in OpenCode has built in
// (opencodeSignInProviders). Delta Agent proxies neither.

// agentProvider is a model provider whose models Claude Code and Codex can
// run on a key Delta Agent holds.
type agentProvider struct {
	// ID is the provider's model prefix (opencode-go/<model>) and the
	// account its key is held under, with kind opencode.
	ID string
	// Label names the provider for people.
	Label string
	// AnthropicURL is Claude Code's ANTHROPIC_BASE_URL: Claude Code posts to
	// <url>/v1/messages.
	AnthropicURL string
	// ResponsesURL is the base_url of Codex's provider: Codex posts to
	// <url>/responses.
	ResponsesURL string
	// ModelsURL lists the provider's models, without a key.
	ModelsURL string
	// CodexID names the provider in Codex's config. It is Delta Agent's own, so
	// a provider of the same name in the operator's config.toml is not
	// replaced.
	CodexID string
	// KeyEnv is the variable a Codex run reads the key from (env_key).
	KeyEnv string
}

// openCodeGo is OpenCode Go, OpenCode's subscription.
var openCodeGo = agentProvider{
	ID:           opencodeModelProvider,
	Label:        "OpenCode Go",
	AnthropicURL: "https://opencode.ai/inference/go/anthropic",
	ResponsesURL: "https://opencode.ai/inference/go/openai/v1",
	ModelsURL:    "https://opencode.ai/inference/go/v1/models",
	CodexID:      "platform-opencode-go",
	KeyEnv:       "DELTA_AGENT_OPENCODE_GO_KEY",
}

// agentProviders are the providers Claude Code and Codex can run models of.
var agentProviders = []agentProvider{openCodeGo}

// Variables a Claude run on a provider's model gets (agent_providers.go).
const (
	envAnthropicBaseURL   = "ANTHROPIC_BASE_URL"
	envAnthropicAuthToken = "ANTHROPIC_AUTH_TOKEN"
	envAnthropicAPIKey    = "ANTHROPIC_API_KEY"
)

// claudeModelPins are Claude Code's variables for the models behind its
// aliases and its subagents. A run on a provider's model sets each to that
// model, so no call asks the provider for a Claude model.
var claudeModelPins = []string{
	"ANTHROPIC_DEFAULT_FABLE_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"CLAUDE_CODE_SUBAGENT_MODEL",
}

// providerCatalogTimeout bounds one read of a provider's model list.
const providerCatalogTimeout = 15 * time.Second

// agentProviderFor returns the provider whose id is id.
func agentProviderFor(id string) (agentProvider, bool) {
	for _, p := range agentProviders {
		if p.ID == id {
			return p, true
		}
	}
	return agentProvider{}, false
}

// agentProviderKey reports whether an agent_login of kind and account is a
// provider key held for Claude Code and Codex, and which provider's.
func agentProviderKey(kind, account string) (agentProvider, bool) {
	if kind != transcript.AgentOpenCode {
		return agentProvider{}, false
	}
	return agentProviderFor(account)
}

// runsProviderModels reports whether kind can run a provider's models.
func runsProviderModels(kind string) bool {
	return kind == transcript.AgentClaude || kind == transcript.AgentCodex
}

// agentProviderModel splits a Claude or Codex model id that names a
// provider's model ("opencode-go/deepseek-v4-pro") into the provider and the
// provider's own id. Any other id, and any other agent's, is not one.
func agentProviderModel(kind, mdl string) (agentProvider, string, bool) {
	if !runsProviderModels(kind) {
		return agentProvider{}, "", false
	}
	prefix, id, ok := strings.Cut(strings.TrimSpace(mdl), "/")
	if !ok || id == "" {
		return agentProvider{}, "", false
	}
	p, ok := agentProviderFor(prefix)
	if !ok {
		return agentProvider{}, "", false
	}
	return p, id, true
}

// planAccount is the account whose plan a task's work counts against: the
// plan that pays for the task's model. A Claude or Codex task on a provider's
// model spends that provider's plan (OpenCode Go is OpenCode's own account);
// an OpenCode task on Claude Agent spends the task's Claude account, whose
// Claude Code signs in to it (opencode_providers.go). An OpenCode task spends
// the plan of the provider its model names: OpenCode Go is OpenCode's own
// account, Mistral and Google are OpenCode's held-key accounts, and OpenAI's
// built-in ChatGPT sign-in is the ChatGPT plan, Codex's account. Any other
// task spends its own account (usageAccount). Billing and the queue's
// plan-usage holds use it; the task's Claude account still chooses its config
// directory.
func planAccount(task model.Task) (kind, account string) {
	if _, _, ok := agentProviderModel(task.AgentKind, task.AgentModel); ok {
		return transcript.AgentOpenCode, ""
	}
	if opencodeOnClaudeAgent(task.AgentKind, task.AgentModel) {
		return transcript.AgentClaude, claudeAccountID(task)
	}
	if task.AgentKind == transcript.AgentOpenCode {
		if provider, _, ok := splitOpenCodeModel(task.AgentModel); ok {
			switch provider {
			case opencodeModelProvider:
				return transcript.AgentOpenCode, ""
			case "openai":
				if _, ok := opencodeSignInFor(provider); ok {
					return transcript.AgentCodex, ""
				}
			default:
				if _, ok := opencodeProviderFor(provider); ok {
					return transcript.AgentOpenCode, provider
				}
			}
		}
	}
	return usageAccount(task)
}

// planName names the plan a usage hold or billing row belongs to. Claude
// keeps its account wording ("claude" or "claude account <id>"); the other
// plans are named after what pays: ChatGPT (Codex and OpenCode's OpenAI
// sign-in), OpenCode Go, Mistral, Google Gemini and Antigravity CLI.
func planName(kind, account string) string {
	switch kind {
	case transcript.AgentClaude:
		if account != "" {
			return fmt.Sprintf("%s account %s", kind, account)
		}
		return kind
	case transcript.AgentCodex:
		if account == "" {
			return "ChatGPT"
		}
	case transcript.AgentOpenCode:
		if account == "" {
			return openCodeGo.Label
		}
		if provider, ok := opencodeProviderFor(account); ok {
			return provider.Label
		}
	case transcript.AgentAgy:
		if account == "" {
			return "Antigravity CLI"
		}
	}
	if account != "" {
		return fmt.Sprintf("%s account %s", kind, account)
	}
	return kind
}

// pricingProviderForTask is the models.dev provider whose list prices a task's
// agent log is priced from when the agent is not billed by its own provider:
// Go's provider id for Claude Code and Codex on opencode-go/<model>. Empty
// prices from the agent's own provider.
func pricingProviderForTask(task model.Task) string {
	if p, _, ok := agentProviderModel(task.AgentKind, task.AgentModel); ok {
		return p.ID
	}
	return ""
}

// pricingProviderForTaskRun is pricingProviderForTask with the run's agent
// kind: a run's log belongs to the agent that ran it, whatever the task is
// now.
func pricingProviderForTaskRun(task model.Task, run model.Run) string {
	if run.AgentKind != "" {
		task.AgentKind = run.AgentKind
	}
	return pricingProviderForTask(task)
}

// pricingProviderForRun reads the run's task to find the provider its model
// is priced from; "" when the task cannot be read.
func pricingProviderForRun(ctx context.Context, st *store.Store, run model.Run) string {
	if st == nil {
		return ""
	}
	task, err := st.GetTask(ctx, run.TaskID)
	if err != nil || task == nil {
		return ""
	}
	return pricingProviderForTaskRun(*task, run)
}

// runProviderLogin is the sign-in of a kind run whose task chose a
// provider's model mdl (the provider's own id): the provider's key Delta Agent
// holds, and nothing of the agent's own. Without a held key the start fails.
func (o *Orchestrator) runProviderLogin(ctx context.Context, kind string, p agentProvider, mdl string) (*runLogin, error) {
	// mdl goes into the run's environment for every alias.
	if err := refuseUnresolvedModel(mdl); err != nil {
		return nil, err
	}
	r, err := o.st.GetAgentLogin(ctx, transcript.AgentOpenCode, p.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("the task runs %s/%s and Delta Agent holds no %s API key: store one under Settings › Subscriptions › Advanced › Other models",
			p.ID, mdl, p.Label)
	}
	if err != nil {
		return nil, fmt.Errorf("read the %s key Delta Agent holds: %w", p.Label, err)
	}
	if r.Method != model.LoginAPIKey {
		return nil, fmt.Errorf("the %s sign-in Delta Agent holds has an unknown method %q; enter it again under Settings › Subscriptions › Advanced", p.Label, r.Method)
	}
	box, err := o.sealer()
	if errors.Is(err, ErrSecretsLocked) {
		return nil, fmt.Errorf("the %s API key Delta Agent holds cannot be opened: %w; "+
			"open Delta Agent with the operator's token, then start the task again", p.Label, ErrSecretsLocked)
	}
	if err != nil {
		return nil, fmt.Errorf("the %s API key Delta Agent holds: %w", p.Label, err)
	}
	value, err := box.Open(r.Sealed)
	if err != nil {
		return nil, fmt.Errorf("the %s API key Delta Agent holds cannot be opened with this secrets key: "+
			"enter it again under Settings › Subscriptions › Advanced", p.Label)
	}
	return providerLogin(kind, p, mdl, value), nil
}

// providerLogin is what a held provider key adds to a kind run on the
// provider's model mdl.
func providerLogin(kind string, p agentProvider, mdl, key string) *runLogin {
	login := &runLogin{method: model.LoginAPIKey, providers: []string{p.ID}, env: map[string]string{}}
	switch kind {
	case transcript.AgentClaude:
		login.env[envAnthropicBaseURL] = p.AnthropicURL
		login.env[envAnthropicAuthToken] = key
		// Claude Code would send these beside the token: an Anthropic key
		// as x-api-key, and nothing else of a Claude sign-in may reach the
		// provider either.
		login.env[envAnthropicAPIKey] = ""
		login.env[envClaudeOAuthToken] = ""
		login.env[envClaudeAPIKey] = ""
		for _, name := range claudeModelPins {
			login.env[name] = mdl
		}
		// An apiKeyHelper in the operator's or the project's settings would
		// add an Anthropic key too; the run's own --settings comes first.
		login.settings = map[string]any{"apiKeyHelper": ""}
	case transcript.AgentCodex:
		login.env[p.KeyEnv] = key
	}
	return login
}

// codexProviderArgs define p as Codex's provider for the run, on the command
// line: Codex parses -c values as TOML. The key travels by its variable's
// name only.
func codexProviderArgs(p agentProvider) []string {
	table := fmt.Sprintf("{name=%s,base_url=%s,env_key=%s,wire_api=%s}",
		tomlString(p.Label), tomlString(p.ResponsesURL), tomlString(p.KeyEnv), tomlString("responses"))
	return []string{
		"-c", "model_provider=" + tomlString(p.CodexID),
		"-c", "model_providers." + p.CodexID + "=" + table,
	}
}

// providerModel is one model of a provider's list (OpenCode Go's
// /v1/models).
type providerModel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Family string `json:"family"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Limit  struct {
		Context int64 `json:"context"`
	} `json:"limit"`
	Capabilities struct {
		Tools struct {
			Supported bool `json:"supported"`
		} `json:"tools"`
		Reasoning struct {
			Supported bool     `json:"supported"`
			Effort    []string `json:"effort"`
		} `json:"reasoning"`
	} `json:"capabilities"`
}

// usable reports whether an agent can work with the model: a chat model
// that calls tools. OpenCode's own menu lists the same ones.
func (m providerModel) usable() bool {
	return m.ID != "" && m.Type == "chat" && m.Capabilities.Tools.Supported && m.Status != "deprecated"
}

// providerCatalogFunc reads a provider's model list.
type providerCatalogFunc func(ctx context.Context, url string) ([]byte, error)

// fetchProviderCatalog is the production providerCatalogFunc: a GET, without
// a key, through the outbound policy.
func (o *Orchestrator) fetchProviderCatalog(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, providerCatalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: providerCatalogTimeout, Transport: OutboundTransport{Offline: o.Offline}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// providerModels lists p's models an agent can work with, cached like the
// agents' own lists.
func (o *Orchestrator) providerModels(ctx context.Context, p agentProvider) ([]providerModel, error) {
	key := "provider\x00" + p.ID
	o.models.mu.Lock()
	if e, ok := o.models.providers[key]; ok && time.Since(e.at) < agentModelsTTL {
		o.models.mu.Unlock()
		return e.models, nil
	}
	o.models.mu.Unlock()
	fetch := o.providerCatalog
	if fetch == nil {
		fetch = o.fetchProviderCatalog
	}
	raw, err := fetch(ctx, p.ModelsURL)
	if err != nil {
		return nil, fmt.Errorf("list %s models: %w", p.Label, err)
	}
	var res struct {
		Data []providerModel `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("list %s models: %w", p.Label, err)
	}
	out := make([]providerModel, 0, len(res.Data))
	for _, m := range res.Data {
		if m.usable() {
			out = append(out, m)
		}
	}
	o.models.mu.Lock()
	if o.models.providers == nil {
		o.models.providers = make(map[string]providerModelsEntry)
	}
	o.models.providers[key] = providerModelsEntry{at: time.Now(), models: out}
	o.models.mu.Unlock()
	return out, nil
}

// providerModelOptions are p's models as kind's model menu offers them:
// prefixed ids, and the effort levels kind can pass on.
func (o *Orchestrator) providerModelOptions(kind string, p agentProvider, models []providerModel) []AgentModelOption {
	out := make([]AgentModelOption, 0, len(models))
	for _, m := range models {
		opt := AgentModelOption{ID: p.ID + "/" + m.ID, Label: m.Name, Plan: p.Label}
		if known, ok := o.catalog().Derive(modelcatalog.Listed{ID: m.ID, Name: m.Name, Family: m.Family, Status: m.Status}); ok {
			opt.Family, opt.Version = known.Family, known.Version
		}
		if m.Capabilities.Reasoning.Supported {
			for _, level := range m.Capabilities.Reasoning.Effort {
				// `claude --effort` takes its own levels only.
				if kind == transcript.AgentClaude && !slices.Contains(claudeEfforts, level) {
					continue
				}
				opt.Efforts = append(opt.Efforts, level)
			}
		}
		out = append(out, opt)
	}
	return out
}

// heldAgentProviders lists the providers Delta Agent holds a key for. A read
// failure answers none.
func (o *Orchestrator) heldAgentProviders(ctx context.Context) []agentProvider {
	stored, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		return nil
	}
	var out []agentProvider
	for _, r := range stored {
		if p, ok := agentProviderKey(r.Kind, r.Account); ok {
			out = append(out, p)
		}
	}
	return out
}

// addProviderModels appends the models of every provider Delta Agent holds a
// key for to kind's menu. A list that cannot be read is a soft error, as
// the agent's own discovery failures are.
func (o *Orchestrator) addProviderModels(ctx context.Context, kind string, out *AgentModels) {
	for _, p := range o.heldAgentProviders(ctx) {
		models, err := o.providerModels(ctx, p)
		if err != nil {
			if out.Error == "" {
				out.Error = err.Error()
			}
			continue
		}
		out.Models = append(out.Models, o.providerModelOptions(kind, p, models)...)
	}
}

// providerModelWindow is the context window p lists for its model id, or 0
// when the list cannot be read or does not name it. Codex knows no metadata
// for a provider's model and falls back to a default window; Claude Code
// assumes 1M tokens. Every OpenCode Go model's window (500k and up on 18
// Dec 2026) is above Delta Agent's compaction ceiling, which therefore needs
// no cap.
func (o *Orchestrator) providerModelWindow(ctx context.Context, p agentProvider, id string) int64 {
	models, err := o.providerModels(ctx, p)
	if err != nil {
		o.log.Warn("provider model window", "provider", p.ID, "err", err)
		return 0
	}
	for _, m := range models {
		if m.ID == id {
			return m.Limit.Context
		}
	}
	return 0
}
