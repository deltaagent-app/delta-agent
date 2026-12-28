package herdr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultSession      = "delta-agent"
	defaultBinary       = "herdr"
	defaultProtocol     = MinProtocol
	defaultStartTimeout = 5 * time.Second
	defaultCallTimeout  = 30 * time.Second

	// eventBufferSize is the capacity of the channel returned by Events. A slow
	// consumer loses events rather than blocking the connection's read loop.
	eventBufferSize = 1024

	// maxFrameSize bounds a single newline-delimited JSON frame. Snapshots are
	// large but should never approach this.
	maxFrameSize = 8 << 20

	// defaultReconnectInitial and defaultReconnectMax bound the reconnect
	// supervisor's exponential backoff.
	defaultReconnectInitial = 1 * time.Second
	defaultReconnectMax     = 30 * time.Second

	// defaultReadyCheck is how often a ready session is re-pinged.
	defaultReadyCheck = 15 * time.Second
)

// Config configures a Client.
type Config struct {
	// Session is the Herdr session name. It defaults to "platform".
	Session string
	// Binary is the herdr executable used for headless bootstrap. It defaults
	// to "herdr".
	Binary string
	// Socket is an optional explicit socket path. When empty it is derived from
	// Session with SocketPath.
	Socket string
	// Protocol is the expected Herdr protocol version. It defaults to
	// MinProtocol and is enforced by Ping.
	Protocol int
	// AcceptNewer makes Protocol the oldest version accepted instead of the
	// only one. Set it for herdr itself; the built-in host is this binary's
	// own and must match exactly.
	AcceptNewer bool
	// Remote is an experimental `herdr --remote <target>` profile used for
	// headless bootstrap. It never changes the local socket path derivation.
	Remote string
	// AutoStart starts a headless server when no socket is present.
	AutoStart bool
	// ServerArgs, when set, is the full argument list AutoStart runs Binary
	// with instead of "--session <name> server". Delta Agent's built-in terminal
	// host (`delta-agent host --socket …`) speaks the same protocol and is
	// started this way.
	ServerArgs []string
	// LogPath is where a started server's output goes. It defaults to
	// <user-cache-dir>/platform/herdr-<session>.log.
	LogPath string
	// Dial, when set, opens a connection to the server in place of the unix
	// socket: a remote runner's terminal host is reached through a stream
	// of the runner's tunnel. AutoStart must be off; Socket and Session
	// only name the server in messages.
	Dial func(ctx context.Context) (net.Conn, error)
	// ReplaceStaleSocket lets AutoStart start a server when the socket file
	// exists but nothing accepts connections on it, which is what a server
	// that died leaves behind. Set it only for a server that removes a stale
	// socket itself, as herdr and the built-in host both do.
	ReplaceStaleSocket bool
	// StartTimeout bounds headless bootstrap, including waiting for the socket
	// and the first successful ping. It defaults to 5s.
	StartTimeout time.Duration
	// CallTimeout bounds ordinary API calls. It defaults to 30s. Calls with a
	// server-side wait (agent.prompt, agent.wait) derive a longer bound from the
	// requested wait.
	CallTimeout time.Duration

	// reconnectInitial and reconnectMax tune the supervisors' backoff. They
	// default to 1s and 30s; they are unexported so only tests shorten them.
	reconnectInitial time.Duration
	reconnectMax     time.Duration
	// readyCheck is how often a ready session is re-pinged. It defaults to 15s.
	readyCheck time.Duration
}

func (cfg Config) withDefaults() Config {
	if cfg.Session == "" {
		cfg.Session = defaultSession
	}
	if cfg.Binary == "" {
		cfg.Binary = defaultBinary
	}
	if cfg.Protocol == 0 {
		cfg.Protocol = defaultProtocol
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = defaultStartTimeout
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = defaultCallTimeout
	}
	if cfg.reconnectInitial <= 0 {
		cfg.reconnectInitial = defaultReconnectInitial
	}
	if cfg.reconnectMax <= 0 {
		cfg.reconnectMax = defaultReconnectMax
	}
	if cfg.reconnectMax < cfg.reconnectInitial {
		cfg.reconnectMax = cfg.reconnectInitial
	}
	if cfg.readyCheck <= 0 {
		cfg.readyCheck = defaultReadyCheck
	}
	return cfg
}

// Client is a connection to one Herdr session.
//
// A Client is safe for concurrent use. Ordinary calls use at most eight
// simultaneous exclusive control connections: each connection carries exactly
// one request/response exchange, matching the Herdr server, which closes a
// control connection after answering it. Concurrency comes from separate
// connections rather than pipelining. Event subscriptions use their own
// dedicated connection. Call Close when done.
type Client struct {
	cfg    Config
	socket string

	// ctx is cancelled when the client shuts down. Supervisors use it for
	// dialing and waiting so Close is not delayed by a pending dial.
	ctx    context.Context
	cancel context.CancelFunc

	idPrefix string
	nextID   atomic.Uint64

	// serverPID is the process behind the latest connection (ServerPID).
	serverPID atomic.Int64

	// poolMu guards control-connection capacity. Control connections are
	// single-use: checkout reserves a slot, dials, and release closes the
	// connection and returns the slot after one request/response exchange.
	poolMu     sync.Mutex
	poolTotal  int
	maxConns   int
	poolNotify chan struct{}

	// subCmd delivers subscribe/unsubscribe requests to the subscription
	// supervisor, which owns the desired subscription set and the single
	// shared subscription connection.
	subCmd chan subCommand

	stateMu sync.RWMutex
	conns   map[*clientConn]struct{}
	closed  atomic.Bool
	wg      sync.WaitGroup

	// ready is set by the reconnect supervisor after a successful
	// EnsureSession/Ping, and cleared when a health check fails or on Close.
	// readyCh is closed on each false-to-true transition and replaced on
	// true-to-false so WaitReady can block without polling.
	readyMu sync.Mutex
	ready   atomic.Bool
	readyCh chan struct{}

	done         chan struct{}
	shutdownOnce sync.Once
	events       chan Event
	eventsOnce   sync.Once
	dropped      atomic.Uint64

	errMu   sync.Mutex
	lastErr error
}

// New connects to the configured Herdr session.
//
// The socket path is derived from Config.Session unless Config.Socket is set.
// When Config.AutoStart is true, EnsureSession is called first: a missing
// session is started headlessly and an existing one is reused. New does not
// ping by itself; call Ping to verify the protocol (EnsureSession already does
// so during AutoStart).
func New(cfg Config) (*Client, error) {
	cfg = cfg.withDefaults()
	if err := validateSession(cfg.Session); err != nil {
		return nil, err
	}

	if cfg.AutoStart {
		// EnsureSession reuses a live server, waits for a starting one, and
		// starts a headless server only when the socket is missing.
		if err := EnsureSession(context.Background(), cfg); err != nil {
			return nil, err
		}
	}

	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}

	// Probe the socket once so a broken deployment is reported by New rather
	// than by the first call. Control connections are single-use, so the probe
	// is closed here instead of being kept in a pool.
	conn, err := c.dial(context.Background())
	if err != nil {
		c.cancel()
		return nil, err
	}
	_ = conn.Close()

	// Subscriptions are recoverable even for a strictly constructed client:
	// the supervisor redials and re-sends the desired set after a loss.
	c.wg.Add(1)
	go c.subSupervisor()
	c.setReady(true)

	return c, nil
}

// newClient validates cfg and allocates a client without opening any socket.
func newClient(cfg Config) (*Client, error) {
	if err := validateSession(cfg.Session); err != nil {
		return nil, err
	}

	socket := cfg.Socket
	if socket == "" {
		var err error
		socket, err = SocketPath(cfg.Session)
		if err != nil {
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		cfg:        cfg,
		socket:     socket,
		ctx:        ctx,
		cancel:     cancel,
		idPrefix:   randomPrefix(),
		maxConns:   defaultMaxConns,
		poolNotify: make(chan struct{}),
		conns:      make(map[*clientConn]struct{}),
		done:       make(chan struct{}),
		events:     make(chan Event, eventBufferSize),
		subCmd:     make(chan subCommand),
		readyCh:    make(chan struct{}),
	}, nil
}

// Close closes the client, fails all pending calls with ErrClosed, closes
// active connections, and closes the channels returned by Events and Done. It
// is idempotent.
func (c *Client) Close() error {
	c.initiateShutdown()
	c.wg.Wait()
	c.closeEvents()
	return nil
}

// Ping checks liveness and protocol compatibility.
//
// A successful pong whose protocol Config does not accept is returned together
// with a *ProtocolError, so callers such as a doctor command can still display
// the server's version.
func (c *Client) Ping(ctx context.Context) (*Pong, error) {
	var res pongResult
	if err := c.call(ctx, "ping", struct{}{}, &res); err != nil {
		return nil, err
	}
	pong := &Pong{
		Version:      res.Version,
		Protocol:     res.Protocol,
		Capabilities: res.Capabilities,
	}
	return pong, c.cfg.checkProtocol(pong)
}

// Ready reports whether the client currently has a ping-verified session. It
// performs no I/O.
//
// A client built with New is ready as soon as New returns and does not run a
// readiness supervisor, so its flag stays true for the client's lifetime.
// Healthy additionally checks the last connection error. A client built with
// NewReconnecting starts out not ready and becomes ready once its supervisor
// reaches the server; it stays ready until a health check fails.
func (c *Client) Ready() bool {
	return !c.isClosed() && c.ready.Load()
}

// WaitReady blocks until the client is ready or ctx is cancelled. It returns
// ErrClosed when the client is closed first. A client built with New is already
// ready, so WaitReady returns immediately; a client built with NewReconnecting
// waits for its supervisor to reach the server.
func (c *Client) WaitReady(ctx context.Context) error {
	for {
		if c.isClosed() {
			return ErrClosed
		}
		if c.ready.Load() {
			return nil
		}

		c.readyMu.Lock()
		ch := c.readyCh
		c.readyMu.Unlock()

		// Re-check with the channel in hand so a transition between the first
		// check and the snapshot cannot be missed.
		if c.isClosed() {
			return ErrClosed
		}
		if c.ready.Load() {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return ErrClosed
		case <-ch:
		}
	}
}

// setReady records the supervisor's view of the session and wakes WaitReady.
func (c *Client) setReady(ready bool) {
	c.readyMu.Lock()
	defer c.readyMu.Unlock()
	if c.ready.Load() == ready {
		return
	}
	c.ready.Store(ready)
	if ready {
		close(c.readyCh)
		return
	}
	c.readyCh = make(chan struct{})
}

// Healthy reports whether the client is usable. It is false after Close, while
// a reconnecting client has not reached its server yet, and after an
// unrecovered control-connection failure. It performs no I/O.
func (c *Client) Healthy() bool {
	if c.isClosed() {
		return false
	}
	return c.Ready() && c.Err() == nil
}

// Snapshot returns the full session graph. It is intended for boot and periodic
// reconciliation, not per-update polling.
func (c *Client) Snapshot(ctx context.Context) (*Snapshot, error) {
	var res snapshotResult
	if err := c.call(ctx, "session.snapshot", struct{}{}, &res); err != nil {
		return nil, err
	}
	return &res.Snapshot, nil
}

// Events returns the channel on which unsolicited notifications are delivered.
// The channel is buffered; when a consumer falls behind, new events are dropped
// and counted by DroppedEvents. A lost subscription connection is recoverable:
// the subscription supervisor reconnects and re-sends the desired
// subscriptions, and the channel stays open until Close.
func (c *Client) Events() <-chan Event {
	return c.events
}

// Done returns a channel that is closed when the client stops. It is closed
// only by Close; connection losses are recovered in the background.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Err returns the last connection-level error, or nil when the client is
// healthy. API errors returned by individual calls and recoverable subscription
// losses are not recorded here.
func (c *Client) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.lastErr
}

// DroppedEvents returns the number of notifications discarded because the
// Events channel was full.
func (c *Client) DroppedEvents() uint64 {
	return c.dropped.Load()
}

// call performs one request/response round trip on the control connection.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	return c.callWithTimeout(ctx, method, params, out, 0)
}

// callWithTimeout is call with an optional hard timeout that overrides
// Config.CallTimeout. A context deadline always wins when it is earlier.
func (c *Client) callWithTimeout(ctx context.Context, method string, params, out any, hard time.Duration) error {
	sc, err := c.checkout(ctx)
	if err != nil {
		return err
	}
	err = sc.doCall(ctx, method, params, out, hard)
	c.release(sc)
	return err
}

// deadline returns the effective deadline for one call: the earlier of the
// context deadline and (hard, if set, otherwise Config.CallTimeout).
func (c *Client) deadline(ctx context.Context, hard time.Duration) time.Time {
	var d time.Time
	switch {
	case hard > 0:
		d = time.Now().Add(hard)
	case c.cfg.CallTimeout > 0:
		d = time.Now().Add(c.cfg.CallTimeout)
	}
	if cd, ok := ctx.Deadline(); ok && (d.IsZero() || cd.Before(d)) {
		d = cd
	}
	return d
}

func (c *Client) nextRequestID() string {
	return c.idPrefix + "-" + strconv.FormatUint(c.nextID.Add(1), 10)
}

func (c *Client) isClosed() bool {
	return c.closed.Load()
}

func (c *Client) setErr(err error) {
	if err == nil {
		return
	}
	c.errMu.Lock()
	c.lastErr = err
	c.errMu.Unlock()
}

func (c *Client) clearErr() {
	c.errMu.Lock()
	c.lastErr = nil
	c.errMu.Unlock()
}

func (c *Client) addConn(sc *clientConn) error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.closed.Load() {
		return ErrClosed
	}
	c.conns[sc] = struct{}{}
	c.wg.Add(1)
	return nil
}

func (c *Client) dropConn(sc *clientConn) {
	c.stateMu.Lock()
	delete(c.conns, sc)
	c.stateMu.Unlock()
}

// initiateShutdown moves the client into its closed state exactly once, fails
// every pending call with ErrClosed, and closes Done. It does not wait for read
// loops to finish, so it is safe to call from a read loop.
func (c *Client) initiateShutdown() {
	c.shutdownOnce.Do(func() {
		c.closed.Store(true)
		c.setReady(false)
		c.cancel()
		c.stateMu.Lock()
		conns := make([]*clientConn, 0, len(c.conns))
		for sc := range c.conns {
			conns = append(conns, sc)
		}
		c.stateMu.Unlock()

		close(c.done)

		// Wake capacity waiters; the connections themselves are closed below.
		c.poolMu.Lock()
		c.poolTotal = 0
		c.broadcastLocked()
		c.poolMu.Unlock()

		for _, sc := range conns {
			sc.fail(ErrClosed)
		}
	})
}

func (c *Client) closeEvents() {
	c.eventsOnce.Do(func() {
		close(c.events)
	})
}

func (c *Client) deliver(ev Event) {
	select {
	case c.events <- ev:
	default:
		c.dropped.Add(1)
	}
}

func randomPrefix() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

// logf writes a diagnostic for a tolerated frame or a supervisor transition. It
// is a variable so tests can silence it if needed.
var logf = log.Printf
