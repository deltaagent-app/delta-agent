package orchestrator

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

// procAddr writes ip and port as /proc/net/tcp does: the IP as 32-bit words
// of hex in the host's byte order, then the port.
func procAddr(ip net.IP, port int) string {
	raw := ip.To4()
	if raw == nil {
		raw = ip.To16()
	}
	out := make([]byte, len(raw))
	for i := 0; i < len(raw); i += 4 {
		binary.BigEndian.PutUint32(out[i:], binary.NativeEndian.Uint32(raw[i:]))
	}
	return strings.ToUpper(hex.EncodeToString(out)) + fmt.Sprintf(":%04X", port)
}

// fakeSocket is a socket of the fake /proc: its table, local address, state
// and whether the process holds it.
type fakeSocket struct {
	table, local, state string
	held                bool
}

// fakeOpenCodeServer gives pid of f what a private OpenCode server has: an
// environment and sockets, in this process's network namespace.
func fakeOpenCodeServer(t *testing.T, f *fakeProcTree, pid int, environ []string, sockets ...fakeSocket) {
	t.Helper()
	dir := filepath.Join(f.proc, strconv.Itoa(pid))
	f.write(filepath.Join(dir, "environ"), strings.Join(environ, "\x00")+"\x00")
	for _, ns := range []string{filepath.Join(f.proc, "self"), dir} {
		if err := os.MkdirAll(filepath.Join(ns, "ns"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(ns, "ns", "net"))
		if err := os.Symlink("net:[4026531840]", filepath.Join(ns, "ns", "net")); err != nil {
			t.Fatal(err)
		}
	}
	fds := filepath.Join(dir, "fd")
	if err := os.MkdirAll(fds, 0o755); err != nil {
		t.Fatal(err)
	}
	// Open files that are not sockets.
	for i, target := range []string{"/dev/null", "pipe:[77]", "anon_inode:[eventfd]"} {
		if err := os.Symlink(target, filepath.Join(fds, strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	tables := map[string][]string{
		"tcp":  {"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"},
		"tcp6": {"  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"},
	}
	for i, s := range sockets {
		inode := strconv.Itoa(90000 + i)
		if s.held {
			if err := os.Symlink("socket:["+inode+"]", filepath.Join(fds, strconv.Itoa(10+i))); err != nil {
				t.Fatal(err)
			}
		}
		remote := "00000000:0000"
		if s.table == "tcp6" {
			remote = "00000000000000000000000000000000:0000"
		}
		tables[s.table] = append(tables[s.table], fmt.Sprintf(
			"%4d: %s %s %s 00000000:00000000 00:00000000 00000000  1000        0 %s 1 0000000000000000 100 0 0 10 0",
			i, s.local, remote, s.state, inode))
	}
	for table, lines := range tables {
		f.write(filepath.Join(dir, "net", table), strings.Join(lines, "\n")+"\n")
	}
}

// mcpListServer is an OpenCode server's /api/mcp for one password: it
// answers with the servers of a directory and records what it was asked.
type mcpListServer struct {
	*httptest.Server
	mu    sync.Mutex
	dirs  []string
	auths []string
}

func newMCPListServer(t *testing.T, password string, servers map[string][]string) *mcpListServer {
	t.Helper()
	s := &mcpListServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		dir := r.URL.Query().Get("location[directory]")
		s.mu.Lock()
		s.dirs = append(s.dirs, dir)
		s.auths = append(s.auths, user)
		s.mu.Unlock()
		if !ok || user != "opencode" || pass != password {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/mcp" {
			http.NotFound(w, r)
			return
		}
		var data []string
		for _, name := range servers[dir] {
			data = append(data, fmt.Sprintf(`{"name":%q,"status":{"status":"connected"}}`, name))
		}
		fmt.Fprintf(w, `{"location":{"directory":%q},"data":[%s]}`, dir, strings.Join(data, ","))
	}))
	t.Cleanup(s.Close)
	return s
}

// port is the test server's port.
func (s *mcpListServer) port(t *testing.T) int {
	t.Helper()
	_, p, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The run's OpenCode TUI is found in its pane, its private server among the
// TUI's children, and that server is asked, with its own password, for the
// MCP servers configured for the session's directory.
func TestOpenCodeMCPServersAsksTheRunsServer(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	f, p := openCodeTree(t)
	o.serverProbe = p.probe()
	const password = "pw-of-the-run"
	srv := newMCPListServer(t, password, map[string][]string{
		"/repo": {"context7", "my_probe", "my.dot", "probe", "treg"},
	})
	loopback := net.ParseIP("127.0.0.1")
	fakeOpenCodeServer(t, f, 101, []string{"HOME=/home/u", "OPENCODE_PASSWORD=" + password, "PATH=/usr/bin"},
		fakeSocket{"tcp", procAddr(loopback, srv.port(t)), "0A", true},
		// A connection of the server's, and a port another process listens on.
		fakeSocket{"tcp", procAddr(loopback, 40001), "01", true},
		fakeSocket{"tcp", procAddr(loopback, 40002), "0A", false},
	)

	src := runLog{kind: "opencode", pane: "pane_s", session: "ses_1"}
	got, err := o.opencodeMCPServers(context.Background(), src, "/repo")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"context7", "my_probe", "my.dot", "probe", "treg"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("servers = %q, want %q", got, want)
	}
	srv.mu.Lock()
	dirs, auths := srv.dirs, srv.auths
	srv.mu.Unlock()
	if !reflect.DeepEqual(dirs, []string{"/repo"}) || !reflect.DeepEqual(auths, []string{"opencode"}) {
		t.Fatalf("the server was asked for %q as %q", dirs, auths)
	}

	// A directory the server lists nothing for lists nothing.
	if got, err := o.opencodeMCPServers(context.Background(), src, "/other"); err != nil || len(got) != 0 {
		t.Fatalf("another directory = %q, %v; want none", got, err)
	}

	// A TUI on the background service has no server of its own.
	f.kill(101, 100)
	if got, err := o.opencodeMCPServers(context.Background(), src, "/repo"); err == nil {
		t.Fatalf("without the TUI's own server = %q; want an error", got)
	}
}

// What the run's server cannot be found or read for certain refuses the
// look-up.
func TestOpenCodeRunServerRefuses(t *testing.T) {
	_, p := openCodeTree(t)
	src := runLog{kind: "opencode", pane: "pane_s"}
	for name, c := range map[string]struct {
		mutate func(*config.Config)
		src    runLog
		reason string
	}{
		"a container":    {func(c *config.Config) { c.Container.Enabled = true }, src, "in a container"},
		"the agent user": {func(c *config.Config) { c.AgentUser.Name = "platform-agent-test-nobody" }, src, "as the agent user"},
		"no pane":        {nil, runLog{kind: "opencode"}, "no pane"},
		"a claude run":   {nil, runLog{kind: "claude", pane: "pane_s"}, "has no OpenCode server"},
		"another pane":   {nil, runLog{kind: "opencode", pane: "pane_s"}, "no OpenCode TUI"},
	} {
		o, _ := newWebhookOrchestrator(t, c.mutate)
		o.serverProbe = p.probe()
		if name == "another pane" {
			empty := &stubProbe{}
			o.serverProbe = empty.probe()
		}
		if pid, err := o.opencodeRunServer(context.Background(), c.src); err == nil || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: = %d, %v; want an error saying %q", name, pid, err, c.reason)
		}
	}
	// The TUI found, the run's server among its children.
	o, _ := newWebhookOrchestrator(t, nil)
	o.serverProbe = p.probe()
	if pid, err := o.opencodeRunServer(context.Background(), src); err != nil || pid != 101 {
		t.Fatalf("server = %d, %v; want 101", pid, err)
	}
}

// The endpoint is read only when it is certain: one password, one port on
// a loopback address, the same network namespace, the same process.
func TestOpenCodeServerEndpoint(t *testing.T) {
	loopback, loopback6 := net.ParseIP("127.0.0.1"), net.ParseIP("::1")
	pw := []string{"OPENCODE_PASSWORD=s3cret"}
	listen := func(table string, ip net.IP, port int) fakeSocket {
		return fakeSocket{table, procAddr(ip, port), "0A", true}
	}
	ok := []struct {
		name    string
		sockets []fakeSocket
		addr    string
	}{
		{"IPv4", []fakeSocket{listen("tcp", loopback, 46881)}, "127.0.0.1:46881"},
		{"IPv6", []fakeSocket{listen("tcp6", loopback6, 46881)}, "[::1]:46881"},
		{"both on one port", []fakeSocket{listen("tcp6", loopback6, 46881), listen("tcp", loopback, 46881)}, "127.0.0.1:46881"},
		{"every address", []fakeSocket{listen("tcp", net.IPv4zero, 46881)}, "127.0.0.1:46881"},
		{"IPv4 in IPv6", []fakeSocket{listen("tcp6", net.ParseIP("::ffff:127.0.0.1"), 46881)}, "127.0.0.1:46881"},
	}
	for _, c := range ok {
		f, _ := openCodeTree(t)
		fakeOpenCodeServer(t, f, 101, pw, c.sockets...)
		ep, err := opencodeServerEndpoint(101)
		if err != nil || ep.Addr != c.addr || ep.Password != "s3cret" {
			t.Errorf("%s: = %+v, %v; want %s", c.name, ep, err, c.addr)
		}
	}

	refused := []struct {
		name    string
		environ []string
		sockets []fakeSocket
	}{
		{"no password", []string{"HOME=/home/u"}, []fakeSocket{listen("tcp", loopback, 46881)}},
		{"an empty password", []string{"OPENCODE_PASSWORD="}, []fakeSocket{listen("tcp", loopback, 46881)}},
		{"two passwords", []string{"OPENCODE_PASSWORD=s3cret", "OPENCODE_PASSWORD=other"}, []fakeSocket{listen("tcp", loopback, 46881)}},
		{"no listener", pw, []fakeSocket{{"tcp", procAddr(loopback, 46881), "01", true}}},
		{"two ports", pw, []fakeSocket{listen("tcp", loopback, 46881), listen("tcp", loopback, 46882)}},
		{"another address", pw, []fakeSocket{listen("tcp", net.ParseIP("192.168.1.20"), 46881)}},
	}
	for _, c := range refused {
		f, _ := openCodeTree(t)
		fakeOpenCodeServer(t, f, 101, c.environ, c.sockets...)
		ep, err := opencodeServerEndpoint(101)
		if err == nil {
			t.Errorf("%s: = %+v; want an error", c.name, ep)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error shows the password: %v", c.name, err)
		}
	}

	// A server in another network namespace: its loopback is not ours.
	f, _ := openCodeTree(t)
	fakeOpenCodeServer(t, f, 101, pw, listen("tcp", loopback, 46881))
	link := filepath.Join(f.proc, "101", "ns", "net")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("net:[4026532999]", link); err != nil {
		t.Fatal(err)
	}
	if ep, err := opencodeServerEndpoint(101); err == nil {
		t.Errorf("another network namespace: = %+v; want an error", ep)
	}
	if ep, err := opencodeServerEndpoint(999); err == nil {
		t.Errorf("a process that is gone: = %+v; want an error", ep)
	}
}
