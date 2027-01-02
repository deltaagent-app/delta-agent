package orchestrator

import (
	"bytes"
	"context"
	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
)

// An agent that runs as the operator's own account inherits everything that
// account can do: docker, sudo, WSL interop to Windows. Any of those makes it
// root, and root reads the server's opened secrets key from memory. With
// [agent_user] set, the run wrapper (see taskscope.go) starts the agent
// through `sudo -u <agent user>` instead, so the agent and every process it
// starts hold only the rights of a dedicated account.
//
// That account reaches only what Delta Agent grants it per run: POSIX ACLs give
// it read/write on the workspace and the repository's git directory, and
// traverse-only (--x) on each directory above them. Default ACLs make files
// either side creates usable by the other. The server reads the agent's own
// transcripts through a view of its home (a bindfs mount that presents the
// agent's files as the server user's), because Claude and Codex write their
// logs owner-only.
//
// The start fails closed: when the agent user is configured but cannot be
// used, the task fails with the reason instead of running as the operator.

// agentUserLookup and agentLookPath are seams for tests.
var (
	agentUserLookup = user.Lookup
	agentLookPath   = exec.LookPath
	// agentCommand runs a helper (setfacl, getfacl, git) and returns its
	// combined output.
	agentCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return out.Bytes(), err
	}
)

// agentHomeViewCheck is checkAgentHomeView behind a variable: a test cannot
// mount the view.
var agentHomeViewCheck = checkAgentHomeView

// agentAccessTimeout bounds the ACL work of one start. A first grant on a
// large checkout walks every file once.
const agentAccessTimeout = 5 * time.Minute

// envPlatformAgentEnv names, in the pane's environment, the variables the
// wrapper hands across sudo to the agent user. sudo resets the environment,
// so anything the agent needs must be listed.
const envPlatformAgentEnv = "DELTA_AGENT_AGENT_ENV"

// agentKeepEnv are the terminal and locale variables a TUI needs on top of
// the run's own environment.
var agentKeepEnv = []string{
	"TERM", "COLORTERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION",
	"LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_MESSAGES",
	"NO_COLOR", "FORCE_COLOR",
}

// agentIdentity is the resolved [agent_user].
type agentIdentity struct {
	Name string
	UID  int
	GID  int
	// Home is the agent's real home directory, as the agent sees it.
	Home string
	// View is where the server reads that home.
	View string
	// Sudo is the sudo binary the wrapper runs.
	Sudo string
	// Operator is the uid Delta Agent runs as on the agent's machine: the
	// server's, or the runner's.
	Operator int
}

// operator is the uid Delta Agent runs as beside id: id.Operator, or this
// process's for an identity made without it.
func (id *agentIdentity) operator() int {
	if id.Operator != 0 {
		return id.Operator
	}
	return os.Getuid()
}

// agentUser returns the configured agent identity on this machine, nil
// when agents run as the server's own user, or an error when the account is
// configured but not usable. An error must fail the start.
func (o *Orchestrator) agentUser() (*agentIdentity, error) {
	return o.agentUserOn(context.Background(), o.localHost())
}

// agentUserOn is agentUser on the machine h: the account of [agent_user]
// name there, read through that machine's view of its home (on a runner,
// the view under the runner's data directory when home_view is the
// default).
func (o *Orchestrator) agentUserOn(ctx context.Context, h *host) (*agentIdentity, error) {
	au := o.conf().AgentUser
	if !au.Enabled() {
		return nil, nil
	}
	u, err := h.lookupUser(ctx, au.Name)
	if err != nil {
		return nil, fmt.Errorf("agent user %q: %w (run delta-agent agent-user setup)", au.Name, err)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("agent user %q has no numeric uid/gid", au.Name)
	}
	if uid == 0 {
		return nil, fmt.Errorf("agent user %q is root", au.Name)
	}
	if uid == h.uid() {
		if h.remote() {
			return nil, fmt.Errorf("agent user %q is the runner's own user", au.Name)
		}
		return nil, fmt.Errorf("agent user %q is the server's own user", au.Name)
	}
	if strings.TrimSpace(u.HomeDir) == "" {
		return nil, fmt.Errorf("agent user %q has no home directory", au.Name)
	}
	sudo, err := h.lookPath(ctx, "sudo", agentLookPath)
	if err != nil {
		return nil, fmt.Errorf("agent user %q: sudo not found", au.Name)
	}
	return &agentIdentity{
		Name: au.Name, UID: uid, GID: gid,
		Home: filepath.Clean(u.HomeDir), View: h.rebase(au.HomeView), Sudo: sudo,
		Operator: h.uid(),
	}, nil
}

// agentReadHome is the home directory the server reads an agent's own files
// (transcripts, sessions) from: the view of the agent user's home, the
// container home when agents run in containers (mounted at the same path
// there), or the server's own home when agents run as the server's user.
// Empty means the process home.
func (o *Orchestrator) agentReadHome() string {
	return config.AgentReadHome(*o.conf())
}

// claudeReadConfigDir is the Claude config directory the server reads a
// task's transcripts from. A separate agent user or container keeps them in its
// own ~/.claude, whichever account a run is on: an account's folder there links
// to the same projects (claude_home_accounts.go).
func (o *Orchestrator) claudeReadConfigDir(configDir string) string {
	if home := o.agentReadHome(); home != "" {
		return filepath.Join(home, ".claude")
	}
	if dir := strings.TrimSpace(configDir); dir != "" {
		return dir
	}
	return defaultClaudeConfigDir()
}

// agentEnvList is the DELTA_AGENT_AGENT_ENV value for env: its names, sorted,
// without PATH (the agent's login shell sets its own) and without a
// CLAUDE_CONFIG_DIR of the operator's (the agent user has its own config); the
// folder an account has in the agent's own home goes along.
func agentEnvList(env map[string]string) string {
	names := make([]string, 0, len(env))
	for k, v := range env {
		if k == "PATH" || (k == claudeConfigDirEnvName && !inClaudeHomeAccounts(v)) || k == envPlatformAgentEnv || !envNameOK(k) {
			continue
		}
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// envNameOK keeps a name sudo's --preserve-env list and sh can carry.
func envNameOK(k string) bool {
	if k == "" || (k[0] >= '0' && k[0] <= '9') {
		return false
	}
	for _, r := range k {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// agentLaunchSnippet is the shell command (without "exec ") the wrapper uses
// to start binary as the agent user. sudo -n never prompts: a missing rule
// fails the start visibly in the pane. -H gives the agent its own HOME, and a
// login shell gives it its own PATH, so the agent's own install of the CLI
// runs. The keep list is built at run time from DELTA_AGENT_AGENT_ENV and the
// HERDR_* variables herdr put in the pane.
func agentLaunchSnippet(id *agentIdentity, binary string) string {
	var b strings.Builder
	b.WriteString(shellQuote(id.Sudo))
	b.WriteString(" -n -u " + shellQuote(id.Name) + " -H")
	b.WriteString(" \"--preserve-env=$platform_keep\" -- /bin/sh -lc 'exec \"$0\" \"$@\"' ")
	b.WriteString(shellQuote(binary))
	return b.String()
}

// agentKeepPrelude computes $platform_keep in the wrapper.
func agentKeepPrelude() string {
	var b strings.Builder
	b.WriteString("platform_keep=" + shellQuote(strings.Join(agentKeepEnv, ",")) + "\n")
	b.WriteString("case \"${" + envPlatformAgentEnv + ":-}\" in\n")
	b.WriteString("  ''|*[!A-Za-z0-9_,]*) ;;\n")
	b.WriteString("  *) platform_keep=\"$platform_keep,$" + envPlatformAgentEnv + "\";;\n")
	b.WriteString("esac\n")
	b.WriteString("for platform_v in $(env | sed -n 's/^\\(HERDR_[A-Za-z0-9_]*\\)=.*/\\1/p'); do\n")
	b.WriteString("  platform_keep=\"$platform_keep,$platform_v\"\n")
	b.WriteString("done\n")
	return b.String()
}

// agentBinaryName is what the agent user runs: an absolute configured binary
// as is, otherwise the bare name its login PATH resolves.
func agentBinaryName(binary string) string {
	if filepath.IsAbs(binary) {
		return binary
	}
	return filepath.Base(binary)
}

// checkAgentHomeView proves the view of the agent's home is mounted: a
// directory on another device than its parent. Without it the server cannot
// read the agent's transcripts.
func checkAgentHomeView(view string) error {
	info, err := os.Stat(view)
	if err != nil {
		return fmt.Errorf("agent home view %s: %w (run delta-agent agent-user setup)", view, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("agent home view %s is not a directory", view)
	}
	parent, err := os.Stat(filepath.Dir(view))
	if err != nil {
		return fmt.Errorf("agent home view %s: %w", view, err)
	}
	if sameDevice(info, parent) {
		return fmt.Errorf("agent home view %s is not mounted (start delta-agent-home.service)", view)
	}
	return nil
}

// prepareAgentAccess grants the agent user what one run needs: read/write on
// the workspace and the repository's git directory, and traverse on every
// directory above them, on the machine h the agent runs on. It is idempotent
// and cheap once granted; the first grant on a checkout walks it once. A run
// also needs the view of the agent's home, to read its transcripts.
func (o *Orchestrator) prepareAgentAccess(ctx context.Context, h *host, id *agentIdentity, cwd string) error {
	if id == nil {
		return nil
	}
	if err := agentACLTools(ctx, h); err != nil {
		return err
	}
	if h.remote() {
		if err := hostHomeViewCheck(ctx, h, id.View); err != nil {
			return err
		}
	} else if err := agentHomeViewCheck(id.View); err != nil {
		return err
	}
	return o.grantAgentWorkspace(ctx, h, id, cwd)
}

// hostHomeViewCheck is checkAgentHomeView on the machine h.
func hostHomeViewCheck(ctx context.Context, h *host, view string) error {
	st, err := h.stat(ctx, view)
	switch {
	case err != nil:
		return fmt.Errorf("agent home view %s: %w", view, err)
	case !st.exists:
		return fmt.Errorf("agent home view %s does not exist (run delta-agent agent-user setup)", view)
	case !st.isDir():
		return fmt.Errorf("agent home view %s is not a directory", view)
	}
	parent, err := h.stat(ctx, filepath.Dir(view))
	if err != nil {
		return fmt.Errorf("agent home view %s: %w", view, err)
	}
	if st.dev != 0 && st.dev == parent.dev {
		return fmt.Errorf("agent home view %s is not mounted (start delta-agent-home.service)", view)
	}
	return nil
}

// agentACLTools reports a missing setfacl or getfacl on the machine h.
func agentACLTools(ctx context.Context, h *host) error {
	if _, err := h.lookPath(ctx, "setfacl", agentLookPath); err != nil {
		return errors.New("setfacl not found: install the acl package")
	}
	if _, err := h.lookPath(ctx, "getfacl", agentLookPath); err != nil {
		return errors.New("getfacl not found: install the acl package")
	}
	return nil
}

// grantAgentWorkspace is prepareAgentAccess's grant: cwd and the
// repository's git directory read/write, the folders above them traverse,
// refused for a tree that holds Delta Agent's state. A project check run as the
// agent user gets the same grant (checkagent.go). The caller has checked
// agentACLTools.
func (o *Orchestrator) grantAgentWorkspace(ctx context.Context, h *host, id *agentIdentity, cwd string) error {
	ctx, cancel := context.WithTimeout(ctx, agentAccessTimeout)
	defer cancel()
	cwd = filepath.Clean(cwd)
	trees := []string{cwd}
	common, err := o.guardAgentRepository(ctx, h, cwd)
	if err != nil {
		return err
	}
	if common != "" && !within(common, h.resolve(ctx, cwd)) {
		trees = append(trees, common)
	}
	// setfacl -R would give the agent user read/write on delta-agent.db (and
	// its -wal/-shm) and the key, which is exactly what running agents as a
	// separate user is meant to prevent.
	if err := o.refuseStateExposureOn(ctx, h, "agent user "+id.Name, trees); err != nil {
		return err
	}
	for _, tree := range trees {
		if err := grantAgentTreeOn(ctx, h, id, tree); err != nil {
			return err
		}
	}
	// Delta Agent rewrites its exported guides on every start with owner-only
	// write bits; let the agent edit them like the rest of the checkout.
	if art := filepath.Join(cwd, artifactspkg.WorkDir); h.isDir(ctx, art) {
		if err := setfaclOn(ctx, h, "-R", "-m", agentTreeSpec(id), art); err != nil {
			return err
		}
	}
	for _, tree := range trees {
		if err := grantAgentTraverseOn(ctx, h, id, filepath.Dir(tree)); err != nil {
			return err
		}
	}
	return nil
}

// resolvePath is path made absolute with its symlinks resolved as far as
// they exist, so a link into the data directory is caught.
func resolvePath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	// A file not created yet (a fresh -wal): resolve its folder.
	if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(r, filepath.Base(abs))
	}
	return abs
}

// agentTreeSpec gives the agent user read/write and makes new entries usable
// by both the agent and the server's user. A default ACL also disables the
// creator's umask, so a directory either side makes stays writable to both.
func agentTreeSpec(id *agentIdentity) string {
	me := strconv.Itoa(id.operator())
	return "u:" + id.Name + ":rwX,d:u:" + id.Name + ":rwX,d:u:" + me + ":rwX"
}

// grantAgentTreeOn grants tree recursively on the machine h unless its root
// already carries the agent's default entry, which a previous grant left.
func grantAgentTreeOn(ctx context.Context, h *host, id *agentIdentity, tree string) error {
	acl, err := readACLOn(ctx, h, tree)
	if err != nil {
		return err
	}
	if e, ok := acl["default:user:"+id.Name]; ok && strings.Contains(e.perms, "rw") {
		if u, ok := acl["user:"+id.Name]; ok && strings.Contains(u.effective(), "rw") {
			return nil
		}
	}
	return setfaclOn(ctx, h, "-R", "-m", agentTreeSpec(id), tree)
}

// grantAgentTraverse is grantAgentTraverseOn on this machine.
func grantAgentTraverse(ctx context.Context, id *agentIdentity, dir string) error {
	return grantAgentTraverseOn(ctx, thisMachine, id, dir)
}

// grantAgentTraverseOn adds --x for the agent on dir and each parent the
// server's user owns, keeping any wider entry already there, on the machine
// h. A parent owned by someone else must already let others through.
func grantAgentTraverseOn(ctx context.Context, h *host, id *agentIdentity, dir string) error {
	me := id.operator()
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		info, err := h.stat(ctx, d)
		if err == nil && !info.exists {
			err = fmt.Errorf("stat %s: %w", d, fs.ErrNotExist)
		}
		if err != nil {
			return fmt.Errorf("grant agent access: %w", err)
		}
		uid, gid, owned := info.uid, info.gid, info.owned
		if owned && uid == me {
			acl, err := readACLOn(ctx, h, d)
			if err != nil {
				return err
			}
			perms := "--x"
			if e, ok := acl["user:"+id.Name]; ok {
				perms = e.perms
				if strings.Contains(e.effective(), "x") {
					perms = ""
				} else if !strings.Contains(perms, "x") {
					perms = perms[:2] + "x"
				}
			}
			if perms != "" {
				if err := setfaclOn(ctx, h, "-m", "u:"+id.Name+":"+perms, d); err != nil {
					return err
				}
			}
		} else if info.mode.Perm()&0o001 == 0 && (!owned || gid != id.GID || info.mode.Perm()&0o010 == 0) {
			return fmt.Errorf("agent user %s cannot pass through %s (not owned by the server's user)", id.Name, d)
		}
		if d == filepath.Dir(d) {
			return nil
		}
	}
}

// reclaimAgentWorktree lets the server's user remove a worktree the agent
// user worked in. The default ACL names the server's user with rwx on every
// folder the agent creates, but the ACL mask caps that entry at the group bits
// of the mode the creating tool asked for: a folder made with 0755 (common in
// Go tools) leaves the server r-x and one made with 0700 leaves it nothing, so
// git stops removing the worktree at the first entry inside such a folder.
// Before the removal, the agent grants the server's user rwx on every folder
// it owns in the checkout and in the worktree's private git directory, which
// also recomputes each mask. It does nothing when agents run as the server's
// user.
func (o *Orchestrator) reclaimAgentWorktree(ctx context.Context, path string) error {
	id, err := o.agentUser()
	if err != nil || id == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, agentAccessTimeout)
	defer cancel()
	path = filepath.Clean(path)
	trees := []string{path}
	if dir := worktreeGitDir(ctx, path); dir != "" {
		trees = append(trees, dir)
	}
	var errs []error
	for _, tree := range trees {
		if err := reclaimAgentTree(ctx, id, tree); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// reclaimAgentTree runs, as the agent user, setfacl on every folder under
// tree that the agent owns, adding rwx for the server's user. A tree whose
// root carries no entry for the agent was never granted to it, so the agent
// created nothing there.
func reclaimAgentTree(ctx context.Context, id *agentIdentity, tree string) error {
	if !filepath.IsAbs(tree) || !isDir(tree) {
		return nil
	}
	acl, err := readACL(ctx, tree)
	if err != nil {
		return err
	}
	if _, ok := acl["user:"+id.Name]; !ok {
		return nil
	}
	find, err := agentLookPath("find")
	if err != nil {
		return errors.New("find not found")
	}
	setfaclBin, err := agentLookPath("setfacl")
	if err != nil {
		return errors.New("setfacl not found: install the acl package")
	}
	// sudo keeps the server's working directory, which the agent usually
	// cannot enter, and GNU find then gives up before it walks the tree.
	out, err := agentCommand(ctx, id.Sudo, "-n", "-u", id.Name, "--",
		"/bin/sh", "-c", `cd / && exec "$0" "$@"`, find, tree,
		"-user", id.Name, "-type", "d",
		"-exec", setfaclBin, "-m", "u:"+strconv.Itoa(os.Getuid())+":rwx", "{}", "+")
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 500 {
			msg = msg[:500] + "…"
		}
		return fmt.Errorf("agent user %s: grant the server's user its folders in %s: %v: %s", id.Name, tree, err, msg)
	}
	return nil
}

// worktreeGitDir is the private git directory of the linked worktree at
// path (<common dir>/worktrees/<name>), which removing the worktree deletes
// too. It is "" for a main checkout, a folder outside git, or a git
// directory inside path.
func worktreeGitDir(ctx context.Context, path string) string {
	out, err := agentCommand(ctx, "git", "-C", path, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return ""
	}
	dir, common := filepath.Clean(strings.TrimSpace(lines[0])), filepath.Clean(strings.TrimSpace(lines[1]))
	if !filepath.IsAbs(dir) || dir == common || within(dir, path) {
		return ""
	}
	return dir
}

type aclEntry struct {
	perms string
	eff   string
}

// effective is the entry's permission after the mask.
func (e aclEntry) effective() string {
	if e.eff != "" {
		return e.eff
	}
	return e.perms
}

// readACL parses `getfacl` output for path into tag:qualifier → entry.
func readACL(ctx context.Context, path string) (map[string]aclEntry, error) {
	return readACLOn(ctx, thisMachine, path)
}

// readACLOn is readACL on the machine h.
func readACLOn(ctx context.Context, h *host, path string) (map[string]aclEntry, error) {
	out, err := h.combined(ctx, "getfacl", "-cp", "--", path)
	if err != nil {
		return nil, fmt.Errorf("getfacl %s: %v: %s", path, err, strings.TrimSpace(string(out)))
	}
	return parseACL(string(out)), nil
}

func parseACL(out string) map[string]aclEntry {
	acl := map[string]aclEntry{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var e aclEntry
		if i := strings.Index(line, "#effective:"); i >= 0 {
			e.eff = strings.TrimSpace(line[i+len("#effective:"):])
			line = strings.TrimSpace(line[:i])
		}
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue
		}
		e.perms = line[i+1:]
		acl[line[:i]] = e
	}
	return acl
}

func setfacl(ctx context.Context, args ...string) error {
	return setfaclOn(ctx, thisMachine, args...)
}

// setfaclOn runs setfacl on the machine h.
func setfaclOn(ctx context.Context, h *host, args ...string) error {
	out, err := h.combined(ctx, "setfacl", args...)
	if err != nil {
		return fmt.Errorf("setfacl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// gitCommonDirOn is the repository's shared git directory for cwd on the
// machine h, or "".
func gitCommonDirOn(ctx context.Context, h *host, cwd string) string {
	out, err := h.combined(ctx, "git", "-C", cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Clean(dir)
}

// within reports whether path is root or below it.
func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
