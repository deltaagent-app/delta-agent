//go:build unix

package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// expandArgs are agent arguments holding every form systemd 254+ rewrites in
// a scope's command line: ${VAR}, $$ (alone and inside a word) and a word
// that is only $VAR. The last one is left alone by systemd and is how the
// agent-user wrapper hands sudo its command.
var expandArgs = []string{
	"--flag=${PLATFORM_EXPAND_TEST_UNSET}",
	"$$",
	"$PLATFORM_EXPAND_TEST_UNSET",
	"--mcp-config=/data/pl$$tform/mcp.json",
	"two words",
	`exec "$0" "$@"`,
}

// expandedArgs is expandArgs as systemd 262 passes them on without
// --expand-environment=no, its variable unset (verified by hand on 262).
var expandedArgs = []string{
	"--flag=",
	"$",
	"--mcp-config=/data/pl$tform/mcp.json",
	"two words",
	`exec "$0" "$@"`,
}

// expandFake is a stand-in for systemd-run --scope and an agent that records
// its arguments.
type expandFake struct {
	dir, systemdRun, agent string
}

// newExpandFake writes the stand-ins. systemd-run answers the
// --expand-environment=no --version probe like systemd 262, or, when
// <dir>/old exists, like a systemd-run before 254, which neither knows the
// switch nor expands in scope mode. From 254 a scope call rewrites the forms
// in expandArgs, every name unset as systemd does for a name it lacks,
// unless --expand-environment=no comes before "--"; then it execs the
// command in place, as systemd-run --scope does.
func newExpandFake(t *testing.T) *expandFake {
	t.Helper()
	dir := t.TempDir()
	f := &expandFake{dir: dir, systemdRun: filepath.Join(dir, "systemd-run"), agent: filepath.Join(dir, "agent", "claude")}
	q := func(name string) string { return shellQuote(filepath.Join(dir, name)) }
	systemdRun := `#!/bin/sh
if [ $# -eq 2 ] && [ "$2" = --version ]; then
  echo probe >>` + q("probes") + `
  if [ -e ` + q("old") + ` ]; then echo "systemd-run: unrecognized option '$1'" >&2; exit 1; fi
  echo 'systemd 262'; exit 0
fi
if [ -e ` + q("no-oom-policy") + ` ]; then
  case "$*" in *OOMPolicy=*) echo 'Unknown assignment: OOMPolicy=continue' >&2; exit 1;; esac
fi
expand=yes
[ -e ` + q("old") + ` ] && expand=no
while [ $# -gt 0 ]; do
  case "$1" in
    --) shift; break;;
    --expand-environment=no)
      if [ -e ` + q("old") + ` ]; then echo "systemd-run: unrecognized option '$1'" >&2; exit 1; fi
      expand=no; shift;;
    --slice|--unit|--description|-p) shift 2;;
    *) shift;;
  esac
done
if [ "$expand" = yes ]; then
  for a do
    shift
    case "$a" in
      '$'[A-Za-z_]*[!A-Za-z0-9_]*) ;;
      '$'[A-Za-z_]*) continue;;
    esac
    a=$(printf '%s.' "$a" | sed -e 's/\${[A-Za-z_][A-Za-z0-9_]*}//g' -e 's/\$\$/$/g')
    set -- "$@" "${a%.}"
  done
fi
exec "$@"
`
	if err := os.WriteFile(f.systemdRun, []byte(systemdRun), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.agent), 0o755); err != nil {
		t.Fatal(err)
	}
	agent := "#!/bin/sh\nprintf '%s\\0' \"$@\" >" + q("agent-argv") + "\n"
	if err := os.WriteFile(f.agent, []byte(agent), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// old makes systemd-run behave like one before systemd 254.
func (f *expandFake) old(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "old"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// refuseOOMPolicy makes systemd-run refuse OOMPolicy= on a scope, as Ubuntu
// 22.04's 249 does.
func (f *expandFake) refuseOOMPolicy(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "no-oom-policy"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// run starts wrapper with expandArgs, the test's variable unset, and returns
// the arguments the agent received.
func (f *expandFake) run(t *testing.T, wrapper string) []string {
	t.Helper()
	_ = os.Remove(filepath.Join(f.dir, "agent-argv"))
	cmd := exec.Command(wrapper, expandArgs...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PLATFORM_EXPAND_TEST_UNSET=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapper: %v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(f.dir, "agent-argv"))
	if err != nil {
		t.Fatalf("the agent was not started: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

// expandTaskScope is a task scope config whose slice no Delta Agent task scope
// uses, so a test run inside one does not take the nested-call branch.
func expandTaskScope() config.TaskScopeConfig {
	ts := config.Defaults().TaskScope
	ts.Slice = "platform-wrapper-test.slice"
	return ts
}

// The stand-in rewrites the arguments the way systemd 254+ does when the
// wrapper does not turn expansion off; without that the tests below would
// pass whatever the wrapper did.
func TestExpandFakeRewritesWithoutSwitch(t *testing.T) {
	f := newExpandFake(t)
	wrapper := filepath.Join(f.dir, "wrapper")
	body := taskWrapperScript(expandTaskScope(), f.systemdRun, "u.scope", "d", "", shellQuote(f.agent), "", systemdRunSupport{})
	if err := writeTaskScopeFile(wrapper, body); err != nil {
		t.Fatal(err)
	}
	if got := f.run(t, wrapper); !equalStrings(got, expandedArgs) {
		t.Fatalf("agent argv = %q, want systemd 254+'s rewrite %q", got, expandedArgs)
	}
}

// An agent argument holding ${VAR}, $$ or a lone $VAR reaches the agent as
// written through the run wrapper: prepareTaskScope probes
// systemd-run, a systemd 254+ is given --expand-environment=no, and an older
// one, which does not expand in scope mode, is not given a switch it would
// refuse. The same goes for OOMPolicy=, and the memory limits stay.
func TestTaskScopeWrapperKeepsDollarArguments(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old        bool
		wantSwitch bool
		noPolicy   bool
	}{
		{name: "systemd 254+", wantSwitch: true},
		{name: "before systemd 254", old: true},
		{name: "Ubuntu 22.04", old: true, noPolicy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExpandFake(t)
			if tc.old {
				f.old(t)
			}
			if tc.noPolicy {
				f.refuseOOMPolicy(t)
			}
			stubTaskScopeRuntime(t)
			oldLook := taskScopeLookPath
			t.Cleanup(func() { taskScopeLookPath = oldLook })
			taskScopeLookPath = func(name string) (string, error) {
				if name == "systemd-run" {
					return f.systemdRun, nil
				}
				return oldLook(name)
			}
			o, _ := newTestOrchestrator(t)
			// After newTestOrchestrator, which puts a stand-in claude of its
			// own first on PATH.
			t.Setenv("PATH", filepath.Dir(f.agent)+string(os.PathListSeparator)+os.Getenv("PATH"))
			dataDir := t.TempDir()
			setConfig(o, func(c *config.Config) {
				c.Storage.DataDir = dataDir
				enabled := true
				c.TaskScope.Enabled = &enabled
				c.TaskScope.Slice = expandTaskScope().Slice
			})

			scope, err := o.prepareTaskScope(context.Background(), model.Task{ID: "tsk_dollar"},
				model.Run{ID: "run_dollar", AgentKind: "claude"})
			if err != nil || scope == nil || scope.Unit == "" {
				t.Fatalf("prepareTaskScope = %+v, %v", scope, err)
			}
			wrapper := filepath.Join(scope.Dir, "claude")
			body, err := os.ReadFile(wrapper)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(body), " --collect --expand-environment=no --slice "); got != tc.wantSwitch {
				t.Errorf("wrapper passes --expand-environment=no: %v, want %v:\n%s", got, tc.wantSwitch, body)
			}
			if !strings.Contains(string(body), "-p 'MemoryHigh=4G' -p 'MemoryMax=6G' -p 'MemorySwapMax=1G'") {
				t.Errorf("wrapper lacks the memory limits:\n%s", body)
			}
			if got := strings.Contains(string(body), "-p 'OOMPolicy=continue'"); got == tc.noPolicy {
				t.Errorf("wrapper passes OOMPolicy=continue: %v, want %v:\n%s", got, !tc.noPolicy, body)
			}
			if !strings.Contains(string(body), "-- "+shellQuote(f.agent)+` "$@"`) {
				t.Fatalf("wrapper does not start the stand-in agent %s:\n%s", f.agent, body)
			}
			if b, _ := os.ReadFile(filepath.Join(f.dir, "probes")); len(b) == 0 {
				t.Error("systemd-run was not probed for --expand-environment")
			}
			// The rank keeper waits up to a minute for a scope this stand-in
			// never makes; it is not what this test is about.
			if err := os.WriteFile(filepath.Join(scope.Dir, taskScopeKeeperName), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if got := f.run(t, wrapper); !equalStrings(got, expandArgs) {
				t.Fatalf("agent argv = %q, want %q unchanged", got, expandArgs)
			}
		})
	}
}

// An Agent reply starts its sandbox in a scope on both sides of systemd 254:
// a systemd-run that knows --expand-environment=no gets it, and an older one,
// which would exit on it, does not. OOMPolicy= goes the same way, and the
// memory limits stay.
func TestThreadScopeExpandSwitch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old        bool
		wantSwitch bool
		noPolicy   bool
	}{
		{name: "systemd 254+", wantSwitch: true},
		{name: "before systemd 254", old: true},
		{name: "Ubuntu 22.04", old: true, noPolicy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExpandFake(t)
			if tc.old {
				f.old(t)
			}
			if tc.noPolicy {
				f.refuseOOMPolicy(t)
			}
			// The turn's PATH is empty, so the stand-ins use shell builtins only.
			script := func(name, body string) string {
				path := filepath.Join(f.dir, name)
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
					t.Fatal(err)
				}
				return path
			}
			calls := filepath.Join(f.dir, "calls")
			runner := script("recorder", `printf '%s\n' "$*" >>`+shellQuote(calls)+"\nexec "+shellQuote(f.systemdRun)+` "$@"`+"\n")
			oldBwrap, oldLook := bwrapPath, taskScopeLookPath
			t.Cleanup(func() { bwrapPath, taskScopeLookPath = oldBwrap, oldLook })
			bwrapPath = script("bwrap", `echo '{"type":"system","subtype":"init","model":"test","tools":[],"mcp_servers":[]}'
echo '{"type":"result","subtype":"success","result":"hello","stop_reason":"end_turn"}'
`)
			taskScopeLookPath = func(name string) (string, error) {
				if name == "systemd-run" {
					return runner, nil
				}
				return oldLook(name)
			}
			if _, err := chatSandbox("/bin/sh", answerStep); err != nil {
				t.Skip(err)
			}
			stubTaskScopeRuntime(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			dir := defaultClaudeConfigDir()
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"local","expiresAt":4294967296000}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			o, _ := newTestOrchestrator(t)
			setConfig(o, func(c *config.Config) {
				enabled := true
				c.TaskScope.Enabled = &enabled
				c.TaskScope.SliceMemoryHigh = "" // never set a limit on this machine's slice
			})

			reply, _, err := o.runClaudeTurn(t.Context(), nil, func(string) {})
			b, _ := os.ReadFile(calls)
			if err != nil || reply != "hello" {
				t.Fatalf("the sandbox did not answer: %q, %v\nsystemd-run calls:\n%s", reply, err, b)
			}
			var scope string
			for line := range strings.Lines(string(b)) {
				if strings.Contains(line, "--scope") {
					scope = line
				}
			}
			launcher, _, ok := strings.Cut(scope, " -- "+bwrapPath+" ")
			if !ok {
				t.Fatalf("the sandbox did not start in a scope:\n%s", b)
			}
			if got := strings.Contains(launcher, "--expand-environment=no"); got != tc.wantSwitch {
				t.Fatalf("systemd-run got --expand-environment=no: %v, want %v:\n%s", got, tc.wantSwitch, launcher)
			}
			if !strings.Contains(launcher, "--property=MemoryHigh=4G --property=MemoryMax=6G --property=MemorySwapMax=1G") {
				t.Fatalf("the scope lacks the memory limits:\n%s", launcher)
			}
			if got := strings.Contains(launcher, "--property=OOMPolicy=continue"); got == tc.noPolicy {
				t.Fatalf("systemd-run got OOMPolicy=continue: %v, want %v:\n%s", got, !tc.noPolicy, launcher)
			}
		})
	}
}

// Only an answer about OOMPolicy= itself drops it: after any other failure of
// the probe a systemd that knows the property would stop the agent with a
// killed child.
func TestSystemdRunOOMPolicyProbe(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"accepted", "exit 0", true},
		{"refused by systemd-run", "echo 'Unknown assignment: OOMPolicy=continue' >&2; exit 1", false},
		{"refused by the user manager", "echo 'Failed to start transient scope unit: Cannot set property OOMPolicy, or unknown property.' >&2; exit 1", false},
		{"another failure", "echo 'Failed to connect to bus: Connection refused' >&2; exit 1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "systemd-run")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if got := systemdRunOOMPolicy(t.Context(), thisMachine, bin); got != tc.want {
				t.Errorf("systemdRunOOMPolicy = %v, want %v", got, tc.want)
			}
		})
	}
}
