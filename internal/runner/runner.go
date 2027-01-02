// Package runner is `delta-agent runner`: the side of a remote runner that runs
// on its own machine. It keeps a terminal host for its agents,
// dials the server and serves runnerapi over the tunnel: the host's herdr
// protocol, the agents' native logs, git worktrees, snapshots and diffs, the
// files the server writes into a run's working directory, and the review
// operations (review.go): branch status, merges, pull and merge requests
// with this machine's gh, glab or az, project checks and the files pane.
//
// The runner holds no task state. The server decides what runs; the runner
// only does it on this machine.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/runtimebackend"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// TokenEnv is the environment variable a runner's token is read from. The
// runner removes it from its own environment before it starts anything, so
// its terminal host and agents never see it.
const TokenEnv = "DELTA_AGENT_RUNNER_TOKEN"

// Options configure a runner.
type Options struct {
	// ServerURL is the server's address, http(s)://host[:port].
	ServerURL string
	// Token is the runner's connect token.
	Token string
	// Name is shown beside the server's own name for the runner.
	Name string
	// DataDir holds the runner's terminal host socket, its worktrees and
	// logs. Default: $XDG_DATA_HOME/delta-agent-runner.
	DataDir string
	// Backend is the terminal runtime: config.BackendDirect (the built-in
	// host, the default) or config.BackendHerdr.
	Backend string
	// HerdrSession names the herdr session under the herdr backend.
	HerdrSession string
	// Version and Build identify this binary.
	Version string
	Build   string
	Logger  *slog.Logger
}

// Runner is one runner process.
type Runner struct {
	opts   Options
	log    *slog.Logger
	cfg    config.Config
	hcfg   herdr.Config
	socket string
	locks  *instancelock.Locks
	wt     *worktree.Manager
	guard  *gitguard.Store
	tr     *transcript.Registry
	home   string
	hello  tunnel.Hello

	hostMu sync.Mutex
	// hostPID is the terminal runtime's process, from the latest connection
	// to it (herdr.PeerPID); 0 until there was one.
	hostPID atomic.Int64
	logs    logTable
	ctr     runnerContainers
	// usage reads this machine's plan usage for the server.
	usage usageState
}

// DefaultDataDir is the runner's data directory when none is given.
func DefaultDataDir() (string, error) {
	dir, err := config.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(dir), "delta-agent-runner"), nil
}

// New prepares a runner: its data directory, its claim on the terminal
// runtime, the transcript readers and the worktree manager. It starts
// nothing.
func New(opts Options) (*Runner, error) {
	if strings.TrimSpace(opts.Token) == "" {
		return nil, fmt.Errorf("a runner needs its token (%s or --token-file)", TokenEnv)
	}
	if strings.TrimSpace(opts.ServerURL) == "" {
		return nil, errors.New("a runner needs the server's address (--server)")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.DataDir == "" {
		dir, err := DefaultDataDir()
		if err != nil {
			return nil, err
		}
		opts.DataDir = dir
	}
	opts.DataDir = config.Expand(opts.DataDir)
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	taskhome.Confine(opts.DataDir)
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("home directory: %w", err)
	}
	scrubTaskScopePath()
	cfg := config.Defaults()
	cfg.Storage.DataDir = opts.DataDir
	cfg.Runtime.Backend = config.BackendDirect
	if opts.Backend != "" {
		cfg.Runtime.Backend = strings.ToLower(strings.TrimSpace(opts.Backend))
	}
	if cfg.Runtime.Backend != config.BackendDirect && cfg.Runtime.Backend != config.BackendHerdr {
		return nil, fmt.Errorf("backend %q must be %q or %q", opts.Backend, config.BackendDirect, config.BackendHerdr)
	}
	cfg.Runtime.HostSocket = filepath.Join(opts.DataDir, "host.sock")
	if opts.HerdrSession != "" {
		cfg.Herdr.Session = opts.HerdrSession
	}
	cfg.Git.WorktreeRoot = filepath.Join(opts.DataDir, "worktrees")
	hcfg, err := runtimebackend.ClientConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("terminal runtime: %w", err)
	}
	socket := hcfg.Socket
	if socket == "" {
		if socket, err = herdr.SocketPath(hcfg.Session); err != nil {
			return nil, err
		}
	}
	// Claim the runtime the way a server does: a server on this machine,
	// or a second runner, must not drive the same host.
	locks := &instancelock.Locks{}
	if err := locks.AcquireRuntime(cfg); err != nil {
		return nil, err
	}
	prices := pricing.NewCatalog()
	r := &Runner{
		opts:   opts,
		log:    opts.Logger,
		cfg:    cfg,
		hcfg:   hcfg,
		socket: socket,
		locks:  locks,
		wt:     worktree.New(cfg.Git.WorktreeRoot),
		tr:     transcript.NewRegistry(transcript.Deps{HomeDir: home, Prices: prices}),
		home:   home,
		logs:   logTable{open: make(map[string]*openLog)},
	}
	r.openGuard()
	r.hello = r.makeHello()
	return r, nil
}

// Close releases the runner's claim on its runtime. The terminal host and
// its agents keep running.
func (r *Runner) Close() {
	r.logs.closeAll()
	r.locks.Release()
}

// Hello is what the runner tells the server about itself.
func (r *Runner) Hello() tunnel.Hello { return r.hello }

func (r *Runner) makeHello() tunnel.Hello {
	host, _ := os.Hostname()
	h := tunnel.Hello{
		Name:      r.opts.Name,
		Hostname:  host,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Version:   r.opts.Version,
		Build:     r.opts.Build,
		Backend:   r.cfg.Runtime.Backend,
		Home:      r.home,
		DataDir:   r.opts.DataDir,
		ServerURL: strings.TrimRight(strings.TrimSpace(r.opts.ServerURL), "/"),
	}
	for _, kind := range []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy} {
		if _, err := exec.LookPath(kind); err == nil {
			h.Agents = append(h.Agents, kind)
		}
	}
	h.AgentVersions = agentVersions(context.Background(), h.Agents)
	h.Features = append(h.Features, tunnel.FeatureReview, tunnel.FeatureMove)
	if codexNoDaemon() {
		h.Features = append(h.Features, tunnel.FeatureCodexNoDaemon)
	}
	// The machine operations a run's launch is made with, the container
	// operations, the event stream, checks run where the server's isolation
	// puts them, the branch operations, the reads and cleanups of the
	// server's background jobs, a task's start from a branch or worktree,
	// the watch on a run held at its memory_high, the end of what an ended
	// run left running, the status of several requests in one call, and the
	// merge of exactly the commit that was checked, where a branch stands
	// against its Git host, exact moves of a main checkout, questions of a
	// sandboxed run, its checks in the same sandbox, its web search switched off
	// in its home, its commits that were kept apart, the tools of its
	// connections, which are called through the server, which sandbox this machine
	// can start, and Codex, Claude Code and ACP agents over structured messages.
	h.Features = append(h.Features, runnerapi.FeatureMachine, runnerapi.FeatureContainer, runnerapi.FeatureSandbox, runnerapi.FeatureSandboxHosts, runnerapi.FeatureTaskHome, runnerapi.FeatureAgentHome, runnerapi.FeatureEvents,
		runnerapi.FeatureCheckIsolation, runnerapi.FeatureBranches, runnerapi.FeatureUpkeep, runnerapi.FeatureStartTarget,
		runnerapi.FeatureScopeMemory, runnerapi.FeatureScopeEnd, runnerapi.FeaturePressure,
		runnerapi.FeatureAgentVersions, runnerapi.FeatureAgentContainerVersion, runnerapi.FeatureOpenCodeCredential,
		runnerapi.FeatureRequestStatuses, runnerapi.FeatureExactMerge, runnerapi.FeatureBranchPush, runnerapi.FeatureProjectGitRead,
		runnerapi.FeatureCheckoutMove, runnerapi.FeatureGitGuard, runnerapi.FeatureGitLook, runnerapi.FeatureGitTask, runnerapi.FeatureGitSubtasks, runnerapi.FeatureSandboxAsk,
		runnerapi.FeatureSandboxCheck, runnerapi.FeatureSandboxSearch, runnerapi.FeatureGitKept, runnerapi.FeatureSandboxTools, runnerapi.FeatureSandboxReport,
		runnerapi.FeatureCodexBridge, runnerapi.FeatureClaudeBridge, runnerapi.FeatureACPBridge)
	return h
}

// codexNoDaemon reports whether the codex on PATH accepts --no-daemon.
func codexNoDaemon() bool {
	path, err := exec.LookPath(transcript.AgentCodex)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--help").Output()
	return err == nil && strings.Contains(string(out), "--no-daemon")
}

// agentVersions reads each agent CLI's version, as the server reads its own
// (internal/agentcheck), so a run on this runner records the version it
// started. A CLI that does not answer is left out.
func agentVersions(ctx context.Context, kinds []string) map[string]string {
	run := agentcheck.ExecRunner("")
	versions := make([]string, len(kinds))
	var wg sync.WaitGroup
	for i, kind := range kinds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			versions[i], _ = agentcheck.Version(ctx, run, kind)
		}()
	}
	wg.Wait()
	out := make(map[string]string, len(kinds))
	for i, kind := range kinds {
		if versions[i] != "" {
			out[kind] = versions[i]
		}
	}
	return out
}

// ensureHost starts the terminal host when it is not running.
func (r *Runner) ensureHost(ctx context.Context) error {
	r.hostMu.Lock()
	defer r.hostMu.Unlock()
	if !r.hcfg.AutoStart {
		return nil
	}
	return herdr.EnsureSession(ctx, r.hcfg)
}

// dialHost connects to the terminal host, starting it again when it is
// gone.
func (r *Runner) dialHost(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", r.socket)
	if err != nil {
		if herr := r.ensureHost(ctx); herr != nil {
			return nil, fmt.Errorf("terminal host: %w", herr)
		}
		if conn, err = d.DialContext(ctx, "unix", r.socket); err != nil {
			return nil, err
		}
	}
	if pid := herdr.PeerPID(conn); pid > 0 {
		r.hostPID.Store(int64(pid))
	}
	return conn, nil
}

// Run starts the terminal host and keeps a connection to the server until
// ctx ends. A refused token ends it; anything else is retried.
func (r *Runner) Run(ctx context.Context) error {
	startCtx, cancel := context.WithTimeout(ctx, time.Minute)
	err := r.ensureHost(startCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("start the terminal runtime: %w", err)
	}
	r.log.Info("runner ready", "data_dir", r.opts.DataDir, "backend", r.cfg.Runtime.Backend,
		"socket", r.socket, "agents", r.hello.Agents, "server", r.hello.ServerURL)
	handler := r.Handler()
	// Container gateways end with the runner; the server reopens those of
	// live runs once it is back.
	defer r.closeGateways()
	backoff := time.Second
	for ctx.Err() == nil {
		conn, err := tunnel.Dial(ctx, r.opts.ServerURL, r.opts.Token, r.hello)
		if err != nil {
			var refused *tunnel.RefusedError
			if errors.As(err, &refused) && (refused.Status == http.StatusUnauthorized || refused.Status == http.StatusForbidden) {
				return fmt.Errorf("the server refused this runner: %w", err)
			}
			if ctx.Err() != nil {
				break
			}
			r.log.Warn("cannot reach the server; retrying", "server", r.hello.ServerURL, "in", backoff.String(), "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		r.log.Info("connected to the server", "server", r.hello.ServerURL)
		err = tunnel.Serve(ctx, conn, handler)
		// Logs opened for this connection are opened again by the next one.
		r.logs.closeAll()
		if ctx.Err() != nil {
			break
		}
		r.log.Warn("connection to the server ended; reconnecting", "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}

// scrubTaskScopePath drops run wrapper directories (…/task-scope/<task>/bin)
// from this process's PATH, as `delta-agent serve` does
// (orchestrator.ScrubTaskScopePath): a runner started from a task's pane
// would otherwise find that run's wrapper for every agent, and so would its
// terminal host and panes.
func scrubTaskScopePath() {
	path := os.Getenv("PATH")
	kept := make([]string, 0, 8)
	for _, dir := range filepath.SplitList(path) {
		clean := filepath.Clean(dir)
		if dir != "" && filepath.Base(clean) == "bin" && filepath.Base(filepath.Dir(filepath.Dir(clean))) == "task-scope" {
			continue
		}
		kept = append(kept, dir)
	}
	if joined := strings.Join(kept, string(os.PathListSeparator)); joined != path {
		_ = os.Setenv("PATH", joined)
	}
}
