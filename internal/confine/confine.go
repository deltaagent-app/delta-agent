// Package confine starts a git that can change files in a few folders only,
// whatever a link in them leads to.
//
// Git follows symbolic links to most of the files it writes (a branch's log,
// the index, packed-refs, FETCH_HEAD, the folders of its objects), and an
// agent that can write the Git folder can put one there at any moment. Looking
// for links first leaves that moment open. So the kernel keeps the limit:
// Landlock on Linux, which checks where a path ends up, for git and every
// program git starts.
//
// Landlock binds the process that asks for it. The command is therefore this
// program again (/proc/self/exe, which also works after an update replaced the
// file), which limits itself and then becomes git. An init function takes that
// start, in the server, a runner and a test alike: no main has to know of it.
//
// A credential helper, ssh and GnuPG have to write in the home folder. Where git
// may need one, a process without the limit stays as git's parent and runs it
// (outside_linux.go).
//
// Landlock does not cover changing the mode or the times of a file.
package confine

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Limits say what a git may change.
type Limits struct {
	// Write are the folders it may change anything in. One that is reached
	// through a link is refused: the paths come without. One that is not there
	// is passed over.
	Write []string `json:"write"`
	// RemoveIn are folders it may remove an empty folder from, at any depth,
	// and nothing else.
	RemoveIn []string `json:"remove_in,omitempty"`
	// SignIn says that the command may need a credential helper.
	SignIn bool `json:"sign_in,omitempty"`
	// Outside are the programs that git may need and that write in a folder of
	// their own. They run without the limit.
	Outside []Outside `json:"outside,omitempty"`
}

// Outside is a program that git starts and that is not limited.
type Outside struct {
	// Kind is what git uses it for: SSH, or the format of a signature, openpgp
	// or x509.
	Kind string `json:"kind"`
	// Program is the one to run. With Shell it is a command for the shell.
	Program string `json:"program"`
	Shell   bool   `json:"shell,omitempty"`
	// StandIn is a file with the text of StandIn, which git starts instead.
	StandIn string `json:"stand_in"`
}

// SSH is the kind of the program that reaches a server over ssh.
const SSH = "ssh"

// StandIn is the shell script that asks for the program of kind.
func StandIn(kind string) string {
	return fmt.Sprintf("#!/bin/sh\nexec /proc/self/fd/%d %s %s \"$@\"\n", outsideSelf, outsideArg, kind)
}

// start is what the command line of the limited process holds.
type start struct {
	Limits
	Git string `json:"git"`
	// Sub is the place of git's subcommand in the arguments that follow, -1
	// when that is not known.
	Sub int `json:"sub"`
	// Inner means that the process outside the limit is there already.
	Inner bool `json:"inner,omitempty"`
}

// startArg is the first argument of a process that is to become a git.
const startArg = "confined-git"

// outsideArg is the first argument of a process that asks for a program to be
// run outside the limit. The next says which (outside_linux.go).
const outsideArg = "git-outside"

// The files that git, and through it such a process, inherits: the socket to
// ask on and this program.
const (
	outsideSocket = 3
	outsideSelf   = 4
)

// Git puts limits on cmd, a git that was not started, whose subcommand is at
// sub in its arguments after the name. It may be called only when Available.
// What the environment of cmd names as the index and the folder for objects
// can be changed too, and so can a repository on this machine that a push goes
// to: the server sets those.
func Git(cmd *exec.Cmd, limits Limits, sub int) error {
	if cmd.Err != nil {
		return nil // there is no git, which starting it says
	}
	limits.Write = slices.Concat(limits.Write, forTest)
	text, err := json.Marshal(start{Limits: limits, Git: cmd.Path, Sub: sub})
	if err != nil {
		return err
	}
	cmd.Args = append([]string{"delta-agent", startArg, string(text)}, cmd.Args[1:]...)
	cmd.Path = self
	return nil
}

// Available reports whether this system can limit a git.
func Available() bool { return !without && supported() }

// without is set where a test wants a system that cannot.
var without bool

// WithoutForTest makes Available false until the function it returns is called.
func WithoutForTest() (restore func()) {
	old := without
	without = true
	return func() { without = old }
}

// forTest are folders any git may write in.
var forTest []string

// AllowForTest lets every git write in dir until the function it returns is
// called, for tests in which a program that git starts leaves a mark.
func AllowForTest(dir string) (restore func()) {
	old := forTest
	forTest = append(slices.Clone(old), dir)
	return func() { forTest = old }
}

// program is this program's file, read before an update can replace it.
var program, programErr = os.Executable()

// Script is a shell script that is the git at path under limits, for a program
// that starts git itself. temp is where that git puts temporary files.
func Script(path, temp string, limits Limits) (string, error) {
	if programErr != nil {
		return "", programErr
	}
	limits.SignIn, limits.Outside = false, nil
	limits.Write = slices.Concat(limits.Write, forTest)
	text, err := json.Marshal(start{Limits: limits, Git: path, Sub: -1})
	if err != nil {
		return "", err
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return "#!/bin/sh\nexport TMPDIR=" + quote(temp) + "\nexec " + quote(program) + " " + startArg + " " + quote(string(text)) + " \"$@\"\n", nil
}
