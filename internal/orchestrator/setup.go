package orchestrator

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runtimebackend"
	"deltaagent.app/delta-agent/internal/transcript"
)

// First-run setup.
//
// GET /api/setup answers what the setup wizard checks before the first task:
// which agent CLIs are installed, their versions against the range Delta Agent
// was verified with, whether each is signed in and how to sign it in; whether
// the runtime answers, whether herdr is installed and which backend fits this
// machine; and how the API is protected. It only reads. The wizard changes
// things through the existing routes: PATCH /api/settings for the agent
// platforms, the backend, worktrees and modules, POST /api/projects for the
// project, POST /api/tasks for the first task.
//
// Asking the CLIs runs a few short processes (claude auth status, codex login
// status, opencode auth list and each one's --version), so the answer is kept
// for setupCacheTTL and a forced refresh is honoured at most once per
// setupRefreshMin.

const (
	setupCacheTTL   = time.Minute
	setupRefreshMin = 2 * time.Second
)

// Isolation modes SetupStatus reports: where agents run, and so where their
// sign-in is read.
const (
	IsolationHost      = "host"
	IsolationAgentUser = "agent_user"
	IsolationContainer = "container"
)

// SetupStatus is GET /api/setup.
type SetupStatus struct {
	Agents  []SetupAgent `json:"agents"`
	Runtime SetupRuntime `json:"runtime"`
	Access  SetupAccess  `json:"access"`
	// Isolation is where agents run: "host", "agent_user" or "container".
	Isolation string `json:"isolation"`
	// AgentUser names the [agent_user] account under that isolation.
	AgentUser string `json:"agent_user,omitempty"`
	// CheckedAt is when the agent CLIs were last asked.
	CheckedAt time.Time `json:"checked_at"`
}

// SetupAgent is one built-in agent CLI as setup sees it.
type SetupAgent struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	// Binary is the executable Delta Agent starts for the kind.
	Binary string `json:"binary"`
	// Installed is the executable on the server's PATH (always true with
	// containers: the image provides it).
	Installed bool `json:"installed"`
	// Path is where it was found on PATH.
	Path string `json:"path,omitempty"`
	// Configured is the platform added under Settings > Agent platforms or [agents]
	// allowed: only configured platforms run tasks.
	Configured bool   `json:"configured"`
	Version    string `json:"version,omitempty"`
	// VersionNote says why Version is empty; VersionNoteMsg words it for the
	// panel.
	VersionNote    string    `json:"version_note,omitempty"`
	VersionNoteMsg *i18n.Msg `json:"version_note_msg,omitempty"`
	// Compat is "ok", "old", "new" or "unknown" against Range.
	Compat string            `json:"compat"`
	Range  agentcheck.Range  `json:"range"`
	SignIn agentcheck.SignIn `json:"sign_in"`
	// LoginCommand signs the CLI in, run in a terminal where the agents run.
	LoginCommand string `json:"login_command"`
	// Install is how to install a CLI that is not on PATH.
	Install *agentcheck.InstallHint `json:"install,omitempty"`
}

// SetupRuntime is the runtime agents run in, and which backend fits.
type SetupRuntime struct {
	// Backend is the current one: "herdr" or "direct".
	Backend string `json:"backend"`
	// Health is the current runtime's live check.
	Health model.HerdrHealth `json:"health"`
	// HostSupported reports whether the built-in terminal host runs on this
	// operating system (Linux or macOS).
	HostSupported bool       `json:"host_supported"`
	Herdr         SetupHerdr `json:"herdr"`
	// Recommended is the backend setup suggests, Reason why. ReasonMsg words
	// the reason for the panel.
	Recommended string    `json:"recommended"`
	Reason      string    `json:"reason"`
	ReasonMsg   *i18n.Msg `json:"reason_msg,omitempty"`
}

// SetupHerdr is what setup knows about herdr without connecting to it.
type SetupHerdr struct {
	Binary    string `json:"binary"`
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	// MinVersion and Protocol are the oldest this build accepts,
	// VerifiedVersion the newest release it was run against.
	MinVersion      string `json:"min_version"`
	VerifiedVersion string `json:"verified_version"`
	Protocol        int    `json:"protocol"`
	// Compat is Version against that range: "ok", "old", "new" (used, but
	// not checked) or "unknown".
	Compat string `json:"compat"`
	// InstallURL is herdr's page on installing and updating it.
	InstallURL string `json:"install_url"`
}

// SetupAccess is how the API is protected. It never carries the token.
type SetupAccess struct {
	// Auth is "off", "token" (plaintext in config.toml) or "token_sha256".
	Auth string `json:"auth"`
	Addr string `json:"addr"`
	// Loopback reports a listen address only this machine reaches.
	Loopback bool `json:"loopback"`
	// PublicURL is [server] public_url, where other devices reach Delta Agent.
	PublicURL string `json:"public_url"`
	// TLS is [server] tls: "" (none, or a proxy's), "acme" or "files".
	TLS string `json:"tls"`
}

// setupCache keeps the last probes. mu is a leaf lock held across the agent
// probe itself, so concurrent requests wait for one probe instead of starting
// several; herdrMu does the same for herdr's version. Neither is ever held
// with o.mu or the database.
type setupCache struct {
	mu     sync.Mutex
	key    string
	at     time.Time
	agents map[string]agentProbe

	herdrMu sync.Mutex
	herdrAt time.Time
	herdr   SetupHerdr
}

// agentProbe is what was learned about one kind by running its CLI.
type agentProbe struct {
	path           string
	version        string
	versionNote    string
	versionNoteMsg *i18n.Msg
	signIn         agentcheck.SignIn
}

// SetupStatus answers GET /api/setup. refresh asks the CLIs again unless they
// were asked within setupRefreshMin.
func (o *Orchestrator) SetupStatus(ctx context.Context, refresh bool) SetupStatus {
	cfg := o.conf()
	isolation, agentUser := setupIsolation(*cfg)
	out := SetupStatus{
		Isolation: isolation,
		AgentUser: agentUser,
		Access:    setupAccess(*cfg),
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		out.Runtime = o.setupRuntime(ctx, *cfg, refresh)
	}()
	probes, at := o.setupAgentProbes(ctx, *cfg, refresh)
	wg.Wait()
	out.CheckedAt = at
	held := o.HeldClaudeLogins()
	for _, kind := range config.BuiltinAgentKinds() {
		a := o.setupAgent(*cfg, kind, probes[kind])
		// A sign-in Delta Agent holds for the default account signs its runs in
		// wherever they run, whatever the runtime's own files say.
		if login, ok := held[DefaultClaudeAccountID]; kind == transcript.AgentClaude && ok && login.Method != "" {
			a.SignIn = heldSignIn(login.Method)
		}
		out.Agents = append(out.Agents, a)
	}
	return out
}

// The sign-in texts the setup wizard words. The agent CLI's own methods and
// details are agentcheck's messages; these are the ones first-run setup
// builds from Delta Agent's files and settings.
var (
	msgHeldToken = i18n.Define("server.setup.signIn.heldToken", "token held by Delta Agent",
		"First-run setup: how Claude Code is signed in when Delta Agent holds an OAuth token for the default account. Lowercase: it follows “Signed in · ”.")
	msgHeldAPIKey = i18n.Define("server.setup.signIn.heldAPIKey", "API key held by Delta Agent",
		"First-run setup: how Claude Code is signed in when Delta Agent holds an API key for the default account. Lowercase: it follows “Signed in · ”.")
	msgSignInInstallFirst = i18n.Define("server.setup.signIn.installFirst", "Install it first.",
		"First-run setup: why an agent CLI's sign-in is unknown when its binary is not on the server's PATH.")
	msgSignInHomeUnconfigured = i18n.Define("server.setup.signIn.homeUnconfigured",
		"The home agents sign in to is not configured.",
		"First-run setup: why an agent CLI's sign-in is unknown when the home folder agents sign in to is not set.")
	msgSignInNoCredentials = i18n.Define("server.setup.signIn.noCredentials",
		"No credentials in {where}. A sign-in through an environment variable is not seen here.",
		"First-run setup: why an agent CLI's sign-in is read as signed out. {where} is where Delta Agent looked for credentials, worded by its own message.")
	msgSignInCredentialsIn = i18n.Define("server.setup.signIn.credentialsIn", "credentials in {where}",
		"First-run setup: how an agent CLI is signed in: by a credential file in its home. {where} is where Delta Agent looked, worded by its own message.")
	msgSignInWhereContainerHome = i18n.Define("server.setup.signIn.where.containerHome", "the container home",
		"First-run setup: the folder task containers sign in to, where Delta Agent reads an agent CLI's credentials.")
	msgSignInWhereAgentUserHome = i18n.Define("server.setup.signIn.where.agentUserHome", "the agent user's home",
		"First-run setup: the separate agent account's home folder, where Delta Agent reads an agent CLI's credentials.")
)

// Why setup shows no version for an agent CLI, worded for the panel.
var (
	msgVersionFromImage = i18n.Define("server.setup.version.fromImage",
		"Agents run from the container image, so its version is the image's.",
		"First-run setup: why an agent CLI's version is not shown when agents run in containers. “its” is the agent CLI.")
	msgVersionNotOnPath = i18n.Define("server.setup.version.notOnPath",
		"{binary} is not on the server's PATH.",
		"First-run setup: why an agent CLI has no version: it was not found. {binary} is the program's name; PATH is the environment variable: keep it.")
	msgVersionUnreadable = i18n.Define("server.setup.version.unreadable",
		"Could not read the version: {error}.",
		"First-run setup: an agent CLI's version command failed. {error} is the raw error.")
)

// Why setup recommends a terminal backend, worded for the panel.
var (
	msgRuntimeHostAnswers = i18n.Define("server.setup.runtime.hostAnswers",
		"The built-in terminal host is running and needs nothing else installed.",
		"First-run setup: why the built-in terminal host is recommended when it is the current runtime and answers.")
	msgRuntimeHerdrAnswers = i18n.Define("server.setup.runtime.herdrAnswers",
		"herdr answers. Keep it if you want its own terminal view of every agent.",
		"First-run setup: why herdr is recommended when it is the current runtime and answers. herdr is a product name, in lower case.")
	msgRuntimeHerdrMissing = i18n.Define("server.setup.runtime.herdrMissing",
		"herdr is not installed. The built-in terminal host needs nothing else and runs the same agents.",
		"First-run setup: why the built-in terminal host is recommended over herdr, the current runtime. herdr is a product name, in lower case.")
	msgRuntimeHerdrOld = i18n.Define("server.setup.runtime.herdrOld",
		"This herdr is older than Delta Agent needs. The built-in terminal host needs nothing else and runs the same agents.",
		"First-run setup: why the built-in terminal host is recommended over herdr, the current runtime. herdr is a product name, in lower case.")
	msgRuntimeHerdrSilent = i18n.Define("server.setup.runtime.herdrSilent",
		"herdr is installed but does not answer. The built-in terminal host needs nothing else and runs the same agents.",
		"First-run setup: why the built-in terminal host is recommended over herdr, the current runtime. herdr is a product name, in lower case.")
	msgRuntimeHostSilent = i18n.Define("server.setup.runtime.hostSilent",
		"The built-in terminal host does not answer here; herdr is installed.",
		"First-run setup: why herdr is recommended over the built-in terminal host, the current runtime. herdr is a product name, in lower case.")
	msgRuntimeHostUnsupported = i18n.Define("server.setup.runtime.hostUnsupported",
		"The built-in terminal host needs Linux or macOS. Use herdr on this machine.",
		"First-run setup: why herdr is recommended where the built-in host is unavailable. herdr is a product name, in lower case.")
	msgRuntimeSilent = i18n.Define("server.setup.runtime.silent",
		"The runtime does not answer yet. Check again in a moment.",
		"First-run setup: shown in place of a reason when the current runtime does not answer and nothing else fits better. The page has a button to check again.")
)

// heldSignIn is Claude Code's sign-in when Delta Agent holds a sign-in for the
// default account, with its method worded for the panel.
func heldSignIn(method string) agentcheck.SignIn {
	m := msgHeldToken
	if method == model.LoginAPIKey {
		m = msgHeldAPIKey
	}
	s := agentcheck.SignIn{State: agentcheck.SignedIn}
	s.Method, s.MethodMsg = m.Say(nil)
	return s
}

func signInUnknown(m i18n.Message, args i18n.Args) agentcheck.SignIn {
	text, msg := m.Say(args)
	return agentcheck.SignIn{State: agentcheck.Unknown, Detail: text, DetailMsg: msg}
}

func signInMethod(m i18n.Message, args i18n.Args) agentcheck.SignIn {
	s := agentcheck.SignIn{State: agentcheck.SignedIn}
	s.Method, s.MethodMsg = m.Say(args)
	return s
}

// setupIsolation says where agents run.
func setupIsolation(cfg config.Config) (string, string) {
	switch {
	case cfg.Container.Enabled:
		return IsolationContainer, ""
	case cfg.AgentUser.Enabled():
		return IsolationAgentUser, strings.TrimSpace(cfg.AgentUser.Name)
	default:
		return IsolationHost, ""
	}
}

func setupAccess(cfg config.Config) SetupAccess {
	a := SetupAccess{Auth: "off", Addr: cfg.Server.Addr, Loopback: loopbackAddr(cfg.Server.Addr),
		PublicURL: cfg.Server.PublicURL, TLS: cfg.Server.TLS}
	switch {
	case cfg.Server.Token != "":
		a.Auth = "token"
	case strings.TrimSpace(cfg.Server.TokenSHA256) != "":
		a.Auth = "token_sha256"
	}
	return a
}

// loopbackAddr reports whether a listen address binds loopback only. An empty
// host ("":8789) or an unspecified one listens on every interface.
func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// setupAgent combines the configuration, which is read fresh, with the cached
// probe of the CLI.
func (o *Orchestrator) setupAgent(cfg config.Config, kind string, probe agentProbe) SetupAgent {
	label := kind
	if spec, ok := agentSpecFor(kind); ok {
		label = spec.Label
	}
	r, _ := agentcheck.RangeFor(kind)
	a := SetupAgent{
		Kind:           kind,
		Label:          label,
		Binary:         o.agentBinary(kind),
		Path:           probe.path,
		Configured:     cfg.AllowedAgent(kind),
		Version:        probe.version,
		VersionNote:    probe.versionNote,
		VersionNoteMsg: probe.versionNoteMsg,
		Compat:         agentcheck.Compatibility(kind, probe.version),
		Range:          r,
		SignIn:         probe.signIn,
	}
	a.Installed = cfg.Container.Enabled || probe.path != ""
	switch {
	case cfg.Container.Enabled:
		a.LoginCommand = "delta-agent container login " + kind
	case cfg.AgentUser.Enabled():
		a.LoginCommand = fmt.Sprintf("sudo -u %s -i %s", strings.TrimSpace(cfg.AgentUser.Name), agentcheck.LoginCommand(kind))
	default:
		a.LoginCommand = agentcheck.LoginCommand(kind)
	}
	if !a.Installed {
		if hint, ok := agentcheck.Install(kind); ok {
			a.Install = &hint
		}
	}
	return a
}

// setupAgentProbes returns the probe of every built-in kind, asking the CLIs
// when the cache is cold, stale, made under another isolation, or a refresh
// is asked for.
func (o *Orchestrator) setupAgentProbes(ctx context.Context, cfg config.Config, refresh bool) (map[string]agentProbe, time.Time) {
	c := &o.setup
	c.mu.Lock()
	defer c.mu.Unlock()
	key := setupProbeKey(cfg)
	now := time.Now()
	age := now.Sub(c.at)
	if c.agents != nil && c.key == key && age < setupCacheTTL && (!refresh || age < setupRefreshMin) {
		return c.agents, c.at
	}
	run := o.setupRunner
	if run == nil {
		run = agentcheck.ExecRunner("")
	}
	kinds := config.BuiltinAgentKinds()
	results := make([]agentProbe, len(kinds))
	var wg sync.WaitGroup
	for i, kind := range kinds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = o.probeAgent(ctx, cfg, run, kind)
		}()
	}
	wg.Wait()
	probes := make(map[string]agentProbe, len(kinds))
	for i, kind := range kinds {
		probes[kind] = results[i]
	}
	if ctx.Err() == nil {
		c.agents, c.at, c.key = probes, now, key
	}
	return probes, now
}

// setupProbeKey changes when what a probe asks changes: the isolation, the
// agent account or a custom binary.
func setupProbeKey(cfg config.Config) string {
	isolation, user := setupIsolation(cfg)
	return isolation + "\x00" + user + "\x00" + cfg.Container.Home + "\x00" + cfg.AgentUser.HomeView
}

// probeAgent asks one CLI for its version and sign-in. With containers the
// agent runs from the image: its version is the image's, and its sign-in is
// the credential file in the container home. Under [agent_user] the agent
// signs in in that account's home, read through the home view.
func (o *Orchestrator) probeAgent(ctx context.Context, cfg config.Config, run agentcheck.Runner, kind string) agentProbe {
	var p agentProbe
	binary := o.agentBinary(kind)
	if cfg.Container.Enabled {
		p.versionNote, p.versionNoteMsg = msgVersionFromImage.Say(nil)
		p.signIn = fileSignIn(cfg.Container.Home, kind, msgSignInWhereContainerHome)
		return p
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		p.versionNote, p.versionNoteMsg = msgVersionNotOnPath.Say(i18n.Args{"binary": binary})
		p.signIn = signInUnknown(msgSignInInstallFirst, nil)
		return p
	}
	p.path = path
	if v, err := agentcheck.Version(ctx, run, path); err != nil {
		p.versionNote, p.versionNoteMsg = msgVersionUnreadable.Say(i18n.Args{"error": err.Error()})
	} else {
		p.version = v
	}
	if cfg.AgentUser.Enabled() {
		p.signIn = fileSignIn(cfg.AgentUser.HomeView, kind, msgSignInWhereAgentUserHome)
		return p
	}
	p.signIn = agentcheck.CheckSignIn(ctx, run, kind, path)
	return p
}

// fileSignIn reads whether home holds kind's sign-in file. A sign-in through
// an environment variable is not seen there, so a missing file is reported as
// signed out with that caveat. where names the home for the panel.
func fileSignIn(home, kind string, where i18n.Message) agentcheck.SignIn {
	if strings.TrimSpace(home) == "" {
		return signInUnknown(msgSignInHomeUnconfigured, nil)
	}
	in, known := container.SignedIn(home, kind)
	whereMsg := where.Msg(nil)
	switch {
	case !known:
		return agentcheck.NoSignInCheck()
	case in:
		return signInMethod(msgSignInCredentialsIn, i18n.Args{"where": whereMsg})
	default:
		text, msg := msgSignInNoCredentials.Say(i18n.Args{"where": whereMsg})
		return agentcheck.SignIn{State: agentcheck.SignedOut, Detail: text, DetailMsg: msg}
	}
}

// setupRuntime checks the current runtime live and herdr's installation, and
// recommends a backend.
func (o *Orchestrator) setupRuntime(ctx context.Context, cfg config.Config, refresh bool) SetupRuntime {
	rt := SetupRuntime{
		Backend:       cfg.Runtime.Backend,
		Health:        o.Health(ctx),
		HostSupported: runtimebackend.HostSupported(),
		Herdr:         o.setupHerdr(ctx, cfg, refresh),
	}
	recommended, reason := recommendBackend(rt)
	rt.Recommended = recommended
	rt.Reason, rt.ReasonMsg = reason.Say(nil)
	return rt
}

// setupHerdr finds herdr on PATH and reads its version, cached like the agent
// probes.
func (o *Orchestrator) setupHerdr(ctx context.Context, cfg config.Config, refresh bool) SetupHerdr {
	binary := strings.TrimSpace(cfg.Herdr.Binary)
	if binary == "" {
		binary = "herdr"
	}
	h := SetupHerdr{
		Binary: binary, MinVersion: herdr.MinVersion, VerifiedVersion: herdr.VerifiedVersion,
		Protocol: cfg.Herdr.Protocol, Compat: agentcheck.CompatUnknown, InstallURL: herdr.InstallURL,
	}
	known := agentcheck.Range{Min: herdr.MinVersion, Verified: herdr.VerifiedVersion}
	path, err := exec.LookPath(binary)
	if err != nil {
		return h
	}
	h.Installed, h.Path = true, path
	c := &o.setup
	c.herdrMu.Lock()
	defer c.herdrMu.Unlock()
	age := time.Since(c.herdrAt)
	if c.herdr.Path == path && age < setupCacheTTL && (!refresh || age < setupRefreshMin) {
		h.Version, h.Compat = c.herdr.Version, c.herdr.Compat
		return h
	}
	run := o.setupRunner
	if run == nil {
		run = agentcheck.ExecRunner("")
	}
	h.Version, _ = agentcheck.Version(ctx, run, path)
	h.Compat = known.Compatibility(h.Version)
	if ctx.Err() == nil {
		c.herdr, c.herdrAt = h, time.Now()
	}
	return h
}

// recommendBackend picks the backend setup suggests: the current one while it
// answers, else the built-in terminal host where it runs (it needs nothing
// installed), else herdr. The message says why.
func recommendBackend(rt SetupRuntime) (string, i18n.Message) {
	current := rt.Backend
	if current == "" {
		current = config.BackendHerdr
	}
	if rt.Health.OK {
		if current == config.BackendDirect {
			return current, msgRuntimeHostAnswers
		}
		return current, msgRuntimeHerdrAnswers
	}
	if current == config.BackendHerdr && rt.HostSupported {
		if rt.Health.Problem == model.RuntimeProtocol || rt.Herdr.Compat == agentcheck.CompatOld {
			return config.BackendDirect, msgRuntimeHerdrOld
		}
		if !rt.Herdr.Installed {
			return config.BackendDirect, msgRuntimeHerdrMissing
		}
		return config.BackendDirect, msgRuntimeHerdrSilent
	}
	if current == config.BackendDirect && rt.Herdr.Installed && rt.Herdr.Compat != agentcheck.CompatOld {
		return config.BackendHerdr, msgRuntimeHostSilent
	}
	if !rt.HostSupported {
		return config.BackendHerdr, msgRuntimeHostUnsupported
	}
	return current, msgRuntimeSilent
}
