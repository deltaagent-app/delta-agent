//go:build unix

package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// serverScript is scripts/server.sh in a checkout of its own, with a
// delta-agent and a make that only write down what they are asked.
type serverScript struct {
	t                      *testing.T
	root, bin, calls, addr string
}

// newServerScript makes the checkout; the login service runs svcBinary, a
// path relative to the checkout.
func newServerScript(t *testing.T, svcBinary string) *serverScript {
	t.Helper()
	for _, tool := range []string{"bash", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	root := t.TempDir()
	copyReleaseScript(t, root, "server.sh")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &serverScript{t: t, root: root, bin: filepath.Join(root, "bin", "delta-agent"),
		calls: filepath.Join(root, "calls"), addr: l.Addr().String()}
	l.Close() // nothing answers there
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	svc := filepath.Join(root, svcBinary)
	write(svc, "#!/bin/sh\n")
	write(filepath.Join(root, "tools", "make"), fmt.Sprintf("#!/bin/sh\necho \"make $1\" >>'%s'\n", s.calls))
	write(s.bin, fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
"paths "*) printf '%%s\n' '%[1]s/config.toml' '%[1]s/data' '%[2]s' ;;
"help "*) echo '  delta-agent service install' ;;
"service status") cat <<'JSON'
{
  "name": "platform",
  "unit": "platform.service",
  "installed": true,
  "running": true,
  "binary": "%[3]s"
}
JSON
;;
*) echo "$*" >>'%[4]s' ;;
esac
`, root, s.addr, svc, s.calls))
	return s
}

// run runs the script and returns its output and what it called.
func (s *serverScript) run(args ...string) (out, calls string, err error) {
	s.t.Helper()
	_ = os.Remove(s.calls)
	env := []string{"PATH=" + filepath.Join(s.root, "tools") + ":" + os.Getenv("PATH")}
	for _, k := range []string{"CONFIG", "ADDR", "BIN", "DATA_DIR", "LOG", "PIDFILE", "STOP_TIMEOUT"} {
		env = append(env, "DELTA_AGENT_"+k+"=")
	}
	out, err = runScript(s.t, s.root, env, "bash", append([]string{filepath.Join(s.root, "scripts", "server.sh")}, args...)...)
	data, _ := os.ReadFile(s.calls)
	return out, strings.TrimSpace(string(data)), err
}

// A rebuild must go live: the login service runs the binary that restart
// built, or the command fails before it touches anything.
func TestServerScriptRestartBuildReachesService(t *testing.T) {
	const stop = "service stop --config %[1]s/config.toml\n"
	for _, tc := range []struct {
		name, svc string
		args      []string
		calls     string
		fails     bool
		says      string
	}{
		{"its own binary", "bin/delta-agent", []string{"restart", "--build"},
			"make build\n" + stop + "service start --config %[1]s/config.toml", false, ""},
		{"another checkout", "elsewhere/bin/delta-agent", []string{"restart", "--build"},
			"", true, "nothing was built or stopped"},
		{"another checkout, no build", "elsewhere/bin/delta-agent", []string{"restart"},
			stop + "service start --config %[1]s/config.toml", false, "warning: the login service runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServerScript(t, tc.svc)
			out, calls, err := s.run(tc.args...)
			want := tc.calls
			if want != "" {
				want = fmt.Sprintf(want, s.root)
			}
			if (err != nil) != tc.fails || calls != want || !strings.Contains(out, tc.says) {
				t.Fatalf("err %v, called:\n%s\nwant:\n%s\nsaid:\n%s", err, calls, want, out)
			}
			if tc.fails && !strings.Contains(out, s.bin+" service install --name platform") {
				t.Errorf("no command to move the service:\n%s", out)
			}
		})
	}
}

// status names a service that runs another binary.
func TestServerScriptStatusFlagsServiceBinary(t *testing.T) {
	s := newServerScript(t, "bin/platform")
	out, _, _ := s.run("status")
	if !strings.Contains(out, "the service runs "+filepath.Join(s.root, "bin", "platform")+", not "+s.bin) {
		t.Errorf("status said:\n%s", out)
	}
	s = newServerScript(t, "bin/delta-agent")
	if out, _, _ = s.run("status"); strings.Contains(out, "the service runs") {
		t.Errorf("status flagged its own binary:\n%s", out)
	}
}
