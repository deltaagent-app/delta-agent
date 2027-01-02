package gitguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"deltaagent.app/delta-agent/internal/childproc"
)

// setting is one value of Git's configuration, and the scope and the file it
// comes from. bare means that it has no value at all, which Git reads as true.
type setting struct {
	scope, file, key, value string
	bare                    bool
}

// ofRepository reports whether the repository's own configuration sets s, or a
// file which that includes.
func (s setting) ofRepository() bool { return s.scope == "local" || s.scope == "worktree" }

// listConfig reads the whole configuration of r, included files too. Listing
// runs nothing.
func listConfig(ctx context.Context, r *repository) ([]setting, error) {
	cmd := exec.CommandContext(ctx, "git", "config", "--list", "--show-scope", "--show-origin", "--includes", "-z")
	cmd.Dir = r.gitDir
	cmd.Env = append(append(os.Environ(), r.env(r.common)...), "GIT_PAGER=cat", "GIT_NO_LAZY_FETCH=1")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := childproc.Run(cmd); err != nil {
		return nil, fmt.Errorf("git config: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	parts := strings.Split(out.String(), "\x00")
	var all []setting
	for i := 0; i+2 < len(parts); i += 3 {
		key, value, valued := strings.Cut(parts[i+2], "\n")
		s := setting{scope: parts[i], key: key, value: value, bare: !valued}
		if file, ok := strings.CutPrefix(parts[i+1], "file:"); ok {
			if !filepath.IsAbs(file) {
				file = filepath.Join(r.gitDir, file)
			}
			s.file = realPath(file)
		}
		all = append(all, s)
	}
	return all, nil
}

// hook is a program Git may start, by the name Git knows it under. text is set
// for one that is run from a copy of it.
type hook struct {
	name, path, text string
}

// audited is what one command may use of a repository's configuration: the
// settings, the hooks that may run, and the names of the hooks in the
// configuration that may not.
type audited struct {
	settings []setting
	hooks    []hook
	skip     []string
}

// audit refuses configuration that an isolated agent could have written and
// that names something to run. With full every file of the repository counts
// as the agent's.
func audit(ctx context.Context, r *repository, full bool) (audited, error) {
	a, err := auditOnce(ctx, r, full)
	if !errors.Is(err, ErrChanged) {
		return a, err
	}
	// The person deletes the record to accept the configuration as it is.
	c := registry.sharedAt(r.common)
	if c == nil {
		return audited{}, err
	}
	if _, statErr := os.Stat(c.file()); !errors.Is(statErr, fs.ErrNotExist) {
		return audited{}, err
	}
	next := *c
	now, baseErr := baseline(ctx, r, nil)
	if baseErr != nil {
		return audited{}, baseErr
	}
	next.Accepted = now
	if writeErr := writeRecord(next.file(), record{Shared: &next}); writeErr != nil {
		return audited{}, writeErr
	}
	registry.putShared(&next)
	return auditOnce(ctx, r, full)
}

func auditOnce(ctx context.Context, r *repository, full bool) (audited, error) {
	// Looked up once: the agent can replace the folder in between.
	c, err := registry.sharedNow(r.common)
	if err != nil {
		return audited{}, err
	}
	settings, err := listConfig(ctx, r)
	if err != nil {
		return audited{}, err
	}
	var accepted []string
	record := ""
	if c == nil {
		full = true // nothing says that the agent cannot write it
	} else {
		accepted, record = c.Accepted, c.file()
		full = full || c.ConfigWritable || registry.inOtherWorkspace(r.common)
	}
	// What a container mounts read-only is the operator's, wherever it lies.
	protected := func(path string) bool {
		return !full && (path == filepath.Join(r.common, "config") || within(path, filepath.Join(r.common, "hooks")))
	}
	byAgent := func(path string) bool {
		return !protected(path) && (registry.agentWrites(path) || full && within(path, r.common))
	}
	for _, s := range settings {
		if s.file == "" || !byAgent(s.file) || harmless(s.key, s.value) || namesRemote(s, settings) {
			continue
		}
		if !slices.Contains(accepted, s.digest()) {
			return audited{}, changed(r.top, fmt.Sprintf("%s in %s may run a program and was not set before its task started", s.key, s.file), record)
		}
		if word := s.agentFile(r.top); word != "" {
			return audited{}, fmt.Errorf("%w: %s: %s in %s runs %s, which an agent can change. Delta Agent runs no Git there. "+
				"Give the setting a program outside the folders of tasks", ErrChanged, r.top, s.key, s.file, word)
		}
	}
	all, err := activeHooks(r, settings)
	if err != nil {
		return audited{}, err
	}
	a := audited{settings: settings}
	for _, h := range all {
		// Where the agent can write the whole Git folder no hook runs but Git
		// LFS's, whose command is always the same: most hooks run files of the
		// work tree, and the git that one starts looks for the repository
		// itself. Elsewhere that goes for the hooks the agent can write.
		if full || byAgent(realPath(h.path)) {
			b, err := os.ReadFile(h.path)
			if err != nil || !lfsHook(h.name, string(b)) {
				warnSkipped(h.path)
				continue
			}
			h.text = string(b)
		}
		a.hooks = append(a.hooks, h)
	}
	if full {
		for _, s := range settings {
			if name, ok := strings.CutPrefix(s.key, "hook."); ok && strings.HasSuffix(name, ".command") {
				a.skip = append(a.skip, strings.TrimSuffix(name, ".command"))
				warnSkipped(s.key)
			}
		}
	}
	return a, nil
}

// commandKeys are the last part of the keys whose value is a command that the
// server's Git may start.
var commandKeys = strings.Fields(`clean smudge process textconv command external driver helper program defaultkeycommand
	sshcommand askpass gitproxy uploadpack receivepack alternaterefscommand`)

// agentFile is the word of a command that names a file an agent can write, ""
// when there is none: one in an agent's folder, or a relative one, which Git
// looks for in the work tree. What the program itself goes on to run is not
// known here.
func (s setting) agentFile(top string) string {
	if strings.HasPrefix(s.key, "hook.") || !slices.Contains(commandKeys, s.key[strings.LastIndexByte(s.key, '.')+1:]) {
		return ""
	}
	if strings.Contains(s.value, "$(") || strings.Contains(s.value, "`") {
		return "the output of another command"
	}
	for _, word := range strings.FieldsFunc(s.value, func(c rune) bool { return strings.ContainsRune(" \t\n\"'`;|&<>()=", c) }) {
		path := strings.TrimPrefix(word, "!")
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, rest)
			}
		}
		if filepath.IsAbs(path) {
			if registry.agentWrites(filepath.Clean(path)) || registry.agentWrites(realPath(path)) {
				return word
			}
			continue
		}
		if strings.Contains(path, "/") && !strings.Contains(path, "://") {
			return word
		}
		if info, err := os.Stat(filepath.Join(top, path)); path != "" && err == nil && info.Mode().IsRegular() {
			return word
		}
	}
	return ""
}

var skipped sync.Map

// warnSkipped says once per process that a hook was left out.
func warnSkipped(path string) {
	if _, seen := skipped.LoadOrStore(path, true); !seen {
		slog.Warn("git guard: a hook that an isolated agent can write is not run", "hook", path)
	}
}

// baseline are the digests of what names a program in r now. With old set
// only what old does not let an agent write, or had accepted, is taken.
func baseline(ctx context.Context, r *repository, old *shared) ([]string, error) {
	settings, err := listConfig(ctx, r)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range settings {
		if s.file == "" || harmless(s.key, s.value) || namesRemote(s, settings) {
			continue
		}
		if old != nil && registry.agentWrites(s.file) && !slices.Contains(old.Accepted, s.digest()) &&
			s.file != filepath.Join(r.common, "config") {
			continue
		}
		out = append(out, s.digest())
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (s setting) digest() string { return digest("config", s.key, s.value) }

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// lfsGuard is the line of a Git LFS hook that stops without git-lfs: it only
// prints a message.
var lfsGuard = regexp.MustCompile(`^command -v git-lfs >/dev/null 2>&1 \|\| \{ (echo|printf) >&2( "(\\n|[^"$\\\x60])*")+; exit 2; \}$`)

// lfsHook reports whether text is the hook `git lfs install` writes.
func lfsHook(name, text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return len(lines) == 3 && lines[0] == "#!/bin/sh" && lfsGuard.MatchString(lines[1]) &&
		lines[2] == `git lfs `+name+` "$@"`
}

var hookName = regexp.MustCompile(`^[a-z0-9-]+$`)

// activeHooks are the hooks Git would run in r under settings.
func activeHooks(r *repository, settings []setting) ([]hook, error) {
	dir := filepath.Join(r.common, "hooks")
	for _, s := range settings {
		if s.key != "core.hookspath" || s.value == "" {
			continue
		}
		dir = s.value
		if rest, ok := strings.CutPrefix(dir, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			dir = filepath.Join(home, rest)
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(r.top, dir)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		// No hooks folder, or one that Git could not use either.
		return nil, nil
	}
	var out []hook
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 || !hookName.MatchString(e.Name()) {
			continue
		}
		out = append(out, hook{name: e.Name(), path: path})
	}
	return out, nil
}

// hookStart begins the wrapper of a hook that no agent can change. The variables that pin the repository would
// otherwise reach the hook: one that runs tests making repositories of their
// own would then work on this one. Of the configuration on the command line
// only the hooks folder is taken out; the rest may be what the hook needs,
// such as the address of a push.
const hookStart = `#!/bin/sh
unset GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE
if [ -n "$GIT_CONFIG_PARAMETERS" ]; then
	GIT_CONFIG_PARAMETERS=$(printf '%s' "$GIT_CONFIG_PARAMETERS" |
		sed -e "s/'core\\.hooks[Pp]ath'='[^']*' *//g" -e "s/'core\\.hooks[Pp]ath=[^']*' *//g")
	export GIT_CONFIG_PARAMETERS
fi
`

// wrapHooks returns a hooks folder in store that starts hooks.
func wrapHooks(store string, hooks []hook) (string, error) {
	if len(hooks) == 0 {
		return os.DevNull, nil
	}
	id := make([]string, 0, 3*len(hooks))
	for _, h := range hooks {
		id = append(id, h.name, h.path, h.text)
	}
	dir := filepath.Join(store, "hooks", digest(id...)[:16])
	for _, h := range hooks {
		script := hookStart + "exec '" + strings.ReplaceAll(h.path, "'", `'\''`) + "' \"$@\"\n"
		if h.text != "" {
			// The file may have changed since it was read. git-lfs keeps the
			// variables: it has to work on the repository this git does.
			script = h.text
		}
		path := filepath.Join(dir, h.name)
		if b, err := os.ReadFile(path); err == nil && string(b) == script {
			continue
		}
		if err := writeFile(path, []byte(script), 0o700); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// worktreeConfig reports whether the config file turns on a config file per
// checkout.
func worktreeConfig(ctx context.Context, file string) bool {
	cmd := exec.CommandContext(ctx, "git", "config", "--file", file, "--type=bool", "--get", "extensions.worktreeConfig")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// harmlessKeys name nothing to run, whatever their value. A subsection is
// written as *. What is not listed is refused, so a key Git gains later is.
var harmlessKeys = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range strings.Fields(`
		core.repositoryformatversion core.filemode core.bare core.logallrefupdates core.ignorecase
		core.precomposeunicode core.symlinks core.autocrlf core.eol core.safecrlf core.sparsecheckout
		core.sparsecheckoutcone core.worktree core.abbrev core.quotepath core.longpaths core.untrackedcache
		core.sharedrepository core.compression core.commitgraph core.multipackindex core.checkstat core.trustctime
		core.protecthfs core.protectntfs core.whitespace core.commentchar core.fscache
		extensions.worktreeconfig extensions.objectformat extensions.refstorage extensions.relativeworktrees
		extensions.partialclone extensions.noop extensions.preciousobjects
		branch.*.merge branch.*.rebase branch.*.description
		branch.*.vscode-merge-base branch.*.github-pr-owner-number branch.*.github-pr-base-branch branch.*.gh-merge-base
		branch.autosetupmerge branch.autosetuprebase branch.sort
		remote.*.fetch remote.*.push remote.*.tagopt remote.*.prune remote.*.prunetags remote.*.mirror
		remote.*.gh-resolved remote.*.glab-resolved remote.*.promisor remote.*.partialclonefilter remote.*.skipdefaultupdate
		remote.*.skipfetchall
		user.name user.email user.useconfigonly author.name author.email committer.name committer.email
		pull.rebase pull.ff push.default push.autosetupremote push.followtags fetch.prune fetch.prunetags fetch.parallel
		merge.ff merge.conflictstyle merge.renames merge.stat merge.autostash rebase.autosquash rebase.autostash
		rerere.enabled rerere.autoupdate commit.gpgsign commit.verbose commit.status tag.gpgsign tag.sort
		diff.algorithm diff.renames diff.mnemonicprefix diff.noprefix diff.colormoved diff.context
		status.showuntrackedfiles status.short status.branch log.date log.decorate log.showsignature
		init.defaultbranch index.version index.threads index.sparse feature.manyfiles
		gc.auto gc.autodetach gc.pruneexpire gc.reflogexpire gc.reflogexpireunreachable gc.worktreepruneexpire
		maintenance.auto maintenance.strategy pack.threads pack.windowmemory
		lfs.repositoryformatversion lfs.*.access lfs.*.locksverify lfs.locksverify lfs.concurrenttransfers
		lfs.fetchinclude lfs.fetchexclude lfs.allowincompletepush lfs.activitytimeout
		submodule.active submodule.*.active submodule.recurse`) {
		m[k] = true
	}
	return m
}()

// namesRemote reports whether s names a remote to use that is the repository
// itself, one that is configured, or a server. Git takes any other value for
// the path of a repository on this machine.
func namesRemote(s setting, settings []setting) bool {
	if s.key != "remote.pushdefault" && !(strings.HasPrefix(s.key, "branch.") &&
		(strings.HasSuffix(s.key, ".remote") || strings.HasSuffix(s.key, ".pushremote"))) {
		return false
	}
	return s.value == "." || networkURL(s.value) || slices.ContainsFunc(settings, func(r setting) bool {
		return r.key == "remote."+s.value+".url"
	})
}

// harmless reports whether a setting cannot make Git run a program.
func harmless(key, value string) bool {
	if strings.HasPrefix(key, "color.") || strings.HasPrefix(key, "advice.") || strings.HasPrefix(key, "gui.") {
		return true
	}
	section, rest, ok := strings.Cut(key, ".")
	if !ok {
		return false
	}
	general, name := key, rest
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		name = rest[i+1:]
		general = section + ".*." + name
	}
	if harmlessKeys[general] {
		return true
	}
	switch general {
	case "remote.*.url", "remote.*.pushurl", "submodule.*.url":
		return networkURL(value)
	case "filter.*.clean", "filter.*.smudge", "filter.*.process", "filter.*.required":
		// What `git lfs install` writes.
		return rest == "lfs."+name && slices.Contains([]string{
			"true", "git-lfs clean -- %f", "git-lfs smudge -- %f", "git-lfs smudge --skip -- %f",
			"git-lfs filter-process", "git-lfs filter-process --skip",
		}, value)
	}
	return false
}

var scpURL = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?[A-Za-z0-9.-]{2,}:[^:]`)

// networkURL reports whether url names a server. A path would be a repository
// on this machine, whose own hooks a push runs here, and name:: starts a
// helper program.
func networkURL(url string) bool {
	if strings.Contains(url, "::") {
		return false
	}
	if scheme, _, ok := strings.Cut(url, "://"); ok {
		return slices.Contains([]string{"https", "http", "ssh", "git"}, scheme)
	}
	return scpURL.MatchString(url) && !strings.HasPrefix(url, "-")
}
