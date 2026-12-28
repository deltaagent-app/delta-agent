// Package agentproc reads an agent's processes from /proc: the agent among a
// pane's foreground processes, the server an OpenCode TUI starts as its own
// child, and how that private server is reached and asked for its MCP
// servers; and the memory cgroup that bounds a run (scopememory.go,
// scopeend.go). The server reads them on its own machine; a remote runner
// reads them on its own. Every function takes the /proc root, which a
// test points at a fake tree. It only reads and signals nothing, but for
// LiftMemoryHigh, which takes the throttle off a run's own memory cgroup,
// and EndScope, which ends what an ended run left in it.
package agentproc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
)

// Root is the /proc this machine's processes are read from.
const Root = "/proc"

// CgroupRoot is where this machine's cgroup2 hierarchy is mounted.
const CgroupRoot = "/sys/fs/cgroup"

const (
	// MaxMCPList caps the answer read from a server's /api/mcp.
	MaxMCPList = 1 << 20
	// ServerUser is the user a private OpenCode server takes its password
	// with (HTTP basic auth).
	ServerUser = "opencode"
	// EnvPassword is the variable an OpenCode TUI hands its private
	// server's password in.
	EnvPassword = "OPENCODE_PASSWORD"
	// MCPTimeout bounds one look-up of a run's MCP servers.
	MCPTimeout = 2 * time.Second
)

// FindAgent is the agent among a pane's foreground processes (info): the
// one that runs binary but not its server (cmd as its first argument; cmd ""
// excludes nothing), the process group leader first, or for an agent user,
// whose TUI is sudo's child, a child of a foreground process. 0 when there is
// none.
func FindAgent(root string, info herdr.ProcessInfo, binary, cmd string) int {
	isAgent := func(argv []string) bool {
		return len(argv) > 0 && filepath.Base(argv[0]) == binary && (cmd == "" || len(argv) < 2 || argv[1] != cmd)
	}
	procs := slices.Clone(info.ForegroundProcesses)
	if info.ForegroundPGID != nil {
		leader := *info.ForegroundPGID
		slices.SortStableFunc(procs, func(a, b herdr.Process) int {
			switch {
			case a.PID == leader && b.PID != leader:
				return -1
			case b.PID == leader && a.PID != leader:
				return 1
			}
			return 0
		})
	}
	for _, p := range procs {
		if isAgent(p.Argv) {
			return p.PID
		}
	}
	for _, p := range procs {
		children, err := Children(root, p.PID)
		if err != nil {
			continue
		}
		for _, c := range children {
			if isAgent(Argv(root, c)) {
				return c
			}
		}
	}
	return 0
}

// FindServer is the child in children that runs binary with cmd as its
// first argument, or 0.
func FindServer(root string, children []int, binary, cmd string) int {
	for _, c := range children {
		argv := Argv(root, c)
		if len(argv) >= 2 && filepath.Base(argv[0]) == binary && argv[1] == cmd {
			return c
		}
	}
	return 0
}

// Children lists pid's direct children from the children file of each of
// its threads. It fails when pid is gone or the kernel has no children files
// (CONFIG_PROC_CHILDREN).
func Children(root string, pid int) ([]int, error) {
	dir := filepath.Join(root, strconv.Itoa(pid), "task")
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var (
		out  []int
		read bool
	)
	for _, t := range tasks {
		b, err := os.ReadFile(filepath.Join(dir, t.Name(), "children"))
		if err != nil {
			continue
		}
		read = true
		for _, f := range strings.Fields(string(b)) {
			if c, err := strconv.Atoi(f); err == nil && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	if !read {
		return nil, fmt.Errorf("no children file under %s", dir)
	}
	return out, nil
}

// Argv is pid's command line, nil when it cannot be read.
func Argv(root string, pid int) []string {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

// Start is pid's start time in clock ticks (field 22 of its stat line), ""
// when it cannot be read. The command name may hold spaces and ") ", so the
// fields are counted from its last ")".
func Start(root string, pid int) string {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return ""
	}
	fields := strings.Fields(string(b[i+1:]))
	// fields[0] is field 3 (state); field 22 is fields[19].
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}

// ServerLook is one look at an agent and the server it started as its own
// child, for the watch that ends a run whose server is gone.
type ServerLook struct {
	// Agent is the agent's pid and AgentStart its start time; Agent is 0
	// when none was found.
	Agent      int
	AgentStart string
	// NeedPane is set when the agent asked about no longer runs (or none
	// was named) and no pane processes were given to find it among: look
	// again with them.
	NeedPane bool
	// ChildrenRead reports that the agent's children could be read, so a
	// Server of 0 means it has none.
	ChildrenRead bool
	// Server is the server's pid among the agent's children, 0 when none.
	Server int
	// OOMKills is the oom_kill count of the agent's cgroup, read when it
	// runs without a server; -1 otherwise or when it cannot be read.
	OOMKills int
}

// LookServer looks at the agent in a pane and the server it started (binary
// run with cmd). agent and agentStart name the agent an earlier look found,
// kept while that process still runs; otherwise it is found among info's
// foreground processes (FindAgent). With neither, the look asks for the
// pane (NeedPane).
func LookServer(root, cgroupRoot string, agent int, agentStart string, info *herdr.ProcessInfo, binary, cmd string) ServerLook {
	l := ServerLook{OOMKills: -1}
	switch {
	case agent > 0 && agentStart != "" && Start(root, agent) == agentStart:
		l.Agent, l.AgentStart = agent, agentStart
	case info == nil:
		l.NeedPane = true
		return l
	default:
		if l.Agent = FindAgent(root, *info, binary, cmd); l.Agent == 0 {
			return l
		}
		l.AgentStart = Start(root, l.Agent)
	}
	if children, err := Children(root, l.Agent); err == nil {
		l.ChildrenRead = true
		l.Server = FindServer(root, children, binary, cmd)
	}
	if l.Server == 0 {
		l.OOMKills = OOMKills(root, cgroupRoot, l.Agent)
	}
	return l
}

// OOMKills is the oom_kill count in the memory.events of pid's cgroup (the
// cgroup2 hierarchy mounted at cgroupRoot), which counts kills by a global
// OOM as well as by the cgroup's own limit. -1 when it cannot be read.
func OOMKills(root, cgroupRoot string, pid int) int {
	cg := cgroupOf(root, pid)
	if cg == "" {
		return -1
	}
	events, err := readCounts(filepath.Join(cgroupRoot, filepath.FromSlash(strings.TrimPrefix(cg, "/")), "memory.events"))
	if err != nil {
		return -1
	}
	n, ok := events["oom_kill"]
	if !ok {
		return -1
	}
	return int(n)
}

// RunServer is the pid of the private server the agent in a pane (info)
// started as its child: binary run with cmd.
func RunServer(root string, info herdr.ProcessInfo, binary, cmd string) (int, error) {
	tui := FindAgent(root, info, binary, cmd)
	if tui == 0 {
		return 0, errors.New("no OpenCode TUI found in the run's pane")
	}
	children, err := Children(root, tui)
	if err != nil {
		return 0, fmt.Errorf("read the children of the OpenCode TUI (pid %d): %w", tui, err)
	}
	server := FindServer(root, children, binary, cmd)
	if server == 0 {
		return 0, fmt.Errorf("the OpenCode TUI (pid %d) runs no server of its own", tui)
	}
	return server, nil
}

// Endpoint is how a private OpenCode server is reached.
type Endpoint struct {
	// Addr is the server's host:port on the loopback interface.
	Addr     string
	Password string
}

// ServerEndpoint reads how the OpenCode server pid is reached: its one
// listening port and the password in its environment. It fails unless the
// process shares this process's network namespace, so that the port is this
// process's to connect to, and is the same process before and after.
func ServerEndpoint(root string, pid int) (Endpoint, error) {
	start := Start(root, pid)
	if start == "" {
		return Endpoint{}, fmt.Errorf("the OpenCode server (pid %d) is gone", pid)
	}
	if err := sameNetNamespace(root, pid); err != nil {
		return Endpoint{}, err
	}
	password, err := Env(root, pid, EnvPassword)
	if err != nil {
		return Endpoint{}, err
	}
	addr, err := ListenAddr(root, pid)
	if err != nil {
		return Endpoint{}, err
	}
	if Start(root, pid) != start {
		return Endpoint{}, fmt.Errorf("the OpenCode server (pid %d) changed while it was read", pid)
	}
	return Endpoint{Addr: addr, Password: password}, nil
}

// sameNetNamespace fails unless pid runs in this process's network
// namespace.
func sameNetNamespace(root string, pid int) error {
	own, err := os.Readlink(filepath.Join(root, "self", "ns", "net"))
	if err != nil {
		return fmt.Errorf("read this process's network namespace: %w", err)
	}
	theirs, err := os.Readlink(filepath.Join(root, strconv.Itoa(pid), "ns", "net"))
	if err != nil {
		return fmt.Errorf("read the network namespace of pid %d: %w", pid, err)
	}
	if own != theirs {
		return fmt.Errorf("pid %d runs in another network namespace", pid)
	}
	return nil
}

// Env is the value of key in pid's environment. It fails when key is
// missing, empty or set twice. The value is never part of an error.
func Env(root string, pid int, key string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "environ"))
	if err != nil {
		return "", fmt.Errorf("read the environment of pid %d: %w", pid, err)
	}
	var value string
	found := 0
	for _, kv := range strings.Split(string(b), "\x00") {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			value = v
			found++
		}
	}
	switch {
	case found == 0 || value == "":
		return "", fmt.Errorf("pid %d has no %s", pid, key)
	case found > 1:
		return "", fmt.Errorf("pid %d has %s set %d times", pid, key, found)
	}
	return value, nil
}

// tcpListen is the state /proc/net/tcp gives a listening socket.
const tcpListen = "0A"

// ListenAddr is the host:port to reach pid's one listening TCP port on:
// every socket pid listens on must be that port, on a loopback or
// unspecified address.
func ListenAddr(root string, pid int) (string, error) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	inodes, err := socketInodes(filepath.Join(dir, "fd"))
	if err != nil {
		return "", fmt.Errorf("read the sockets of pid %d: %w", pid, err)
	}
	var (
		port       uint64
		ipv4, seen bool
	)
	for _, table := range []string{"tcp", "tcp6"} {
		listens, err := tcpListeners(filepath.Join(dir, "net", table), inodes)
		if err != nil {
			return "", fmt.Errorf("read the listening sockets of pid %d: %w", pid, err)
		}
		for _, l := range listens {
			if !l.ip.IsLoopback() && !l.ip.IsUnspecified() {
				return "", fmt.Errorf("pid %d listens on %s", pid, net.JoinHostPort(l.ip.String(), strconv.FormatUint(l.port, 10)))
			}
			if seen && l.port != port {
				return "", fmt.Errorf("pid %d listens on more than one port", pid)
			}
			port, seen = l.port, true
			ipv4 = ipv4 || l.ip.To4() != nil
		}
	}
	switch {
	case !seen:
		return "", fmt.Errorf("pid %d listens on no TCP port", pid)
	case ipv4:
		return net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10)), nil
	}
	return net.JoinHostPort("::1", strconv.FormatUint(port, 10)), nil
}

// socketInodes is the set of socket inodes among the open files listed in
// fdDir.
func socketInodes(fdDir string) (map[string]bool, error) {
	fds, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool)
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
		if err != nil {
			// Closed since it was listed.
			continue
		}
		if inode, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(inode, "]") {
			out[strings.TrimSuffix(inode, "]")] = true
		}
	}
	return out, nil
}

// tcpListener is a listening socket of a /proc/net/tcp table.
type tcpListener struct {
	ip   net.IP
	port uint64
}

// tcpListeners reads the listening sockets of the /proc/net/tcp or tcp6
// table at path whose inode is in inodes. A missing table (no IPv6) lists
// none.
func tcpListeners(path string, inodes map[string]bool) ([]tcpListener, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []tcpListener
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 4096), 1<<20)
	for first := true; s.Scan(); first = false {
		// sl local_address rem_address st tx_queue:rx_queue tr:tm->when
		// retrnsmt uid timeout inode …
		fields := strings.Fields(s.Text())
		if first || len(fields) < 10 || fields[3] != tcpListen || !inodes[fields[9]] {
			continue
		}
		l, err := parseProcAddr(fields[1])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, l)
	}
	return out, s.Err()
}

// parseProcAddr reads a /proc/net/tcp address, "0100007F:B721": the IP as
// 32-bit words of hex in the host's byte order, then the port in hex.
func parseProcAddr(s string) (tcpListener, error) {
	host, portHex, ok := strings.Cut(s, ":")
	if !ok || len(host) != 8 && len(host) != 32 {
		return tcpListener{}, fmt.Errorf("unexpected address %q", s)
	}
	raw, err := hex.DecodeString(host)
	if err != nil {
		return tcpListener{}, fmt.Errorf("unexpected address %q", s)
	}
	ip := make(net.IP, len(raw))
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(ip[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return tcpListener{}, fmt.Errorf("unexpected port in %q", s)
	}
	return tcpListener{ip: ip, port: port}, nil
}

// localClient asks a private OpenCode server on the loopback interface:
// never through a proxy, never following a redirect.
var localClient = &http.Client{
	Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// ListOpenCodeMCP asks the OpenCode server at ep for the MCP servers it has
// configured for dir.
func ListOpenCodeMCP(ctx context.Context, ep Endpoint, dir string) ([]string, error) {
	u := url.URL{
		Scheme:   "http",
		Host:     ep.Addr,
		Path:     "/api/mcp",
		RawQuery: url.Values{"location[directory]": {dir}}.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(ServerUser, ep.Password)
	req.Header.Set("Accept", "application/json")
	resp, err := localClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ask the OpenCode server for its MCP servers: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxMCPList+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("read the OpenCode server's MCP servers: %w", err)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the OpenCode server answered %s for its MCP servers", resp.Status)
	case len(body) > MaxMCPList:
		return nil, errors.New("the OpenCode server's list of MCP servers is too long")
	}
	var out struct {
		Location struct {
			Directory *string `json:"directory"`
		} `json:"location"`
		Data *[]struct {
			Name *string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Data == nil || out.Location.Directory == nil {
		return nil, errors.New("the OpenCode server's list of MCP servers is not in the expected form")
	}
	if *out.Location.Directory != dir {
		return nil, fmt.Errorf("the OpenCode server listed the MCP servers of %q, not %q", *out.Location.Directory, dir)
	}
	names := make([]string, 0, len(*out.Data))
	for _, s := range *out.Data {
		if s.Name == nil {
			return nil, errors.New("the OpenCode server listed an MCP server without a name")
		}
		names = append(names, *s.Name)
	}
	return names, nil
}

// MCPServers lists the MCP servers the OpenCode run in a pane (info) has
// configured for dir, asking the private server its TUI started.
func MCPServers(ctx context.Context, root string, info herdr.ProcessInfo, binary, cmd, dir string) ([]string, error) {
	pid, err := RunServer(root, info, binary, cmd)
	if err != nil {
		return nil, err
	}
	ep, err := ServerEndpoint(root, pid)
	if err != nil {
		return nil, err
	}
	return ListOpenCodeMCP(ctx, ep, dir)
}
