// Command delta-agent runs the local agent control plane.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/api"
	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/servetls"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

func main() {
	args := os.Args[1:]
	// A box is started from its run's environment, before anything clears it.
	if sandbox.RunCommand(args) {
		return
	}
	// Consumers need the caller's credentials only until they have read them.
	switch {
	case len(args) > 0 && callsAsTask(args[0]):
	case len(args) == 0:
		clearTaskEnv()
	case args[0] == "token" || args[0] == "pause" || args[0] == "resume" || args[0] == "stop-all" || args[0] == "runner" ||
		args[0] == agentBridgeCommand:
	default:
		clearTaskEnv()
	}
	if len(args) > 0 {
		switch args[0] {
		case "paths":
			runPaths(args[1:])
			return
		case "serve":
			os.Exit(runServe(args[1:]))
		case "doctor":
			runDoctor(args[1:])
			return
		case "bug-report":
			runBugReport(args[1:])
			return
		case "host":
			runHost(args[1:])
			return
		case "attach":
			runAttach(args[1:])
			return
		case "runner":
			runRunner(args[1:])
			return
		case "backup":
			runBackup(args[1:])
			return
		case "export":
			runExport(args[1:])
		case "import":
			runImport(args[1:])
		case "pack":
			runPack(args[1:])
			return
		case "restore":
			runRestore(args[1:])
			return
		case "db":
			runDB(args[1:])
			return
		case "secrets":
			runSecrets(args[1:])
			return
		case "token":
			runToken(args[1:])
			return
		case "config":
			runConfig(args[1:])
			return
		case "user":
			runUser(args[1:])
			return
		case "pause":
			runPause(args[1:])
			return
		case "resume":
			runResume(args[1:])
			return
		case "stop-all":
			runStopAll(args[1:])
			return
		case "task":
			runTask(args[1:])
			return
		case "issue":
			runIssue(args[1:])
			return
		case "project":
			runProject(args[1:])
			return
		case "mcp":
			runMCP(args[1:])
			return
		case "container":
			runContainer(args[1:])
			return
		case "agent-user":
			runAgentUser(args[1:])
			return
		case "service":
			runService(args[1:])
			return
		case "uninstall":
			runUninstall(args[1:])
			return
		case agentBridgeCommand:
			runAgentBridge(args[1:])
			return
		case scratchpadCleanCommand:
			runScratchpadClean(args[1:])
			return
		case "update":
			runUpdate(args[1:])
			return
		case "version", "--version", "-v":
			fmt.Println(version)
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}
	os.Exit(runServe(args))
}

func usage() {
	fmt.Print(`delta-agent — local control plane for coding agents

Usage:
  delta-agent [flags]              start the server (default)
  delta-agent serve [flags]        start the server
  delta-agent doctor [flags]       check the runtime (herdr or terminal host), config and agent health
  delta-agent doctor --e2e         end-to-end check: create a workspace, run an agent, prompt it
  delta-agent doctor --fix-usage   recount ended Claude runs' token usage (backs up first; --dry-run previews)
  delta-agent bug-report [--task ID]
                                write a zip for a bug report: versions, the checks, the
                                effective configuration and the end of the logs, with
                                secrets, addresses and private folders taken out; with a
                                task, its runs and timeline (--messages adds its brief and
                                conversation). Nothing is sent anywhere.
  delta-agent host [status|stop]   run, inspect or stop the built-in terminal host
                                ([runtime] backend = "direct"; serve starts it on demand)
  delta-agent runner --server URL  run this machine's agents for a Delta Agent server elsewhere
                                (token in DELTA_AGENT_RUNNER_TOKEN or --token-file; see
                                Settings › Runners on the server)
  delta-agent attach [TASK]        show a task's agent from the terminal host here and type
                                into it (Ctrl-] detaches); without TASK, list them
  delta-agent backup [--out PATH]  write a compressed database backup (raw SQLite if PATH is not .zst)
  delta-agent restore [BACKUP]     list the backups, or replace the database with one
                                (stop the server first; --check only checks it;
                                --user NAME: an admin's password (stdin) opens a
                                locked secrets key to check it opens the backup)
  delta-agent db compact           shrink the database file after deletions (stop the
                                server first; VACUUM INTO a checked copy, swap it in)
  delta-agent export [--out PATH]  write a JSON export (--out - for stdout)
  delta-agent import <SRC>         import a pack file, directory, starter id or git URL
  delta-agent pack export|preview|import|starters
                                share or import agents, skills, memories, rubrics and templates
  delta-agent service install      start the server at login, and now: a systemd user service
                                on Linux, a launchd agent on macOS (--boot: at boot too, on
                                Linux; --replace: take over from a server running here)
  delta-agent service status|start|stop|restart|logs [-f]|uninstall
                                manage it; stopping the server never ends an agent
                                (delta-agent service help says more)
  delta-agent uninstall [--keep-data] [--yes] [--config PATH]
                                remove Delta Agent from this machine: service, terminal host,
                                scopes, worktrees, branches, artifacts, runtime files,
                                data and config (--keep-data keeps the database, backups,
                                secrets key and worktrees); refuses while tasks are live,
                                prints the herdr and agent-user steps to do by hand
  delta-agent agent-user setup     create the separate account agents run as ([agent_user]) and
                                its sudo rule, through sudo (Linux; --dry-run previews);
                                agent-user remove undoes it
  delta-agent container build      build the agent image for [container] (--pull: newest agents)
  delta-agent container login [AGENT]
                                sign an agent in inside a container (default claude);
                                codex or agy with --sandbox: for its tasks in projects
                                with the sandbox on
  delta-agent container shell      open a shell in a container with the container home
  delta-agent token url            print a one-time link that signs a browser in to the
                                running server, without the operator token
  delta-agent token new            make a new operator token (also: token rotate):
                                config.toml gets its SHA-256, the token and a
                                sign-in link are printed once
                                (--if-missing: only when none is set;
                                --current-token-stdin: relock a locked secrets key)
  delta-agent config set KEY=VALUE…
                                change config.toml settings, keeping its comments
                                (e.g. server.public_url=https://platform.example.com)
  delta-agent config unset KEY…    remove settings so their defaults apply
  delta-agent config check         validate config.toml: unknown, deprecated and invalid keys
                                 with line numbers and accepted values
  delta-agent config show          print config.toml with defaults and value sources
                                 (--effective adds the Settings overrides; --json for scripts)
  delta-agent secrets status       show whether the secrets key is locked
  delta-agent secrets relock       lock the secrets key under a new operator token
                                (stdin: the current token, then the new one;
                                an empty new token stores the key plain;
                                --user NAME: that admin's password replaces the
                                current token)
  delta-agent secrets scrub        mask secret values and credentials in text stored
                                before masking (--dry-run counts; --token-stdin,
                                or --user NAME with an admin's password on stdin,
                                opens a locked key)
  delta-agent user list            show the user accounts (sign-in with roles)
  delta-agent user add NAME --role admin|operator|viewer [--name TEXT]
                                add an account; the first must be an admin and
                                switches sign-in on (password on stdin)
  delta-agent user passwd NAME     set a new password (stdin); signs them out
  delta-agent user role NAME ROLE  change a role; disable|enable|remove NAME too
                                (these work on the database, server running or not)
  delta-agent pause [status]       hold new agent work: the queue, schedules, triggers and
                                subtasks (--project ID|NAME|PATH for one project,
                                --reason TEXT); status shows what is paused
  delta-agent resume               lift a pause (--project for a project's own pause)
  delta-agent stop-all             pause, then stop every active task (asks first;
                                --yes, --project, --reason)
                                These three talk to the running server: DELTA_AGENT_URL or
                                [server] addr, with DELTA_AGENT_TOKEN, [server] token or a
                                short sign-in made in the server's data directory.
  delta-agent task new|list|show|reply|approve|stop|done
                                drive tasks over the HTTP API (--json for scripts)
  delta-agent issue new|list    create or list issues in a project (--json for scripts)
  delta-agent project list|use  list projects or save the default project for this server
  delta-agent mcp               run a stdio MCP server exposing tasks, issues, projects
                                and artifacts (same auth and human gates as the API)
  delta-agent update [--check] [--version X.Y.Z] [--from SOURCE] [--manifest URL|PATH] [--dir PATH]
                                upgrade an install-script install in one step; other installs
                                print the command to run instead (--check only reports)
  delta-agent paths             print config file, data directory and server address
  delta-agent version           print the version

Flags:
  --config PATH      configuration file (default ~/.config/delta-agent/config.toml)
  --addr ADDR        override the listen address (default 127.0.0.1:8789)
  --log-level LVL    debug|info|warn|error (default info)
  --log-format FMT   text|json (default text, or [logs] format)
  --no-open          do not open the first start's sign-in link in a browser
`)
}

// newLogger builds the slog handler for serve. An empty format falls back to
// text; anything other than text/json is a configuration error.
func newLogger(format string, level slog.Level) (*slog.Logger, error) {
	format, err := config.NormalizeLogFormat(format)
	if err != nil {
		return nil, err
	}
	opts := &slog.HandlerOptions{Level: level}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts)), nil
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts)), nil
}

// agentReadHome is where transcripts are read from: the view of the agent
// user's home, the container home, or "" for the server's own home.
func agentReadHome(cfg config.Config) string {
	return config.AgentReadHome(cfg)
}

func logLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// servePlatformMessage explains why delta-agent serve cannot run on goos, or is
// empty when it can. Native Windows is refused before config, directories or
// the instance lock are touched, with the supported path instead of the lock
// failure that would otherwise be the first thing the user sees.
func servePlatformMessage(goos string) string {
	if goos != "windows" {
		return ""
	}
	return "Delta Agent's server does not run on native Windows: it needs Unix file locks and PTYs.\n" +
		"Run it inside WSL 2 (see docs/user/getting-started/install.md, Windows: run inside WSL 2) or use the container image (docs/guides/remote.md).\n" +
		"Open http://127.0.0.1:8789 in your Windows browser, and keep projects in the Linux filesystem (not /mnt/c)."
}

// lockErrorTitle is the log line for a failed instance lock: another server
// holding it is not the only reason taking it can fail (an unsupported
// system, a permission or a filesystem error).
func lockErrorTitle(err error) string {
	if errors.Is(err, instancelock.ErrLocked) {
		return "another instance is running"
	}
	return "cannot take the instance lock"
}

// runServe runs the server until a signal or a listener that fails, and
// returns the process's exit status: 1 when a listener could not serve (a
// port in use, say), after the same orderly shutdown.
func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	addr := fs.String("addr", "", "listen address override")
	level := fs.String("log-level", "info", "log level")
	logFormat := fs.String("log-format", "", "log format: text|json")
	noOpen := fs.Bool("no-open", false, "do not open the first start's sign-in link in a browser")
	_ = fs.Parse(args)
	// A misspelt command must not start a server: `platform servce` would
	// otherwise serve.
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "delta-agent: unknown command %q (delta-agent help lists them)\n", fs.Arg(0))
		return 2
	}
	if msg := servePlatformMessage(hostOS); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		return 1
	}
	// The server's own build, which the terminal host's is compared with.
	build := buildid.Self(version)

	// Bootstrap a text logger so config errors are readable; the real logger
	// (text or JSON) is built once the config has been loaded.
	boot := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel(*level)}))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		boot.Error("load config", "err", err)
		os.Exit(1)
	}
	format := *logFormat
	if format == "" {
		format = cfg.Logs.Format
	}
	logger, err := newLogger(format, logLevel(*level))
	if err != nil {
		boot.Error("log format", "err", err)
		os.Exit(1)
	}
	slog.SetDefault(logger)
	// A server restarted from a task's pane inherits that run's wrapper
	// directory first on PATH; the agent binaries it runs and the processes
	// it starts must find the real agents.
	if dropped := orchestrator.ScrubTaskScopePath(); len(dropped) > 0 {
		logger.Warn("dropped task-scope wrapper directories from PATH", "dirs", dropped)
	}
	addAgentInstallDirs(cfg)
	if err := keepMemoryPrivate(); err != nil {
		logger.Warn("could not make the server's memory private; other processes of this user may read the opened secrets key", "err", err)
	}
	if *addr != "" {
		cfg.Server.Addr = *addr
	}
	// A server that should ask for a sign-in and has no token makes one once
	// its database is open (prepareSignIn). Any other that would listen
	// beyond this machine, or behind a public URL, without the operator's
	// token refuses here: anyone who reaches the address could start agents
	// as this user.
	needsToken := cfg.Server.NeedsToken(!fileExists(cfg.Server.DB))
	refuseExposed := func() {
		if err := cfg.Server.CheckExposure(); err != nil {
			logger.Error("refusing to start", "err", err)
			fmt.Fprintf(os.Stderr, "\n%v\n", err)
			os.Exit(1)
		}
	}
	if !needsToken {
		refuseExposed()
	}
	// HTTPS is prepared before anything else starts, so a certificate file
	// that does not load fails the start.
	var tlsSetup *servetls.Setup
	if cfg.Server.ServesTLS() {
		if tlsSetup, err = servetls.New(cfg.Server, logger); err != nil {
			logger.Error("https", "err", err)
			os.Exit(1)
		}
	}
	if err := cfg.EnsureDirs(); err != nil {
		logger.Error("create data dirs", "err", err)
		os.Exit(1)
	}
	// Refuse to share the database before touching it; the runtime lock is
	// taken after the store is open because Settings may have replaced the
	// file's backend.
	locks, err := instancelock.AcquireDatabase(cfg)
	if err != nil {
		logger.Error(lockErrorTitle(err), "err", err)
		os.Exit(1)
	}
	defer locks.Release()

	// Installed before the store opens so SIGINT/SIGTERM can interrupt a
	// long migration; the interrupted one rolls back and resumes next start.
	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.OpenContext(rootCtx, cfg.Server.DB, storeOptions(cfg, logger)...)
	if err != nil {
		var tooNew *store.SchemaTooNewError
		if errors.As(err, &tooNew) {
			logger.Error("database schema is newer than this build; refusing to start",
				"db_schema", tooNew.Version, "build_schema", tooNew.Known, "path", cfg.Server.DB, "restore", tooNew.Backup)
			fmt.Fprintf(os.Stderr, "\n%s\n", tooNew.Error())
			os.Exit(1)
		}
		logger.Error("open database", "err", err, "path", cfg.Server.DB)
		os.Exit(1)
	}
	defer st.Close()

	shownConfig := *cfgPath
	if shownConfig == "" {
		shownConfig, _ = config.DefaultPath()
	} else {
		shownConfig = config.Expand(shownConfig)
	}
	var firstCode string
	if cfg, firstCode, err = prepareSignIn(rootCtx, st, shownConfig, cfg, needsToken); err != nil {
		logger.Error("make the operator token", "err", err)
		os.Exit(1)
	}
	refuseExposed()

	// Settings stores the runtime backend as an override. Build the first
	// client, and take the runtime lock, for the backend it last chose; New
	// layers every override on the file configuration afterwards.
	runtimeCfg, settings, err := orchestrator.StartupSettings(rootCtx, st, cfg)
	if err != nil {
		logger.Error("cannot determine outbound policy from stored settings", "err", err)
		return 1
	}
	if err := locks.AcquireRuntime(runtimeCfg); err != nil {
		logger.Error(lockErrorTitle(err), "err", err)
		os.Exit(1)
	}

	hcfg, err := runtimeClientConfig(runtimeCfg)
	if err != nil {
		logger.Error("runtime backend", "err", err, "backend", runtimeCfg.Runtime.Backend)
		os.Exit(1)
	}
	h, err := herdr.NewReconnecting(hcfg)
	if err != nil {
		logger.Error("invalid "+backendName(runtimeCfg)+" configuration", "err", err, "session", runtimeCfg.Herdr.Session)
		os.Exit(1)
	}
	defer h.Close()
	if !h.Ready() {
		logger.Warn(backendName(runtimeCfg)+" is not ready; retrying in the background", "backend", runtimeCfg.Runtime.Backend)
	}

	bus := events.New()
	// List prices put a cost on Codex and subscription OpenCode usage. The
	// built-in snapshot serves at once; the refresher lays the cached and
	// then the fetched catalog over it.
	prices := pricing.NewCatalog()
	refresher := &pricing.Refresher{Catalog: prices, CachePath: cfg.Pricing.CachePath, Logger: logger}
	refresher.URL = cfg.Pricing.URL
	// With a separate agent user the agents' own logs live in that user's
	// home, which the server reads through its view.
	registry := transcript.NewRegistry(transcript.Deps{HomeDir: agentReadHome(cfg), Prices: prices})
	orch := orchestrator.New(orchestrator.Deps{
		Config: cfg, Settings: settings, Store: st, Herdr: h, Locks: locks, Bus: bus, Transcript: registry, Prices: prices, Logger: logger,
		Build: build, ConfigPath: shownConfig, InvokedBy: invokingTask,
	})
	defer orch.Close()
	// Start only after the stored offline and refresh overrides are live.
	refresher.Enabled = orch.RefreshPrices
	refresher.Client = &http.Client{Timeout: time.Minute, Transport: orchestrator.OutboundTransport{Offline: func() bool { return !orch.RefreshPrices() }}}
	go refresher.Run(rootCtx)
	if err := orch.ConnectionCatalogError(); err != nil {
		logger.Error("connection catalogue", "err", err)
		fmt.Fprintf(os.Stderr, "\n%v\n", err)
		return 1
	}
	// One plan-usage collector serves the top bar and the limit-aware queue,
	// so the queue reuses the cached readings instead of asking providers on
	// its own. The collector lists Claude accounts through the orchestrator,
	// which is why it is connected after New.
	usage := api.NewLimitsCollector(orch, version)
	orch.SetUsageSource(usage)

	// Every project ships with the platform guide skills. Seeding is
	// idempotent and runs before the API starts serving.
	if n, err := orch.EnsureBuiltinSkills(rootCtx); err != nil {
		logger.Warn("seed builtin skills", "err", err)
	} else if n > 0 {
		logger.Info("builtin skills seeded", "count", n)
	}

	// Retention is opt-in and runs once at boot, then daily.
	orch.StartRetention(rootCtx)
	// Scheduled backups run daily at [storage] backup_time local.
	orch.StartBackups(rootCtx)
	// The opt-in release check runs daily when enabled and online.
	orch.StartUpdates(rootCtx)
	// Saving a secret or connection value scrubs it from the text stored
	// before, in the background.
	orch.StartSecretScrub(rootCtx)
	// Older tool results that stored screenshots as base64 get short
	// placeholders once, in the background, leaving their search rows in step.
	orch.StartMessageImageCleanup(rootCtx)
	// Each agent CLI's version, for Settings and each run's record.
	orch.WarmAgentVersions(rootCtx)
	// `delta-agent user` may have changed accounts while the server was down:
	// a slot of an account that may no longer open the key goes.
	orch.PruneKeySlots(rootCtx)

	if h != nil {
		go func() {
			// Wait for the reconnect supervisor instead of snapshotting a
			// herdr that is still starting. The HTTP server keeps serving in
			// degraded mode while this waits.
			if err := h.WaitReady(rootCtx); err != nil {
				if rootCtx.Err() == nil && !errors.Is(err, herdr.ErrClosed) {
					logger.Warn(backendName(runtimeCfg)+" is not ready; reconcile skipped", "err", err)
				}
				return
			}
			logger.Info(backendName(runtimeCfg) + " ready; reconciling")
			if err := orch.StartReconcile(rootCtx); err != nil {
				logger.Error("reconcile failed", "err", err)
			}
		}()
	}

	apiOpts := api.Options{
		Token:          cfg.Server.Token,
		TokenSHA256:    cfg.Server.TokenSHA256,
		AllowedOrigins: cfg.Server.AllowedOrigins,
		AllowedHosts:   cfg.Server.AllowedHosts,
		Addr:           cfg.Server.Addr,
		PublicURL:      cfg.Server.PublicURL,
		Limits:         usage,
		// Settings › Health runs doctor's checks against the live
		// configuration and runtime client.
		Checks: func(ctx context.Context, opts health.Options, rep health.Reporter) {
			live := orch.RuntimeClient()
			effective := orch.Config()
			configIssues, issuesChecked := configIssuesFor(shownConfig)
			client := runChecks(ctx, checkEnv{
				cfg: effective, configPath: shownConfig, opts: opts,
				fromSettings: effective.Runtime.Backend != cfg.Runtime.Backend,
				runtime:      live, server: true, secrets: orch.SecretsKey, outbound: orch.OutboundChecks, runnerSandboxes: orch.RunnerSandboxChecks,
				configIssues: configIssues, configIssuesChecked: issuesChecked,
			}, rep)
			if client != nil && client != live {
				_ = client.Close()
			}
		},
		// Report a problem describes the installation as `platform
		// bug-report` does, with the runtime the server last reached.
		Environment: func(ctx context.Context) bugreport.Environment {
			return bugReportEnvironment(ctx, orch.Config(), "server", healthVersion(orch.Health(ctx)))
		},
	}
	apiSrv := api.NewWithOptions(orch, logger, version, apiOpts)
	apiSrv.StartHealthChecks(rootCtx)
	// Task containers reach the API through their run's gateway, with the
	// run's token only; this also reopens the gateways of live runs.
	orch.SetContainerAPI(apiSrv.ContainerHandler)
	// The database opened and the startup checks passed: the copy an offline
	// compaction kept beside the database is no longer needed.
	if removed, err := store.RemoveCompactPrevious(cfg.Server.DB); err != nil {
		logger.Warn("remove the database copy kept from compaction", "err", err)
	} else if removed != "" {
		logger.Info("removed the database copy kept from compaction", "path", removed)
	}
	// net/http's own errors: a handler's panic as a warning, a scanner's
	// failed TLS handshake at debug.
	httpErrors := servetls.ErrorLog(logger)
	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          httpErrors,
	}
	// Shutdown waits for active requests without cancelling them, and an
	// event stream lasts until its browser tab closes. End the streams when
	// shutdown begins so an open UI does not hold it for the full grace.
	srv.RegisterOnShutdown(apiSrv.CloseStreams)
	servers := []*http.Server{srv}
	var listenFailed atomic.Bool
	serveOne := func(s *http.Server, what string, listen func() error) {
		if err := listen(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error(what, "err", err, "addr", s.Addr)
			listenFailed.Store(true)
			stop()
		}
	}
	go func() {
		logger.Info("delta-agent listening", "addr", cfg.Server.Addr, "backend", runtimeCfg.Runtime.Backend,
			"herdr_session", hcfg.Session, "db", cfg.Server.DB,
			"data_dir", cfg.Storage.DataDir,
			"version", version, "build", build.ID, "auth", cfg.Server.AuthConfigured(),
			"public_url", cfg.Server.PublicURL, "log_format", format)
		announceSignIn(os.Stderr, logger, format, cfg, firstCode, signInOpen(rootCtx, st, cfg))
		if firstCode != "" && !*noOpen && format != "json" && cfg.Server.PublicURL == "" {
			if argv := thisDesktop(rootCtx).opener(signInLink(cfg, firstCode)); argv != nil {
				go openSignIn(rootCtx, os.Stderr, cfg, argv)
			}
		}
		serveOne(srv, "http server", srv.ListenAndServe)
	}()
	if tlsSetup != nil {
		secure := &http.Server{
			Addr:              cfg.Server.HTTPSAddr,
			Handler:           servetls.HSTS(apiSrv.Handler()),
			TLSConfig:         tlsSetup.TLS,
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       120 * time.Second,
			ErrorLog:          httpErrors,
		}
		servers = append(servers, secure)
		go func() {
			logger.Info("delta-agent listening for https", "addr", cfg.Server.HTTPSAddr, "public_url", cfg.Server.PublicURL, "certificate", tlsSetup.Describe)
			serveOne(secure, "https server", func() error { return secure.ListenAndServeTLS("", "") })
		}()
		if cfg.Server.HTTPAddr != "" {
			plain := &http.Server{
				Addr:              cfg.Server.HTTPAddr,
				Handler:           tlsSetup.Plain,
				ReadHeaderTimeout: 5 * time.Second,
				IdleTimeout:       30 * time.Second,
				ErrorLog:          httpErrors,
			}
			servers = append(servers, plain)
			go func() {
				logger.Info("delta-agent redirecting http to https", "addr", cfg.Server.HTTPAddr)
				serveOne(plain, "http redirect server", plain.ListenAndServe)
			}()
		}
	}

	<-rootCtx.Done()
	logger.Info("shutting down")
	// A start from the UI runs inside its request, which Shutdown waits for
	// without cancelling. Cancel the starts in flight and refuse new ones
	// first, so HTTP shutdown and the deferred Close wait on the same
	// cancelled work within one ShutdownGrace instead of two in a row.
	orch.BeginShutdown()
	ctx, cancel := context.WithTimeout(context.Background(), orchestrator.ShutdownGrace)
	defer cancel()
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Shutdown(ctx); err != nil {
				logger.Warn("http shutdown", "err", err, "addr", s.Addr)
			}
		}()
	}
	wg.Wait()
	if listenFailed.Load() {
		return 1
	}
	return 0
}
