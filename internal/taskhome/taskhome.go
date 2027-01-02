// Package taskhome makes the home folder of a task in a project with the
// sandbox on, for the server and the runner alike: the home itself, kept as
// long as the task, the folder with the sign-in of the task's agent, and a
// read-only copy of the person's own instructions and skills. An agent whose
// sign-in cannot live apart from its home has one home for all its tasks
// instead (agenthome.go).
//
// In the machine's data directory:
//
//	task-homes/<task>/home       the task's $HOME
//	task-homes/<task>/etc        its passwd and group files
//	task-homes/<task>/personal   the person's instructions and skills
//	task-homes/<task>/checks/home   the $HOME of the task's checks (checkhome.go)
//	agent-signins/<agent>/default   one agent's sign-in, nothing else
//	sandbox-homes/<agent>/home   the $HOME that one agent's tasks share
//	sandbox-homes/<agent>/etc    its passwd and group files
//
// The agent writes what it likes in its home, so every path there goes
// through internal/homefs. Which agents keep their sign-in in a folder of its
// own, and what was tried for each, is in docs/notes/agent-homes.md.
package taskhome

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
)

const (
	// RootName is the folder with the tasks' homes in the data directory.
	RootName = "task-homes"
	// SignInsName is the folder with the agents' sign-ins.
	SignInsName = "agent-signins"

	homeName     = "home"
	etcName      = "etc"
	personalName = "personal"
	// defaultAccount is the account of an agent Delta Agent keeps one
	// account of.
	defaultAccount = "default"
)

// signIn is how an agent's sign-in lives apart from its home.
type signIn struct {
	// access is what the agent's tasks may do in the sign-in folder.
	access string
	// file is the sign-in, in the folder. links are the paths in a home that
	// lead to files in the folder.
	file  string
	links map[string]string
	// keep are the files that may be in the folder besides file.
	keep []string
}

// signIns are the agents whose sign-in works from a folder of its own.
var signIns = map[string]signIn{
	// Codex renews auth.json in place, through the link, and guards it with
	// the lock: every task must write the one file, since a used refresh
	// token is refused.
	"codex": {
		access: model.SandboxWrite,
		file:   "auth.json",
		links: map[string]string{
			".codex/auth.json": "auth.json",
			".codex/auth.lock": "auth.lock",
		},
		keep: []string{"auth.lock", "auth.json.lock"},
	},
	// Antigravity CLI writes a renewed token beside the old one and renames
	// it, which replaces the link in the task's home; the refresh token in
	// the folder stays good.
	"agy": {
		access: model.SandboxRead,
		file:   "antigravity-oauth-token",
		links: map[string]string{
			".gemini/antigravity-cli/antigravity-oauth-token": "antigravity-oauth-token",
		},
	},
}

// otherSignIns are the sign-in files of agents that keep theirs in the home.
var otherSignIns = map[string][]string{
	"claude":   {".claude/.credentials.json"},
	"opencode": {".local/share/opencode/auth.json"},
}

// SignInAccess is the access an agent's tasks need to its sign-in folder, ""
// for an agent whose sign-in cannot live apart from its home.
func SignInAccess(agent string) string { return signIns[agent].access }

// NoSignInError is a start of an agent whose sign-in folder, or home, holds
// no sign-in yet.
type NoSignInError struct {
	Agent string
	// Account is the added Claude account that has none, "" or "default" for
	// the home's own.
	Account string
	// DataDir is the runner's data directory, which the command must be
	// told; empty on the server's machine.
	DataDir string
}

// Command is what signs in, run on the machine in question.
func (e *NoSignInError) Command() string {
	cmd := "delta-agent container login " + e.Agent + " --sandbox"
	if e.added() {
		cmd += " --account " + e.Account
	}
	if e.DataDir != "" {
		cmd += " --data-dir " + e.DataDir
	}
	return cmd
}

func (e *NoSignInError) added() bool { return claudeAccountDir("/", e.Account) != "" }

func (e *NoSignInError) Error() string {
	who, tasks := e.Agent, "every sandboxed "+e.Agent+" task"
	if e.added() {
		who, tasks = "Claude account "+e.Account, "every sandboxed task on that account"
	}
	msg := fmt.Sprintf("%s has no sign-in for the sandbox on this machine yet: run `%s` there, which signs in once for %s", who, e.Command(), tasks)
	if e.Agent == "claude" {
		msg += "; or store an Anthropic API key for the account in Delta Agent (Settings › Subscriptions › Advanced), which also gives each task a home of its own"
	}
	return msg
}

// taskIDRE is a task id that is a folder name as it is.
var taskIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Root is the folder with the tasks' homes.
func Root(dataDir string) string { return filepath.Join(dataDir, RootName) }

// Confine has every path in a task's or an agent's home opened below that home
// (homefs.Confine). The server and the runner call it before they read or
// write one.
func Confine(dataDir string) {
	if dataDir != "" {
		homefs.Confine(Root(dataDir))
		homefs.Confine(filepath.Join(dataDir, AgentHomesName))
	}
}

// Dir is the home of a task, "" for an id that cannot name one.
func Dir(dataDir, taskID string) string {
	if dataDir == "" || !taskIDRE.MatchString(taskID) {
		return ""
	}
	return filepath.Join(Root(dataDir), taskID, homeName)
}

// PersonalDir is the copy of the person's files beside a task's home.
func PersonalDir(home string) string { return filepath.Join(filepath.Dir(home), personalName) }

// PasswdDir is where the passwd file that names home goes: beside a task's or
// an agent's home, else shared, the folder for the home every container shares.
func PasswdDir(home, shared string) string {
	if homefs.Confined(home) {
		return filepath.Join(filepath.Dir(home), etcName)
	}
	return shared
}

// SignInDir is an agent's sign-in folder, "" for an agent without one.
func SignInDir(dataDir, agent string) string {
	if _, ok := signIns[agent]; !ok || dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, SignInsName, agent, defaultAccount)
}

// SignedIn reports whether an agent's sign-in folder holds a sign-in. ok is
// false for an agent without a folder.
func SignedIn(dataDir, agent string) (signedIn, ok bool) {
	dir := SignInDir(dataDir, agent)
	if dir == "" {
		return false, false
	}
	info, err := os.Lstat(filepath.Join(dir, signIns[agent].file))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0, true
}

// Request is what Prepare makes a home from.
type Request struct {
	// DataDir is the machine's data directory, UserHome the home of the
	// person Delta Agent runs as there.
	DataDir  string
	UserHome string
	TaskID   string
	Agent    string
	// Account is the Claude account of the run, "" for another agent's.
	Account string
	Recipe  *model.SandboxRecipe
}

// Home is a task's home, ready for a start.
type Home struct {
	Dir string
	// Mounts are the home and the folders that go with it.
	Mounts []container.Mount
	// Skipped are the person's files that were left out, and why.
	Skipped []model.SandboxSkipped
}

// Prepare makes the home a run starts with, or brings the one its task has up
// to date: what the agent left there stays, and the sign-in is linked in
// afresh. The recipe says whether the home is the task's own or its agent's.
func Prepare(req Request) (Home, error) {
	switch req.Recipe.HomeShared() {
	case "":
	case model.SandboxSharedAgent:
		return prepareAgent(req)
	default:
		return Home{}, errors.New("the sandbox recipe gives the task neither a home of its own nor its agent's")
	}
	home := Dir(req.DataDir, req.TaskID)
	if home == "" {
		return Home{}, fmt.Errorf("task id %q cannot name a home folder", req.TaskID)
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		return Home{}, fmt.Errorf("create the task's home: %w", err)
	}
	Confine(req.DataDir)
	if err := container.EnsureHome(home); err != nil {
		return Home{}, err
	}
	if err := setSearch(home, req.Agent, req.Recipe.SearchOff()); err != nil {
		return Home{}, fmt.Errorf("the agent's web search in the task's home: %w", err)
	}
	if err := passFirstRun(home, req.Agent); err != nil {
		return Home{}, fmt.Errorf("the agent's first screens in the task's home: %w", err)
	}
	out := Home{Dir: home, Mounts: []container.Mount{{Source: home}}}
	// The copy of the person's files is made anew for every start.
	if err := removePersonal(home); err != nil {
		return Home{}, fmt.Errorf("the person's instructions and skills: %w", err)
	}
	folder := req.Recipe.Access(model.SandboxSignInFolder)
	if err := clearSignIns(home, req.Agent, folder != ""); err != nil {
		return Home{}, fmt.Errorf("the task's home: %w", err)
	}
	if folder != "" {
		s, ok := signIns[req.Agent]
		if !ok || s.access != folder {
			return Home{}, fmt.Errorf("the sandbox has no sign-in folder with access %q for %s", folder, req.Agent)
		}
		dir := SignInDir(req.DataDir, req.Agent)
		if err := checkSignInDir(dir, req.Agent); err != nil {
			return Home{}, err
		}
		if err := linkSignIn(home, dir, req.Agent); err != nil {
			return Home{}, fmt.Errorf("the task's home: %w", err)
		}
		out.Mounts = append(out.Mounts, container.Mount{Source: dir, ReadOnly: folder == model.SandboxRead})
	}
	if req.Recipe.Access(model.SandboxPersonal) != "" {
		skipped, err := preparePersonal(home, req.UserHome, req.Agent)
		if err != nil {
			return Home{}, fmt.Errorf("the person's instructions and skills: %w", err)
		}
		out.Skipped = skipped
		out.Mounts = append(out.Mounts, container.Mount{Source: PersonalDir(home), ReadOnly: true})
	}
	return out, nil
}

// clearSignIns removes the sign-in files that other agents of the task left
// in its home, and the agent's own link when the recipe has no folder for it.
func clearSignIns(home, agent string, folder bool) error {
	var files []string
	for kind, s := range signIns {
		if kind != agent || !folder {
			files = slices.AppendSeq(files, maps.Keys(s.links))
		}
	}
	for kind, own := range otherSignIns {
		if kind != agent {
			files = append(files, own...)
		}
	}
	for _, rel := range files {
		path := filepath.Join(home, filepath.FromSlash(rel))
		if _, err := homefs.Lstat(path); err != nil {
			// Not there, or behind a link out of the home, where the agent
			// finds nothing either.
			continue
		}
		if err := homefs.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

// checkSignInDir refuses a sign-in folder without a sign-in, and removes
// what does not belong there: a task of this agent may write in it, and must
// find nothing another left.
func checkSignInDir(dir, agent string) error {
	s := signIns[agent]
	r, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return &NoSignInError{Agent: agent}
	}
	if err != nil {
		return fmt.Errorf("the sign-in folder: %w", err)
	}
	defer r.Close()
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return fmt.Errorf("the sign-in folder: %w", err)
	}
	for _, e := range entries {
		if e.Type().IsRegular() && (e.Name() == s.file || slices.Contains(s.keep, e.Name())) {
			continue
		}
		if e.Name() == s.file {
			return fmt.Errorf("the sign-in of %s in %s is not a file: remove it and sign in again with `delta-agent container login %s --sandbox`", agent, dir, agent)
		}
		if err := r.RemoveAll(e.Name()); err != nil {
			return fmt.Errorf("the sign-in folder: %w", err)
		}
	}
	if info, err := r.Lstat(s.file); err != nil || info.Size() == 0 {
		return &NoSignInError{Agent: agent}
	}
	return nil
}

// linkSignIn makes the links from a home into the sign-in folder dir.
func linkSignIn(home, dir, agent string) error {
	for rel, file := range signIns[agent].links {
		if err := link(home, filepath.FromSlash(rel), filepath.Join(dir, file)); err != nil {
			return err
		}
	}
	return nil
}

// link puts a link to target at rel in home, in the place of whatever is
// there.
func link(home, rel, target string) error {
	if err := ensureDir(home, filepath.Dir(rel)); err != nil {
		return err
	}
	path := filepath.Join(home, rel)
	if err := homefs.RemoveAll(path); err != nil {
		return err
	}
	return homefs.Symlink(target, path)
}

// ensureDir makes the folder rel in home. A link or a file on the way, which
// the agent can have put there, is replaced.
func ensureDir(home, rel string) error {
	if rel == "." {
		return nil
	}
	if err := ensureDir(home, filepath.Dir(rel)); err != nil {
		return err
	}
	path := filepath.Join(home, rel)
	info, err := homefs.Lstat(path)
	if err == nil && info.IsDir() {
		return nil
	}
	if err == nil {
		if err := homefs.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return homefs.MkdirAll(path, 0o700)
}
