package confine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Some programs that git starts have to write in the home folder. A credential
// helper whose token runs out saves the new one, and a server takes each
// renewal once. ssh shares its connections over a socket there, and ends when
// it cannot make that. GnuPG locks its keys. So the limited git gets this
// program in their place, which asks git's parent to run the real one, with the
// same input and output. What can be asked is fixed: git credential, which
// writes nothing in a repository, and the programs in Limits.Outside.
//
// They talk over a socket git inherits, so no other process can ask.

// question is what the stand-in asks. Its input, output and errors come with
// it, and a socket for the exit code.
type question struct {
	Kind string   `json:"kind"`
	Args []string `json:"args"`
	// Protocol is GIT_PROTOCOL, which git sets for ssh to send.
	Protocol string `json:"protocol,omitempty"`
}

const signIn = "sign-in"

// verbs are what git credential calls the three questions to a helper.
var verbs = map[string]string{"get": "fill", "store": "approve", "erase": "reject"}

// withOutside runs the limited git as a child and what it asks for outside the
// limit. It returns the child's exit code.
func withOutside(s start, args []string) int {
	err := func() error {
		var only []string
		if s.SignIn {
			// An empty value drops the helpers named before it.
			only = append(only, "-c", "credential.helper=", "-c",
				fmt.Sprintf("credential.helper=!/proc/self/fd/%d %s %s", outsideSelf, outsideArg, signIn))
		}
		env := os.Environ()
		for _, o := range s.Outside {
			if o.Kind == SSH {
				// The variable comes before the setting.
				env = append(env, "GIT_SSH_COMMAND='"+strings.ReplaceAll(o.StandIn, "'", `'\''`)+"'")
			} else {
				only = append(only, "-c", "gpg."+o.Kind+".program="+o.StandIn)
			}
		}
		inner := s
		inner.Inner, inner.Sub = true, s.Sub+len(only)
		text, err := json.Marshal(inner)
		if err != nil {
			return err
		}
		program, err := os.Open(self)
		if err != nil {
			return err
		}
		pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		theirs := os.NewFile(uintptr(pair[1]), "outside")
		cmd := exec.Command(self, slices.Concat([]string{startArg, string(text)}, args[:s.Sub], only, args[s.Sub:])...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = env
		cmd.ExtraFiles = []*os.File{theirs, program}
		// The signal comes when the thread that started the child ends.
		runtime.LockOSThread()
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			return err
		}
		theirs.Close()
		go answer(pair[0], s, args[:s.Sub])
		return cmd.Wait()
	}()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		fmt.Fprintf(os.Stderr, "fatal: git was not started: %v\n", err)
	}
	return exitCode(err)
}

// answer takes questions from socket until no process holds its other end.
// global are the options that git got before its subcommand.
func answer(socket int, s start, global []string) {
	const files = 4
	for {
		text, rights := make([]byte, 64<<10), make([]byte, unix.CmsgSpace(4*files))
		n, rn, _, _, err := unix.Recvmsg(socket, text, rights, unix.MSG_CMSG_CLOEXEC)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			return
		}
		messages, err := unix.ParseSocketControlMessage(rights[:rn])
		if err != nil || len(messages) != 1 {
			continue
		}
		fds, err := unix.ParseUnixRights(&messages[0])
		if err != nil {
			continue
		}
		with := make([]*os.File, len(fds))
		for i, fd := range fds {
			with[i] = os.NewFile(uintptr(fd), "question")
		}
		var q question
		if json.Unmarshal(text[:n], &q) == nil && len(with) == files {
			go run(q, s, global, with)
		}
	}
}

// run starts what q asks for and sends its exit code.
func run(q question, s start, global []string, with []*os.File) {
	defer func() {
		for _, f := range with {
			f.Close()
		}
	}()
	var cmd *exec.Cmd
	if q.Kind == signIn {
		if len(q.Args) != 1 || verbs[q.Args[0]] == "" {
			_, _ = with[3].Write([]byte{0}) // a question that a later git has
			return
		}
		cmd = exec.Command(s.Git, slices.Concat(global, []string{"credential", verbs[q.Args[0]]})...)
		// Only the helpers are asked. The limited git goes on to what else
		// there is.
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	} else {
		i := slices.IndexFunc(s.Outside, func(o Outside) bool { return o.Kind == q.Kind })
		if i < 0 {
			return
		}
		if program := s.Outside[i].Program; s.Outside[i].Shell {
			cmd = exec.Command("/bin/sh", append([]string{"-c", program + ` "$@"`, program}, q.Args...)...)
		} else {
			cmd = exec.Command(program, q.Args...)
		}
		if q.Protocol != "" {
			cmd.Env = append(os.Environ(), "GIT_PROTOCOL="+q.Protocol)
		}
	}
	// It ends with this process, as it would with git. The thread has to last.
	runtime.LockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = with[0], with[1], with[2]
	err := cmd.Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		fmt.Fprintln(with[2], err)
	}
	_, _ = with[3].Write([]byte{byte(exitCode(err))})
}

// ask is the stand-in: it has the program of kind run with args.
func ask(kind string, args []string) int {
	code := []byte{1}
	err := func() error {
		text, err := json.Marshal(question{Kind: kind, Args: args, Protocol: os.Getenv("GIT_PROTOCOL")})
		if err != nil {
			return err
		}
		pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		err = unix.Sendmsg(outsideSocket, text, unix.UnixRights(0, 1, 2, pair[1]), nil, 0)
		unix.Close(pair[1])
		if err != nil {
			return err
		}
		_, err = os.NewFile(uintptr(pair[0]), "answer").Read(code)
		return err
	}()
	if err != nil {
		fmt.Fprintf(os.Stderr, "git %s: %v\n", kind, err)
	}
	return int(code[0])
}

// exitCode is the code to pass on for a program that ended with err.
func exitCode(err error) int {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case !errors.As(err, &exit):
		return 128
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exit.ExitCode()
}
