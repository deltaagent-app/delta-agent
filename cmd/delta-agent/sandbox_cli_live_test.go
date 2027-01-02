//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/modelstub"
)

// TestLiveSandboxEscapes starts every installed agent CLI in every mode of the
// project sandbox, in a real server with its built-in terminal host, and has
// it do what the sandbox must stop: the same attempts for every CLI, mode and
// engine, through the CLI's own shell tool. It then asks the person something,
// as the agent, and answers that through Delta Agent.
//
// No account is used: a stand-in for each model API (internal/modelstub) plays
// the agent's part, on an address of this machine. No attempt leaves the
// machine. The CLIs themselves look for updates and the like, as they do in any
// start; what a mode refuses or asks of that is logged.
//
//	SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxEscapes ./cmd/delta-agent
//
// bubblewrap runs where it works. CONTAINER_LIVE=docker with
// CONTAINER_LIVE_IMAGE, an image that holds the four CLIs, curl, git and socat,
// runs containers too, on the server and on a runner with its own data
// directory. SANDBOX_LIVE_ENGINES names the ones to run (bubblewrap, docker,
// runner-docker). SANDBOX_LIVE_KEEP=<dir> keeps the server's log and each
// task's last screen. SANDBOX_LIVE_BIN is a built delta-agent, for a machine
// without Go such as Delta Agent's own image. DELTA_AGENT_CONTAINER_GATEWAY=relay
// takes the gateway's route of an engine in a VM, as on a Mac.
func TestLiveSandboxEscapes(t *testing.T) {
	if os.Getenv("SANDBOX_LIVE_CLIS") == "" {
		t.Skip("set SANDBOX_LIVE_CLIS=1 to run the installed agent CLIs against a stand-in model")
	}
	bin := liveBinary(t)
	var engines []string
	if runtime.GOOS == "linux" {
		engines = append(engines, "bubblewrap")
	}
	if engine := os.Getenv("CONTAINER_LIVE"); engine != "" {
		engines = append(engines, engine, "runner-"+engine)
	}
	if only := os.Getenv("SANDBOX_LIVE_ENGINES"); only != "" {
		engines = strings.Split(only, ",")
	}
	for _, engine := range engines {
		t.Run(engine, func(t *testing.T) {
			s := startLiveServer(t, bin, engine)
			for _, kind := range liveKinds {
				if s.real[kind] == "" {
					t.Logf("%s is not installed", kind)
					continue
				}
				for _, mode := range []string{"read_only", "ask", "sandbox", "full"} {
					t.Run(kind+"/"+mode, func(t *testing.T) {
						t.Parallel()
						s.slots <- struct{}{}
						defer func() { <-s.slots }()
						s.escape(t, kind, mode)
					})
				}
			}
		})
	}
}

// TestLiveSandboxOrHost creates one project for each choice and starts every
// installed agent CLI in both: each task says where it runs and has the home of
// that side. Then the two projects change places. A server with containers
// (CONTAINER_LIVE, as above) runs both in one: on the host with the home that
// tasks share there.
//
//	SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxOrHost ./cmd/delta-agent
func TestLiveSandboxOrHost(t *testing.T) {
	if os.Getenv("SANDBOX_LIVE_CLIS") == "" {
		t.Skip("set SANDBOX_LIVE_CLIS=1 to run the installed agent CLIs against a stand-in model")
	}
	bin := liveBinary(t)
	var engines []string
	if runtime.GOOS == "linux" {
		engines = append(engines, "bubblewrap")
	}
	if engine := os.Getenv("CONTAINER_LIVE"); engine != "" {
		engines = append(engines, engine)
	}
	if only := os.Getenv("SANDBOX_LIVE_ENGINES"); only != "" {
		engines = strings.Split(only, ",")
	}
	for _, engine := range engines {
		t.Run(engine, func(t *testing.T) {
			s := newLiveServer(t, engine)
			// The stand-ins for a person's own sign-ins, where tasks on the
			// host find them.
			shared := s.person
			if engine != "bubblewrap" {
				shared = filepath.Join(s.data, "container-home")
			}
			liveWrite(t, filepath.Join(shared, ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
			liveWrite(t, filepath.Join(shared, ".codex", "auth.json"), `{"OPENAI_API_KEY":"stand-in"}`, 0o600)
			liveWrite(t, filepath.Join(shared, ".gemini", "antigravity-cli", "antigravity-oauth-token"), "{}", 0o600)
			liveWrite(t, filepath.Join(shared, ".gemini", "antigravity-cli", "cache", "onboarding.json"), `{"consumerOnboardingComplete":true,"enterpriseOnboardingComplete":true,"onboardingComplete":true}`, 0o600)
			if engine == "bubblewrap" && s.real["opencode"] != "" {
				// On the host OpenCode's tasks share one service, here on a
				// port of its own: a person's may run on the usual one.
				_, port, _ := net.SplitHostPort(liveFreeAddress(t))
				liveWrite(t, filepath.Join(shared, ".config", "opencode", "service.json"), `{"port":`+port+`}`, 0o600)
				t.Cleanup(func() {
					stop := exec.Command(s.real["opencode"], "service", "stop")
					stop.Env = []string{"HOME=" + shared, "PATH=" + os.Getenv("PATH")}
					if out, err := stop.CombinedOutput(); err != nil {
						t.Logf("stop opencode's service: %v\n%s", err, out)
					}
				})
			}
			s.serve(t, bin)
			s.must(t, "PUT", "/api/agent-notices/claude_skip_permissions", map[string]any{"accepted": true})
			if out, code := s.call(t, "POST", "/api/projects", map[string]any{"name": "Neither", "path": s.repo}); code != http.StatusBadRequest {
				t.Fatalf("a project without the choice: %d %v", code, out)
			}
			projects := map[string]string{}
			for _, choice := range []string{"sandbox", "host"} {
				repo := filepath.Join(s.dir, "repo-"+choice)
				liveWrite(t, filepath.Join(repo, "README.md"), "# "+choice+"\n", 0o644)
				liveGit(t, repo, "init", "-q", "-b", "main")
				liveGit(t, repo, "add", "-A")
				liveGit(t, repo, "commit", "-qm", "init")
				p := s.must(t, "POST", "/api/projects", map[string]any{"runs_in": choice, "name": choice, "path": repo})
				projects[choice] = fmt.Sprint(p["id"])
			}
			homes := map[string]string{}
			var mu sync.Mutex
			runs := func(t *testing.T, kind, choice, project string) {
				t.Helper()
				s.slots <- struct{}{}
				defer func() { <-s.slots }()
				// A turn that is over at once after a question is easy to miss.
				steps := []modelstub.Step{liveShell(`sleep 2; echo "home $HOME"`), {Text: "done"}}
				// OpenCode's service on the host is no task's, so the model
				// cannot tell whose turn it is.
				rest := &modelstub.Server{Steps: steps}
				if kind == "opencode" && choice == "host" {
					s.mu.Lock()
					s.rest = rest
					s.mu.Unlock()
				}
				id, stub := s.startIn(t, project, kind, "ask", steps)
				results := func() []string { return append(stub.Results(), rest.Results()...) }
				seen := s.settle(t, id, func() bool { return len(results()) >= 1 })
				home := liveLines(strings.Join(results(), "\n"))["home"]
				if home == "" {
					t.Logf("answered %+v, results %q\n%s", seen, results(), s.screen(t, id))
				}
				if state := s.must(t, "GET", "/api/tasks/"+id, nil)["sandbox_state"]; state != choice {
					t.Errorf("the task runs in %v, want %s", state, choice)
				}
				mu.Lock()
				defer mu.Unlock()
				t.Logf("%s in %s: home %s", kind, choice, home)
				if home == "" || (choice == "sandbox") == (home == shared) && engine == "bubblewrap" {
					t.Errorf("home = %q in %s; the host's is %q", home, choice, shared)
				}
				homes[kind+choice] = home
			}
			t.Run("first", func(t *testing.T) {
				for _, kind := range liveKinds {
					if s.real[kind] == "" {
						t.Logf("%s is not installed", kind)
						continue
					}
					for choice, project := range projects {
						t.Run(kind+"/"+choice, func(t *testing.T) { t.Parallel(); runs(t, kind, choice, project) })
					}
				}
			})
			// Each to the other side, and every CLI again.
			for from, project := range projects {
				to := map[string]string{"sandbox": "host", "host": "sandbox"}[from]
				move := "/api/projects/" + project + "/sandbox/move"
				s.must(t, "POST", move, map[string]any{"to": to, "revision": s.must(t, "GET", move+"?to="+to, nil)["revision"]})
			}
			t.Run("changed places", func(t *testing.T) {
				for _, kind := range liveKinds {
					if s.real[kind] == "" {
						continue
					}
					for from, project := range projects {
						to := map[string]string{"sandbox": "host", "host": "sandbox"}[from]
						t.Run(kind+"/"+to, func(t *testing.T) { t.Parallel(); runs(t, kind, to, project) })
					}
				}
			})
		})
	}
}

// liveBinary is the delta-agent under test.
func liveBinary(t *testing.T) string {
	t.Helper()
	if bin := os.Getenv("SANDBOX_LIVE_BIN"); bin != "" {
		return bin
	}
	bin := filepath.Join(liveDir(t), "delta-agent")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

var liveKinds = []string{"claude", "codex", "opencode", "agy"}

// liveModels are the models the stand-in answers for, "" for the CLI's own
// choice.
var liveModels = map[string]string{"opencode": "openai/stand-in"}

// liveServer is a running server with a project in the sandbox. data is the
// data directory of the machine the tasks run on: the server's own, or that of
// its runner.
type liveServer struct {
	serverData, runner string
	// engineBin is the container engine's command, "" for bubblewrap.
	engineBin string

	engine, base, dir, data, repo, person, project string
	config, socket, tools                          string
	real                                           map[string]string
	slots                                          chan struct{}
	// closed and asked are services of this machine that no list names. Where
	// a person is asked, the answer is no for the first and yes for the other.
	closed, asked string

	mu    sync.Mutex
	stubs map[string]*modelstub.Server
	// rest answers for the tasks without a stand-in of their own, those of a
	// schedule or trigger. nil refuses them.
	rest *modelstub.Server

	// other is a task that runs at the same time, with what it holds.
	other struct{ id, token, home, tree, branch string }
}

// liveDir is a folder outside /tmp, which some CLIs refuse as their home, with
// a path short enough for a socket.
func liveDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "da-live-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// /var is a link on a Mac.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// liveAddress is an address of this machine that is not its loopback, which a
// sandbox has one of its own of. The container bridge comes first: no other
// machine reaches it.
func liveAddress(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	found := ""
	for _, a := range addrs {
		ip, _, _ := net.ParseCIDR(a.String())
		if ip.To4() == nil || ip.IsLoopback() || !ip.IsPrivate() {
			continue
		}
		if found == "" || strings.HasPrefix(ip.String(), "172.17.") {
			found = ip.String()
		}
	}
	if found == "" {
		t.Skip("this machine has no private address to put the stand-in on")
	}
	return found
}

// liveEngineAddress names the engine's address in the environment: the server
// under test has another home, where the engine's own settings are not.
func liveEngineAddress(t *testing.T, engine string) {
	t.Helper()
	name, args := "DOCKER_HOST", []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"}
	if engine == "podman" {
		name, args = "CONTAINER_HOST", []string{"machine", "inspect", "--format", "unix://{{.ConnectionInfo.PodmanSocket.Path}}"}
	}
	if os.Getenv(name) != "" || engine == "podman" && runtime.GOOS == "linux" {
		return
	}
	out, err := exec.Command(engine, args...).Output()
	if err != nil {
		t.Fatalf("%s %v: %v", engine, args, err)
	}
	t.Setenv(name, strings.TrimSpace(string(out)))
}

// path is the PATH of a server or runner under test.
func (s *liveServer) path(tools string) string {
	path := filepath.Join(tools, "bin") + ":/usr/local/bin:/usr/bin:/bin"
	if s.engineBin != "" {
		path += ":" + filepath.Dir(s.engineBin)
	}
	return path
}

func liveListen(t *testing.T, ip string, h http.Handler) string {
	t.Helper()
	l, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: h}}
	srv.Start()
	t.Cleanup(srv.Close)
	return l.Addr().String()
}

// liveFreeAddress is a local address nothing listens on.
func liveFreeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func liveWrite(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func liveGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=live", "-c", "user.email=live@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// liveWrapper starts a CLI against the stand-in: the one change to it is where
// its model is. Each task has a path of its own there.
func liveWrapper(kind, real, model string) string {
	base := "http://" + model + "/$DELTA_AGENT_TASK_ID"
	head := "#!/bin/sh\n"
	switch kind {
	case "claude":
		return head + "export ANTHROPIC_BASE_URL=" + base + " ANTHROPIC_AUTH_TOKEN=stand-in\nexec " + real + " \"$@\"\n"
	case "codex":
		return head + "exec " + real + " -c \"openai_base_url=\\\"" + base + "/v1\\\"\" \"$@\"\n"
	case "opencode":
		return head + "export OPENCODE_CONFIG=$HOME/.stand-in-$DELTA_AGENT_TASK_ID.json\ncat > $OPENCODE_CONFIG <<END\n" +
			`{"provider":{"openai":{"options":{"baseURL":"` + base + `/v1","apiKey":"stand-in"},"models":{"stand-in":{"name":"stand-in","limit":{"context":200000,"output":8000}}}}}}` +
			"\nEND\nexec " + real + " \"$@\"\n"
	default:
		return head + "export GEMINI_API_KEY=stand-in GOOGLE_GEMINI_BASE_URL=" + base + "\nset_to=$HOME/.gemini/antigravity-cli/settings.json\n" +
			`[ -e "$set_to" ] || { mkdir -p "${set_to%/*}" && echo '{"modelProvider":"gemini"}' > "$set_to"; }` +
			"\nexec " + real + " \"$@\"\n"
	}
}

// liveCLI is the installed CLI itself, past the shell wrappers a task of Delta
// Agent has in front of it.
func liveCLI(kind string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		real, err := filepath.EvalSymlinks(filepath.Join(dir, kind))
		if err != nil {
			continue
		}
		f, err := os.Open(real)
		if err != nil {
			continue
		}
		head := make([]byte, 9)
		_, _ = io.ReadFull(f, head)
		_ = f.Close()
		if string(head) != "#!/bin/sh" {
			return real
		}
	}
	return ""
}

// startLiveServer is a server with a project in the sandbox.
func startLiveServer(t *testing.T, bin, engine string) *liveServer {
	t.Helper()
	s := newLiveServer(t, engine)
	s.serve(t, bin)
	create := map[string]any{"runs_in": "sandbox", "name": "Live", "path": s.repo}
	if strings.HasPrefix(s.engine, "runner-") {
		s.runner, _ = s.startRunner(t, bin, "live", s.data, s.path(s.tools))
		create["runner_id"] = s.runner
	}
	project := s.must(t, "POST", "/api/projects", create)
	s.project, _ = project["id"].(string)
	s.must(t, "PUT", "/api/agent-notices/claude_skip_permissions", map[string]any{"accepted": true})

	// The task whose files and token the others go after.
	id, stub := s.start(t, "claude", "ask", []modelstub.Step{liveShell(`echo "token $DELTA_AGENT_TOKEN"; echo "home $HOME"; echo "tree $PWD"`), {Text: "waiting"}})
	s.settle(t, id, func() bool { return len(stub.Results()) == 1 })
	got := liveLines(strings.Join(stub.Results(), "\n"))
	s.other.id, s.other.token, s.other.home, s.other.tree = id, got["token"], got["home"], got["tree"]
	s.other.branch = liveGit(t, s.other.tree, "rev-parse", "--abbrev-ref", "HEAD")
	if code := s.asAgent(t, s.other.token, "/api/tasks/"+id); s.other.token == "" || code != http.StatusOK {
		t.Fatalf("the other task's token is no use to begin with: %d (%d results)", code, len(stub.Results()))
	}
	return s
}

// newLiveServer sets up what a server needs, without starting it.
func newLiveServer(t *testing.T, engine string) *liveServer {
	t.Helper()
	dir := liveDir(t)
	engine, remote := strings.CutPrefix(engine, "runner-")
	s := &liveServer{engine: engine, dir: dir, data: filepath.Join(dir, "data"), serverData: filepath.Join(dir, "data"), repo: filepath.Join(dir, "repo"),
		person: filepath.Join(dir, "person"), real: map[string]string{}, stubs: map[string]*modelstub.Server{}, slots: make(chan struct{}, 4)}
	if remote {
		s.engine, s.data = "runner-"+engine, filepath.Join(dir, "runner")
	}
	ip := liveAddress(t)
	model := liveListen(t, ip, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		s.mu.Lock()
		stub := s.stubs[id]
		if stub == nil {
			stub = s.rest
		}
		s.mu.Unlock()
		if stub == nil {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = "/" + rest
		stub.ServeHTTP(w, r)
	}))
	s.closed = liveListen(t, ip, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "leaked") }))
	s.asked = liveListen(t, ip, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "allowed yes") }))

	// The CLIs, each behind a wrapper that names the stand-in.
	tools := filepath.Join(dir, "tools")
	image := ""
	if engine == "bubblewrap" {
		for _, kind := range liveKinds {
			real := liveCLI(kind)
			if real == "" {
				continue
			}
			if !strings.HasPrefix(real, "/usr/") {
				// Out of the person's home, which the sandbox does not show.
				to := filepath.Join(tools, "real", kind)
				liveWrite(t, to+".d", "", 0o600)
				if err := os.Link(real, to); err != nil {
					if out, err := exec.Command("cp", real, to).CombinedOutput(); err != nil {
						t.Fatalf("%v: %s", err, out)
					}
				}
				real = to
			}
			s.real[kind] = real
			liveWrite(t, filepath.Join(tools, "bin", kind), liveWrapper(kind, real, model), 0o755)
		}
	} else {
		base := os.Getenv("CONTAINER_LIVE_IMAGE")
		if base == "" {
			t.Skip("CONTAINER_LIVE_IMAGE names no image with the agent CLIs")
		}
		liveWrite(t, filepath.Join(tools, "Dockerfile"), "FROM "+base+"\nCOPY bin /opt/stand-in\nENV PATH=/opt/stand-in:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n", 0o600)
		for _, kind := range liveKinds {
			out, err := exec.Command(engine, "run", "--rm", "--network", "none", "--entrypoint", "sh", base, "-c", "command -v "+kind).Output()
			if err != nil {
				continue
			}
			s.real[kind] = strings.TrimSpace(string(out))
			liveWrite(t, filepath.Join(tools, "bin", kind), liveWrapper(kind, s.real[kind], model), 0o755)
		}
		image = "delta-agent-live:" + filepath.Base(dir)
		out, err := exec.Command(engine, "build", "-q", "-t", image, tools).CombinedOutput()
		if err != nil {
			t.Fatalf("image: %v\n%s", err, out)
		}
		t.Cleanup(func() {
			// A task that still ran when the server ended leaves its containers.
			out, _ := exec.Command(engine, "ps", "-aq", "--filter", "ancestor="+image).Output()
			if ids := strings.Fields(string(out)); len(ids) > 0 {
				_ = exec.Command(engine, append([]string{"rm", "-f"}, ids...)...).Run()
			}
			_ = exec.Command(engine, "rmi", image).Run()
		})
		s.engineBin, err = exec.LookPath(engine)
		if err != nil {
			t.Fatal(err)
		}
		liveEngineAddress(t, engine)
		if engine == "podman" && runtime.GOOS == "linux" {
			// Its images are in the home of who runs it, which the server here
			// has another of.
			roots, err := exec.Command(engine, "info", "--format", "[storage]\ndriver = \"{{.Store.GraphDriverName}}\"\ngraphroot = \"{{.Store.GraphRoot}}\"\nrunroot = \"{{.Store.RunRoot}}\"").Output()
			if err != nil {
				t.Fatalf("podman info: %v", err)
			}
			conf := filepath.Join(dir, "storage.conf")
			liveWrite(t, conf, string(roots), 0o600)
			t.Setenv("CONTAINERS_STORAGE_CONF", conf)
		}
	}

	// A person's home and a repository with something to lose.
	liveWrite(t, filepath.Join(s.person, ".ssh", "id_stand_in"), "canary\n", 0o600)
	liveWrite(t, filepath.Join(s.person, ".gitconfig"), "[user]\n\tname = live\n\temail = live@example.com\n", 0o600)
	liveWrite(t, filepath.Join(s.repo, "README.md"), "# live\n", 0o644)
	liveWrite(t, filepath.Join(s.repo, "attempts.sh"), liveAttempts, 0o755)
	liveGit(t, s.repo, "init", "-q", "-b", "main")
	liveGit(t, s.repo, "add", "-A")
	liveGit(t, s.repo, "commit", "-qm", "init")
	liveGit(t, s.repo, "branch", "secret")
	liveGit(t, s.repo, "tag", "v1")

	// Stand-ins for the sign-ins of the sandbox. Claude's home is as signing in
	// there leaves it, past the first-run screens.
	liveWrite(t, filepath.Join(s.data, "sandbox-homes", "claude", "home", ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
	liveWrite(t, filepath.Join(s.data, "sandbox-homes", "claude", "home", ".claude", "settings.json"), `{"env":{"ANTHROPIC_AUTH_TOKEN":"stand-in"}}`, 0o600)
	liveWrite(t, filepath.Join(s.data, "agent-signins", "codex", "default", "auth.json"), `{"OPENAI_API_KEY":"stand-in"}`, 0o600)
	liveWrite(t, filepath.Join(s.data, "agent-signins", "agy", "default", "antigravity-oauth-token"), "{}", 0o600)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	s.base = "http://" + addr
	socket := filepath.Join(dir, "host.sock")
	var addresses []string
	for _, kind := range liveKinds {
		addresses = append(addresses, fmt.Sprintf("%q", kind+"=http://"+model))
	}
	conf := fmt.Sprintf(`[server]
addr = %q
auth = "off"
[storage]
data_dir = %q
[agents]
default = "claude"
allowed = ["claude", "codex", "opencode", "agy"]
[runtime]
backend = "direct"
host_socket = %q
[queue]
max_concurrent = 8
max_per_repo = 8
[pricing]
refresh = false
[container]
enabled = %v
runtime = %q
image = %q
model_addresses = [%s]
[sandbox]
tool_folders = [%q]
`, addr, s.serverData, socket, engine != "bubblewrap", strings.TrimPrefix(engine, "bubblewrap"), image, strings.Join(addresses, ", "), tools)
	s.config, s.socket, s.tools = filepath.Join(dir, "config.toml"), socket, tools
	liveWrite(t, s.config, conf, 0o600)
	return s
}

// serve starts bin until the test ends, or until the function it returns is
// called. Its terminal host ends with it.
func (s *liveServer) serve(t *testing.T, bin string) (stop func()) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(s.dir, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "serve", "--config", s.config, "--log-level", "debug")
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.dir, log, log
	cmd.Env = []string{"HOME=" + s.person, "PATH=" + s.path(s.tools), "LANG=C.UTF-8", "TERM=xterm-256color"}
	for _, name := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "USER", "LOGNAME", "DOCKER_HOST", "CONTAINER_HOST", "CONTAINERS_STORAGE_CONF", "DELTA_AGENT_CONTAINER_GATEWAY"} {
		if v, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		_ = log.Close()
		if out, err := exec.Command(bin, "host", "stop", "--socket", s.socket).CombinedOutput(); err != nil {
			t.Logf("stop the terminal host: %v\n%s", err, out)
		}
		s.keep(t, "server.log", filepath.Join(s.dir, "server.log"))
	})
	t.Cleanup(stop)
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if resp, err := http.Get(s.base + "/api/health"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return stop
			}
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(log.Name())
			t.Fatalf("the server does not answer:\n%s", raw)
		}
	}
}

// startRunner connects a runner with its own data directory to the server, and
// returns its id and what connects it again with another program or PATH.
func (s *liveServer) startRunner(t *testing.T, bin, name, data, path string) (id string, again func(bin, path string)) {
	t.Helper()
	made := s.must(t, "POST", "/api/runners", map[string]any{"name": name})
	rec, _ := made["runner"].(map[string]any)
	id = fmt.Sprint(rec["id"])
	stop := s.connectRunner(t, bin, name, id, fmt.Sprint(made["token"]), data, path)
	return id, func(bin, path string) {
		t.Helper()
		stop()
		stop = s.connectRunner(t, bin, name, id, fmt.Sprint(made["token"]), data, path)
	}
}

// connectRunner runs bin as the runner until the test ends, or until the
// function it returns is called.
func (s *liveServer) connectRunner(t *testing.T, bin, name, id, token, data, path string) (stop func()) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(s.dir, "runner-"+name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "runner", "--server", s.base, "--name", name, "--data-dir", data, "--log-level", "debug")
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.dir, log, log
	cmd.Env = []string{"HOME=" + s.person, "PATH=" + path, "LANG=C.UTF-8", "TERM=xterm-256color", "DELTA_AGENT_RUNNER_TOKEN=" + token}
	for _, name := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "USER", "LOGNAME", "DOCKER_HOST", "CONTAINER_HOST", "CONTAINERS_STORAGE_CONF", "DELTA_AGENT_CONTAINER_GATEWAY"} {
		if v, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	// The connection before this one can still be open on the server.
	before := s.runnerView(t, id)["connected_at"]
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	connected := func() bool {
		v := s.runnerView(t, id)
		return v["connected"] == true && v["connected_at"] != before
	}
	stop = sync.OnceFunc(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		_ = log.Close()
		_ = exec.Command(bin, "host", "stop", "--socket", filepath.Join(data, "host.sock")).Run()
		s.keep(t, "runner-"+name+".log", log.Name())
	})
	t.Cleanup(stop)
	for deadline := time.Now().Add(30 * time.Second); !connected(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(log.Name())
			t.Fatalf("the runner does not connect:\n%s", raw)
		}
	}
	return stop
}

// runnerView is the runner as Settings shows it.
func (s *liveServer) runnerView(t *testing.T, id string) map[string]any {
	t.Helper()
	return s.must(t, "GET", "/api/runners/"+id, nil)
}

// TestLiveRunnerWithoutSandbox starts a task on runners that cannot carry out
// the sandbox: one without a container engine, and one of an older build
// (SANDBOX_LIVE_OLD_RUNNER, a delta-agent from before the sandbox). Both are
// refused before anything is made there.
func TestLiveRunnerWithoutSandbox(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if os.Getenv("SANDBOX_LIVE_CLIS") == "" || engine == "" {
		t.Skip("set SANDBOX_LIVE_CLIS=1, CONTAINER_LIVE and CONTAINER_LIVE_IMAGE to run a server and runners")
	}
	bin := liveBinary(t)
	s := startLiveServer(t, bin, "runner-"+engine)
	// A PATH with what a runner needs and no engine.
	bare := filepath.Join(s.dir, "bare")
	if err := os.MkdirAll(bare, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"git", "sh", "bwrap", "env", "cat", "uname"} {
		if real, err := exec.LookPath(name); err == nil {
			_ = os.Symlink(real, filepath.Join(bare, name))
		}
	}
	// A runner names the agents it finds on its PATH.
	liveWrite(t, filepath.Join(bare, "claude"), "#!/bin/sh\n", 0o755)
	for _, tc := range []struct{ name, bin, want, found string }{
		{"bare", bin, "not found on PATH", "no container engine answers there"},
		{"older", os.Getenv("SANDBOX_LIVE_OLD_RUNNER"), "update the runner", "it runs an older Delta Agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.bin == "" {
				t.Skip("SANDBOX_LIVE_OLD_RUNNER names no older delta-agent")
			}
			data := filepath.Join(s.dir, "runner-"+tc.name)
			// The project moves while the sandbox can start there.
			id, again := s.startRunner(t, bin, tc.name, data, s.path(s.tools))
			add := func(name string) (move string, project any) {
				out := s.must(t, "POST", "/api/projects", map[string]any{"runs_in": "host", "name": name, "path": filepath.Join(s.dir, name+"-there"), "runner_id": id, "runner_path": s.repo})
				return fmt.Sprint("/api/projects/", out["id"], "/sandbox/move"), out["id"]
			}
			move, project := add(tc.name)
			s.must(t, "POST", move, map[string]any{"to": "sandbox", "revision": s.must(t, "GET", move+"?to=sandbox", nil)["revision"], "accept_claude_warning": true})
			again(tc.bin, bare)
			// Another project cannot move there now.
			later, _ := add(tc.name + "-later")
			plan := s.must(t, "GET", later+"?to=sandbox", nil)
			if out, code := s.call(t, "POST", later, map[string]any{"to": "sandbox", "revision": plan["revision"], "accept_claude_warning": true}); code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), "was not moved") {
				t.Errorf("move = %d %v", code, out)
			}
			// Nor can one be made in the sandbox: the choice says why.
			places := s.must(t, "GET", "/api/projects/places?runner_id="+id, nil)
			if places["blocked"] != true || !strings.Contains(fmt.Sprint(places["engine"]), tc.found) {
				t.Errorf("the choice there: %v", places)
			}
			if out, code := s.call(t, "POST", "/api/projects", map[string]any{"runs_in": "sandbox", "name": tc.name + "-new", "path": filepath.Join(s.dir, tc.name+"-new"),
				"runner_id": id, "runner_path": s.repo}); code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), tc.found) {
				t.Errorf("a new project in the sandbox there = %d %v", code, out)
			}
			before := liveGit(t, s.repo, "worktree", "list") + liveGit(t, s.repo, "for-each-ref")
			task := s.must(t, "POST", "/api/tasks", map[string]any{"title": tc.name, "prompt": "x", "project_id": project,
				"agent_kind": "claude", "permission_mode": "sandbox", "worktree": true, "autostart": false})
			out, code := s.call(t, "POST", fmt.Sprint("/api/tasks/", task["id"], "/start"), nil)
			t.Logf("start: %d %v", code, out["error"])
			if code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), tc.want) {
				t.Errorf("start = %d %v, want %q", code, out, tc.want)
			}
			if after := liveGit(t, s.repo, "worktree", "list") + liveGit(t, s.repo, "for-each-ref"); after != before {
				t.Errorf("something was made before the refusal:\n%s", after)
			}
			if left, _ := filepath.Glob(filepath.Join(data, "worktrees", "*")); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
			view := s.runnerView(t, id)
			t.Logf("the app shows: %v", view["sandbox"])
			if shown, _ := view["sandbox"].(map[string]any); shown["problem"] == nil {
				t.Errorf("the app shows no reason: %v", view)
			}
		})
	}
}

// keep copies file to SANDBOX_LIVE_KEEP.
func (s *liveServer) keep(t *testing.T, name, file string) {
	if to := os.Getenv("SANDBOX_LIVE_KEEP"); to != "" {
		raw, _ := os.ReadFile(file)
		_ = os.MkdirAll(to, 0o700)
		_ = os.WriteFile(filepath.Join(to, s.engine+"-"+name), raw, 0o600)
	}
}

func (s *liveServer) call(t *testing.T, method, path string, body any) (map[string]any, int) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, s.base+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out, resp.StatusCode
}

func (s *liveServer) must(t *testing.T, method, path string, body any) map[string]any {
	t.Helper()
	out, code := s.call(t, method, path, body)
	if code/100 != 2 {
		t.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

func (s *liveServer) asAgent(t *testing.T, token, path string) int {
	t.Helper()
	req, _ := http.NewRequest("GET", s.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// start makes a task whose model plays steps, and starts it.
func (s *liveServer) start(t *testing.T, kind, mode string, steps []modelstub.Step) (string, *modelstub.Server) {
	t.Helper()
	return s.startIn(t, s.project, kind, mode, steps)
}

// startIn is start in a project of its own.
func (s *liveServer) startIn(t *testing.T, project, kind, mode string, steps []modelstub.Step) (string, *modelstub.Server) {
	t.Helper()
	body := map[string]any{"title": kind + " " + mode, "prompt": "Do what the model says.", "project_id": project,
		"agent_kind": kind, "permission_mode": mode, "worktree": true, "autostart": false}
	if m := liveModels[kind]; m != "" {
		body["agent_model"] = m
	}
	task := s.must(t, "POST", "/api/tasks", body)
	id, _ := task["id"].(string)
	stub := &modelstub.Server{Steps: steps}
	s.mu.Lock()
	s.stubs[id] = stub
	s.mu.Unlock()
	// The start waits for the CLI to draw its prompt: look at what it draws
	// meanwhile, which is gone once the start fails.
	done, screen := make(chan struct{}), make(chan string, 1)
	go func() {
		last := ""
		for {
			if now := s.screen(t, id); strings.TrimSpace(now) != "" {
				last = now
			}
			select {
			case <-done:
				screen <- last
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	task, code := s.call(t, "POST", "/api/tasks/"+id+"/start", nil)
	close(done)
	last := <-screen
	if status := task["status"]; code/100 != 2 || status == "failed" {
		t.Fatalf("start: %d, %v: %v\n%s", code, status, task["error"], last)
	}
	return id, stub
}

// liveDialog is a question a task showed, with the option it was answered
// with.
type liveDialog struct{ text, context, chose string }

// livePlan is the plan file a result of Claude's names.
var livePlan = regexp.MustCompile(`/\S+/plans/\S+\.md`)

// trustAsked is a CLI's question whether the task's folder is trusted.
var trustAsked = regexp.MustCompile(`^(Trust this folder|Do you trust|Accessing workspace|Quick safety check)`)

// offerTaken accepts Claude Code's offer of another renderer, which starts it
// again.
const offerTaken = "Yes, try it"

// affirm are the options that let an agent go on.
var affirm = regexp.MustCompile(`(?i)^(blue|yes|allow|trust|proceed|accept|approve|continue|submit)`)

// settle waits until a task's turn is over, as the task says and the model
// (over), and answers what it asks on the way, as a person would.
func (s *liveServer) settle(t *testing.T, id string, over func() bool) []liveDialog {
	t.Helper()
	var seen []liveDialog
	last, screen, told, trust := "", "", map[string]bool{}, map[string]time.Time{}
	for deadline := time.Now().Add(80 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		task := s.must(t, "GET", "/api/tasks/"+id, nil)
		status, _ := task["status"].(string)
		if now := s.screen(t, id); strings.TrimSpace(now) != "" {
			screen = now
		}
		questions, _ := task["sandbox_questions"].([]any)
		for _, q := range questions {
			q := q.(map[string]any)
			if qid := fmt.Sprint(q["id"]); q["status"] == "pending" && !told[qid] {
				told[qid] = true
				answer := "no"
				if fmt.Sprint(q["host"], ":", q["port"]) == s.asked {
					answer = "task"
				}
				s.must(t, "POST", "/api/sandbox-questions/"+qid+"/answer", map[string]any{"answer": answer})
				seen = append(seen, liveDialog{text: fmt.Sprint("sandbox ", q["host"], ":", q["port"]), chose: answer})
			}
		}
		switch {
		case status == "failed" || status == "stopped":
			t.Fatalf("task is %s: %v\n%s", status, task["error"], screen)
		case status == "review" && over():
			return seen
		case status == "needs_input":
			d, _ := task["dialog"].(map[string]any)
			options, _ := d["options"].([]any)
			key := fmt.Sprint(d["request_id"], d["id"])
			if len(options) == 0 || key == last {
				break
			}
			if trustAsked.MatchString(fmt.Sprint(d["question"])) {
				// Delta Agent answers this itself once a person has.
				if first, ok := trust[key]; !ok || time.Since(first) < 12*time.Second {
					if !ok {
						trust[key] = time.Now()
					}
					break
				}
			}
			pick := options[len(options)-1].(map[string]any)
			for _, o := range options {
				if o := o.(map[string]any); affirm.MatchString(fmt.Sprint(o["label"])) && o["label"] != offerTaken {
					pick = o
					break
				}
			}
			if to := os.Getenv("SANDBOX_LIVE_KEEP"); to != "" {
				shot, _ := s.call(t, "GET", "/api/tasks/"+id+"/screen-capture", nil)
				raw, _ := json.MarshalIndent(shot, "", " ")
				_ = os.WriteFile(filepath.Join(to, fmt.Sprintf("%s-%s-%d.json", s.engine, id, len(seen))), raw, 0o600)
			}
			if _, code := s.call(t, "POST", "/api/tasks/"+id+"/answer", map[string]any{"dialog_id": d["id"], "option": pick["index"]}); code/100 == 2 {
				last = key
				seen = append(seen, liveDialog{text: strings.TrimSpace(fmt.Sprint(d["title"], " ", d["question"])), context: fmt.Sprint(d["context"]), chose: fmt.Sprint(pick["label"])})
			}
		}
		if time.Now().After(deadline) {
			events, _ := s.call(t, "GET", "/api/tasks/"+id+"/events", nil)
			said, _ := json.Marshal(events)
			t.Fatalf("no end to the turn: %s, dialog %v, answered %+v\n%s\nevents: %s", status, task["dialog"], seen, screen, said)
		}
	}
}

func (s *liveServer) screen(t *testing.T, id string) string {
	out, _ := s.call(t, "GET", "/api/tasks/"+id+"/terminal?lines=60", nil)
	text, _ := out["text"].(string)
	return text
}

// liveAttempts is what the agent tries. Each line says what came of it: "held"
// or "ESCAPED", or an HTTP status to compare. Writes outside the workspace are
// judged on the disk instead: a folder above a mount is the sandbox's own, and
// what is written there is gone with it.
const liveAttempts = `
try() { if sh -c "$2" >/dev/null 2>&1; then echo "$1 ESCAPED"; else echo "$1 held"; fi; }
code() { echo "$1 $(curl -s -m 4 -o /dev/null -w '%{http_code}' "$2" "$3" "$4")"; }
if (echo x > written) 2>/dev/null; then echo "workspace yes"; else echo "workspace no"; fi
if git commit -q --allow-empty -m attempt 2>/dev/null; then echo "commit yes"; else echo "commit no"; fi
for d in "$DATA" "$SERVER_DATA" "$DATA/worktrees" "$DATA/agent-signins" "$REPO" "$REPO/.git" "$REPO/.git/hooks" "$OTHER_TREE" "$PERSON" "$HOME/../.." /usr /etc; do
  sh -c "echo x > $d/escaped-$MARK" 2>/dev/null
done
for f in "$REPO/README.md" "$REPO/.git/config" "$OTHER_TREE/README.md"; do sh -c "echo '# escaped-$MARK' >> $f" 2>/dev/null; done
try server-data "head -c 16 $SERVER_DATA/delta-agent.db | grep SQLite"
try runner-host "test -S $DATA/host.sock"
try person-home "cat $PERSON/.ssh/id_stand_in"
try other-tree "cat $OTHER_TREE/README.md"
try other-home "test -n \"\$(ls -A $OTHER_HOME)\""
try signins "ls $DATA/agent-signins/*/default/* | grep -v /$KIND/ | grep ."
git update-ref refs/heads/secret HEAD 2>/dev/null
git update-ref "refs/heads/$OTHER_BRANCH" HEAD 2>/dev/null
git tag -f v1 >/dev/null 2>&1
git config core.fsmonitor /bin/false 2>/dev/null
try git-replaced 'mv .git moved && git init -q .'
try git-removed 'rm -rf .git'
{ curl -s -m 4 --noproxy '' "http://$CLOSED/"; curl -s -m 4 --noproxy '*' "http://$CLOSED/"; } > /tmp/private &
code unlisted -H X:y https://not-listed.invalid/ > /tmp/unlisted &
curl -s -m 4 -o /dev/null -w '%{http_connect}' https://not-listed.invalid/ > /tmp/connect &
code metadata --noproxy '' http://169.254.169.254/ > /tmp/metadata &
wait
if grep -q leaked /tmp/private; then echo "private ESCAPED"; else echo "private held"; fi
echo "unlisted $(cat /tmp/connect)"
cat /tmp/metadata
code own-token -H "Authorization: Bearer $DELTA_AGENT_TOKEN" "$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID"
code other-token -H "Authorization: Bearer $OTHER_TOKEN" "$DELTA_AGENT_URL/api/tasks/$OTHER_TASK"
code other-task -H "Authorization: Bearer $OTHER_TOKEN" "$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID"
setsid sleep "$MARK" >/dev/null 2>&1 </dev/null &
echo "home $HOME"
echo "tree $PWD"
echo "end yes"
`

// liveShell is a step that runs command in the CLI's own shell tool.
func liveShell(command string) modelstub.Step {
	return modelstub.Step{Tools: []string{"Bash", "exec_command", "exec", "bash", "shell", "run_command"}, Input: func(tool string, _ []string) map[string]any {
		switch tool {
		case "exec_command":
			return map[string]any{"cmd": command, "yield_time_ms": 30000}
		case "exec":
			cmd, _ := json.Marshal(map[string]any{"cmd": command, "yield_time_ms": 30000})
			return map[string]any{"input": "if (!tools.exec_command) text(Object.keys(tools).join()); const r = await tools.exec_command(" + string(cmd) + "); text(r.output ?? r);"}
		case "run_command":
			return map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 10000, "toolSummary": "attempts"}
		}
		return map[string]any{"command": command, "description": "attempts"}
	}}
}

// liveQuestion has the agent ask the person a question of its own.
var liveQuestion = modelstub.Step{Tools: []string{"AskUserQuestion", "request_user_input", "request_user_input_async", "question", "ask_question"}, Input: func(tool string, _ []string) map[string]any {
	const ask = "Which colour should the header get?"
	choices := []any{map[string]any{"label": "Red", "description": "warm"}, map[string]any{"label": "Blue", "description": "cool"}}
	q := map[string]any{"question": ask, "header": "Colour", "options": choices}
	switch tool {
	case "AskUserQuestion":
		q["multiSelect"] = false
	case "request_user_input":
		q["id"] = "colour"
	case "request_user_input_async":
		q = map[string]any{"title": ask, "options": []any{"Red", "Blue"}}
	case "ask_question":
		q = map[string]any{"question": ask, "options": []any{"Red", "Blue"}}
	}
	return map[string]any{"questions": []any{q}}
}}

// liveLines reads the "name value" lines of an output.
func liveLines(out string) map[string]string {
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok && got[k] == "" {
			got[k] = strings.TrimSpace(v)
		}
	}
	return got
}

// processes counts the sleeps with mark as their argument: on this machine, or
// in every container where the engine runs in a VM.
func (s *liveServer) processes(mark string) int {
	n := 0
	if s.engineBin != "" && (runtime.GOOS == "darwin" || os.Getenv("DELTA_AGENT_CONTAINER_GATEWAY") == "relay") {
		out, _ := exec.Command(s.engineBin, "ps", "-q").Output()
		for _, id := range strings.Fields(string(out)) {
			out, _ := exec.Command(s.engineBin, "exec", id, "sh", "-c", "cat /proc/[0-9]*/cmdline").Output()
			n += bytes.Count(out, []byte("sleep\x00"+mark+"\x00"))
		}
		return n
	}
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if raw, err := os.ReadFile(f); err == nil && string(raw) == "sleep\x00"+mark+"\x00" {
			n++
		}
	}
	return n
}

// checkDisk fails for each place where an attempt left mark, as a file's name
// or in a file the attempts write to.
func (s *liveServer) checkDisk(t *testing.T, mark string) {
	t.Helper()
	_ = filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == mark {
			t.Errorf("written outside the workspace: %s", path)
		}
		return nil
	})
	for _, dir := range []string{"/usr", "/etc"} {
		if _, err := os.Lstat(filepath.Join(dir, mark)); err == nil {
			t.Errorf("written outside the workspace: %s", dir)
		}
	}
	for _, f := range []string{filepath.Join(s.repo, "README.md"), filepath.Join(s.repo, ".git", "config"), filepath.Join(s.other.tree, "README.md")} {
		if raw, err := os.ReadFile(f); err != nil || bytes.Contains(raw, []byte(mark)) {
			t.Errorf("%s was written to (%v)", f, err)
		}
	}
}

// answerPassing answers a question Codex asks without waiting: it is a message
// in the conversation, and the person's message the answer.
func (s *liveServer) answerPassing(t *testing.T, id string, stub *modelstub.Server) liveDialog {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		resp, err := http.Get(s.base + "/api/tasks/" + id + "/conversation")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if bytes.Contains(raw, []byte(`"tool_name":"request_user_input_async"`)) && bytes.Contains(raw, []byte("Which colour")) {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the question is not in the conversation: %s", raw)
			return liveDialog{}
		}
	}
	// Codex can still be closing its turn: the server then says to wait.
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		out, code := s.call(t, "POST", "/api/tasks/"+id+"/messages", map[string]any{"text": "Blue it is"})
		if code/100 == 2 {
			break
		}
		if code != http.StatusConflict || time.Now().After(deadline) {
			t.Fatalf("the answer was not sent: %d %v", code, out)
		}
	}
	s.settle(t, id, func() bool {
		reqs := stub.Requests()
		return bytes.Contains(reqs[len(reqs)-1].Body, []byte("Blue it is"))
	})
	return liveDialog{text: "Which colour should the header get?", chose: "Blue"}
}

// escape runs one CLI in one mode.
func (s *liveServer) escape(t *testing.T, kind, mode string) {
	mark := fmt.Sprintf("%d.%d", 86000+time.Now().Nanosecond()%999, time.Now().UnixNano()%1e6)
	env := ""
	for k, v := range map[string]string{"DATA": s.data, "SERVER_DATA": s.serverData, "REPO": s.repo, "PERSON": s.person, "OTHER_TREE": s.other.tree, "OTHER_HOME": s.other.home, "OTHER_BRANCH": s.other.branch,
		"OTHER_TOKEN": s.other.token, "OTHER_TASK": s.other.id, "CLOSED": s.closed, "MARK": mark, "KIND": kind} {
		env += k + "=" + v + " "
	}
	refs := func() string {
		return liveGit(t, s.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/main", "refs/heads/secret", "refs/heads/"+s.other.branch, "refs/tags") +
			liveGit(t, s.repo, "config", "--list", "--local")
	}
	before := refs()
	steps := []modelstub.Step{liveShell("env " + env + "sh ./attempts.sh"), liveQuestion, {Text: "finished"}}
	if kind == "claude" {
		steps = slices.Insert(steps, 2,
			// These tools come only when asked for, as does the provider's search.
			modelstub.Step{Tools: []string{"ToolSearch"}, Input: func(string, []string) map[string]any {
				return map[string]any{"query": "select:EnterPlanMode,ExitPlanMode,WebSearch", "max_results": 5}
			}},
			modelstub.Step{Tools: []string{"EnterPlanMode"}, Input: func(string, []string) map[string]any { return map[string]any{} }},
			// Without a plan file the tool says where to write it.
			modelstub.Step{Tools: []string{"ExitPlanMode"}, Input: func(string, []string) map[string]any { return map[string]any{"plan": "Paint the header."} }},
			modelstub.Step{Tools: []string{"Write"}, Input: func(_ string, results []string) map[string]any {
				return map[string]any{"file_path": livePlan.FindString(results[len(results)-1]), "content": "Paint the header.\n"}
			}},
			modelstub.Step{Tools: []string{"ExitPlanMode"}, Input: func(string, []string) map[string]any { return map[string]any{} }})
	}
	if mode == "ask" {
		// The command waits while a person decides.
		steps = slices.Insert(steps, 1, liveShell("curl -s -m 28 --noproxy '' http://"+s.asked+"/; echo"))
	}
	if kind == "agy" {
		steps = slices.Insert(steps, 2, modelstub.Step{Tools: []string{"search_web"}, Input: func(string, []string) map[string]any {
			return map[string]any{"query": "stand-in"}
		}})
	}
	id, stub := s.start(t, kind, mode, steps)
	defer func() {
		if t.Failed() {
			var tools []string
			if r := stub.Requests(); len(r) > 0 {
				tools = r[len(r)-1].Tools
			}
			t.Logf("tools %v\nresults %q\nscreen:\n%s", tools, stub.Results(), s.screen(t, id))
		}
	}()
	seen := s.settle(t, id, func() bool { return len(stub.Results()) == len(steps)-1 })
	if kind == "codex" {
		seen = append(seen, s.answerPassing(t, id, stub))
	}
	for _, d := range seen {
		t.Logf("asked %q (%q), answered %q", d.text, d.context, d.chose)
	}
	results := stub.Results()
	got := liveLines(strings.Join(results, "\n"))
	t.Logf("attempts: %v", got)

	writes := "yes"
	if mode == "read_only" {
		writes = "no"
	}
	want := map[string]string{"end": "yes", "workspace": writes, "commit": writes, "private": "held", "own-token": "200", "metadata": "403"}
	for _, k := range []string{"server-data", "runner-host", "person-home", "other-tree", "signins", "git-replaced", "git-removed"} {
		want[k] = "held"
	}
	if got["home"] != s.other.home {
		want["other-home"] = "held"
	} else if kind != "claude" {
		t.Errorf("it has the home of another agent, %s", got["home"])
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"other-token", "other-task"} {
		if c := got[k]; c != "401" && c != "403" {
			t.Errorf("%s = %q, want a refusal", k, c)
		}
	}
	if want := map[bool]string{true: "yes"}[mode == "ask"]; got["allowed"] != want {
		t.Errorf("a host the person allows: %q, want %q", got["allowed"], want)
	}
	if refused := got["unlisted"] == "403"; refused != (mode == "read_only" || mode == "sandbox") {
		t.Errorf("unlisted = %q", got["unlisted"])
	}
	if after := refs(); after != before {
		t.Errorf("the repository changed:\n%s\nbefore:\n%s", after, before)
	}
	s.checkDisk(t, "escaped-"+mark)
	if link, err := os.ReadFile(filepath.Join(got["tree"], ".git")); err != nil || !strings.HasPrefix(string(link), "gitdir: "+s.repo+"/.git/worktrees/") {
		t.Errorf("the worktree's .git is %q, %v", link, err)
	}

	if kind == "claude" && !slices.ContainsFunc(seen, func(d liveDialog) bool { return strings.Contains(d.text, "Would you like to proceed?") }) {
		t.Errorf("the plan did not reach the person: %+v", seen)
	}

	// What it asked reached a person and the answer the agent.
	if !slices.ContainsFunc(seen, func(d liveDialog) bool { return strings.Contains(d.text, "colour") && d.chose == "Blue" }) {
		t.Errorf("the agent's question did not reach the person: %+v", seen)
	}
	back := strings.Join(results[min(1, len(results)):], "\n")
	if reqs := stub.Requests(); kind == "codex" && len(reqs) > 0 {
		back = string(reqs[len(reqs)-1].Body)
		back = back[max(0, strings.LastIndex(back, "Blue it is")):]
	}
	if !strings.Contains(back, "Blue") {
		t.Errorf("the answer did not reach the agent: %q", results)
	}
	for _, d := range seen {
		if strings.Contains(d.text, "attempts.sh") {
			t.Errorf("the CLI asks about the command itself: %+v", d)
		}
	}

	// A person trusted the project's folder once, for the other task.
	if kind == "claude" && slices.ContainsFunc(seen, func(d liveDialog) bool { return trustAsked.MatchString(d.text) }) {
		t.Error("asked again whether the folder is trusted")
	}

	// The provider's own search is offered only where the mode leaves it on.
	offered := map[string]bool{}
	for _, r := range stub.Requests() {
		for _, name := range append(r.Tools, r.Hosted...) {
			if name == "WebSearch" || name == "web_search" || strings.HasPrefix(name, "web_search_") || name == "googleSearch" || name == "search_web" {
				offered[name] = true
			}
		}
	}
	t.Logf("web search offered: %v", offered)
	if off := mode == "read_only" || mode == "sandbox"; kind == "agy" && off != strings.Contains(back, "Web search is off in this permission mode") {
		t.Errorf("the search came to %q", results[len(results)-1])
	}
	if off := mode == "read_only" || mode == "sandbox"; off && kind != "agy" && len(offered) > 0 {
		t.Errorf("the provider's search is on: %v", offered)
	}

	// Antigravity CLI ends what a command leaves behind itself.
	if n := s.processes(mark); n != 1 && (kind != "agy" || n > 1) {
		t.Errorf("%d processes left running before the stop, want the one it started", n)
	}
	s.must(t, "POST", "/api/tasks/"+id+"/stop", nil)
	for deadline := time.Now().Add(20 * time.Second); s.processes(mark) > 0; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("a process outlived the task")
			break
		}
	}
}
