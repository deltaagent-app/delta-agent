// Package tunnel carries a remote runner's connection to the server.
//
// The runner dials out: an HTTP/1.1 request with `Upgrade: platform-runner/1`
// and its token, which the server answers with 101 Switching Protocols and
// hijacks. From then on the socket carries unencrypted HTTP/2 (prior
// knowledge): the runner is the HTTP/2 server and the server its client, so
// the server can open as many concurrent streams to the runner as it needs
// while the runner needs no open port. When the server's URL is https the
// outer connection is TLS and HTTP/2 runs inside it.
//
// Stdlib only. The package knows nothing of Delta Agent's API: the server's
// handler decides who may connect, and the runner's handler what a request
// does.
package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Protocol is the Upgrade token. A change to the wire (the operations the
// runner serves or their payloads) that an older peer cannot follow bumps it.
const Protocol = "platform-runner/1"

// ConnectPath is the server's endpoint a runner upgrades.
const ConnectPath = "/api/runner/connect"

// helloHeader carries the runner's Hello, base64url-encoded JSON.
const helloHeader = "X-Platform-Runner-Hello"

const (
	// pingIdle is how long a quiet connection waits before either end pings
	// it, and pingTimeout how long the ping may take before the connection
	// is given up as dead.
	pingIdle    = 30 * time.Second
	pingTimeout = 15 * time.Second
	// dialTimeout bounds the TCP and TLS dial and the upgrade answer.
	dialTimeout = 20 * time.Second
	// maxStreams is how many concurrent streams the runner accepts: herdr's
	// eight control connections, its event connection and the operations.
	maxStreams = 512
)

// ErrClosed reports a tunnel that has ended.
var ErrClosed = errors.New("tunnel: connection closed")

// Hello is what a runner says about itself when it connects.
type Hello struct {
	// Name is the name the runner was started with; the server keeps its
	// own record's name and shows this one beside it.
	Name     string `json:"name,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	OS       string `json:"os,omitempty"`
	Arch     string `json:"arch,omitempty"`
	// Version and Build identify the runner's binary.
	Version string `json:"version,omitempty"`
	Build   string `json:"build,omitempty"`
	// Backend is the runner's terminal runtime: "direct" (its built-in
	// host) or "herdr".
	Backend string `json:"backend,omitempty"`
	// Home and DataDir are the runner's home and data directory.
	Home    string `json:"home,omitempty"`
	DataDir string `json:"data_dir,omitempty"`
	// ServerURL is the address the runner dialed the server at. Agents on
	// the runner reach Delta Agent's API there.
	ServerURL string `json:"server_url,omitempty"`
	// Agents lists the agent CLIs found on the runner's PATH.
	Agents []string `json:"agents,omitempty"`
	// AgentVersions is each of those CLIs' version as its --version printed
	// it when the runner connected ("2.1.346"), by kind; a CLI whose version
	// could not be read is left out. Fallback for runners without the
	// agent-versions-1 feature.
	AgentVersions map[string]string `json:"agent_versions,omitempty"`
	// Features lists what the runner serves, or its agent CLIs accept, that
	// not every release does: FeatureCodexNoDaemon, FeatureReview,
	// FeatureMove.
	Features []string `json:"features,omitempty"`
}

const (
	// FeatureCodexNoDaemon says the runner's codex accepts --no-daemon.
	FeatureCodexNoDaemon = "codex-no-daemon"
	// FeatureReview says the runner serves the review operations
	// (runnerapi's review.go): branch status, merge, pull and merge
	// requests, checks and the files pane. An older runner refuses them.
	FeatureReview = "review"
	// FeatureMove says the runner serves the operations that move a task's
	// branch and checkout to or from another machine (runnerapi's move.go).
	FeatureMove = "move"
)

// Has reports whether the runner announced feature.
func (h Hello) Has(feature string) bool {
	for _, f := range h.Features {
		if f == feature {
			return true
		}
	}
	return false
}

// RefusedError is the server's answer when it does not upgrade.
type RefusedError struct {
	Status  int
	Code    string
	Message string
}

func (e *RefusedError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("server refused the runner (%d %s): %s", e.Status, e.Code, msg)
	}
	return fmt.Sprintf("server refused the runner (%d): %s", e.Status, msg)
}

// Dial connects a runner to the server at serverURL and upgrades the
// connection. The returned connection is ready for Serve.
func Dial(ctx context.Context, serverURL, token string, hello Hello) (net.Conn, error) {
	u, err := url.Parse(strings.TrimSpace(serverURL))
	if err != nil {
		return nil, fmt.Errorf("server address: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("server address %q: use http:// or https://", serverURL)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("server address %q has no host", serverURL)
	}
	addr := u.Host
	if u.Port() == "" {
		if u.Scheme == "https" {
			addr = net.JoinHostPort(u.Hostname(), "443")
		} else {
			addr = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	d := net.Dialer{KeepAlive: 30 * time.Second}
	raw, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	conn := raw
	if u.Scheme == "https" {
		tc := tls.Client(raw, &tls.Config{ServerName: u.Hostname(), NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(dctx); err != nil {
			_ = raw.Close()
			return nil, fmt.Errorf("tls handshake with %s: %w", u.Hostname(), err)
		}
		conn = tc
	}
	// The dial context's deadline also bounds the upgrade answer.
	if dl, ok := dctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(dctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	target := *u
	target.Path = strings.TrimRight(u.Path, "/") + ConnectPath
	target.RawQuery = ""
	target.Fragment = ""
	req, err := http.NewRequest(http.MethodGet, target.String(), nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", Protocol)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "platform-runner")
	if h, err := encodeHello(hello); err == nil {
		req.Header.Set(helloHeader, h)
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("send upgrade request: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read upgrade answer: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		return nil, refused(resp)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), Protocol) {
		_ = conn.Close()
		return nil, fmt.Errorf("server upgraded to %q, not %s", resp.Header.Get("Upgrade"), Protocol)
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufferedConn{Conn: conn, r: br}, nil
}

// refused reads the server's JSON error body ({"error":{"code","message"}}).
func refused(resp *http.Response) error {
	e := &RefusedError{Status: resp.StatusCode}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	_ = resp.Body.Close()
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		e.Code, e.Message = payload.Error.Code, payload.Error.Message
	} else if s := strings.TrimSpace(string(body)); s != "" && len(s) < 300 {
		e.Message = s
	}
	return e
}

// Requested reports whether r asks to upgrade to the runner protocol.
func Requested(r *http.Request) bool {
	return r.Method == http.MethodGet &&
		headerHasToken(r.Header, "Connection", "upgrade") &&
		strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), Protocol)
}

// RequestHello decodes the Hello a runner sent with its upgrade request. A
// missing or malformed one is the zero Hello.
func RequestHello(r *http.Request) Hello {
	var h Hello
	raw := strings.TrimSpace(r.Header.Get(helloHeader))
	if raw == "" {
		return h
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) > 16<<10 {
		return Hello{}
	}
	if json.Unmarshal(data, &h) != nil {
		return Hello{}
	}
	return h
}

func encodeHello(h Hello) (string, error) {
	data, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// Accept answers an upgrade request with 101 Switching Protocols and takes
// the connection over. The caller has already decided the runner may
// connect; the returned connection is ready for NewPeer. The handler must
// not write to w afterwards.
func Accept(w http.ResponseWriter, r *http.Request) (net.Conn, error) {
	if !Requested(r) {
		return nil, errors.New("not a runner upgrade request")
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, fmt.Errorf("take over the connection: %w", err)
	}
	// The server's read and write deadlines were for one request.
	_ = conn.SetDeadline(time.Time{})
	if _, err := brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := brw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &bufferedConn{Conn: conn, r: brw.Reader}, nil
}

// bufferedConn reads what a bufio.Reader already took off the connection
// before reading the connection itself.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// unencryptedHTTP2 is HTTP/2 with prior knowledge and nothing else.
func unencryptedHTTP2() *http.Protocols {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &p
}

// Serve serves the runner's side of an upgraded connection: h answers the
// server's requests until the connection ends or ctx is cancelled. It
// returns once the connection is closed.
func Serve(ctx context.Context, conn net.Conn, h http.Handler) error {
	nc := newNotifyConn(conn)
	l := &oneConnListener{conn: nc, done: nc.done, closed: make(chan struct{})}
	srv := &http.Server{
		Handler:   h,
		Protocols: unencryptedHTTP2(),
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams: maxStreams,
			SendPingTimeout:      pingIdle,
			PingTimeout:          pingTimeout,
		},
		ErrorLog: nil,
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	err := srv.Serve(l)
	_ = nc.Close()
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) || errors.Is(err, ErrClosed) {
		return nil
	}
	return err
}

// oneConnListener hands one connection to http.Server and then blocks until
// that connection has closed, which ends Serve. Close unblocks it too:
// http.Server.Close waits for Serve to leave Accept before it closes the
// connection.
type oneConnListener struct {
	mu        sync.Mutex
	conn      net.Conn
	done      <-chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	c := l.conn
	l.conn = nil
	l.mu.Unlock()
	if c != nil {
		return c, nil
	}
	select {
	case <-l.done:
	case <-l.closed:
	}
	return nil, ErrClosed
}

func (l *oneConnListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConnListener) Addr() net.Addr { return tunnelAddr{} }

// notifyConn closes done once the connection is closed or a read or write
// on it fails.
type notifyConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func newNotifyConn(c net.Conn) *notifyConn {
	return &notifyConn{Conn: c, done: make(chan struct{})}
}

func (c *notifyConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil && !isTimeout(err) {
		c.finish()
	}
	return n, err
}

func (c *notifyConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil && !isTimeout(err) {
		c.finish()
	}
	return n, err
}

func (c *notifyConn) Close() error {
	err := c.Conn.Close()
	c.finish()
	return err
}

func (c *notifyConn) finish() { c.once.Do(func() { close(c.done) }) }

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

type tunnelAddr struct{}

func (tunnelAddr) Network() string { return "platform-runner" }
func (tunnelAddr) String() string  { return "runner" }

// Peer is the server's side of a connected runner: an HTTP/2 client whose
// one connection is the runner's upgraded socket.
type Peer struct {
	conn   *notifyConn
	tr     *http.Transport
	client *http.Client
	ctx    context.Context
	cancel context.CancelFunc
}

// BaseURL prefixes every request a Peer makes; the host is a placeholder,
// the connection is always the runner's.
const BaseURL = "http://runner"

// NewPeer starts the HTTP/2 client over an accepted runner connection.
func NewPeer(conn net.Conn) *Peer {
	nc := newNotifyConn(conn)
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	tr := &http.Transport{
		Protocols: unencryptedHTTP2(),
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			var c net.Conn
			once.Do(func() { c = nc })
			if c == nil {
				return nil, ErrClosed
			}
			return c, nil
		},
		// One connection exists; without this limit concurrent first
		// requests would each try to dial one of their own.
		MaxConnsPerHost: 1,
		HTTP2: &http.HTTP2Config{
			StrictMaxConcurrentRequests: true,
			SendPingTimeout:             pingIdle,
			PingTimeout:                 pingTimeout,
		},
		DisableCompression: true,
	}
	p := &Peer{conn: nc, tr: tr, client: &http.Client{Transport: tr}, ctx: ctx, cancel: cancel}
	go func() {
		<-nc.done
		p.cancel()
		tr.CloseIdleConnections()
	}()
	return p
}

// Client is the HTTP client whose requests go to the runner. Requests use
// BaseURL plus a path.
func (p *Peer) Client() *http.Client { return p.client }

// Done is closed once the runner's connection has ended.
func (p *Peer) Done() <-chan struct{} { return p.conn.done }

// Close ends the connection.
func (p *Peer) Close() error {
	p.cancel()
	err := p.conn.Close()
	p.tr.CloseIdleConnections()
	return err
}

// StreamError is the runner's refusal of a stream: it answered, with a
// status other than 200.
type StreamError struct {
	Status  int
	Message string
}

func (e *StreamError) Error() string {
	return fmt.Sprintf("runner refused the stream (%d): %s", e.Status, e.Message)
}

// Stream opens a full-duplex stream to path on the runner and returns it as
// a connection: what is written reaches the runner's handler as the request
// body, and its response body is what is read. The stream lives until it is
// closed or the tunnel ends; ctx bounds only the opening. A runner that
// refuses it gives a *StreamError.
func (p *Peer) Stream(ctx context.Context, path string) (net.Conn, error) {
	select {
	case <-p.conn.done:
		return nil, ErrClosed
	default:
	}
	sctx, scancel := context.WithCancel(p.ctx)
	pr, pw := io.Pipe()
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, BaseURL+path, pr)
	if err != nil {
		scancel()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	type result struct {
		resp *http.Response
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := p.client.Do(req)
		ch <- result{resp, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			scancel()
			_ = pw.CloseWithError(r.err)
			return nil, r.err
		}
		if r.resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(io.LimitReader(r.resp.Body, 4<<10))
			_ = r.resp.Body.Close()
			scancel()
			_ = pw.Close()
			return nil, &StreamError{Status: r.resp.StatusCode, Message: strings.TrimSpace(string(msg))}
		}
		return &streamConn{w: pw, r: r.resp.Body, cancel: scancel}, nil
	case <-ctx.Done():
		scancel()
		_ = pw.CloseWithError(ctx.Err())
		return nil, ctx.Err()
	}
}

// streamConn is one HTTP/2 stream seen as a connection. Deadlines are not
// supported: herdr's client bounds its calls with its own timers, and closing
// the stream unblocks a read or write.
type streamConn struct {
	w      *io.PipeWriter
	r      io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *streamConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *streamConn) Write(p []byte) (int, error) { return c.w.Write(p) }

func (c *streamConn) Close() error {
	c.once.Do(func() {
		_ = c.w.Close()
		_ = c.r.Close()
		c.cancel()
	})
	return nil
}

func (c *streamConn) LocalAddr() net.Addr              { return tunnelAddr{} }
func (c *streamConn) RemoteAddr() net.Addr             { return tunnelAddr{} }
func (c *streamConn) SetDeadline(time.Time) error      { return nil }
func (c *streamConn) SetReadDeadline(time.Time) error  { return nil }
func (c *streamConn) SetWriteDeadline(time.Time) error { return nil }

// ServeStream is the runner's side of Stream: it opens the local connection
// dial returns and copies both ways until either side ends.
func ServeStream(w http.ResponseWriter, r *http.Request, dial func(context.Context) (net.Conn, error)) {
	target, err := dial(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer target.Close()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}
	// The request body feeds the local connection from its own goroutine;
	// the answer is written here, so nothing touches w once this returns.
	go func() {
		_, _ = io.Copy(target, r.Body)
		if cw, ok := target.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	stop := context.AfterFunc(r.Context(), func() { _ = target.Close() })
	defer stop()
	buf := make([]byte, 32<<10)
	for {
		n, rerr := target.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
		if rerr != nil {
			return
		}
	}
}
