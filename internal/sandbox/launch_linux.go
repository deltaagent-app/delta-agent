package sandbox

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"deltaagent.app/delta-agent/internal/container"
)

// launch turns this process into bwrap as the spec at args[0] says, with the
// rest of args for the command. bwrap starts with the box's environment and
// not with this one: its first process stays in the box, where the agent can
// read what it was started with.
func launch(args []string) error {
	if len(args) == 0 {
		return errors.New("no spec file")
	}
	spec, err := readSpec(args[0])
	if err != nil {
		return err
	}
	if spec.Limit != nil {
		report := os.NewFile(3, "report")
		if err := holdTo(*spec.Limit, "/proc", "/sys/fs/cgroup", report); err != nil {
			return fmt.Errorf("memory limit: %w", err)
		}
		_ = report.Close()
	}
	filter, err := filterFile()
	if err != nil {
		return err
	}
	argv := append([]string{filepath.Base(spec.Bwrap)}, spec.Args...)
	argv = append(argv, "--seccomp", strconv.Itoa(int(filter.Fd())), "--")
	if spec.Relay {
		argv = append(argv, boxSelf, commandEnter)
	}
	argv = append(argv, spec.Command...)
	argv = append(argv, args[1:]...)
	env := spec.environ(os.Environ(), EnvListVar)
	// Nothing this process has open goes along but the terminal and the
	// filter, which bwrap reads and closes.
	if err := closeOnExec(); err != nil {
		return err
	}
	if _, err := unix.FcntlInt(filter.Fd(), unix.F_SETFD, 0); err != nil {
		return fmt.Errorf("pass the system call filter: %w", err)
	}
	err = syscall.Exec(spec.Bwrap, argv, env)
	runtime.KeepAlive(filter)
	return fmt.Errorf("%s: %w", spec.Bwrap, err)
}

// closeOnExec marks every open file but the standard three.
func closeOnExec() error {
	if err := unix.CloseRange(3, math.MaxInt32, unix.CLOSE_RANGE_CLOEXEC); err == nil {
		return nil
	}
	// Linux before 5.11.
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return fmt.Errorf("list open files: %w", err)
	}
	for _, e := range entries {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			unix.CloseOnExec(fd)
		}
	}
	return nil
}

// relayReadyTimeout bounds the wait for the relay to listen.
const relayReadyTimeout = 10 * time.Second

// enter starts the relay and turns this process into args. Without a relay
// the agent could reach nothing, so a relay that does not listen is an error.
func enter(args []string) error {
	if len(args) == 0 {
		return errors.New("no command")
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := exec.Command(boxSelf, commandRelay)
	cmd.Dir, cmd.Env = "/", []string{}
	cmd.ExtraFiles = []*os.File{w}
	// A session of its own: what the terminal sends the agent is not for it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("gateway relay: %w", err)
	}
	_ = w.Close()
	_ = r.SetReadDeadline(time.Now().Add(relayReadyTimeout))
	said, err := io.ReadAll(r)
	if err != nil || string(said) != relayReady {
		return fmt.Errorf("gateway relay: %s", firstOf(string(said), "it does not listen"))
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		return err
	}
	return fmt.Errorf("%s: %w", path, syscall.Exec(path, args, os.Environ()))
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// relayReady is what the relay writes to its parent once it listens.
const relayReady = "ready"

// relay listens on the gateway's address in the box and forwards every
// connection to the gateway's socket, until the box ends. A gateway that does
// not answer at the start is an error.
func relay() error {
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGPIPE)
	parent := os.NewFile(3, "parent")
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(container.GatewayPort)))
	if err != nil {
		_, _ = io.WriteString(parent, err.Error())
		return err
	}
	socket := filepath.Join(container.GatewayMount, container.GatewaySocket)
	conn, err := net.DialTimeout("unix", socket, relayReadyTimeout/2)
	if err != nil {
		_, _ = io.WriteString(parent, "the gateway does not answer: "+err.Error())
		return err
	}
	_ = conn.Close()
	_, _ = io.WriteString(parent, relayReady)
	_ = parent.Close()
	return forward(ln, socket)
}

// forward copies between each connection on ln and a new one to socket.
func forward(ln net.Listener, socket string) error {
	for {
		in, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			// Out of files, or a client that left: others may still come.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go func() {
			defer in.Close()
			out, err := net.Dial("unix", socket)
			if err != nil {
				return
			}
			defer out.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.Copy(out, in)
				_ = out.(*net.UnixConn).CloseWrite()
			}()
			_, _ = io.Copy(in, out)
			_ = in.(*net.TCPConn).CloseWrite()
			<-done
		}()
	}
}
