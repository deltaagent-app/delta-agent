package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Gateway is the HTTP handler behind one container's socket. A request in
// origin form ("GET /api/tasks") is Delta Agent's API; a CONNECT or a request in
// absolute form ("GET http://host/path") is a proxy request, served only when
// Policy is set and only to a destination it allows. An absolute-form request
// to the relay's own address is an API request too, for a client that sends
// everything through its proxy.
type Gateway struct {
	// API serves Delta Agent's API; nil answers 503.
	API http.Handler
	// Policy, when set, makes the gateway the container's proxy to the
	// destinations it allows. Nil refuses every proxy request: the
	// container then reaches the internet itself.
	Policy *Policy
	// Port is the relay's port on the container's loopback.
	Port int
	// OnBlock, when set, is told about every refused proxy destination.
	OnBlock func(host string, port int, reason string)
	// Asks, when set, asks about a host that a sandbox policy does not open
	// and holds the connection for the answer. A destination that a question
	// stands for is not told to OnBlock.
	Asks *Asks
	// Reserved are Delta Agent's own ports on this machine. A sandbox policy
	// never opens them, listed or not: the API there may take a caller
	// without a token for the person.
	Reserved []int
	// MaxTunnels bounds the connections proxied at once; 0 takes 256.
	MaxTunnels int

	// Seams for tests: name resolution, dialling, this machine's own
	// addresses.
	Lookup     func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial       func(ctx context.Context, network, addr string) (net.Conn, error)
	LocalAddrs func() []netip.Addr

	once      sync.Once
	slots     chan struct{}
	transport *http.Transport
	local     localCache

	// tunnels are the connections of open CONNECT tunnels, which the HTTP
	// server no longer tracks once they are hijacked; closed is set by
	// closeTunnels. Both guarded by mu.
	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
	closed  bool
}

// BlockedHeader marks a response the gateway itself wrote to refuse a
// destination, so a probe can tell it from a refusal by the destination.
const BlockedHeader = "X-Platform-Egress"

// dialTimeout bounds connecting to one destination.
const dialTimeout = 15 * time.Second

func (g *Gateway) init() {
	g.once.Do(func() {
		n := g.MaxTunnels
		if n <= 0 {
			n = 256
		}
		g.slots = make(chan struct{}, n)
		g.transport = &http.Transport{
			Proxy:                 nil,
			DialContext:           g.dialAllowed,
			MaxIdleConns:          32,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	})
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.init()
	switch {
	case r.Method == http.MethodConnect:
		g.serveConnect(w, r)
	case r.URL.IsAbs():
		if g.selfURL(r.URL.Host) {
			// The client sent its API request through the proxy.
			r = r.Clone(r.Context())
			r.RequestURI = r.URL.RequestURI()
			r.URL.Scheme, r.URL.Host = "", ""
			g.serveAPI(w, r)
			return
		}
		g.serveForward(w, r)
	default:
		g.serveAPI(w, r)
	}
}

func (g *Gateway) serveAPI(w http.ResponseWriter, r *http.Request) {
	if g.API == nil {
		http.Error(w, "Delta Agent's API is not served on this gateway", http.StatusServiceUnavailable)
		return
	}
	g.API.ServeHTTP(w, r)
}

// selfURL reports whether hostport is the relay's own address.
func (g *Gateway) selfURL(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return false
	}
	switch normalizeHost(host) {
	case "127.0.0.1", "localhost", "::1":
	default:
		return false
	}
	return g.Port != 0 && port == strconv.Itoa(g.Port)
}

// refuse answers a proxy request the gateway will not serve, and reports it.
func (g *Gateway) refuse(w http.ResponseWriter, host string, port int, status int, reason string) {
	if g.OnBlock != nil && status == http.StatusForbidden {
		g.OnBlock(host, port, reason)
	}
	refusal(w, host, port, status, reason)
}

// refusal answers a proxy request the gateway will not serve.
func refusal(w http.ResponseWriter, host string, port int, status int, reason string) {
	w.Header().Set(BlockedHeader, "blocked")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	fmt.Fprintf(w, "Delta Agent refused %s: %s\n", net.JoinHostPort(host, strconv.Itoa(port)), reason)
}

// check applies the policy to host and port and returns the addresses the
// gateway may connect to, or the status and reason it answers instead: 403
// for a destination the policy refuses, 502 for an allowed name that does
// not resolve.
func (g *Gateway) check(ctx context.Context, host string, port int) ([]netip.Addr, int, string) {
	if g.Policy == nil {
		return nil, http.StatusForbidden, "this container reaches the internet itself; the gateway is no proxy"
	}
	if !g.Policy.Allows(host, port) {
		reason := g.Policy.Refusal
		if reason == "" {
			reason = "not on the container allowlist ([container] allow)"
		}
		return nil, http.StatusForbidden, reason
	}
	addrs, err := g.resolve(ctx, host)
	if err != nil {
		return nil, http.StatusBadGateway, "cannot resolve: " + err.Error()
	}
	if g.Policy.sandbox {
		allowed, reason := g.reach(host, port, addrs)
		if reason != "" {
			return nil, http.StatusForbidden, reason
		}
		return allowed, 0, ""
	}
	allowed := g.publicAddrs(addrs)
	if len(allowed) == 0 {
		return nil, http.StatusForbidden, "resolves only to this machine, a link-local or a multicast address"
	}
	return allowed, 0, ""
}

func (g *Gateway) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	host = normalizeHost(host)
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	lookup := g.Lookup
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	addrs, err := lookup(ctx, host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return nil, errors.New("no such host")
		}
		return nil, err
	}
	return addrs, nil
}

// publicAddrs drops the addresses a container must never reach through the
// gateway, whatever name led to them: loopback (Delta Agent's own API without
// a token among them), this machine's own interfaces, unspecified, link-local
// (cloud metadata), multicast and broadcast.
func (g *Gateway) publicAddrs(addrs []netip.Addr) []netip.Addr {
	local := g.localAddrs()
	var v4, v6 []netip.Addr
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		if blockedAddr(a) || local[a] {
			continue
		}
		if a.Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	// IPv4 first: a host whose IPv6 route is broken would otherwise make
	// every connection wait out the dial timeout before trying it.
	return append(v4, v6...)
}

var (
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	broadcast   = netip.MustParseAddr("255.255.255.255")
)

func blockedAddr(a netip.Addr) bool {
	return !a.IsValid() || a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() ||
		a == broadcast || (a.Is4() && thisNetwork.Contains(a))
}

// localCache holds this machine's interface addresses for a few seconds.
type localCache struct {
	mu    sync.Mutex
	at    time.Time
	addrs map[netip.Addr]bool
}

func (g *Gateway) localAddrs() map[netip.Addr]bool {
	g.local.mu.Lock()
	defer g.local.mu.Unlock()
	if g.local.addrs != nil && time.Since(g.local.at) < 10*time.Second {
		return g.local.addrs
	}
	list := g.LocalAddrs
	if list == nil {
		list = interfaceAddrs
	}
	m := map[netip.Addr]bool{}
	for _, a := range list() {
		m[a.Unmap().WithZone("")] = true
	}
	g.local.addrs, g.local.at = m, time.Now()
	return m
}

func interfaceAddrs() []netip.Addr {
	ifaddrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, ia := range ifaddrs {
		if p, err := netip.ParsePrefix(ia.String()); err == nil {
			out = append(out, p.Addr())
		}
	}
	return out
}

// dial connects to the first of addrs that answers.
func (g *Gateway) dial(ctx context.Context, addrs []netip.Addr, port int) (net.Conn, error) {
	dial := g.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
		dial = d.DialContext
	}
	var first error
	for _, a := range addrs {
		c, err := dial(ctx, "tcp", netip.AddrPortFrom(a, uint16(port)).String())
		if err == nil {
			return c, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

// dialAllowed is the forward proxy's dialer: it checks the destination
// again, so a redirect or a reused transport cannot reach what the handler
// would refuse.
func (g *Gateway) dialAllowed(ctx context.Context, network, addr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return nil, err
	}
	port := int(n)
	addrs, _, reason := g.check(ctx, host, port)
	if reason != "" {
		return nil, errors.New(reason)
	}
	return g.dial(ctx, addrs, port)
}

// serveConnect opens a tunnel to an allowed host:port.
func (g *Gateway) serveConnect(w http.ResponseWriter, r *http.Request) {
	host, portStr, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		http.Error(w, "CONNECT needs a port from 1 to 65535", http.StatusBadRequest)
		return
	}
	host = normalizeHost(host)
	// A client that half-closes after its CONNECT (nc -N, a probe piping
	// one request) makes the server cancel the request's context; the
	// lookup, the wait for an answer and the dial have their own deadlines
	// instead.
	detached := context.WithoutCancel(r.Context())
	addrs, status, reason, asked := g.admit(detached, host, port)
	if reason != "" {
		if asked {
			refusal(w, host, port, status, reason)
			return
		}
		g.refuse(w, host, port, status, reason)
		return
	}
	ctx, cancel := context.WithTimeout(detached, dialTimeout)
	defer cancel()
	select {
	case g.slots <- struct{}{}:
	default:
		g.refuse(w, host, port, http.StatusServiceUnavailable, "too many connections through the gateway")
		return
	}
	defer func() { <-g.slots }()
	upstream, err := g.dial(ctx, addrs, port)
	if err != nil {
		g.refuse(w, host, port, http.StatusBadGateway, "cannot connect: "+err.Error())
		return
	}
	defer upstream.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "the gateway cannot tunnel on this connection", http.StatusInternalServerError)
		return
	}
	client, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if !g.track(client, upstream) {
		return
	}
	defer g.untrack(client, upstream)
	if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := rw.Flush(); err != nil {
		return
	}
	splice(client, rw.Reader, upstream)
}

// track records an open tunnel's connections; false once the gateway is
// closed.
func (g *Gateway) track(conns ...net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	if g.tunnels == nil {
		g.tunnels = map[net.Conn]struct{}{}
	}
	for _, c := range conns {
		g.tunnels[c] = struct{}{}
	}
	return true
}

func (g *Gateway) untrack(conns ...net.Conn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range conns {
		delete(g.tunnels, c)
	}
}

// closeTunnels ends every open tunnel and refuses new ones.
func (g *Gateway) closeTunnels() {
	if g.Asks != nil {
		g.Asks.close()
	}
	g.mu.Lock()
	g.closed = true
	conns := make([]net.Conn, 0, len(g.tunnels))
	for c := range g.tunnels {
		conns = append(conns, c)
	}
	g.tunnels = nil
	g.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	if g.transport != nil {
		g.transport.CloseIdleConnections()
	}
}

// splice copies both ways until both directions end, passing a half-close
// on. Bytes the client sent after its CONNECT are in buffered.
func splice(client net.Conn, buffered *bufio.Reader, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, buffered)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// serveForward proxies a plain-HTTP request in absolute form.
func (g *Gateway) serveForward(w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "http" {
		http.Error(w, "the gateway forwards http:// requests; use CONNECT for https", http.StatusBadRequest)
		return
	}
	host := normalizeHost(r.URL.Hostname())
	port := 80
	if p := r.URL.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			http.Error(w, "bad port", http.StatusBadRequest)
			return
		}
		port = n
	}
	if _, status, reason, asked := g.admit(r.Context(), host, port); reason != "" {
		if asked {
			refusal(w, host, port, status, reason)
			return
		}
		g.refuse(w, host, port, status, reason)
		return
	}
	select {
	case g.slots <- struct{}{}:
	default:
		g.refuse(w, host, port, http.StatusServiceUnavailable, "too many connections through the gateway")
		return
	}
	defer func() { <-g.slots }()
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = pr.In.URL
			pr.Out.Host = pr.In.Host
		},
		Transport: g.transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			g.refuse(w, host, port, http.StatusBadGateway, err.Error())
		},
	}
	rp.ServeHTTP(w, r)
}

// Server is a Gateway listening on a Unix socket or a TCP address.
type Server struct {
	srv  *http.Server
	gw   *Gateway
	path string
	addr string
	done chan struct{}
}

// Listen serves g on a Unix socket at path, private to this user: a stale
// socket there is replaced, and the folder must exist.
func Listen(path string, g *Gateway) (*Server, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		// The socket stays when the server closes: a restarted server
		// replaces it at the same path, which the container sees through
		// its mounted folder, and an old process must never unlink its
		// successor's socket. The caller removes the folder for good.
		ul.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	s := serve(ln, g)
	s.path = path
	return s, nil
}

// ListenTCP serves g on a TCP address, for an engine that runs containers
// in a VM, which reaches this machine's loopback but not a Unix socket on
// it (container.TransportRelay). addr is a loopback host and a port; port 0
// picks a free one (Addr). Everything else on this machine can connect too:
// the API there takes the task's run token only, and the proxy reaches what
// this machine reaches anyway.
func ListenTCP(addr string, g *Gateway) (*Server, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip, err := netip.ParseAddr(host); err != nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("gateway address %s is not on the loopback", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := serve(ln, g)
	s.addr = ln.Addr().String()
	return s, nil
}

func serve(ln net.Listener, g *Gateway) *Server {
	s := &Server{
		srv: &http.Server{
			Handler:           g,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
		},
		gw:   g,
		done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		_ = s.srv.Serve(ln)
	}()
	return s
}

// Path is the socket's path; empty for a TCP listener.
func (s *Server) Path() string { return s.path }

// Addr is the TCP listener's host:port; empty for a socket.
func (s *Server) Addr() string { return s.addr }

// Port is the TCP listener's port; 0 for a socket.
func (s *Server) Port() int {
	if s.addr == "" {
		return 0
	}
	_, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(port)
	return n
}

// Close stops listening and ends the connections in flight, tunnels
// included.
func (s *Server) Close() error {
	err := s.srv.Close()
	<-s.done
	s.gw.init()
	s.gw.closeTunnels()
	return err
}

// MaxSocketPath is the longest Unix socket path every platform takes
// (macOS allows 103 bytes, Linux 107).
const MaxSocketPath = 103

// SocketPathOK reports whether path fits in a Unix socket address.
func SocketPathOK(path string) bool { return len(filepath.Clean(path)) <= MaxSocketPath }
