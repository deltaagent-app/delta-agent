package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/api"
	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/termhost"
)

// The checks `delta-agent doctor` prints and Settings › Health shows. Both run
// runChecks: doctor against config.toml with the stored settings on top, the
// server against its live configuration and runtime client. Every check that
// is not OK says what it means and how to fix it, and a failing one means no
// task can run (health.Summary.Ready).

// checkEnv is what one run of the checks looks at.
type checkEnv struct {
	cfg config.Config
	// configPath is config.toml's path, shown as a fact.
	configPath string
	// fromSettings: the backend is the one Settings chose, not the file's.
	fromSettings bool
	opts         health.Options
	// runtime is the server's live client; nil makes the checks dial one.
	runtime *herdr.Client
	// server marks a run inside delta-agent serve.
	server bool
	// startHost lets a run outside the server start a missing terminal host
	// (doctor --e2e).
	startHost bool
	// secrets reports the secrets key; nil reads it as a process without
	// the operator's token would.
	secrets func() orchestrator.SecretsKeyStatus
	// outbound reports webhooks, push devices and issue trackers from what
	// the server stored; nil (doctor) leaves them out.
	outbound func(context.Context) []health.Check
	// runnerSandboxes reports which runners can start a project's sandbox.
	// Only the server is connected to them; nil leaves them out.
	runnerSandboxes func(context.Context) []health.Check
	// configIssues are config.Check's findings for configPath (unknown,
	// deprecated and invalid keys). configIssuesChecked distinguishes a clean
	// file from a run that did not inspect it.
	configIssues        []config.Issue
	configIssuesChecked bool
}

// Each text a check shows is a message of the panel's catalogue
// (internal/i18n, keys server.health.*), defined beside the check that says
// it: doctor prints the English, Settings › Health words it in the panel's
// language. Raw errors (a check's detail), commands, paths and versions stay
// as they are.

// Places in the panel a fix links to, and the label of a fix the server
// performs.
var (
	placeBackend = i18n.Define("server.health.place.backend", "Settings › Runtime",
		"Settings › Health: a place in the panel a fix links to (the runtime backend's settings).")
	placeAgents = i18n.Define("server.health.place.agents", "Settings › Subscriptions",
		"Settings › Health: a place in the panel a fix links to.")
	placeData = i18n.Define("server.health.place.data", "Settings › Data",
		"Settings › Health: a place in the panel a fix links to (retention and backups).")
	placeAccess = i18n.Define("server.health.place.access", "Settings › Access",
		"Settings › Health: a place in the panel a fix links to (the API token and remote access).")
	placeSecrets = i18n.Define("server.health.place.secrets", "Settings › Secrets",
		"Settings › Health: a place in the panel a fix links to.")
	actionRestrictNow = i18n.Define("server.health.action.restrictNow", "Restrict now",
		"Settings › Health: a button that makes files readable by the server's own user only.")
)

// agentLabels names the built-in agent platforms.
var agentLabels = map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode", "agy": "Antigravity CLI"}

func agentLabel(kind string) string {
	if l, ok := agentLabels[kind]; ok {
		return l
	}
	return kind
}

// runChecks runs every check against rep. It returns the runtime client
// that answered, which doctor --e2e drives; the caller closes it when it is
// not env.runtime. In the server the sections run side by side and are
// reported in order; doctor prints each line as it comes.
func runChecks(ctx context.Context, env checkEnv, rep health.Reporter) *herdr.Client {
	reportFacts(ctx, env, rep)
	var client *herdr.Client
	sections := []func(health.Reporter){
		func(r health.Reporter) { client = checkRuntime(ctx, env, r) },
		func(r health.Reporter) { checkAgents(ctx, env, r) },
		func(r health.Reporter) { checkAgentInstructions(ctx, env, r) },
		func(r health.Reporter) { checkTools(ctx, env, r) },
		func(r health.Reporter) { checkSignIns(ctx, env, r) },
		func(r health.Reporter) { checkStorage(ctx, env, r) },
		func(r health.Reporter) { checkSecurity(ctx, env, r) },
		func(r health.Reporter) {
			if env.cfg.Container.Enabled && !env.cfg.Network.Offline {
				checkContainer(ctx, env, r)
			}
		},
		func(r health.Reporter) {
			if env.outbound != nil {
				for _, c := range env.outbound(ctx) {
					r.Check(c)
				}
			}
		},
		func(r health.Reporter) {
			// Doctor alone: the panel would send audio on every visit.
			if !env.server {
				checkVoice(ctx, env, r)
			}
		},
		func(r health.Reporter) { checkServer(ctx, env, r) },
	}
	if !env.server {
		for _, s := range sections {
			s(rep)
		}
		return client
	}
	parts := make([]health.Collector, len(sections))
	var wg sync.WaitGroup
	for i, s := range sections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s(&parts[i])
		}()
	}
	wg.Wait()
	for i := range parts {
		r := parts[i].Report(time.Now(), env.opts)
		for _, f := range r.Facts {
			rep.Fact(f)
		}
		for _, c := range r.Checks {
			rep.Check(c)
		}
		for _, l := range r.Logs {
			rep.Log(l)
		}
	}
	return client
}

// reportFacts is doctor's header: where things are and how they are set.
func reportFacts(ctx context.Context, env checkEnv, rep health.Reporter) {
	cfg := env.cfg
	rep.Fact(health.Fact{Label: "version", Value: version})
	if env.configPath != "" {
		rep.Fact(health.Fact{Label: "config", Value: env.configPath, Path: true})
	}
	rep.Fact(health.Fact{Label: "data", Value: cfg.Storage.DataDir, Path: true})
	rep.Fact(health.Fact{Label: "database", Value: cfg.Server.DB, Path: true})
	schema := health.Fact{Label: "schema"}
	schema.Value, schema.ValueMsg = schemaStatus(ctx, cfg)
	rep.Fact(schema)
	reportNetwork(ctx, cfg, rep)
	source := i18n.Args{"fromSettings": yesNo(env.fromSettings)}
	if cfg.Runtime.Direct() {
		rep.Fact(wordedFact("backend", msgFactBackendDirect, source))
	} else {
		rep.Fact(wordedFact("backend", msgFactBackendHerdr, source))
		rep.Fact(health.Fact{Label: "herdr session", Value: cfg.Herdr.Session})
		if cfg.Herdr.Remote != "" {
			rep.Fact(wordedFact("remote", msgFactRemote, i18n.Args{"remote": cfg.Herdr.Remote}))
		} else {
			rep.Fact(wordedFact("remote", msgFactDisabled, nil))
		}
	}
	switch {
	case cfg.Server.TokenSHA256 != "":
		rep.Fact(wordedFact("auth", msgFactAuthHashed, nil))
	case cfg.Server.Token != "":
		rep.Fact(wordedFact("auth", msgFactAuthPlain, nil))
	default:
		rep.Fact(wordedFact("auth", msgFactDisabled, nil))
	}
	secrets := health.Fact{Label: "secrets"}
	secrets.Value, secrets.ValueMsg = secretsKeyText(env.secretsKey())
	rep.Fact(secrets)
	if cfg.Container.Enabled {
		rep.Fact(wordedFact("container", msgFactContainer, i18n.Args{"network": cfg.Container.Network, "home": cfg.Container.Home}))
	}
	rep.Fact(health.Fact{Label: "os", Value: runtime.GOOS + "/" + runtime.GOARCH + ", " + runtime.Version()})
}

// wordedFact is a fact whose value is words: m with args.
func wordedFact(label string, m i18n.Message, args i18n.Args) health.Fact {
	f := health.Fact{Label: label}
	f.Value, f.ValueMsg = m.Say(args)
	return f
}

// yesNo is a yes/no select value of a message.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// The facts' values that are words.
var (
	msgFactBackendDirect = i18n.Define("server.health.fact.backend.direct",
		"direct (built-in terminal host{fromSettings, select, yes {, from Settings} other {}})",
		"Settings › Health, the runtime backend fact. direct is the setting's value: keep it. \", from Settings\" says Settings chose it rather than config.toml.")
	msgFactBackendHerdr = i18n.Define("server.health.fact.backend.herdr",
		"herdr{fromSettings, select, yes {, from Settings} other {}}",
		"Settings › Health, the runtime backend fact. herdr is a program: keep its name. \", from Settings\" says Settings chose it rather than config.toml.")
	msgFactRemote = i18n.Define("server.health.fact.remote", "{remote} (experimental)",
		"Settings › Health, the fact of herdr's remote host. {remote} is a host name.")
	msgFactDisabled = i18n.Define("server.health.fact.disabled", "disabled",
		"Settings › Health, the value of a fact (herdr's remote host, or the API's sign-in) that is off.")
	msgFactAuthHashed = i18n.Define("server.health.fact.auth.hashed", "token required (config holds its SHA-256)",
		"Settings › Health, the API sign-in fact. config is config.toml.")
	msgFactAuthPlain = i18n.Define("server.health.fact.auth.plain", "token required (plaintext in config; see token_sha256)",
		"Settings › Health, the API sign-in fact. config is config.toml; token_sha256 is its setting: keep it.")
	msgFactContainer = i18n.Define("server.health.fact.container", "on ({network} network, home {home})",
		"Settings › Health, the container isolation fact. {network} is the network setting's value (full, allowlist or host); {home} is a folder.")
	msgFactHostRunning = i18n.Define("server.health.fact.host.running", "running (pid {pid})",
		"Settings › Health, the terminal host's state. {pid} is a process id.")
	msgFactHostStopped = i18n.Define("server.health.fact.host.stopped", "not running (delta-agent serve starts it on demand)",
		"Settings › Health, the terminal host's state. delta-agent serve is a command: keep it.")
	msgFactSocketMissing = i18n.Define("server.health.fact.socket.missing", "missing (auto_start will create it)",
		"Settings › Health, the state of herdr's socket file. auto_start is a setting: keep it.")
	msgFactSocketPresent = i18n.Define("server.health.fact.socket.present", "present",
		"Settings › Health, the state of herdr's socket file: it exists.")
)

func (env checkEnv) secretsKey() orchestrator.SecretsKeyStatus {
	if env.secrets != nil {
		return env.secrets()
	}
	accounts := accountsExist(context.Background(), env.cfg)
	key := orchestrator.SecretsKeyOffline(env.cfg, accounts)
	// Before the first start there is no token yet; that start makes one,
	// and the key is locked with it.
	if key.State == "none" && !accounts && !env.server && !fileExists(env.cfg.Server.DB) && env.cfg.Server.NeedsToken(true) {
		return orchestrator.SecretsKeyStatus{State: "none", Protected: true}
	}
	return key
}

// --- runtime ---------------------------------------------------------------

// The runtime's checks. {backend} is "direct" (the built-in terminal host)
// or "herdr".
var (
	msgRuntimeTitle = i18n.Define("server.health.runtime.title",
		"{backend, select, direct {Terminal host} other {herdr}}",
		"Settings › Health, the title of the runtime's checks: Delta Agent's built-in terminal host, or herdr (a program: keep its name).")
	msgRuntimeDownExplain = i18n.Define("server.health.runtime.down.explain",
		"Delta Agent runs every agent in {backend, select, direct {its built-in terminal host} other {herdr}}. "+
			"Until it answers, no task can start, running tasks cannot be reached and their conversations stop updating.",
		"Settings › Health: what a runtime that does not answer means. herdr is a program: keep its name.")
	msgRuntimeFixHost = i18n.Define("server.health.runtime.fix.host",
		"Read the terminal host's log (Settings › Health › Logs), then restart Delta Agent's server, which starts a new host",
		"Settings › Health: the fix for a terminal host that does not answer. Settings › Health › Logs is a place in the panel.")
	msgRuntimeFixInstall = i18n.Define("server.health.runtime.fix.install",
		"Install herdr {min} or later{host, select, yes {, or switch to the built-in terminal host, which needs nothing installed} other {}}",
		"Settings › Health: the fix when herdr is not installed. herdr is a program: keep its name. {min} is a version. {host} says whether the built-in terminal host runs on this system.")
	msgRuntimeFixStart = i18n.Define("server.health.runtime.fix.start",
		"Start herdr's server for this session{host, select, yes {, or switch to the built-in terminal host under Settings › Runtime} other {}}",
		"Settings › Health: the fix when herdr does not answer. herdr is a program: keep its name. {host} says whether the built-in terminal host runs on this system.")
	msgRuntimeNotInstalled = i18n.Define("server.health.runtime.notInstalled", "herdr is not installed ({binary} is not in PATH)",
		"Settings › Health: a check's finding. herdr is a program: keep its name. {binary} is the program looked for; PATH is the search path: keep it.")
	msgRuntimeConfig = i18n.Define("server.health.runtime.config",
		"{backend, select, direct {terminal host} other {herdr}} is not configured correctly",
		"Settings › Health: a check's finding, in lower case like the other findings. herdr is a program: keep its name.")
	msgRuntimeSocket = i18n.Define("server.health.runtime.socket", "herdr's socket path cannot be worked out",
		"Settings › Health: a check's finding. herdr is a program: keep its name.")
	msgRuntimeLinuxOnly = i18n.Define("server.health.runtime.linuxOnly", "the built-in terminal host needs Linux or macOS",
		"Settings › Health: a check's finding.")
	msgRuntimeLinuxOnlyExplain = i18n.Define("server.health.runtime.linuxOnly.explain", "No task can start with this backend here.",
		"Settings › Health: what it means that the built-in terminal host cannot run on this system.")
	msgRuntimeFixUseHerdr = i18n.Define("server.health.runtime.fix.useHerdr", "Switch the backend to herdr",
		"Settings › Health: a fix. herdr is a program: keep its name.")
	msgRuntimeHostSkipped = i18n.Define("server.health.runtime.hostSkipped",
		"terminal host checks skipped until it runs; --e2e starts it",
		"Settings › Health: a check's finding. --e2e is a flag of delta-agent doctor: keep it.")
	msgRuntimeUnreachable = i18n.Define("server.health.runtime.unreachable",
		"{backend, select, direct {terminal host} other {herdr}} cannot be reached",
		"Settings › Health: a check's finding. herdr is a program: keep its name.")
	msgRuntimeNoAnswer = i18n.Define("server.health.runtime.noAnswer",
		"{backend, select, direct {terminal host} other {herdr}} does not answer on {socket}",
		"Settings › Health: a check's finding. herdr is a program: keep its name. {socket} is a file path.")
	msgRuntimeProtocol = i18n.Define("server.health.runtime.protocol",
		"{backend, select, direct {terminal host} other {herdr}} {version} speaks protocol {have}; this Delta Agent needs {want}{backend, select, direct {} other { or later}}",
		"Settings › Health: a check's finding. herdr is a program: keep its name. {version} is its version; {have} and {want} are protocol numbers.")
	msgRuntimeProtocolExplain = i18n.Define("server.health.runtime.protocol.explain",
		"Delta Agent and its runtime cannot understand each other, so no task can start.",
		"Settings › Health: what a protocol mismatch with the runtime (herdr or the terminal host) means.")
	msgRuntimeProtocolFixHost = i18n.Define("server.health.runtime.protocol.fix.host",
		"Stop the terminal host when no task needs its agents; the server starts one built from its own binary",
		"Settings › Health: the fix for a terminal host that speaks another protocol.")
	msgRuntimeProtocolFixHerdr = i18n.Define("server.health.runtime.protocol.fix.herdr",
		"Update herdr to {min} or later and restart its server, which ends the agents in it"+
			"{host, select, yes {, or switch to the built-in terminal host} other {}}",
		"Settings › Health: the fix for a herdr that is too old. herdr is a program: keep its name. {min} is a version. {host} says whether the built-in terminal host runs on this system.")
	msgRuntimeNewer = i18n.Define("server.health.runtime.newer",
		"herdr {version} speaks protocol {have}, newer than this Delta Agent was checked with ({verified}, protocol {want})",
		"Settings › Health: a check's finding. herdr is a program: keep its name. {version} and {verified} are versions; {have} and {want} are protocol numbers.")
	msgRuntimeNewerExplain = i18n.Define("server.health.runtime.newer.explain",
		"Tasks run as before while herdr's API stays compatible. If agents stop starting or their state is wrong, look here first.",
		"Settings › Health: what a herdr newer than Delta Agent knows means. herdr is a program: keep its name.")
	msgRuntimeNewerFix = i18n.Define("server.health.runtime.newer.fix",
		"Update Delta Agent{host, select, yes {, or switch to the built-in terminal host if agents misbehave} other {}}",
		"Settings › Health: the fix for a herdr newer than Delta Agent knows. {host} says whether the built-in terminal host runs on this system.")
	msgRuntimeUseHost = i18n.Define("server.health.runtime.useHost", "Switch to the terminal host",
		"Settings › Health: the button that moves agents from herdr to Delta Agent's built-in terminal host.")
	msgHerdrInstallPage = i18n.Define("server.health.runtime.installPage", "herdr's install page",
		"Settings › Health: a link to herdr's own install instructions. herdr is a program: keep its name.")
	msgRuntimePing = i18n.Define("server.health.runtime.ping",
		"{backend, select, direct {terminal host} other {herdr}} {version}, protocol {protocol}",
		"Settings › Health: the runtime answers. herdr is a program: keep its name. {version} is its version, {protocol} a number.")
	msgRuntimeSnapshot = i18n.Define("server.health.runtime.snapshot",
		"{backend, select, direct {terminal host} other {herdr}} answers but cannot list its session",
		"Settings › Health: a check's finding. herdr is a program: keep its name.")
	msgSessionTitle = i18n.Define("server.health.runtime.session.title", "Session",
		"Settings › Health: the title of the check that lists the runtime's session (its workspaces, panes and agents).")
	msgSessionState = i18n.Define("server.health.runtime.session",
		"session state: {workspaces, plural, one {# workspace} other {# workspaces}}, "+
			"{panes, plural, one {# pane} other {# panes}}, {agents, plural, one {# agent} other {# agents}}",
		"Settings › Health: what the runtime's session holds. A workspace is a task's place in the runtime; a pane is a terminal in it.")
)

// backendArg is the {backend} value of the runtime's messages.
func backendArg(cfg config.Config) string {
	if cfg.Runtime.Direct() {
		return "direct"
	}
	return "herdr"
}

// runtimeFix says how to get the runtime answering again.
func runtimeFix(env checkEnv) *health.Fix {
	cfg := env.cfg
	if cfg.Runtime.Direct() {
		return health.NewFix(msgRuntimeFixHost, nil).WithCommand("delta-agent host status")
	}
	if orchestrator.HerdrMissing(cfg) {
		return herdrFix(env, msgRuntimeFixInstall)
	}
	return health.NewFix(msgRuntimeFixStart, i18n.Args{"host": yesNo(hostSupported())}).
		WithCommand(strings.Join(append([]string{cfg.Herdr.Binary}, serverArgsFor(cfg)...), " ")).
		WithLink("/settings#herdr", placeBackend)
}

// herdrFix is the fix for a herdr that cannot be used at all: m names the
// version to install, and where the built-in terminal host runs, switching to
// it is one click in the panel and one command here.
func herdrFix(env checkEnv, m i18n.Message) *health.Fix {
	fix := health.NewFix(m, i18n.Args{"min": herdr.MinVersion, "host": yesNo(hostSupported())}).
		WithLink("/settings#herdr", placeBackend).
		WithURL(herdr.InstallURL, msgHerdrInstallPage)
	if !hostSupported() {
		return fix
	}
	fix.WithAction(health.ActionUseHost, msgRuntimeUseHost)
	// A backend Settings chose wins over config.toml.
	if !env.fromSettings {
		fix.WithCommand("delta-agent config set runtime.backend=direct")
	}
	return fix
}

func serverArgsFor(cfg config.Config) []string {
	var args []string
	if cfg.Herdr.Remote != "" {
		args = append(args, "--remote", cfg.Herdr.Remote)
	}
	return append(args, "--session", cfg.Herdr.Session, "server")
}

// checkRuntime pings the runtime and reads its session. It returns a
// client that answered, or nil.
func checkRuntime(ctx context.Context, env checkEnv, rep health.Reporter) *herdr.Client {
	cfg := env.cfg
	backend := i18n.Args{"backend": backendArg(cfg)}
	title, titleMsg := msgRuntimeTitle.Say(backend)
	direct := cfg.Runtime.Direct()
	check := func(id string, status health.Status) health.Check {
		return health.Check{ID: id, Group: health.GroupRuntime, Status: status, Title: title, TitleMsg: titleMsg}
	}
	fail := func(id string, m i18n.Message, args i18n.Args, err error) {
		c := check(id, health.Fail)
		c.Summary, c.SummaryMsg = m.Say(args)
		if orchestrator.HerdrMissing(cfg) {
			c.Summary, c.SummaryMsg = msgRuntimeNotInstalled.Say(i18n.Args{"binary": cfg.Herdr.Binary})
		}
		c.Explain, c.ExplainMsg = msgRuntimeDownExplain.Say(backend)
		c.Fix = runtimeFix(env)
		if err != nil {
			c.Detail = err.Error()
		}
		rep.Check(c)
	}
	wrongProtocol := func(p *herdr.ProtocolError) {
		c := check("runtime.protocol", health.Fail)
		c.Summary, c.SummaryMsg = msgRuntimeProtocol.Say(i18n.Args{
			"backend": backendArg(cfg), "version": p.Version,
			"have": strconv.Itoa(p.Protocol), "want": strconv.Itoa(p.Want),
		})
		c.Explain, c.ExplainMsg = msgRuntimeProtocolExplain.Say(nil)
		c.Detail = p.Error()
		c.Fix = protocolFix(env)
		rep.Check(c)
	}
	if direct && !hostSupported() {
		c := check("runtime.host", health.Fail)
		c.Summary, c.SummaryMsg = msgRuntimeLinuxOnly.Say(nil)
		c.Explain, c.ExplainMsg = msgRuntimeLinuxOnlyExplain.Say(nil)
		c.Fix = health.NewFix(msgRuntimeFixUseHerdr, nil).WithLink("/settings#herdr", placeBackend)
		rep.Check(c)
		return nil
	}
	hcfg, err := runtimeClientConfig(cfg)
	if err != nil {
		fail("runtime.config", msgRuntimeConfig, backend, err)
		return nil
	}
	sock := hcfg.Socket
	if !direct {
		if sock, err = herdr.SocketPath(cfg.Herdr.Session); err != nil {
			fail("runtime.socket", msgRuntimeSocket, nil, err)
			return nil
		}
	}
	rep.Fact(health.Fact{Label: "socket", Value: sock, Path: true})
	if direct {
		if pid := termhost.PID(sock); pid > 0 {
			rep.Fact(wordedFact("host state", msgFactHostRunning, i18n.Args{"pid": strconv.Itoa(pid)}))
		} else {
			rep.Fact(wordedFact("host state", msgFactHostStopped, nil))
			if !env.server && !env.startHost {
				c := check("runtime.host", health.Info)
				c.Summary, c.SummaryMsg = msgRuntimeHostSkipped.Say(nil)
				rep.Check(c)
				return nil
			}
			hcfg.AutoStart = !env.server
		}
	} else if _, err := os.Stat(sock); err != nil {
		rep.Fact(wordedFact("socket state", msgFactSocketMissing, nil))
	} else {
		rep.Fact(wordedFact("socket state", msgFactSocketPresent, nil))
	}

	client := env.runtime
	dialled := false
	if client == nil {
		client, err = herdr.New(hcfg)
		if p, ok := herdr.AsProtocolError(err); ok {
			wrongProtocol(p)
			return nil
		}
		if err != nil {
			fail("runtime.ping", msgRuntimeUnreachable, backend, err)
			return nil
		}
		dialled = true
	}
	closeDialled := func() {
		if dialled {
			_ = client.Close()
		}
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	pong, err := client.Ping(pctx)
	cancel()
	if p, ok := herdr.AsProtocolError(err); ok {
		wrongProtocol(p)
		closeDialled()
		return nil
	}
	if err != nil {
		fail("runtime.ping", msgRuntimeNoAnswer, i18n.Args{"backend": backendArg(cfg), "socket": sock}, err)
		closeDialled()
		return nil
	}
	ping := check("runtime.ping", health.OK)
	ping.Summary, ping.SummaryMsg = msgRuntimePing.Say(i18n.Args{
		"backend": backendArg(cfg), "version": pong.Version, "protocol": strconv.Itoa(pong.Protocol),
	})
	if !direct && pong.Protocol > herdr.VerifiedProtocol {
		ping.Status = health.Warn
		ping.Summary, ping.SummaryMsg = msgRuntimeNewer.Say(i18n.Args{
			"version": pong.Version, "have": strconv.Itoa(pong.Protocol),
			"verified": herdr.VerifiedVersion, "want": strconv.Itoa(herdr.VerifiedProtocol),
		})
		ping.Explain, ping.ExplainMsg = msgRuntimeNewerExplain.Say(nil)
		ping.Fix = health.NewFix(msgRuntimeNewerFix, i18n.Args{"host": yesNo(hostSupported())}).
			WithLink("/settings#herdr", placeBackend)
	}
	rep.Check(ping)

	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	snap, err := client.Snapshot(sctx)
	cancel()
	if err != nil {
		fail("runtime.snapshot", msgRuntimeSnapshot, backend, err)
		closeDialled()
		return nil
	}
	agents := 0
	for _, a := range snap.Agents {
		if a.Agent != "" {
			agents++
		}
	}
	session := health.Check{ID: "runtime.session", Group: health.GroupRuntime, Status: health.OK}
	session.Title, session.TitleMsg = msgSessionTitle.Say(nil)
	session.Summary, session.SummaryMsg = msgSessionState.Say(i18n.Args{
		"workspaces": len(snap.Workspaces), "panes": len(snap.Panes), "agents": agents,
	})
	rep.Check(session)
	if direct {
		rep.Check(checkHostBuild(buildid.Self(version), pong, agents))
	} else {
		// The manifest check reads herdr's own Claude rules; the terminal
		// host carries its rules in the binary.
		if c, ok := checkClaudeManifest(ctx, cfg.Herdr); ok {
			rep.Check(c)
		}
	}
	return client
}

func protocolFix(env checkEnv) *health.Fix {
	if env.cfg.Runtime.Direct() {
		return health.NewFix(msgRuntimeProtocolFixHost, nil).WithCommand("delta-agent host stop")
	}
	return herdrFix(env, msgRuntimeProtocolFixHerdr)
}

// --- agents ----------------------------------------------------------------

// agentRunner runs the agent CLIs for their version and sign-in; tests
// replace it.
var agentRunner = agentcheck.ExecRunner("")

// The agents' checks. {agent} is an agent platform's name (Claude Code,
// Codex, OpenCode, Antigravity CLI or a custom agent's kind), {kind} its kind
// (claude, codex, opencode, agy): names, kept as they are.
var (
	msgAgentsTitle = i18n.Define("server.health.agents.title", "Agent platforms",
		"Settings › Health: the title of the checks about the agent CLIs as a whole.")
	msgAgentsNone = i18n.Define("server.health.agents.none", "no agent platform is enabled",
		"Settings › Health: a check's finding, in lower case like the other findings.")
	msgAgentsNoneExplain = i18n.Define("server.health.agents.none.explain",
		"Tasks need Claude Code, Codex, OpenCode or Antigravity CLI. Being installed is not enough: Delta Agent uses the ones enabled under Settings › Subscriptions.",
		"Settings › Health: what it means that no agent platform is enabled. Claude Code, Codex, OpenCode and Antigravity CLI are product names.")
	msgAgentsNoneFix = i18n.Define("server.health.agents.none.fix", "Add an agent platform under Settings › Subscriptions",
		"Settings › Health: a fix.")
	msgAgentsNoneFixCommand = i18n.Define("server.health.agents.none.fix.command",
		"Add an agent platform under Settings › Subscriptions, or add the installed ones in config.toml and restart the server",
		"Settings › Health: a fix; the command that writes config.toml (a file name) is shown beside it.")
	msgAgentsNoCLI = i18n.Define("server.health.agents.noCLI", "no agent CLI is installed, and no agent platform is enabled",
		"Settings › Health: a check's finding, in lower case like the other findings. A CLI is a command-line program.")
	msgAgentsNoCLIExplain = i18n.Define("server.health.agents.noCLI.explain",
		"Tasks run in Claude Code, Codex, OpenCode or Antigravity CLI, and Delta Agent finds none of them in PATH.",
		"Settings › Health: what it means that no agent CLI is installed. Claude Code, Codex, OpenCode and Antigravity CLI are product names; PATH is the search path: keep them.")
	msgAgentsNoCLIFix = i18n.Define("server.health.agents.noCLI.fix",
		"Install one, then add it under Settings › Subscriptions. This installs {agent}",
		"Settings › Health: a fix; the command that installs {agent}, a product name, is shown beside it.")
	msgAgentsSignedOut = i18n.Define("server.health.agents.signedOut", "no agent CLI is signed in",
		"Settings › Health: a check's finding, in lower case like the other findings. A CLI is a command-line program.")
	msgAgentsSignedOutExplain = i18n.Define("server.health.agents.signedOut.explain",
		"Every task stops at its agent's sign-in screen until one of them is.",
		"Settings › Health: what it means that no agent CLI is signed in.")
	msgAgentsSignedOutFix = i18n.Define("server.health.agents.signedOut.fix", "Sign one of the installed agents in. This signs {agent} in",
		"Settings › Health: a fix; the command that signs {agent}, a product name, in is shown beside it.")
	msgAgentsUnusable = i18n.Define("server.health.agents.unusable", "none of the enabled agent CLIs is installed",
		"Settings › Health: a check's finding. A CLI is a command-line program.")
	msgAgentsUnusableExplain = i18n.Define("server.health.agents.unusable.explain", "No task can start until one of them is.",
		"Settings › Health: what it means that no enabled agent CLI is installed.")
	msgAgentsUnusableFix = i18n.Define("server.health.agents.unusable.fix",
		"Install one of the agents above, or enable one that is installed", "Settings › Health: a fix.")
	msgAgentInImage = i18n.Define("server.health.agent.inImage", "agent {kind} runs from the container image {image}",
		"Settings › Health: an agent CLI runs in task containers. {image} is an image name.")
	msgAgentMissing = i18n.Define("server.health.agent.missing", "agent {kind} not found in PATH (binary {binary})",
		"Settings › Health: an enabled agent CLI is not installed. PATH is the search path: keep it. {binary} is the program's name, in quotes.")
	msgAgentMissingExplain = i18n.Define("server.health.agent.missing.explain",
		"{agent} is enabled, so tasks may pick it, but they fail to start until it is installed where the server finds it.",
		"Settings › Health: what a missing agent CLI means.")
	msgAgentMissingFix = i18n.Define("server.health.agent.missing.fix", "Install it, or remove it under Settings › Subscriptions",
		"Settings › Health: a fix for a missing agent CLI.")
	msgAgentMissingFixInstall = i18n.Define("server.health.agent.missing.fix.install",
		"Install {agent} (or remove it under Settings › Subscriptions)",
		"Settings › Health: a fix for a missing agent CLI; the install command is shown beside it.")
	msgAgentMissingFixCustom = i18n.Define("server.health.agent.missing.fix.custom",
		"Install it, or correct its binary under [agents.custom] in config.toml",
		"Settings › Health: a fix for a missing custom agent CLI. [agents.custom] and config.toml are a setting and a file: keep them.")
	msgAgentAt = i18n.Define("server.health.agent.at", "agent {kind} {path}",
		"Settings › Health: an agent CLI is installed. {path} is the program's path.")
	msgAgentAtVersion = i18n.Define("server.health.agent.atVersion", "agent {kind} {path} ({version}, tested with {tested})",
		"Settings › Health: an agent CLI is installed. {path} is the program's path, {version} its version, {tested} the range of versions Delta Agent was tested with (2.1.0–2.1.x).")
	msgAgentVersionUnreadExplain = i18n.Define("server.health.agent.version.unread.explain",
		"Delta Agent could not read its version, so it cannot tell whether this {agent} is one it was tested with.",
		"Settings › Health: an agent CLI did not report its version.")
	msgAgentOld = i18n.Define("server.health.agent.old",
		"agent {kind} {version} is older than Delta Agent supports ({min} or later)",
		"Settings › Health: an agent CLI is too old. {version} and {min} are versions.")
	msgAgentOldExplain = i18n.Define("server.health.agent.old.explain",
		"An older {agent} may lack a flag or a log format Delta Agent relies on: its tasks can fail to start, or show no conversation.",
		"Settings › Health: what a too old agent CLI means.")
	msgAgentUpdate = i18n.Define("server.health.agent.update", "Update {agent}",
		"Settings › Health: a fix; the update command is shown beside it.")
	msgAgentNew = i18n.Define("server.health.agent.new",
		"agent {kind} {version} is newer than the versions Delta Agent was tested with ({tested})",
		"Settings › Health: an agent CLI is newer than Delta Agent knows. {version} is a version, {tested} the range Delta Agent was tested with (2.1.0–2.1.x).")
	msgAgentNewExplain = i18n.Define("server.health.agent.new.explain",
		"A newer version usually works. If its tasks misbehave (no conversation, approvals not shown), this is the first thing to suspect: docs/compatibility.md lists what was tested, and a screen Delta Agent cannot read can be captured from the task for a bug report.",
		"Settings › Health: what a newer agent CLI than Delta Agent was tested with means. docs/compatibility.md is a file: keep it.")
)

// sayAgent words an agent check's summary from args, which name its kind.
// doctor pads the kind to line its column up; the panel takes it as it is.
func sayAgent(m i18n.Message, args i18n.Args) (string, *i18n.Msg) {
	msg := m.Msg(args)
	padded := make(i18n.Args, len(args))
	for k, v := range args {
		padded[k] = v
	}
	padded["kind"] = fmt.Sprintf("%-9s", args["kind"])
	return m.Text(padded), msg
}

// checkAgents reports each enabled agent platform: installed, its version
// against the range Delta Agent was verified with, and whether it is signed in.
// The version and sign-in come from internal/agentcheck, as the first-run
// setup asks them, so both say the same.
func checkAgents(ctx context.Context, env checkEnv, rep health.Reporter) {
	cfg := env.cfg
	kinds := cfg.AgentKinds()
	overall := func(id string) health.Check {
		c := health.Check{ID: id, Group: health.GroupAgents, Status: health.Fail}
		c.Title, c.TitleMsg = msgAgentsTitle.Say(nil)
		return c
	}
	// Nothing enabled: the CLIs found here still get their lines, so one run
	// says what is left to do. They are candidates, not problems.
	enabled := len(kinds) > 0
	if !enabled && !cfg.Container.Enabled {
		kinds = installedAgents()
	}
	report := func(c health.Check) {
		if !enabled && c.Status == health.Warn {
			c.Status = health.Info
		}
		rep.Check(c)
	}
	usable := 0
	held := heldAgentLogins(ctx, cfg)
	// signedOut are the sign-in checks of the agents that cannot work until
	// they are signed in; an agent nobody can tell that of is not among them.
	signedOut := map[string]health.Check{}
	for _, kind := range kinds {
		label := agentLabel(kind)
		bin := kind
		custom, isCustom := cfg.CustomAgent(kind)
		if isCustom {
			bin = custom.Binary
		}
		id := "agent." + kind
		if cfg.Container.Enabled {
			image, _ := containerImage(cfg)
			c := health.Check{ID: id + ".installed", Group: health.GroupAgents, Status: health.OK, Title: label}
			c.Summary, c.SummaryMsg = sayAgent(msgAgentInImage, i18n.Args{"kind": kind, "image": image})
			rep.Check(c)
			usable++
			// checkContainer reports the sign-in itself.
			if in, ok := containerSignInCheck(cfg.Container.Home, kind, held[kind]); ok && needsSignIn(ctx, cfg, kind, in) {
				signedOut[kind] = in
			}
			continue
		}
		path, err := exec.LookPath(bin)
		if err != nil {
			fix := health.NewFix(msgAgentMissingFix, nil)
			if hint, ok := agentcheck.Install(kind); ok {
				fix = health.NewFix(msgAgentMissingFixInstall, i18n.Args{"agent": label}).WithCommand(hint.Command)
			} else if isCustom {
				fix = health.NewFix(msgAgentMissingFixCustom, nil)
			}
			c := health.Check{ID: id + ".installed", Group: health.GroupAgents, Status: health.Warn, Title: label}
			c.Summary, c.SummaryMsg = sayAgent(msgAgentMissing, i18n.Args{"kind": kind, "binary": strconv.Quote(bin)})
			c.Explain, c.ExplainMsg = msgAgentMissingExplain.Say(i18n.Args{"agent": label})
			c.Detail = err.Error()
			c.Fix = fix.WithLink("/settings#agents", placeAgents)
			rep.Check(c)
			continue
		}
		usable++
		if isCustom {
			c := health.Check{ID: id + ".installed", Group: health.GroupAgents, Status: health.OK, Title: label}
			c.Summary, c.SummaryMsg = sayAgent(msgAgentAt, i18n.Args{"kind": kind, "path": path})
			rep.Check(c)
			continue
		}
		ver, verErr := agentcheck.Version(ctx, agentRunner, path)
		report(agentVersionCheck(kind, path, ver, verErr))
		in := withHeldSignIns(agentSignInCheck(ctx, cfg, kind, path), held[kind])
		report(in)
		if needsSignIn(ctx, cfg, kind, in) {
			signedOut[kind] = in
		}
	}
	for _, c := range claudeTokenChecks(ctx, cfg) {
		report(c)
	}
	if !enabled {
		rep.Check(noAgentsCheck(overall("agents.none"), cfg, kinds))
	}
	if usable > 0 && len(signedOut) == usable {
		c := overall("agents.signed_in")
		c.Summary, c.SummaryMsg = msgAgentsSignedOut.Say(nil)
		c.Explain, c.ExplainMsg = msgAgentsSignedOutExplain.Say(nil)
		kind := cfg.Agents.Default
		if _, ok := signedOut[kind]; !ok {
			kind = slices.Sorted(maps.Keys(signedOut))[0]
		}
		c.Fix = health.NewFix(msgAgentsSignedOutFix, i18n.Args{"agent": agentLabel(kind)}).WithCommand(signedOut[kind].Fix.Command)
		rep.Check(c)
	}
	if enabled && usable == 0 {
		c := overall("agents.usable")
		c.Summary, c.SummaryMsg = msgAgentsUnusable.Say(nil)
		c.Explain, c.ExplainMsg = msgAgentsUnusableExplain.Say(nil)
		c.Fix = health.NewFix(msgAgentsUnusableFix, nil).WithLink("/settings#agents", placeAgents)
		rep.Check(c)
	}
}

// installedAgents are the built-in agent CLIs on PATH.
func installedAgents() []string {
	var out []string
	for _, kind := range config.BuiltinAgentKinds() {
		if _, err := exec.LookPath(kind); err == nil {
			out = append(out, kind)
		}
	}
	return out
}

// noAgentsCheck completes c for an installation without an enabled agent
// platform: what to enable when CLIs are installed, else what to install.
// Containers bring the CLIs in their image.
func noAgentsCheck(c health.Check, cfg config.Config, installed []string) health.Check {
	if hint, ok := agentcheck.Install(agentcheck.Claude); ok && len(installed) == 0 && !cfg.Container.Enabled {
		c.Summary, c.SummaryMsg = msgAgentsNoCLI.Say(nil)
		c.Explain, c.ExplainMsg = msgAgentsNoCLIExplain.Say(nil)
		c.Fix = health.NewFix(msgAgentsNoCLIFix, i18n.Args{"agent": agentLabel(agentcheck.Claude)}).
			WithCommand(hint.Command).WithLink("/settings#agents", placeAgents)
		return c
	}
	c.Summary, c.SummaryMsg = msgAgentsNone.Say(nil)
	c.Explain, c.ExplainMsg = msgAgentsNoneExplain.Say(nil)
	c.Fix = health.NewFix(msgAgentsNoneFix, nil)
	if len(installed) > 0 {
		c.Fix = health.NewFix(msgAgentsNoneFixCommand, nil).
			WithCommand("delta-agent config set agents.allowed=" + strings.Join(installed, ","))
	}
	c.Fix.WithLink("/settings#agents", placeAgents)
	return c
}

// needsSignIn reports whether in, kind's sign-in check, says that none of
// its tasks can work until it is signed in. A warning alone does not: an
// OpenCode without a provider still runs the models its configuration or a
// free tier gives it, a Codex or Claude set up for another provider needs no
// account, and a Claude account added under Settings signs in on its own.
func needsSignIn(ctx context.Context, cfg config.Config, kind string, in health.Check) bool {
	switch {
	case in.Status != health.Warn, kind == agentcheck.OpenCode, ownProvider(config.AgentReadHome(cfg), kind):
		return false
	case kind == agentcheck.Claude:
		return !hasClaudeAccounts(ctx, cfg)
	default:
		return true
	}
}

// ownProvider reports whether kind's own settings name a provider or key
// that stands in for its account: Codex's model_provider, the key helper or
// provider variables in Claude's settings.json, or Antigravity CLI's
// modelProvider or Gemini API key variable. home is the home agents run in,
// "" for this user's.
func ownProvider(home, kind string) bool {
	codexHome := ""
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return false
		}
		codexHome = strings.TrimSpace(os.Getenv("CODEX_HOME"))
	}
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	switch kind {
	case agentcheck.Codex:
		var cfg struct {
			ModelProvider string `toml:"model_provider"`
		}
		_, err := toml.DecodeFile(filepath.Join(codexHome, "config.toml"), &cfg)
		return err == nil && cfg.ModelProvider != "" && cfg.ModelProvider != "openai"
	case agentcheck.Claude:
		raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
		var settings struct {
			APIKeyHelper string         `json:"apiKeyHelper"`
			Env          map[string]any `json:"env"`
		}
		if err != nil || json.Unmarshal(raw, &settings) != nil {
			return false
		}
		for name := range settings.Env {
			switch name {
			case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY":
				return true
			}
		}
		return settings.APIKeyHelper != ""
	case agentcheck.Agy:
		raw, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"))
		var settings struct {
			ModelProvider string `json:"modelProvider"`
		}
		if err == nil && json.Unmarshal(raw, &settings) == nil && strings.TrimSpace(settings.ModelProvider) != "" {
			return true
		}
		return strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" || strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")) != ""
	}
	return false
}

// agentVersionCheck reports an installed CLI and where its version falls in
// the range Delta Agent was verified with.
func agentVersionCheck(kind, path, ver string, verErr error) health.Check {
	label := agentLabel(kind)
	c := health.Check{ID: "agent." + kind + ".installed", Group: health.GroupAgents, Status: health.OK, Title: label}
	r, _ := agentcheck.RangeFor(kind)
	args := i18n.Args{"kind": kind, "path": path, "version": ver, "agent": label, "tested": r.String()}
	if ver != "" {
		c.Summary, c.SummaryMsg = sayAgent(msgAgentAtVersion, args)
	} else {
		c.Summary, c.SummaryMsg = sayAgent(msgAgentAt, args)
	}
	update, _ := agentcheck.Update(kind)
	switch {
	case verErr != nil:
		c.Status = health.Info
		c.Explain, c.ExplainMsg = msgAgentVersionUnreadExplain.Say(args)
		c.Detail = verErr.Error()
	case agentcheck.Compatibility(kind, ver) == agentcheck.CompatOld:
		c.Status = health.Warn
		args["min"] = r.Min
		c.Summary, c.SummaryMsg = sayAgent(msgAgentOld, args)
		c.Explain, c.ExplainMsg = msgAgentOldExplain.Say(args)
		c.Fix = health.NewFix(msgAgentUpdate, args).WithCommand(update)
	case agentcheck.Compatibility(kind, ver) == agentcheck.CompatNew:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = sayAgent(msgAgentNew, args)
		c.Explain, c.ExplainMsg = msgAgentNewExplain.Say(nil)
	}
	return c
}

// agentSignInCheck asks an agent CLI whether it is signed in, as the
// first-run setup does. Under [agent_user] the server cannot run the CLI as
// that account, so it reads the account's credential files through the home
// view instead.
func agentSignInCheck(ctx context.Context, cfg config.Config, kind, path string) health.Check {
	label := agentLabel(kind)
	c := health.Check{ID: "agent." + kind + ".signed_in", Group: health.GroupAgents}
	args := i18n.Args{"agent": label, "who": "self"}
	c.Title, c.TitleMsg = msgSignInTitle.Say(args)
	login := agentcheck.LoginCommand(kind)
	var in agentcheck.SignIn
	if cfg.AgentUser.Enabled() {
		name := strings.TrimSpace(cfg.AgentUser.Name)
		args["who"], args["user"] = "agentUser", name
		login = fmt.Sprintf("sudo -u %s -i %s", name, login)
		in = homeSignIn(cfg.AgentUser.HomeView, kind)
	} else {
		in = agentcheck.CheckSignIn(ctx, agentRunner, kind, path)
	}
	switch in.State {
	case agentcheck.SignedIn:
		c.Status = health.OK
		switch in.Method {
		case "":
			c.Summary, c.SummaryMsg = msgSignedIn.Say(args)
		case homeCredentials:
			c.Summary, c.SummaryMsg = msgSignedInHome.Say(args)
		default:
			args["method"] = in.Method
			if in.MethodMsg != nil {
				args["method"] = in.MethodMsg
			}
			c.Summary, c.SummaryMsg = msgSignedInHow.Say(args)
		}
	case agentcheck.SignedOut:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgSignedOut.Say(args)
		c.Explain, c.ExplainMsg = msgSignedOutExplain.Say(args)
		if kind == agentcheck.OpenCode {
			c.Summary, c.SummaryMsg = msgSignedOutOpenCode.Say(args)
			c.Explain, c.ExplainMsg = msgSignedOutOpenCodeExplain.Say(nil)
		}
		c.Detail = in.Detail
		c.Fix = health.NewFix(msgSignInFix, args).WithCommand(login)
	default:
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgSignInUnknown.Say(args)
		c.Explain, c.ExplainMsg = msgSignInUnknownExplain.Say(nil)
		c.Detail = in.Detail
		c.Fix = health.NewFix(msgSignInFix, args).WithCommand(login)
	}
	return c
}

// The sign-in checks. {who} is "self" (the server's own user) or
// "agentUser" ([agent_user], named {user}).
var (
	msgSignInTitle = i18n.Define("server.health.agent.signIn.title", "{agent} sign-in",
		"Settings › Health: the title of an agent CLI's sign-in check. {agent} is a product name (Claude Code, Codex, OpenCode, Antigravity CLI).")
	msgSignedIn = i18n.Define("server.health.agent.signedIn", "{agent} is signed in",
		"Settings › Health: an agent CLI is signed in to its account.")
	msgSignedInHow = i18n.Define("server.health.agent.signedIn.method", "{agent} is signed in ({method})",
		"Settings › Health: an agent CLI is signed in. {method} is how (Claude account, API key, a provider's name), worded by its own message unless it is a name.")
	msgSignedInHome = i18n.Define("server.health.agent.signedIn.home", "{agent} is signed in (credentials in its home)",
		"Settings › Health: an agent CLI is signed in for the separate agent user: its home folder holds the CLI's credentials.")
	msgSignedOut = i18n.Define("server.health.agent.signedOut",
		"{agent} is not signed in for {who, select, self {this user} other {the agent user {user}}}",
		"Settings › Health: an agent CLI is not signed in. this user is the account the server runs as; the agent user is the separate account agents run as, {user} its name.")
	msgSignedOutExplain = i18n.Define("server.health.agent.signedOut.explain",
		"{agent} tasks stop at its sign-in screen until it is.",
		"Settings › Health: what a signed-out agent CLI means.")
	msgSignedOutOpenCode = i18n.Define("server.health.agent.signedOut.opencode",
		"OpenCode has no provider signed in for {who, select, self {this user} other {the agent user {user}}}",
		"Settings › Health: OpenCode (a product name) has no model provider signed in. The agent user is the separate account agents run as, {user} its name.")
	msgSignedOutOpenCodeExplain = i18n.Define("server.health.agent.signedOut.opencode.explain",
		"OpenCode tasks have no model to talk to unless a provider's API key is set in its environment or opencode.json.",
		"Settings › Health: what it means that OpenCode has no provider. opencode.json is a file name.")
	msgSignInFix = i18n.Define("server.health.agent.signIn.fix", "Sign {agent} in, in a terminal",
		"Settings › Health: a fix; the sign-in command is shown beside it.")
	msgSignInUnknown = i18n.Define("server.health.agent.signIn.unknown", "Delta Agent could not tell whether {agent} is signed in",
		"Settings › Health: a check's finding.")
	msgSignInUnknownExplain = i18n.Define("server.health.agent.signIn.unknown.explain",
		"If its tasks stop at a sign-in screen, sign it in.",
		"Settings › Health: what to do when an agent CLI's sign-in could not be read.")
)

// homeCredentials is how an agent user's home signs an agent in.
const homeCredentials = "credentials in its home"

// homeSignIn reads whether home holds kind's credential file.
func homeSignIn(home, kind string) agentcheck.SignIn {
	if strings.TrimSpace(home) == "" {
		return agentcheck.SignIn{State: agentcheck.Unknown, Detail: "The agent user's home view is not configured."}
	}
	in, known := container.SignedIn(home, kind)
	switch {
	case !known:
		return agentcheck.SignIn{State: agentcheck.Unknown, Detail: "Delta Agent has no sign-in check for this agent."}
	case in:
		return agentcheck.SignIn{State: agentcheck.SignedIn, Method: homeCredentials}
	default:
		return agentcheck.SignIn{State: agentcheck.SignedOut, Detail: "No credentials in the agent user's home. A sign-in through an environment variable is not seen here."}
	}
}

// --- tools -----------------------------------------------------------------

// checkTools reports git, the programs of Claude's sandbox, the forge CLIs
// and the claude shell wrapper.
func checkTools(ctx context.Context, env checkEnv, rep health.Reporter) {
	checkGit(ctx, rep)
	claude := slices.Contains(env.cfg.AgentKinds(), agentcheck.Claude)
	if claude && hostOS == "linux" && !env.cfg.Container.Enabled {
		rep.Check(sandboxToolsCheck())
	}
	if !env.opts.Full {
		return
	}
	if claude {
		if c, ok := checkClaudeShellWrapper(ctx); ok {
			rep.Check(c)
		}
	}
	if !env.cfg.Network.Offline {
		checkForgeCLIs(ctx, rep, projectHosts(ctx, env).Providers)
	}
}

// gitMinMinor is the oldest git 2.x whose patch-id Delta Agent trusts
// (internal/worktree, patchIDMinMinor).
const gitMinMinor = 39

// The git check. git is a program: its name stays.
var (
	msgGitMissing = i18n.Define("server.health.git.missing", "git is not installed",
		"Settings › Health: a check's finding. git is a program: keep its name.")
	msgGitMissingExplain = i18n.Define("server.health.git.missing.explain",
		"Worktrees, diffs, branches, merges and the Changes view all run git: tasks in a repository cannot start without it.",
		"Settings › Health: what a missing git means. The Changes view is a part of the panel.")
	msgGitMissingFix = i18n.Define("server.health.git.missing.fix",
		"Install git 2.39 or later with your system's package manager", "Settings › Health: a fix.")
	msgGitBroken = i18n.Define("server.health.git.broken", "git at {path} does not run",
		"Settings › Health: a check's finding. {path} is the program's path.")
	msgGitAppleFix = i18n.Define("server.health.git.broken.fix.apple", "Install Apple's command line tools, which hold git",
		"Settings › Health: a fix on macOS; the install command is shown beside it.")
	msgGitNoVersion = i18n.Define("server.health.git.noVersion", "git at {path} did not report its version",
		"Settings › Health: a check's finding. {path} is the program's path.")
	msgGitNoVersionExplain = i18n.Define("server.health.git.noVersion.explain",
		"Delta Agent cannot tell whether it is {min} or later, so it takes squash- and rebase-merged branches for unmerged.",
		"Settings › Health: what a git of unknown version means. {min} is a version.")
	msgGitOld = i18n.Define("server.health.git.old", "git {version} at {path} is older than {min}",
		"Settings › Health: a check's finding. {version} and {min} are versions, {path} the program's path.")
	msgGitOldExplain = i18n.Define("server.health.git.old.explain",
		"Delta Agent cannot then tell a branch whose work was squash- or rebase-merged by its patches, so such branches can read as unmerged.",
		"Settings › Health: what a too old git means.")
	msgGitOldFix = i18n.Define("server.health.git.old.fix", "Install git {min} or later",
		"Settings › Health: a fix. {min} is a version.")
	msgGitOK = i18n.Define("server.health.git.ok", "git {version} at {path}",
		"Settings › Health: git is installed. {version} is its version, {path} its path.")
)

func checkGit(ctx context.Context, rep health.Reporter) {
	c := health.Check{ID: "tools.git", Group: health.GroupTools, Title: "git"}
	path, err := exec.LookPath("git")
	if err != nil {
		c.Status = health.Fail
		c.Summary, c.SummaryMsg = msgGitMissing.Say(nil)
		c.Explain, c.ExplainMsg = msgGitMissingExplain.Say(nil)
		c.Fix = health.NewFix(msgGitMissingFix, nil).WithCommand(health.InstallCommand("git"))
		rep.Check(c)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	out, err := exec.CommandContext(cctx, path, "--version").Output()
	cancel()
	ver := agentcheck.ParseVersion(string(out))
	args := i18n.Args{"path": path, "version": ver, "min": fmt.Sprintf("2.%d", gitMinMinor)}
	if err != nil {
		// macOS ships a /usr/bin/git that only asks for the command line
		// tools until they are installed.
		c.Status = health.Fail
		c.Summary, c.SummaryMsg = msgGitBroken.Say(args)
		c.Explain, c.ExplainMsg = msgGitMissingExplain.Say(nil)
		c.Detail = err.Error()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			c.Detail = firstLine(string(exit.Stderr), err)
		}
		c.Fix = health.NewFix(msgGitMissingFix, nil).WithCommand(health.InstallCommand("git"))
		if hostOS == "darwin" {
			c.Fix = health.NewFix(msgGitAppleFix, nil).WithCommand("xcode-select --install")
		}
		rep.Check(c)
		return
	}
	defer func() { rep.Check(gitIdentityCheck(ctx, path)) }()
	if ver == "" {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgGitNoVersion.Say(args)
		c.Explain, c.ExplainMsg = msgGitNoVersionExplain.Say(args)
		c.Fix = health.NewFix(msgGitMissingFix, nil)
		rep.Check(c)
		return
	}
	parts := strings.Split(ver, ".")
	major, _ := strconv.Atoi(parts[0])
	minor, _ := strconv.Atoi(parts[1])
	if major < 2 || (major == 2 && minor < gitMinMinor) {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgGitOld.Say(args)
		c.Explain, c.ExplainMsg = msgGitOldExplain.Say(nil)
		c.Fix = health.NewFix(msgGitOldFix, args)
		rep.Check(c)
		return
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgGitOK.Say(args)
	rep.Check(c)
}

// --- storage ---------------------------------------------------------------

// Disk space below these leaves the database and worktrees short.
const (
	diskFailBytes = 512 << 20
	diskWarnBytes = 2 << 30
)

// diskSpace measures the disk that holds a path; tests replace it.
var diskSpace = health.DiskSpace

// The storage checks.
var (
	msgDataDirTitle = i18n.Define("server.health.storage.dataDir.title", "Data directory",
		"Settings › Health: the title of the check of the folder that holds Delta Agent's database, logs and worktrees.")
	msgDataDirReadOnly = i18n.Define("server.health.storage.dataDir.readOnly", "the data directory {dir} is not writable",
		"Settings › Health: a check's finding, in lower case like the other findings. {dir} is a folder.")
	msgDataDirReadOnlyExplain = i18n.Define("server.health.storage.dataDir.readOnly.explain",
		"Delta Agent keeps its database, logs, worktrees and backups there: it cannot record tasks or start agents.",
		"Settings › Health: what a data directory Delta Agent cannot write means.")
	msgDataDirReadOnlyFix = i18n.Define("server.health.storage.dataDir.readOnly.fix", "Give the server's user write access to it",
		"Settings › Health: a fix; a command that shows the folder's owner is shown beside it.")
	msgDataDirLater = i18n.Define("server.health.storage.dataDir.later", "data directory {dir} is created when the server starts",
		"Settings › Health: a check's finding, in lower case like the other findings. {dir} is a folder.")
	msgDataDirCannotCreate = i18n.Define("server.health.storage.dataDir.cannotCreate",
		"the data directory {dir} cannot be created: {parent} is not writable",
		"Settings › Health: a check's finding, in lower case like the other findings. {dir} and {parent} are folders.")
	msgDataDirCreateFix = i18n.Define("server.health.storage.dataDir.cannotCreate.fix",
		"Create it for the server's user, or set [storage] data_dir in config.toml to a folder that user can write",
		"Settings › Health: a fix; the command that creates the folder is shown beside it. [storage] data_dir is a setting and config.toml a file: keep them.")
	msgDataDirWritable = i18n.Define("server.health.storage.dataDir.writable", "data directory {dir} is writable",
		"Settings › Health: a check's finding. {dir} is a folder.")
	msgDiskTitle = i18n.Define("server.health.storage.disk.title", "Disk space",
		"Settings › Health: the title of the free disk space check.")
	msgDiskUnmeasured = i18n.Define("server.health.storage.disk.unmeasured", "free disk space not measured",
		"Settings › Health: a check's finding.")
	msgDiskFree = i18n.Define("server.health.storage.disk.free", "{free} free of {total} on the data directory's disk",
		"Settings › Health: free disk space. {free} and {total} are sizes such as 12 GiB.")
	msgDiskLowExplain = i18n.Define("server.health.storage.disk.low.explain",
		"Worktrees, backups and the database grow with every task; when the disk fills, writes fail and tasks stop being recorded.",
		"Settings › Health: what low disk space means.")
	msgDiskLowFix = i18n.Define("server.health.storage.disk.low.fix",
		"Free space, or turn on retention under Settings › Data to remove old tasks",
		"Settings › Health: a fix; a command that lists what takes the space is shown beside it.")
	msgSchemaTitle = i18n.Define("server.health.storage.schema.title", "Database schema",
		"Settings › Health: the title of the check of the database's schema version.")
	msgSchemaUnread = i18n.Define("server.health.storage.schema.unread", "the database's schema version could not be read",
		"Settings › Health: a check's finding.")
	msgSchemaTooNew = i18n.Define("server.health.storage.schema.tooNew",
		"the database (schema {db}) is newer than this build (schema {build})",
		"Settings › Health: a check's finding. {db} and {build} are schema version numbers.")
	msgSchemaTooNewExplain = i18n.Define("server.health.storage.schema.tooNew.explain",
		"A newer Delta Agent build migrated it. This build refuses to start on it, so it cannot touch data it does not understand.",
		"Settings › Health: what a database newer than this build means.")
	msgSchemaTooNewFix = i18n.Define("server.health.storage.schema.tooNew.fix",
		"Run the newer build again, or restore the copy taken before that migration",
		"Settings › Health: a fix; the restore command is shown beside it.")
)

func checkStorage(ctx context.Context, env checkEnv, rep health.Reporter) {
	cfg := env.cfg
	dir := cfg.Storage.DataDir
	// Writable: the database, logs and worktrees all live here.
	w := health.Check{ID: "storage.data_dir", Group: health.GroupStorage}
	w.Title, w.TitleMsg = msgDataDirTitle.Say(nil)
	// Before the first start it does not exist yet: the server makes it in
	// the nearest folder that does.
	at := existingParent(dir)
	dirArgs := i18n.Args{"dir": dir, "parent": at}
	if f, err := os.CreateTemp(at, ".health-*"); err != nil {
		w.Status = health.Fail
		w.Explain, w.ExplainMsg = msgDataDirReadOnlyExplain.Say(nil)
		w.Detail = err.Error()
		if at == dir {
			w.Summary, w.SummaryMsg = msgDataDirReadOnly.Say(dirArgs)
			w.Fix = health.NewFix(msgDataDirReadOnlyFix, nil).WithCommand("ls -ld " + shellArg(dir))
		} else {
			w.Summary, w.SummaryMsg = msgDataDirCannotCreate.Say(dirArgs)
			w.Fix = health.NewFix(msgDataDirCreateFix, nil).WithCommand(`sudo install -d -m 700 -o "$(id -un)" ` + shellArg(dir))
		}
	} else {
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
		w.Status = health.OK
		w.Summary, w.SummaryMsg = msgDataDirWritable.Say(dirArgs)
		if at != dir {
			w.Summary, w.SummaryMsg = msgDataDirLater.Say(dirArgs)
		}
	}
	rep.Check(w)

	d := health.Check{ID: "storage.disk", Group: health.GroupStorage}
	d.Title, d.TitleMsg = msgDiskTitle.Say(nil)
	free, total, err := diskSpace(at)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
	case err != nil:
		d.Status, d.Detail = health.Info, err.Error()
		d.Summary, d.SummaryMsg = msgDiskUnmeasured.Say(nil)
		rep.Check(d)
	default:
		d.Summary, d.SummaryMsg = msgDiskFree.Say(i18n.Args{"free": bytesText(free), "total": bytesText(total)})
		d.Status = health.OK
		if free < diskWarnBytes {
			d.Status = health.Warn
			d.Explain, d.ExplainMsg = msgDiskLowExplain.Say(nil)
			if free < diskFailBytes {
				d.Status = health.Fail
			}
			d.Fix = health.NewFix(msgDiskLowFix, nil).WithCommand("du -sh "+shellArg(at)+"/*").WithLink("/settings#data", placeData)
		}
		rep.Check(d)
	}

	if c, ok := schemaCheck(ctx, cfg); ok {
		rep.Check(c)
	}
	rep.Check(checkStateDirPerms(cfg))
}

// schemaCheck flags a database this build cannot open or will not.
func schemaCheck(ctx context.Context, cfg config.Config) (health.Check, bool) {
	if !fileExists(cfg.Server.DB) {
		return health.Check{}, false
	}
	known := store.SchemaVersion()
	v, err := store.FileSchemaVersion(ctx, cfg.Server.DB)
	c := health.Check{ID: "storage.schema", Group: health.GroupStorage}
	c.Title, c.TitleMsg = msgSchemaTitle.Say(nil)
	switch {
	case err != nil:
		c.Status, c.Detail = health.Warn, err.Error()
		c.Summary, c.SummaryMsg = msgSchemaUnread.Say(nil)
	case v > known:
		c.Status = health.Fail
		c.Summary, c.SummaryMsg = msgSchemaTooNew.Say(i18n.Args{"db": strconv.Itoa(v), "build": strconv.Itoa(known)})
		c.Explain, c.ExplainMsg = msgSchemaTooNewExplain.Say(nil)
		c.Fix = health.NewFix(msgSchemaTooNewFix, nil).WithCommand("delta-agent restore")
	default:
		return c, false
	}
	return c, true
}

// --- security --------------------------------------------------------------

func checkSecurity(ctx context.Context, env checkEnv, rep health.Reporter) {
	cfg := env.cfg
	install := authInstall{fresh: !env.server && !fileExists(cfg.Server.DB)}
	if !cfg.Server.AuthConfigured() {
		install.accounts = accountsExist(ctx, cfg)
	}
	rep.Check(authCheck(cfg, install))
	rep.Check(remoteAccessCheck(cfg, time.Now()))
	if c, ok := tailscaleOperatorCheck(ctx, cfg); ok {
		rep.Check(c)
	}
	rep.Check(secretsKeyCheck(env.secretsKey()))
	if hostOS == "linux" || cfg.Container.Enabled {
		rep.Check(taskScopeCheck(cfg))
	} else if hostOS != "windows" {
		rep.Check(linuxOnlyCheck())
	}
	if hostOS == "darwin" {
		rep.Check(hostFeaturesCheck())
	}
	if !cfg.Container.Enabled {
		checkAgentIsolation(ctx, cfg, rep)
		checkProjectSandbox(ctx, env, rep)
		if hostOS == "linux" {
			checkSandboxSignIns(ctx, cfg, rep)
		}
	}
	if env.runnerSandboxes != nil {
		for _, c := range env.runnerSandboxes(ctx) {
			rep.Check(c)
		}
	}
}

// The API sign-in check. [server] token and token_sha256 are config.toml's
// settings: names that stay.
var (
	msgAuthTitle = i18n.Define("server.health.security.auth.title", "API sign-in",
		"Settings › Health: the title of the check of how Delta Agent's API is protected.")
	msgAuthHashed = i18n.Define("server.health.security.auth.hashed",
		"the API takes the operator's token (config.toml holds only its SHA-256)",
		"Settings › Health: a check's finding, in lower case like the other findings. config.toml is a file name.")
	msgAuthPlain = i18n.Define("server.health.security.auth.plain", "the operator's token is in config.toml in plain text",
		"Settings › Health: a check's finding. config.toml is a file name.")
	msgAuthPlainExplain = i18n.Define("server.health.security.auth.plain.explain",
		"Anything that can read config.toml, an agent running as this user included, can sign in as you and open the secrets key.",
		"Settings › Health: what a token in plain text means.")
	msgAuthPlainFix = i18n.Define("server.health.security.auth.plain.fix",
		"Replace [server] token with token_sha256, the token's SHA-256, and restart the server",
		"Settings › Health: a fix. [server] token and token_sha256 are settings: keep them.")
	msgAuthOpen = i18n.Define("server.health.security.auth.open", "the API takes no token, and the server listens on {addr}",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgAuthOpenPublic = i18n.Define("server.health.security.auth.openPublic", "the API takes no token, and [server] public_url is {url}",
		"Settings › Health: a check's finding. [server] public_url is a setting: keep it. {url} is an address.")
	msgAuthOpenExplain = i18n.Define("server.health.security.auth.open.explain",
		"Anyone who can reach that address could start agents, read every task and change settings, so the server refuses to start this way.",
		"Settings › Health: what an API without a token on the network means.")
	msgAuthOpenFix = i18n.Define("server.health.security.auth.open.fix",
		"Run delta-agent token new: it turns sign-in on and prints a sign-in link. Or listen on 127.0.0.1 only and clear [server] public_url",
		"Settings › Health: a fix. delta-agent token new is a command; [server] public_url is a setting: keep them.")
	msgAuthLocal = i18n.Define("server.health.security.auth.local", "the API takes no token; it listens on this machine only ({addr})",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgAuthOff = i18n.Define("server.health.security.auth.off", "sign-in is switched off ([server] auth = \"off\"); the API listens on this machine only ({addr})",
		"Settings › Health: a check's finding. [server] auth = \"off\" is a setting: keep it. {addr} is a network address.")
	msgAuthLocalExplain = i18n.Define("server.health.security.auth.local.explain",
		"Any program on this machine, another user's or a task's agent included, can call it as you: start agents, answer their questions, mark work done and define checks, which run commands as you.",
		"Settings › Health: what an API without a token on this machine only means.")
	msgAuthLocalFix = i18n.Define("server.health.security.auth.local.fix", "Turn sign-in on under Settings › Access. Or run delta-agent token new, which prints a sign-in link, and restart the server",
		"Settings › Health: a fix. Settings › Access is a place in the panel; delta-agent token new is a command: keep it.")
	msgAuthNextStart = i18n.Define("server.health.security.auth.nextStart", "the next start makes the operator's token and prints a sign-in link",
		"Settings › Health: a check's finding, in lower case like the other findings, before the server has ever run with sign-in on.")
	msgAuthAccounts = i18n.Define("server.health.security.auth.accounts", "people sign in with their user accounts",
		"Settings › Health: a check's finding, in lower case like the other findings.")
)

// authInstall is what authCheck cannot read from the configuration.
type authInstall struct {
	// fresh: the server never ran, so its database does not exist.
	fresh bool
	// accounts: user accounts exist, which ask for a sign-in by themselves.
	accounts bool
}

// authCheck reports how the API is protected.
func authCheck(cfg config.Config, install authInstall) health.Check {
	c := health.Check{ID: "security.auth", Group: health.GroupSecurity}
	c.Title, c.TitleMsg = msgAuthTitle.Say(nil)
	srv := cfg.Server
	addr := i18n.Args{"addr": srv.Addr}
	switch {
	case srv.TokenSHA256 != "":
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgAuthHashed.Say(nil)
	case srv.Token != "":
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgAuthPlain.Say(nil)
		c.Explain, c.ExplainMsg = msgAuthPlainExplain.Say(nil)
		c.Fix = health.NewFix(msgAuthPlainFix, nil).WithCommand(`printf %s "$DELTA_AGENT_TOKEN" | sha256sum`)
	case srv.NeedsToken(install.fresh) && (!install.accounts || srv.CheckExposure() != nil):
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgAuthNextStart.Say(nil)
	case srv.CheckExposure() != nil:
		c.Status = health.Fail
		if srv.PublicURL != "" {
			c.Summary, c.SummaryMsg = msgAuthOpenPublic.Say(i18n.Args{"url": srv.PublicURL})
		} else {
			c.Summary, c.SummaryMsg = msgAuthOpen.Say(i18n.Args{"addr": exposedAt(srv)})
		}
		c.Explain, c.ExplainMsg = msgAuthOpenExplain.Say(nil)
		c.Fix = health.NewFix(msgAuthOpenFix, nil).WithCommand("delta-agent token new")
	case install.accounts:
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgAuthAccounts.Say(nil)
	default:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgAuthLocal.Say(addr)
		if srv.Auth == config.AuthOff {
			c.Summary, c.SummaryMsg = msgAuthOff.Say(addr)
		}
		c.Explain, c.ExplainMsg = msgAuthLocalExplain.Say(nil)
		c.Fix = health.NewFix(msgAuthLocalFix, nil).WithLink("/settings#access", placeAccess)
	}
	return c
}

// exposedAt names the first listener other machines may reach.
func exposedAt(srv config.ServerConfig) string {
	for _, a := range srv.Listeners() {
		if config.ListensBeyondLoopback(a) {
			return a
		}
	}
	return srv.Addr
}

// secretsKeyCheck reports whether the key that seals connection values and
// secrets is protected from an agent that reads the state directory.
func secretsKeyCheck(s orchestrator.SecretsKeyStatus) health.Check {
	c := health.Check{ID: "security.secrets_key", Group: health.GroupSecurity}
	c.Title, c.TitleMsg = msgSecretsTitle.Say(nil)
	c.Summary, c.SummaryMsg = msgSecretsSummary.Say(secretsArgs(s))
	switch {
	// Only admins' passwords and passkeys open it, or will: protected from
	// the agents, but every value is lost with the last of them.
	case s.PasswordsOnly && s.Note != "", !s.Protected && s.Note != "" && s.State != "none":
		c.Status = health.Warn
	case s.Protected || s.State == "none" && s.Note == "":
		c.Status = health.OK
		return c
	case s.Note != "":
		c.Status = health.Warn
	default:
		c.Status = health.Info
		return c
	}
	// A note that is a raw error has no message.
	c.Explain, c.ExplainMsg = s.Note, s.NoteMsg
	c.Fix = health.NewFix(msgSecretsFix, nil).WithLink("/settings#secrets", placeSecrets).WithCommand(health.QuotedCommand(s.Note))
	return c
}

// secretsKeyText is the secrets fact.
func secretsKeyText(s orchestrator.SecretsKeyStatus) (string, *i18n.Msg) {
	return msgFactSecrets.Say(secretsArgs(s))
}

// secretsArgs is the {state} of the secrets key's messages: the key's
// state, or "pending" (none yet) and "sealed" (locked) for a key the
// operator's token protects, "passwords" and "openPasswords" for one only
// admins' passwords and passkeys open.
func secretsArgs(s orchestrator.SecretsKeyStatus) i18n.Args {
	state := s.State
	switch {
	case s.State == "none" && s.Protected:
		state = "pending"
	case s.State == "locked" && s.Protected && s.PasswordsOnly:
		state = "passwords"
	case s.State == "open" && s.Protected && s.PasswordsOnly:
		state = "openPasswords"
	case s.State == "locked" && s.Protected:
		state = "sealed"
	}
	return i18n.Args{"state": state}
}

// The secrets key's fact and check. The key seals connection values and
// secrets; its state is none (nothing sealed yet), plain (stored as it is),
// locked or open.
const secretsStates = "{state, select, " +
	"pending {no key yet; it will be locked with the operator's token} " +
	"sealed {key locked with the operator's token; nothing on disk opens it} " +
	"passwords {key locked with admins' passwords or passkeys alone; nothing on disk opens it} " +
	"openPasswords {key open, locked with admins' passwords or passkeys alone} " +
	"none {key none} plain {key plain} locked {key locked} open {key open} other {key {state}}}"

var (
	msgFactSecrets = i18n.Define("server.health.fact.secrets", secretsStates,
		"Settings › Health, the secrets key fact. The key seals stored connection values and secrets: none is no key yet, "+
			"plain is a key stored as it is, locked is a key only the operator's token opens, open is a key opened for this server."+
			" passwords and openPasswords are a key only admins' passwords and passkeys open, locked or open.")
	msgSecretsTitle = i18n.Define("server.health.security.secrets.title", "Secrets key",
		"Settings › Health: the title of the check of the key that seals stored connection values and secrets.")
	msgSecretsSummary = i18n.Define("server.health.security.secrets", "secrets: "+secretsStates,
		"Settings › Health: the state of the key that seals stored connection values and secrets. none is no key yet, "+
			"plain is a key stored as it is, locked is a key only the operator's token opens, open is a key opened for this server."+
			" passwords and openPasswords are a key only admins' passwords and passkeys open, locked or open.")
	msgSecretsFix = i18n.Define("server.health.security.secrets.fix", "See Settings › Secrets",
		"Settings › Health: a fix that links to a place in the panel.")
)

// taskScopeCheck reports whether tasks get their own memory-limited scope.
// The task memory limits check. {max} and {high} are sizes such as 6G.
var (
	msgScopeImage = i18n.Define("server.health.security.taskScope.image",
		"Delta Agent runs in its container image: the container's own limits bound every task",
		"Settings › Health: a check's finding when Delta Agent itself runs in its Docker image.")
	msgScopeImageExplain = i18n.Define("server.health.security.taskScope.image.explain",
		"There is no systemd in the container to cap each task, and the container may not write its own cgroup. "+
			"A task's build or browser can use all the memory the container may; when that runs out, the kernel kills "+
			"a task's build or browser before an agent or the server. "+
			"An MCP server that runs as a program does not start in the bubblewrap sandbox without such a limit.",
		"Settings › Health: what running inside Delta Agent's container image without per-task cgroups means for task memory. A cgroup is the kernel's group of processes with its own limits.")
	msgScopeImageFix = i18n.Define("server.health.security.taskScope.image.fix",
		"Give the container a memory limit (deploy.resources.limits.memory in compose, or docker run --memory); "+
			"to cap each task at {max}, let it write its own cgroup (Task memory in docs/guides/remote.md)",
		"Settings › Health: a fix. deploy.resources.limits.memory, docker run --memory and docs/guides/remote.md are settings, a command and a file: keep them. {max} is a size such as 6G.")
	msgScopeCgroup = i18n.Define("server.health.security.taskScope.cgroup",
		"each task runs in its own cgroup (memory high {high}, max {max})",
		"Settings › Health: a check's finding where there is no systemd but Delta Agent makes a cgroup per task. {high} and {max} are sizes such as 4G; high slows a task down, max is its limit.")
	msgScopeRanksExplain = i18n.Define("server.health.security.taskScope.ranks.explain",
		"Delta Agent starts each task in a systemd scope capped at {max} when a systemd user manager runs; "+
			"without one, a task's build or browser can take the whole machine, though the kernel kills it "+
			"before an agent or the server when memory runs out. "+
			"An MCP server that runs as a program does not start in the bubblewrap sandbox without such a limit.",
		"Settings › Health: what tasks without a memory limit but with OOM ranks means. systemd is a program; a scope is its group of processes. {max} is a size such as 6G.")
	msgScopeTitle = i18n.Define("server.health.security.taskScope.title", "Task memory limits",
		"Settings › Health: the title of the check of each task's memory limit.")
	msgScopeContainer = i18n.Define("server.health.security.taskScope.container", "each task's container is limited to {max} of memory",
		"Settings › Health: a check's finding, in lower case like the other findings. {max} is a size such as 6G.")
	msgScopeOff = i18n.Define("server.health.security.taskScope.off", "task scopes are off ([task_scope] enabled = false)",
		"Settings › Health: a check's finding. [task_scope] enabled = false is the setting: keep it.")
	msgScopeUnboundedExplain = i18n.Define("server.health.security.taskScope.unbounded.explain",
		"A task's build or browser can use all of this machine's memory.",
		"Settings › Health: what tasks without a memory limit means.")
	msgScopeUnavailable = i18n.Define("server.health.security.taskScope.unavailable", "tasks run without memory limits: {reason}",
		"Settings › Health: a check's finding. {reason} says why (such as no systemd user manager), worded by its own message.")
	msgScopeUnavailableExplain = i18n.Define("server.health.security.taskScope.unavailable.explain",
		"Delta Agent starts each task in a systemd scope capped at {max} when a systemd user manager runs; "+
			"without one, a task's build or browser can take the whole machine. "+
			"An MCP server that runs as a program does not start in the bubblewrap sandbox without such a limit.",
		"Settings › Health: what tasks without a memory limit means. systemd is a program; a scope is its group of processes. {max} is a size such as 6G.")
	msgScopeFix = i18n.Define("server.health.security.taskScope.fix",
		"Run the server inside a systemd user session (with XDG_RUNTIME_DIR set)",
		"Settings › Health: a fix. XDG_RUNTIME_DIR is an environment variable: keep it.")
	msgScopeOn = i18n.Define("server.health.security.taskScope.on",
		"each task runs in its own systemd scope (memory high {high}, max {max})",
		"Settings › Health: a check's finding. {high} and {max} are sizes such as 4G; high slows a task down, max is its limit.")
)

// inPlatformImage reports a server running in Delta Agent's own container
// image, whose Dockerfile sets DELTA_AGENT_IN_CONTAINER.
var inPlatformImage = func() bool { return os.Getenv("DELTA_AGENT_IN_CONTAINER") == "1" }

// taskBoundWithoutSystemd is what bounds a run here without a systemd user
// manager (orchestrator.TaskBoundWithoutSystemd); a test stubs it.
var taskBoundWithoutSystemd = orchestrator.TaskBoundWithoutSystemd

// taskScopeCheck reports what bounds a task's memory on Linux, or in a
// container anywhere; linuxOnlyCheck speaks for the rest.
func taskScopeCheck(cfg config.Config) health.Check {
	c := health.Check{ID: "security.task_scope", Group: health.GroupSecurity}
	c.Title, c.TitleMsg = msgScopeTitle.Say(nil)
	ts := cfg.TaskScope
	args := i18n.Args{"max": ts.MemoryMax, "high": ts.MemoryHigh}
	switch {
	case cfg.Container.Enabled:
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgScopeContainer.Say(args)
	case !ts.TaskScopeEnabled():
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgScopeOff.Say(nil)
		c.Explain, c.ExplainMsg = msgScopeUnboundedExplain.Say(nil)
	default:
		run, why := orchestrator.TaskScopeRunner()
		if run != "" {
			c.Status = health.OK
			c.Summary, c.SummaryMsg = msgScopeOn.Say(args)
			break
		}
		// No systemd user manager: a cgroup of Delta Agent's own, or the
		// agents' descendants ranked for the OOM killer.
		cgroupDir, ranks := taskBoundWithoutSystemd(context.Background())
		if cgroupDir != "" {
			c.Status = health.OK
			c.Summary, c.SummaryMsg = msgScopeCgroup.Say(args)
			break
		}
		if inPlatformImage() {
			c.Status = health.Info
			c.Summary, c.SummaryMsg = msgScopeImage.Say(nil)
			c.Explain, c.ExplainMsg = msgScopeImageExplain.Say(nil)
			c.Fix = health.NewFix(msgScopeImageFix, args)
			break
		}
		c.Status = health.Warn
		args["reason"] = why.Msg(nil)
		c.Summary, c.SummaryMsg = msgScopeUnavailable.Say(args)
		if ranks {
			c.Explain, c.ExplainMsg = msgScopeRanksExplain.Say(args)
		} else {
			c.Explain, c.ExplainMsg = msgScopeUnavailableExplain.Say(args)
		}
		c.Fix = health.NewFix(msgScopeFix, nil).WithCommand("systemctl --user status")
	}
	return c
}

// --- server ----------------------------------------------------------------

// The server's checks and logs.
var (
	msgUITitle = i18n.Define("server.health.server.ui.title", "Web UI",
		"Settings › Health: the title of the check of the panel built into the server.")
	msgUIEmbedded = i18n.Define("server.health.server.ui.embedded", "the web UI is built into this binary",
		"Settings › Health: a check's finding, in lower case like the other findings.")
	msgUIMissing = i18n.Define("server.health.server.ui.missing", "this binary has no web UI",
		"Settings › Health: a check's finding.")
	msgUIMissingExplain = i18n.Define("server.health.server.ui.missing.explain",
		"It was built without the UI (a plain go build), so the browser gets \"UI not built\".",
		"Settings › Health: what a server without its web UI means. go build is a command; \"UI not built\" is the page the browser shows: keep both.")
	msgUIFix = i18n.Define("server.health.server.ui.fix", "Build it with the UI",
		"Settings › Health: a fix; the build command is shown beside it.")
	msgLogServer = i18n.Define("server.health.log.server", "Server log",
		"Settings › Health › Logs: the label of the server's log.")
	msgLogServerStderr = i18n.Define("server.health.log.server.stderr",
		"the server's standard error (a terminal, or the journal of the service that started it)",
		"Settings › Health › Logs: where the server's log goes when it is not a file. The journal is systemd's log.")
	msgLogHost = i18n.Define("server.health.log.host", "Terminal host log",
		"Settings › Health › Logs: the label of the built-in terminal host's log.")
	msgLogHerdr = i18n.Define("server.health.log.herdr", "herdr log",
		"Settings › Health › Logs: the label of herdr's log. herdr is a program: keep its name.")
	msgLogHerdrNote = i18n.Define("server.health.log.herdr.note", "written only when Delta Agent started herdr's server itself",
		"Settings › Health › Logs: why herdr's log may not exist. herdr is a program: keep its name.")

	msgConfigKeysTitle = i18n.Define("server.health.config.title", "Configuration keys",
		"Settings › Health: the title of the check of config.toml's keys (unknown, deprecated or invalid).")
	msgConfigKeysOK = i18n.Define("server.health.config.ok", "no unknown or deprecated keys in config.toml",
		"Settings › Health: a check's finding, in lower case like the other findings. config.toml is the configuration file.")
	msgConfigKeysIssues = i18n.Define("server.health.config.issues",
		"{errors, plural, =0 {no errors} one {# error} other {# errors}}, {warnings, plural, =0 {no warnings} one {# warning} other {# warnings}} in config.toml",
		"Settings › Health: a check's finding about config.toml's keys. errors and warnings are counts.")
	msgConfigKeysExplain = i18n.Define("server.health.config.explain",
		"Unknown keys are ignored by the server, so a setting with a typo does not take effect; deprecated keys still work but should be replaced.",
		"Settings › Health: what unknown and deprecated configuration keys mean. config.toml is the configuration file.")
	msgConfigKeysFix = i18n.Define("server.health.config.fix", "Correct the keys named in config.toml",
		"Settings › Health: a fix; the check command is shown beside it. config.toml is the configuration file.")
)

func checkServer(ctx context.Context, env checkEnv, rep health.Reporter) {
	if c, ok := osCheck(); ok {
		rep.Check(c)
	}
	checkListeners(ctx, env, rep)
	ui := health.Check{ID: "server.ui", Group: health.GroupServer}
	ui.Title, ui.TitleMsg = msgUITitle.Say(nil)
	if api.UIEmbedded() {
		ui.Status = health.OK
		ui.Summary, ui.SummaryMsg = msgUIEmbedded.Say(nil)
	} else {
		ui.Status = health.Fail
		ui.Summary, ui.SummaryMsg = msgUIMissing.Say(nil)
		ui.Explain, ui.ExplainMsg = msgUIMissingExplain.Say(nil)
		ui.Fix = health.NewFix(msgUIFix, nil).WithCommand("make build")
	}
	rep.Check(ui)
	if env.configIssuesChecked {
		rep.Check(configKeysCheck(env))
	}
	if c, ok := loginServiceCheck(env, lookupLoginService(ctx, env)); ok {
		rep.Check(c)
	}
	for _, l := range logFiles(env) {
		rep.Log(l)
	}
}

// configKeysCheck reports config.Check's findings for config.toml: unknown
// keys, deprecated keys in use and values that fail validation. Unknown or
// invalid keys fail the check (a typo silently ignores the setting); a
// deprecated key is a warning.
func configKeysCheck(env checkEnv) health.Check {
	c := health.Check{ID: "server.config_keys", Group: health.GroupServer}
	c.Title, c.TitleMsg = msgConfigKeysTitle.Say(nil)
	if len(env.configIssues) == 0 {
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgConfigKeysOK.Say(nil)
		return c
	}
	errors, warnings := 0, 0
	lines := make([]string, 0, len(env.configIssues))
	for _, issue := range env.configIssues {
		if issue.Severity == config.SeverityError {
			errors++
		} else {
			warnings++
		}
		path := env.configPath
		if path == "" {
			path = "config.toml"
		}
		lines = append(lines, configIssueText(path, issue))
	}
	c.Status = health.Warn
	if errors > 0 {
		c.Status = health.Fail
	}
	c.Summary, c.SummaryMsg = msgConfigKeysIssues.Say(i18n.Args{"errors": errors, "warnings": warnings})
	c.Explain, c.ExplainMsg = msgConfigKeysExplain.Say(nil)
	c.Detail = strings.Join(lines, "\n")
	fix := health.NewFix(msgConfigKeysFix, nil)
	if env.configPath != "" {
		fix.WithCommand("delta-agent config check --config " + shellArg(env.configPath))
	} else {
		fix.WithCommand("delta-agent config check")
	}
	c.Fix = fix
	return c
}

// logFiles lists the logs worth reading: the server's, and the runtime's.
func logFiles(env checkEnv) []health.LogFile {
	cfg := env.cfg
	file := func(label i18n.Message, path string) health.LogFile {
		l := health.LogFile{Path: path}
		l.Label, l.LabelMsg = label.Say(nil)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			l.Exists, l.Size = true, info.Size()
		}
		return l
	}
	var out []health.LogFile
	server := os.Getenv("DELTA_AGENT_LOG")
	if env.server {
		// The server logs to its standard error; scripts/start.sh and the
		// login service point that at a file.
		if target, err := os.Readlink("/proc/self/fd/2"); err == nil && filepath.IsAbs(target) && !strings.HasPrefix(target, "/dev/") {
			server = target
		}
	}
	if server == "" {
		server = filepath.Join(cfg.Storage.DataDir, "server.log")
	}
	sl := file(msgLogServer, server)
	if env.server && !sl.Exists {
		sl = health.LogFile{}
		sl.Label, sl.LabelMsg = msgLogServer.Say(nil)
		sl.Note, sl.NoteMsg = msgLogServerStderr.Say(nil)
	}
	out = append(out, sl)
	if cfg.Runtime.Direct() {
		out = append(out, file(msgLogHost, filepath.Join(cfg.Storage.DataDir, "host.log")))
	} else if cfg.Herdr.Remote == "" {
		if p, err := herdr.SessionLogPath(cfg.Herdr.Session); err == nil {
			l := file(msgLogHerdr, p)
			if !l.Exists {
				l.Note, l.NoteMsg = msgLogHerdrNote.Say(nil)
			}
			out = append(out, l)
		}
	}
	return out
}

// --- helpers ---------------------------------------------------------------

func bytesText(n uint64) string {
	const gib = 1 << 30
	if n >= 10*gib {
		return fmt.Sprintf("%.0f GiB", float64(n)/gib)
	}
	if n >= gib {
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	}
	return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
}

// shellArg quotes s for a command shown to copy, when it needs quoting.
func shellArg(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == '~' || r == '+' ||
			r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
