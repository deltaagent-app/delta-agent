package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// OpenCode reaches models through providers, each with a sign-in of its own:
// OpenCode Go through OpenCode's own account, Mistral and Google through an
// API key. Delta Agent can hold the API key of a provider listed here and give
// it to every OpenCode run, wherever it runs, as an AgentLogin of kind
// opencode whose account is the provider's id. OpenCode's own sign-in
// (account "") stays per runtime.
//
// Mistral: a Pro or Team plan (mistral.ai/pricing) includes two monthly
// allowances, one for Vibe and one for the API. Mistral counts calls from
// third-party coding tools such as OpenCode against the API allowance, and
// past it against pay-as-you-go credits when the plan allows them
// (docs.mistral.ai/admin/billing-usage, read 18 Dec 2026). The key is an
// ordinary one from Mistral Studio (console.mistral.ai › API keys): keys are
// not scoped to plans, and each uses its organization's plan. OpenCode's
// built-in mistral provider reads it from MISTRAL_API_KEY. Delta Agent does not
// imitate the Vibe client to draw on the Vibe allowance instead.
//
// Google: a Google AI Pro or Ultra plan includes monthly Gemini API credits
// for the plan's primary subscriber, applied to one Cloud Billing account and
// spent by that account's paid Gemini API keys in any application, once a
// prepaid account holds a balance (aistudio.google.com/docs/google-ai-plans,
// read 18 Dec 2026). That key is the plan's only route into OpenCode that
// Delta Agent can hold: since 18 June 2026 the plans no longer sign in to Gemini
// CLI, Antigravity's terms bar its OAuth tokens in other tools, and the
// Ultra plan's own sign-in for listed apps, OpenCode among them, is a sign-in
// OpenCode stores itself. The key comes from Google AI Studio
// (aistudio.google.com › Get API key). OpenCode's built-in google provider
// reads it from GOOGLE_GENERATIVE_AI_API_KEY and sends it as x-goog-api-key
// to generativelanguage.googleapis.com, for the task's model and, on a
// Gemini model, for OpenCode's own small calls such as the session title
// (verified against OpenCode 2.3.0 with a capture server).
//
// OpenCode uses a credential it stores itself (`opencode auth login`) before
// the provider's variable, even an inactive one, and before an apiKey in its
// config (verified against OpenCode 2.3.0). A runtime whose OpenCode stores
// its own credential for a provider would run the task on that one, so
// Settings shows it, and a run whose task chose that provider's model fails
// to start there rather than run on another sign-in (runOpenCodeLogins).
// While Delta Agent holds no key for a provider, a task may still pick its
// models and runs on OpenCode's own sign-in, as for opencodeSignInProviders.

// opencodeProvider is a model provider whose API key Delta Agent can hold for
// OpenCode.
type opencodeProvider struct {
	// ID is OpenCode's provider id, the prefix of its models
	// (mistral/<model>).
	ID string
	// Label names the provider for people.
	Label string
	// Env is the variable OpenCode's built-in provider reads the key from.
	Env string
}

// opencodeProviders are the providers Delta Agent can hold a key for.
var opencodeProviders = []opencodeProvider{
	{ID: "mistral", Label: "Mistral", Env: "MISTRAL_API_KEY"},
	{ID: "google", Label: "Google Gemini", Env: "GOOGLE_GENERATIVE_AI_API_KEY"},
}

// opencodeProviderFor returns the provider whose id is id.
func opencodeProviderFor(id string) (opencodeProvider, bool) {
	for _, p := range opencodeProviders {
		if p.ID == id {
			return p, true
		}
	}
	return opencodeProvider{}, false
}

// opencodeSignInFor returns the sign-in provider whose id is id.
func opencodeSignInFor(id string) (opencodeProvider, bool) {
	for _, p := range opencodeSignInProviders {
		if p.ID == id {
			return p, true
		}
	}
	return opencodeProvider{}, false
}

// opencodeProviderIDs lists the providers' ids.
func opencodeProviderIDs() []string {
	out := make([]string, 0, len(opencodeProviders))
	for _, p := range opencodeProviders {
		out = append(out, p.ID)
	}
	return out
}

// opencodeSignInProviders are providers OpenCode signs in to itself, in
// each runtime, whose models a task may pick too. OpenAI: OpenCode's
// built-in "ChatGPT Plus/Pro" sign-in (`opencode auth login`, then OpenAI)
// runs OpenAI's models on a ChatGPT plan, the plan Codex uses. Delta Agent
// cannot hold that sign-in: like Codex's, its refresh token rotates. The
// models are listed while the runtime's OpenCode is signed in.
var opencodeSignInProviders = []opencodeProvider{
	{ID: "openai", Label: "OpenAI"},
}

// opencodeModelProviders are the OpenCode providers a task may pick a model
// from: OpenCode Go, the providers Delta Agent can hold a key for, those
// OpenCode signs in to itself, and Claude Agent. Other providers configured
// in OpenCode are neither listed nor accepted.
func opencodeModelProviders() []string {
	out := append([]string{opencodeModelProvider}, opencodeProviderIDs()...)
	for _, p := range opencodeSignInProviders {
		out = append(out, p.ID)
	}
	return append(out, opencodeClaudeAgent.ID)
}

// Claude Agent: a Claude plan in OpenCode.
//
// OpenCode's Claude Agent provider (claude-agent/<model>, OpenCode 2.3) runs
// the Claude Code installed where OpenCode runs, through the Claude Agent
// SDK, so every request still comes from Claude Code itself on the
// account it is signed in to: the one way Anthropic's terms let a Claude
// plan be used (code.claude.com/docs/en/legal-and-compliance). Verified
// against OpenCode 2.3.0 and Claude Code 2.1.353:
//
//   - OpenCode spawns `claude` from OPENCODE_CLAUDE_PATH or its PATH, with its
//     own environment, so Claude Code takes CLAUDE_CONFIG_DIR from the run's
//     pane and signs in from that folder. The provider passes no apiKeyHelper or
//     settings file (no setting sources), so a held API key goes in
//     ANTHROPIC_API_KEY (runClaudeAgentLogin): it was sent as x-api-key, before
//     a sign-in in the folder, and asked nothing (OpenCode 2.7.0, Claude Code
//     2.1.358). An empty folder without one answers "Not logged in".
//   - The first start in a home that never listed its models can answer "Model
//     unavailable": OpenCode asks Claude Code for the list in the background.
//   - Claude Code's own tools are off (tools: []): OpenCode hands it its tools
//     as an MCP server and lets it call only those, without asking
//     (permissionMode dontAsk). Every tool call is OpenCode's, under the
//     task's OPENCODE_CONFIG_CONTENT rules: a denied tool is not offered and
//     an "ask" raises OpenCode's own permission request. Delta Agent's mode
//     mapping and dialog parsing apply unchanged.
//   - OpenCode lists the models (opus, fable, sonnet, haiku, each with the
//     variants low to max) only while it has a Claude Agent connection,
//     which `opencode auth login` (or /connect) › Claude Agent makes. The
//     connection is a credential row holding no secret, in each runtime's
//     OpenCode, so a task whose runtime has none fails to start
//     (claudeAgentConnected). The model list itself comes from Claude Code
//     and is stored in OpenCode's kv table with each alias's resolved model,
//     which prices the run (transcript.OpenCodeClaudeAgentModels).
//   - OpenCode records no cost for it, the tokens it does. Claude Code
//     keeps its own session in the account's projects folder.
//
// Such a task carries a Claude account, as a Claude Code task does
// (runsOnClaudeAccount): its run gets the account's CLAUDE_CONFIG_DIR and
// held sign-in, and its work counts against that account's plan
// (planAccount). There is no automatic account failover; a person can switch
// a task that hit a usage limit to another subscription and model.
var opencodeClaudeAgent = opencodeProvider{ID: "claude-agent", Label: "Claude Agent"}

// opencodeOnClaudeAgent reports whether an OpenCode task's model mdl is one
// of Claude Agent's.
func opencodeOnClaudeAgent(kind, mdl string) bool {
	if kind != transcript.AgentOpenCode {
		return false
	}
	provider, _, ok := splitOpenCodeModel(mdl)
	return ok && provider == opencodeClaudeAgent.ID
}

// opencodeCredentialTimeout bounds asking a runner whether its OpenCode
// stores a credential row.
const opencodeCredentialTimeout = 5 * time.Second

// claudeAgentConnected reports whether the OpenCode that run starts, in the
// home it has on its machine, has a Claude Agent connection, and
// where it looked (as opencodeOwnCredential). One it cannot read — or a
// runner without FeatureOpenCodeCredential — counts as connected: OpenCode
// then says so itself.
func (o *Orchestrator) claudeAgentConnected(ctx context.Context, run model.Run) (string, bool) {
	runnerID := run.RunnerID
	if runnerID == "" {
		home := o.runHome(run)
		where := home
		if where == "" {
			where = "this machine's home"
		}
		stored, ok := transcript.OpenCodeCredentialStored(ctx, home, opencodeClaudeAgent.ID)
		return where, !ok || stored
	}
	rc := o.runnerConn(runnerID)
	readHome := o.agentReadHome()
	if rc == nil || !rc.hello.Has(runnerapi.FeatureOpenCodeCredential) || (readHome != "" && rc.facts == nil) {
		return "", true
	}
	home := (&host{o: o, rc: rc}).rebase(readHome)
	if run.Sandbox.ApartHome() && rc.facts != nil {
		home = (&host{o: o, rc: rc}).forRun(run).home
	}
	name := o.runnerName(ctx, runnerID)
	where := "runner " + name + "'s home"
	if home != "" {
		where = home + " on runner " + name
	}
	var out runnerapi.OpenCodeCredentialResponse
	if err := rc.callWithin(ctx, opencodeCredentialTimeout, runnerapi.PathOpenCodeCredential,
		runnerapi.OpenCodeCredentialRequest{Home: home, Integration: opencodeClaudeAgent.ID}, &out); err != nil {
		o.log.Warn("opencode credential check on runner failed", "runner", runnerID, "err", err)
		return where, true
	}
	return where, !out.OK || out.Stored
}

// opencodeModelListPlaceholder stands in for a provider's key when Delta Agent
// asks OpenCode for its models or its default model. OpenCode counts a
// provider's models only while the provider is signed in, and it takes any
// value of the variable for that without calling the provider. It is not a credential, so it may
// travel in argv; the held key never does.
const opencodeModelListPlaceholder = "platform-model-list"

// heldOpenCodeProviders lists the providers Delta Agent holds a key for. A read
// failure answers none.
func (o *Orchestrator) heldOpenCodeProviders(ctx context.Context) []opencodeProvider {
	stored, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		return nil
	}
	var out []opencodeProvider
	for _, r := range stored {
		if r.Kind != transcript.AgentOpenCode {
			continue
		}
		if p, ok := opencodeProviderFor(r.Account); ok {
			out = append(out, p)
		}
	}
	return out
}

// heldOpenCodeEnv sets the variable of each provider Delta Agent holds a key for
// to the placeholder (NAME=value).
func (o *Orchestrator) heldOpenCodeEnv(ctx context.Context) []string {
	var env []string
	for _, p := range o.heldOpenCodeProviders(ctx) {
		env = append(env, p.Env+"="+opencodeModelListPlaceholder)
	}
	return env
}

// runOpenCodeLogins resolves the keys Delta Agent holds for OpenCode's
// providers, or nil when it holds none. Every OpenCode run gets them all,
// since a session may switch to any of its models. A key that cannot be
// opened fails the start, as any held sign-in does.
//
// A task that chose a provider's model must run on the held key: when the
// runtime's OpenCode stores its own credential for that provider, which
// OpenCode would use instead, the start fails and says how to remove it. A
// runner's OpenCode is not read here. Nor is a sandboxed task's (sandboxed):
// with a key held for its provider it has a home of its own, without any
// credential.
func (o *Orchestrator) runOpenCodeLogins(ctx context.Context, task model.Task, sandboxed bool) (*runLogin, error) {
	stored, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the sign-ins Delta Agent holds: %w", err)
	}
	var held []store.AgentLoginRecord
	for _, r := range stored {
		if _, ok := opencodeProviderFor(r.Account); ok && r.Kind == transcript.AgentOpenCode {
			held = append(held, r)
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	box, err := o.sealer()
	if errors.Is(err, ErrSecretsLocked) {
		return nil, fmt.Errorf("the API keys Delta Agent holds for OpenCode cannot be opened: %w; "+
			"open Delta Agent with the operator's token, then start the task again", ErrSecretsLocked)
	}
	if err != nil {
		return nil, fmt.Errorf("the API keys Delta Agent holds for OpenCode: %w", err)
	}
	login := &runLogin{method: model.LoginAPIKey, env: map[string]string{}, opencodeOnly: true}
	chosen, _, _ := splitOpenCodeModel(task.AgentModel)
	for _, r := range held {
		p, _ := opencodeProviderFor(r.Account)
		if r.Method != model.LoginAPIKey {
			return nil, fmt.Errorf("the %s sign-in Delta Agent holds for OpenCode has an unknown method %q; enter it again under Settings › Subscriptions › Advanced", p.Label, r.Method)
		}
		value, err := box.Open(r.Sealed)
		if err != nil {
			return nil, fmt.Errorf("the %s API key Delta Agent holds for OpenCode cannot be opened with this secrets key: "+
				"enter it again under Settings › Subscriptions › Advanced", p.Label)
		}
		if chosen == p.ID && task.RunnerID == "" && !sandboxed {
			if where, own := o.opencodeOwnCredential(ctx, p.ID); own {
				return nil, fmt.Errorf("OpenCode in %s has a %s sign-in of its own, which it uses before the key Delta Agent holds: "+
					"remove it there with `opencode auth logout %s`, or remove Delta Agent's under Settings › Subscriptions › Advanced",
					where, p.Label, p.ID)
			}
		}
		login.env[p.Env] = value
		login.providers = append(login.providers, p.ID)
	}
	slices.Sort(login.providers)
	return login, nil
}

// opencodeOwnCredential reports whether the OpenCode new runs start on this
// machine stores a credential of its own for provider, and where: in the
// container home or the agent user's home when runs start there, else in
// the server's own home. One it cannot read counts as none.
func (o *Orchestrator) opencodeOwnCredential(ctx context.Context, provider string) (string, bool) {
	home := o.agentReadHome()
	where := home
	if where == "" {
		where = "this machine's home"
	}
	stored, ok := transcript.OpenCodeCredentialStored(ctx, home, provider)
	return where, ok && stored
}

// opencodeProviderSignedIn reports whether OpenCode in home ("" for the
// server's own) stores a credential of its own for provider.
func opencodeProviderSignedIn(home, provider string) bool {
	stored, ok := transcript.OpenCodeCredentialStored(context.Background(), home, provider)
	return ok && stored
}

// opencodeProviderModelForms names the providers' model forms for an
// error: "Mistral (mistral/<model>)".
func opencodeProviderModelForms() string {
	forms := make([]string, 0, len(opencodeProviders)+len(opencodeSignInProviders))
	for _, p := range opencodeProviders {
		forms = append(forms, p.Label+" ("+p.ID+"/<model>)")
	}
	for _, p := range append(slices.Clone(opencodeSignInProviders), opencodeClaudeAgent) {
		forms = append(forms, p.Label+" ("+p.ID+"/<model>)")
	}
	return strings.Join(forms, ", ")
}
