package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"deltaagent.app/delta-agent/internal/container"
)

// tryCalls makes the test binary report, in a box, what the kernel answers to
// calls the filter refuses and to ones it lets through.
const tryCalls = "try-calls"

// TestMain lets the test binary stand in for Delta Agent's own program.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == tryCalls {
		call := func(name string, nr, a, b, c uintptr) {
			_, _, errno := unix.Syscall(nr, a, b, c)
			fmt.Printf("%s %d\n", name, int(errno))
		}
		call("sti", unix.SYS_IOCTL, 0, unix.TIOCSTI, 0)
		call("sti-high", unix.SYS_IOCTL, 0, unix.TIOCSTI|1<<32, 0)
		call("winsize", unix.SYS_IOCTL, 0, unix.TIOCGWINSZ, 0)
		call("keyctl", unix.SYS_KEYCTL, 0, 0, 0)
		call("vsock", unix.SYS_SOCKET, unix.AF_VSOCK, unix.SOCK_STREAM, 0)
		call("unix", unix.SYS_SOCKET, unix.AF_UNIX, unix.SOCK_STREAM, 0)
		os.Exit(0)
	}
	RunCommand(os.Args[1:])
	os.Exit(m.Run())
}

// liveBox is a box that really starts, or a skipped test.
func liveBox(t *testing.T) (Box, string) {
	t.Helper()
	bwrap, err := Bubblewrap(context.Background(), "bwrap")
	if err != nil {
		t.Skipf("no usable bubblewrap here: %v", err)
	}
	b := testBox(t)
	if b.Self, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	if err := WriteEtc(b.Etc, b.Home, b.Network); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink(bwrap, link); err != nil {
		t.Fatal(err)
	}
	b.Tools = []container.Mount{{Source: b.Self}}
	b.Mounts = []container.Mount{{Source: b.Workdir}}
	return b, link
}

// runBox runs command in the box through the launcher, with extra files open.
func runBox(t *testing.T, b Box, bwrap string, env []string, command ...string) (string, error) {
	t.Helper()
	spec, err := b.Spec(bwrap, []string{"TERM"}, nil, command)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "box.json")
	if err := spec.Write(path); err != nil {
		t.Fatal(err)
	}
	open, err := os.Open("/etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	cmd := exec.Command(b.Self, CommandExec, path)
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{open}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The box gets the variables it may have, and neither it nor its first
// process any other variable or open file of the launcher.
func TestLiveBoxStartsClean(t *testing.T) {
	b, bwrap := liveBox(t)
	out, err := runBox(t, b, bwrap, []string{"TERM=xterm", "PERSON_SECRET=x", "RUN=1", EnvListVar + "=RUN"},
		"/bin/sh", "-c", `env; tr '\0' '\n' </proc/1/environ; ls /proc/self/fd /proc/1/fd; ls -A /; id -u`)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "TERM=xterm\n") || !strings.Contains(out, "RUN=1\n") || strings.Contains(out, "PERSON_SECRET") {
		t.Errorf("environment:\n%s", out)
	}
	if strings.Contains(out, "\nhome\n") && !strings.HasPrefix(b.Home, "/home/") {
		t.Errorf("the box shows /home:\n%s", out)
	}
	out, err = runBox(t, b, bwrap, nil, "/bin/sh", "-c", `readlink /proc/self/fd/3; readlink /proc/1/fd/3; true`)
	if err != nil || strings.Contains(out, "passwd") {
		t.Errorf("open files of the launcher: %v\n%s", err, out)
	}
}

func TestLiveBoxRefusesCalls(t *testing.T) {
	b, bwrap := liveBox(t)
	out, err := runBox(t, b, bwrap, nil, b.Self, tryCalls)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, errno, _ := strings.Cut(line, " ")
		got[name] = errno
	}
	refused := fmt.Sprint(int(syscall.EPERM))
	for _, name := range []string{"sti", "sti-high", "keyctl", "vsock"} {
		if got[name] != refused {
			t.Errorf("%s answers %q, want EPERM", name, got[name])
		}
	}
	if got["winsize"] == refused || got["unix"] != "0" {
		t.Errorf("the filter refuses too much: %v", got)
	}
}

// The gateway's socket answers at the address the CLIs are given; without one
// that listens the box does not start the command.
func TestLiveBoxReachesItsGateway(t *testing.T) {
	b, bwrap := liveBox(t)
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, container.GatewaySocket))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "served "+r.URL.Path) })}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	b.Gateway = dir
	script := `exec 3<>/dev/tcp/127.0.0.1/28789; printf 'GET /api/health HTTP/1.0\r\n\r\n' >&3; cat <&3; ls /sys/class/net 2>/dev/null; echo done`
	out, err := runBox(t, b, bwrap, nil, "/bin/bash", "-c", script)
	if err != nil || !strings.Contains(out, "served /api/health") || !strings.Contains(out, "done") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestLaunchFailsOnABadSpec(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(self, CommandExec, filepath.Join(t.TempDir(), "none")).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 126 || !strings.Contains(string(out), "the sandbox did not start") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// decide runs the filter over one call, as the kernel does.
func decide(t *testing.T, prog []unix.SockFilter, arch, call uint32, args [2]uint64) uint32 {
	t.Helper()
	data := map[uint32]uint32{offCall: call, offArch: arch,
		offArg0: uint32(args[0]), offArg0 + 4: uint32(args[0] >> 32), offArg1: uint32(args[1]), offArg1 + 4: uint32(args[1] >> 32)}
	var a uint32
	for pc := 0; pc < len(prog); pc++ {
		in := prog[pc]
		ok := false
		switch in.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			a = data[in.K]
			continue
		case unix.BPF_RET | unix.BPF_K:
			return in.K
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K:
			ok = a == in.K
		case unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K:
			ok = a >= in.K
		default:
			t.Fatalf("instruction %d: %+v", pc, in)
		}
		if ok {
			pc += int(in.Jt)
		} else {
			pc += int(in.Jf)
		}
	}
	t.Fatal("the filter does not answer")
	return 0
}

func TestSeccompFilter(t *testing.T) {
	const (
		allow  = unix.SECCOMP_RET_ALLOW
		refuse = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
		none   = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
	)
	for _, tc := range []struct {
		name, goarch string
		arch, call   uint32
		args         [2]uint64
		want         uint32
	}{
		{"read", "amd64", unix.AUDIT_ARCH_X86_64, 0, [2]uint64{}, allow},
		{"typing into the terminal", "amd64", unix.AUDIT_ARCH_X86_64, 16, [2]uint64{0, unix.TIOCSTI}, refuse},
		{"with high bits set", "amd64", unix.AUDIT_ARCH_X86_64, 16, [2]uint64{0, unix.TIOCSTI | 1<<40}, refuse},
		{"the console", "amd64", unix.AUDIT_ARCH_X86_64, 16, [2]uint64{0, unix.TIOCLINUX}, refuse},
		{"window size", "amd64", unix.AUDIT_ARCH_X86_64, 16, [2]uint64{0, unix.TIOCGWINSZ}, allow},
		{"keyctl", "amd64", unix.AUDIT_ARCH_X86_64, 250, [2]uint64{}, refuse},
		{"vsock", "amd64", unix.AUDIT_ARCH_X86_64, 41, [2]uint64{unix.AF_VSOCK}, refuse},
		{"unix socket", "amd64", unix.AUDIT_ARCH_X86_64, 41, [2]uint64{unix.AF_UNIX}, allow},
		{"x32", "amd64", unix.AUDIT_ARCH_X86_64, x32Bit | 514, [2]uint64{0, unix.TIOCSTI}, none},
		{"32-bit ioctl", "amd64", unix.AUDIT_ARCH_I386, 54, [2]uint64{0, unix.TIOCSTI}, refuse},
		{"32-bit socketcall", "amd64", unix.AUDIT_ARCH_I386, 102, [2]uint64{}, refuse},
		{"32-bit write", "amd64", unix.AUDIT_ARCH_I386, 4, [2]uint64{}, allow},
		{"another architecture", "amd64", unix.AUDIT_ARCH_ARM, 4, [2]uint64{}, none},
		{"arm64 write", "arm64", unix.AUDIT_ARCH_AARCH64, 64, [2]uint64{}, allow},
		{"arm64 ioctl", "arm64", unix.AUDIT_ARCH_AARCH64, 29, [2]uint64{0, unix.TIOCSTI}, refuse},
		{"32-bit arm", "arm64", unix.AUDIT_ARCH_ARM, 4, [2]uint64{}, none},
	} {
		prog, err := seccompFilter(tc.goarch)
		if err != nil {
			t.Fatal(err)
		}
		if got := decide(t, prog, tc.arch, tc.call, tc.args); got != tc.want {
			t.Errorf("%s: %#x, want %#x", tc.name, got, tc.want)
		}
	}
	if _, err := seccompFilter("riscv64"); err == nil {
		t.Error("a processor without a filter starts")
	}
}

// A connection carries both directions and ends when either side is done.
func TestForward(t *testing.T) {
	dir, err := os.MkdirTemp("", "fw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	back, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	go func() {
		for {
			c, err := back.Accept()
			if err != nil {
				return
			}
			all, _ := io.ReadAll(c)
			_, _ = io.WriteString(c, "got "+string(all)+"\n")
			_ = c.Close()
		}
	}()
	front, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- forward(front, sock) }()
	c, err := net.Dial("tcp4", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "hello")
	_ = c.(*net.TCPConn).CloseWrite()
	line, _ := bufio.NewReader(c).ReadString('\n')
	_ = c.Close()
	if line != "got hello\n" {
		t.Errorf("answer %q", line)
	}
	_ = front.Close()
	if err := <-ended; !errors.Is(err, net.ErrClosed) {
		t.Errorf("forward = %v", err)
	}
}
