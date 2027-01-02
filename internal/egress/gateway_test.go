package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fixture is a gateway on a Unix socket whose names resolve from a table and
// whose dials all land on one local test server, so a test controls where
// "allowed.test" points without the network.
type fixture struct {
	gw   *Gateway
	srv  *Server
	path string

	// The server's goroutines record into these; the race detector does
	// not count the socket as synchronisation.
	mu       sync.Mutex
	dialedL  []string
	blockedL []string
}

func (f *fixture) dialed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dialedL...)
}

func (f *fixture) blocked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.blockedL...)
}

func newFixture(t *testing.T, policy *Policy, names map[string]string, target string) *fixture {
	t.Helper()
	dir, err := os.MkdirTemp("", "egw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fixture{path: filepath.Join(dir, "gw.sock")}
	api := http.NewServeMux()
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "api %s %s auth=%s", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	})
	f.gw = &Gateway{
		API:    api,
		Policy: policy,
		Port:   28789,
		OnBlock: func(host string, port int, reason string) {
			f.mu.Lock()
			f.blockedL = append(f.blockedL, net.JoinHostPort(host, fmt.Sprint(port)))
			f.mu.Unlock()
		},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			ip, ok := names[host]
			if !ok {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			f.mu.Lock()
			f.dialedL = append(f.dialedL, addr)
			f.mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, "tcp", target)
		},
		LocalAddrs: func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.168.1.5")} },
	}
	f.srv, err = Listen(f.path, f.gw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.srv.Close() })
	return f
}

// raw sends one raw request over the socket and returns the status line and
// the connection, for a tunnel.
func (f *fixture) raw(t *testing.T, req string) (string, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	return strings.TrimSpace(line), c, br
}

// client is an HTTP client whose every connection goes to the socket.
func (f *fixture) client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", f.path)
		},
	}}
}

func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// A CONNECT to an allowed host opens a tunnel to the address it resolves to;
// bytes sent right after the request (a TLS hello) reach it too.
func TestGatewayTunnelsToAllowedHost(t *testing.T) {
	f := newFixture(t, NewPolicy(Rule{Host: "allowed.test"}), map[string]string{"allowed.test": "203.0.113.7"}, echoServer(t))
	status, c, br := f.raw(t, "CONNECT allowed.test:443 HTTP/1.1\r\nHost: allowed.test:443\r\n\r\nhello")
	if status != "HTTP/1.1 200 Connection Established" {
		t.Fatalf("status = %q", status)
	}
	if blank, _ := br.ReadString('\n'); blank != "\r\n" {
		t.Fatalf("header end = %q", blank)
	}
	if _, err := io.WriteString(c, " world\n"); err != nil {
		t.Fatal(err)
	}
	echo, err := br.ReadString('\n')
	if err != nil || echo != "hello world\n" {
		t.Fatalf("echo = %q, %v", echo, err)
	}
	if d := f.dialed(); len(d) != 1 || d[0] != "203.0.113.7:443" {
		t.Errorf("dialed %q, want the resolved address", d)
	}
}

// Everything else is refused with 403 and the gateway's header, before any
// dial: a host off the list, a port off the list, a name that resolves to
// this machine (loopback, an interface address, link-local metadata), and
// any proxy request when the gateway has no policy.
func TestGatewayRefusesWhatThePolicyDoesNot(t *testing.T) {
	names := map[string]string{
		"allowed.test":  "203.0.113.7",
		"rebind.test":   "127.0.0.1",
		"self.test":     "192.168.1.5",
		"metadata.test": "169.254.169.254",
		"mapped.test":   "::ffff:127.0.0.1",
		"zero.test":     "0.1.2.3",
	}
	policy := NewPolicy(Rule{Host: "allowed.test"}, Rule{Host: "rebind.test"}, Rule{Host: "self.test"},
		Rule{Host: "metadata.test"}, Rule{Host: "mapped.test"}, Rule{Host: "zero.test"}, Rule{Host: "127.0.0.1"}, Rule{Host: "nxdomain.test"})
	f := newFixture(t, policy, names, echoServer(t))
	for _, target := range []string{
		"example.com:443", "allowed.test:22", "rebind.test:443", "self.test:443", "metadata.test:80",
		"mapped.test:443", "zero.test:443", "127.0.0.1:443", "[::1]:443",
	} {
		status, _, br := f.raw(t, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		if !strings.Contains(status, " 403 ") {
			t.Errorf("CONNECT %s = %q, want 403", target, status)
			continue
		}
		resp, _ := io.ReadAll(br)
		if !strings.Contains(string(resp), BlockedHeader+": blocked") || !strings.Contains(string(resp), "Delta Agent refused") {
			t.Errorf("CONNECT %s refusal lacks the gateway's marks:\n%s", target, resp)
		}
	}
	if d := f.dialed(); len(d) != 0 {
		t.Errorf("refused destinations were dialled: %q", d)
	}
	if b := f.blocked(); len(b) != 9 {
		t.Errorf("OnBlock heard %q, want every refusal", b)
	}
	// An allowed name that does not resolve is the destination's failure,
	// not a refusal.
	status, _, _ := f.raw(t, "CONNECT nxdomain.test:443 HTTP/1.1\r\nHost: nxdomain.test:443\r\n\r\n")
	if !strings.Contains(status, " 502 ") {
		t.Errorf("CONNECT to an allowed name that does not resolve = %q, want 502", status)
	}
	if b := f.blocked(); len(b) != 9 {
		t.Errorf("a resolution failure was reported as refused: %q", b)
	}

	open := newFixture(t, nil, names, echoServer(t))
	status, _, _ = open.raw(t, "CONNECT allowed.test:443 HTTP/1.1\r\nHost: allowed.test:443\r\n\r\n")
	if !strings.Contains(status, " 403 ") {
		t.Errorf("a gateway without a policy tunnels: %q", status)
	}
}

// A plain-HTTP request in absolute form is forwarded to an allowed host
// (Proxy-Authorization never goes on) and refused to any other.
func TestGatewayForwardsPlainHTTP(t *testing.T) {
	var gotAuth, gotProxyAuth, gotPath string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotProxyAuth, gotPath = r.Header.Get("Authorization"), r.Header.Get("Proxy-Authorization"), r.URL.RequestURI()
		io.WriteString(w, "from origin")
	}))
	defer origin.Close()
	f := newFixture(t, NewPolicy(Rule{Host: "deb.test"}), map[string]string{"deb.test": "203.0.113.9"},
		strings.TrimPrefix(origin.URL, "http://"))
	status, _, br := f.raw(t, "GET http://deb.test/dists/x?y=1 HTTP/1.1\r\nHost: deb.test\r\nAuthorization: a\r\nProxy-Authorization: p\r\nConnection: close\r\n\r\n")
	if status != "HTTP/1.1 200 OK" {
		t.Fatalf("status = %q", status)
	}
	body, _ := io.ReadAll(br)
	if !strings.HasSuffix(string(body), "from origin") {
		t.Errorf("body = %q", body)
	}
	if gotPath != "/dists/x?y=1" || gotAuth != "a" || gotProxyAuth != "" {
		t.Errorf("origin saw path %q auth %q proxy-auth %q", gotPath, gotAuth, gotProxyAuth)
	}
	status, _, _ = f.raw(t, "GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n")
	if !strings.Contains(status, " 403 ") {
		t.Errorf("forward to a host off the list = %q", status)
	}
	status, _, _ = f.raw(t, "GET https://deb.test/ HTTP/1.1\r\nHost: deb.test\r\nConnection: close\r\n\r\n")
	if !strings.Contains(status, " 400 ") {
		t.Errorf("an https:// absolute URL = %q, want 400", status)
	}
}

// Origin-form requests are the API; so is an absolute-form request to the
// relay's own address, for a client that sends everything through its
// proxy. Without an API handler the gateway answers 503.
func TestGatewayServesAPI(t *testing.T) {
	f := newFixture(t, NewPolicy(), nil, echoServer(t))
	resp, err := f.client().Get("http://127.0.0.1:28789/api/tasks")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "api GET /api/tasks auth=" {
		t.Errorf("API body = %q", body)
	}
	status, _, br := f.raw(t, "GET http://127.0.0.1:28789/api/health HTTP/1.1\r\nHost: 127.0.0.1:28789\r\nAuthorization: Bearer x\r\nConnection: close\r\n\r\n")
	rest, _ := io.ReadAll(br)
	if status != "HTTP/1.1 200 OK" || !strings.HasSuffix(string(rest), "api GET /api/health auth=Bearer x") {
		t.Errorf("API through the proxy = %q %q", status, rest)
	}
	if b := f.blocked(); len(b) != 0 {
		t.Errorf("an API request counted as refused egress: %q", b)
	}

	none := newFixture(t, NewPolicy(), nil, echoServer(t))
	none.gw.API = nil
	status, _, _ = none.raw(t, "GET /api/health HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if !strings.Contains(status, " 503 ") {
		t.Errorf("no API handler = %q, want 503", status)
	}
}

// Close ends the open tunnels too, which the HTTP server no longer tracks;
// the socket stays for a restarted server to replace.
func TestServerCloseEndsTunnels(t *testing.T) {
	f := newFixture(t, NewPolicy(Rule{Host: "allowed.test"}), map[string]string{"allowed.test": "203.0.113.7"}, echoServer(t))
	status, _, br := f.raw(t, "CONNECT allowed.test:443 HTTP/1.1\r\nHost: allowed.test:443\r\n\r\n")
	if !strings.Contains(status, " 200 ") {
		t.Fatalf("status = %q", status)
	}
	_, _ = br.ReadString('\n')
	if err := f.srv.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := br.ReadByte()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("tunnel still carries data after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel still open after Close")
	}
	if info, err := os.Lstat(f.path); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Errorf("socket after Close = %v, %v; want it kept", info, err)
	}
	// A new server takes the path over.
	again, err := Listen(f.path, &Gateway{})
	if err != nil {
		t.Fatalf("listen again: %v", err)
	}
	again.Close()
}

// Listen refuses to replace a file that is not a socket.
func TestListenRefusesNonSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "egw")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "gw.sock")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Listen(p, &Gateway{}); err == nil {
		s.Close()
		t.Fatal("Listen replaced a regular file")
	}
}

func TestSocketPathOK(t *testing.T) {
	if !SocketPathOK("/run/user/1000/platform-gw/abc/run_0123456789abcdef/gw.sock") {
		t.Error("a short path is refused")
	}
	if SocketPathOK("/" + strings.Repeat("a", MaxSocketPath)) {
		t.Error("a long path is accepted")
	}
}

// On an engine in a VM the gateway listens on this machine's loopback
// instead of a socket: the same handler, on a port it picks or is given,
// and never on another address.
func TestListenTCP(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "api "+r.URL.Path) })
	srv, err := ListenTCP("127.0.0.1:0", &Gateway{API: api, Port: 28789})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Port() == 0 || srv.Path() != "" || !strings.HasPrefix(srv.Addr(), "127.0.0.1:") {
		t.Fatalf("addr %q port %d path %q", srv.Addr(), srv.Port(), srv.Path())
	}
	resp, err := http.Get("http://" + srv.Addr() + "/api/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "api /api/x" {
		t.Errorf("API over TCP = %q", body)
	}
	port := srv.Port()
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	// A restarted server listens on the same port again.
	again, err := ListenTCP(fmt.Sprintf("127.0.0.1:%d", port), &Gateway{API: api})
	if err != nil {
		t.Fatalf("listen again on %d: %v", port, err)
	}
	again.Close()
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "localhost:0"} {
		if s, err := ListenTCP(addr, &Gateway{}); err == nil {
			s.Close()
			t.Errorf("ListenTCP(%q) listened", addr)
		}
	}
}

// A port past 65535 is refused, not cut to the 16 bits a dial takes.
func TestDialAllowedRefusesAPortOutOfRange(t *testing.T) {
	g := &Gateway{}
	for _, port := range []string{"65616", "-1", "http"} {
		if c, err := g.dialAllowed(t.Context(), "tcp", net.JoinHostPort("example.com", port)); !errors.Is(err, strconv.ErrRange) && !errors.Is(err, strconv.ErrSyntax) {
			t.Errorf("port %s = %v, %v", port, c, err)
		}
	}
}
