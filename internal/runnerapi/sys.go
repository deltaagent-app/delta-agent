package runnerapi

import (
	"fmt"
	"io/fs"
	"time"
)

// The runner's machine operations. A run on a runner gets what a
// run on the server gets: its wrapper (task memory scope, agent user,
// container), its MCP configuration files, the agent user's grants, an
// OpenCode session made before the agent starts. The server decides all of
// it, with the same code as for its own runs, and does it on the runner
// through these few operations: a command run, a file written, stat'ed, read
// or removed, a link made, a user looked up. They run as the runner's own
// user and add nothing the server could not already do on a connected
// runner, whose terminals it types into.
const (
	PathSysFacts    = "/v1/sys/facts"
	PathSysExec     = "/v1/sys/exec"
	PathSysStat     = "/v1/sys/stat"
	PathSysWrite    = "/v1/sys/write"
	PathSysMkdir    = "/v1/sys/mkdir"
	PathSysRead     = "/v1/sys/read"
	PathSysRemove   = "/v1/sys/remove"
	PathSysSymlink  = "/v1/sys/symlink"
	PathSysUser     = "/v1/sys/user"
	PathSysLookPath = "/v1/sys/lookpath"
	PathSysList     = "/v1/sys/list"
)

// FeatureMachine is the hello feature of a runner that serves the machine
// operations above, the container operations and the log reads of
// log-confirmed answers. A runner without it runs its tasks the
// way phase 1 did.
const FeatureMachine = "machine-1"

// FactsEnv are the environment variables Facts reports: what the server's
// code for its own machine reads from its own environment.
var FactsEnv = []string{
	"PATH", "HOME", "SHELL", "XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_DATA_HOME",
	"CODEX_HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "CONTAINER_HOST", "CONTAINER_CONNECTION",
}

// Facts describe the runner's machine as its runs see it.
type Facts struct {
	OS      string `json:"os"`
	UID     int    `json:"uid"`
	GID     int    `json:"gid"`
	Home    string `json:"home"`
	DataDir string `json:"data_dir"`
	// Executable is the runner's own binary, its links resolved; empty
	// from a runner of an older build (FeatureUpkeep).
	Executable string `json:"executable,omitempty"`
	// Env holds the variables of FactsEnv that are set.
	Env map[string]string `json:"env,omitempty"`
}

// ExecRequest runs one command, without a shell: Argv[0] is looked up on
// the runner's PATH. Env entries ("NAME=value") are added to the runner's
// own environment; Stdin is the command's input. TimeoutMS bounds it (0 is
// the runner's default); MaxOutput bounds each of stdout and stderr (0 is
// the runner's default).
type ExecRequest struct {
	Argv      []string `json:"argv"`
	Dir       string   `json:"dir,omitempty"`
	Env       []string `json:"env,omitempty"`
	Stdin     []byte   `json:"stdin,omitempty"`
	TimeoutMS int64    `json:"timeout_ms,omitempty"`
	MaxOutput int      `json:"max_output,omitempty"`
}

// ExecResponse is a finished command. ExitCode is -1 when it did not exit
// on its own (it could not start, was killed or timed out), and Error then
// says why.
type ExecResponse struct {
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

// ExecError is a command on a runner that failed: it exited with a code
// other than 0, or did not exit on its own.
type ExecError struct {
	ExitCode int
	Message  string
}

func (e *ExecError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("exit status %d", e.ExitCode)
}

// Err is the command's failure, nil for one that exited 0.
func (r ExecResponse) Err() error {
	switch {
	case r.Error != "":
		return &ExecError{ExitCode: r.ExitCode, Message: r.Error}
	case r.ExitCode != 0:
		return &ExecError{ExitCode: r.ExitCode}
	}
	return nil
}

// StatRequest stats a path; Lstat does not follow a final link.
type StatRequest struct {
	Path  string `json:"path"`
	Lstat bool   `json:"lstat,omitempty"`
}

// StatResponse is a path's state. Mode is the fs.FileMode bits; Dev the
// device it is on; UID and GID its owner when Owned; Resolved the path with
// its links resolved, when it exists.
type StatResponse struct {
	Exists   bool   `json:"exists"`
	Mode     uint32 `json:"mode,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Dev      uint64 `json:"dev,omitempty"`
	Owned    bool   `json:"owned,omitempty"`
	UID      int    `json:"uid,omitempty"`
	GID      int    `json:"gid,omitempty"`
	Link     string `json:"link,omitempty"`
	Resolved string `json:"resolved,omitempty"`
}

// FileMode is the response's mode.
func (s StatResponse) FileMode() fs.FileMode { return fs.FileMode(s.Mode) }

// WriteRequest replaces Path with Data atomically, through a temporary file
// in its folder, with permissions Mode. DirMode makes the missing folders
// above it (0 refuses a missing folder).
type WriteRequest struct {
	Path    string `json:"path"`
	Data    []byte `json:"data"`
	Mode    uint32 `json:"mode"`
	DirMode uint32 `json:"dir_mode,omitempty"`
}

// MkdirRequest makes a folder and the missing ones above it.
type MkdirRequest struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

// ReadRequest reads a file of at most Max bytes (too_large beyond).
type ReadRequest struct {
	Path string `json:"path"`
	Max  int64  `json:"max"`
}

// RemoveRequest removes a path; All removes a folder with its content.
type RemoveRequest struct {
	Path string `json:"path"`
	All  bool   `json:"all,omitempty"`
}

// SymlinkRequest points Link at Target, replacing what is there.
type SymlinkRequest struct {
	Target string `json:"target"`
	Link   string `json:"link"`
}

// UserRequest looks up an account by name.
type UserRequest struct {
	Name string `json:"name"`
}

// UserResponse is an account.
type UserResponse struct {
	UID  string `json:"uid"`
	GID  string `json:"gid"`
	Home string `json:"home"`
}

// LookPathRequest finds Name, an executable regular file, in the first of
// Dirs that has one (the runner's PATH when Dirs is empty).
type LookPathRequest struct {
	Name string   `json:"name"`
	Dirs []string `json:"dirs,omitempty"`
}

// LookPathResponse is the file found and its first bytes, so the server can
// tell a script it generated from the real program; Dir is the folder of
// Dirs it is in.
type LookPathResponse struct {
	Path string `json:"path"`
	Dir  string `json:"dir,omitempty"`
	Head []byte `json:"head,omitempty"`
}

// MaxListEntries bounds the entries a list answers.
const MaxListEntries = 4096

// ListRequest names a folder to list.
type ListRequest struct {
	Path string `json:"path"`
}

// ListEntry is one entry of a folder: its name, whether it is a folder, and
// when it last changed.
type ListEntry struct {
	Name    string    `json:"name"`
	Dir     bool      `json:"dir,omitempty"`
	Regular bool      `json:"regular,omitempty"`
	ModTime time.Time `json:"mod_time"`
}

// ListResponse holds a folder's entries, at most MaxListEntries.
type ListResponse struct {
	Entries []ListEntry `json:"entries"`
}
