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

// setting is one value of Git's configuration and the file it comes from.
type setting struct {
	file, key, value string
}

// listConfig reads the whole configuration of the repository env names,
// included files too. Listing runs nothing.
func listConfig(ctx context.Context, gitDir string, env []string) ([]setting, error) {
	cmd := exec.CommandContext(ctx, "git", "config", "--list", "--show-origin", "--includes", "-z")
	cmd.Dir = gitDir
	cmd.Env = append(append(os.Environ(), env...), "GIT_PAGER=cat")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := childproc.Run(cmd); err != nil {
		return nil, fmt.Errorf("git config: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	parts := strings.Split(out.String(), "\x00")
	var all []setting
	for i := 0; i+1 < len(parts); i += 2 {
		key, value, _ := strings.Cut(parts[i+1], "\n")
		s := setting{key: key, value: value}
		if file, ok := strings.CutPrefix(parts[i], "file:"); ok {
			if !filepath.IsAbs(file) {
				file = filepath.Join(gitDir, file)
			}
			s.file = realPath(file)
		}
		all = append(all, s)
	}
	return all, nil
}

// hook is a program Git may start, by the name Git knows it under.
type hook struct {
	name, path string
}

// audit refuses configuration that an isolated agent could have written and
// that names something to run, and returns the hooks that may run. With full
// every file of the repository counts as the agent's.
func audit(ctx context.Context, r *repository, env []string, full bool) ([]hook, error) {
	hooks, err := auditOnce(ctx, r, env, full)
	if !errors.Is(err, ErrChanged) {
		return hooks, err
	}
	// The person deletes the record to accept the configuration as it is.
	c := registry.sharedAt(r.common)
	if c == nil {
		return nil, err
	}
	if _, statErr := os.Stat(c.file()); !errors.Is(statErr, fs.ErrNotExist) {
		return nil, err
	}
	next := *c
	now, baseErr := baseline(ctx, r, nil)
	if baseErr != nil {
		return nil, baseErr
	}
	next.Accepted = now
	if writeErr := writeRecord(next.file(), record{Shared: &next}); writeErr != nil {
		return nil, writeErr
	}
	registry.putShared(&next)
	return auditOnce(ctx, r, env, full)
}

func auditOnce(ctx context.Context, r *repository, env []string, full bool) ([]hook, error) {
	settings, err := listConfig(ctx, r.gitDir, env)
	if err != nil {
		return nil, err
	}
	c := registry.sharedAt(r.common)
	var accepted []string
	record := ""
	if c != nil {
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
		if s.file == "" || !byAgent(s.file) || harmless(s.key, s.value) || namesRemote(s, settings) || slices.Contains(accepted, s.digest()) {
			continue
		}
		return nil, changed(r.top, fmt.Sprintf("%s in %s may run a program and was not set before its task started", s.key, s.file), record)
	}
	all, err := activeHooks(r, settings)
	if err != nil {
		return nil, err
	}
	var hooks []hook
	for _, h := range all {
		if byAgent(realPath(h.path)) && !h.allowed(r, accepted) {
			warnSkipped(h.path)
			continue
		}
		hooks = append(hooks, h)
	}
	return hooks, nil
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
	env := []string{"GIT_DIR=" + r.gitDir, "GIT_COMMON_DIR=" + r.common}
	if !r.bare {
		env = append(env, "GIT_WORK_TREE="+r.top)
	}
	settings, err := listConfig(ctx, r.gitDir, env)
	if err != nil {
		return nil, err
	}
	var out []string
	take := func(path, digest string) {
		if old != nil && registry.agentWrites(path) && !slices.Contains(old.Accepted, digest) &&
			path != filepath.Join(r.common, "config") && !within(path, filepath.Join(r.common, "hooks")) {
			return
		}
		out = append(out, digest)
	}
	for _, s := range settings {
		if s.file != "" && !harmless(s.key, s.value) && !namesRemote(s, settings) {
			take(s.file, s.digest())
		}
	}
	hooks, err := activeHooks(r, settings)
	if err != nil {
		return nil, err
	}
	for _, h := range hooks {
		if d := h.digest(); d != "" {
			take(realPath(h.path), d)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (s setting) digest() string { return digest("config", s.key, s.value) }

// digest is the hook's name and content, "" when it cannot be read.
func (h hook) digest() string {
	b, err := os.ReadFile(h.path)
	if err != nil {
		return ""
	}
	return digest("hook", h.name, string(b))
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// allowed reports whether a hook the agent can write may run after all: one
// in the repository's own hooks folder that was there before, or Git LFS's. A
// hook in the work tree changes with every commit, so it never may.
func (h hook) allowed(r *repository, accepted []string) bool {
	if !within(realPath(h.path), filepath.Join(r.common, "hooks")) {
		return false
	}
	b, err := os.ReadFile(h.path)
	if err != nil {
		return false
	}
	return lfsHook(h.name, string(b)) || slices.Contains(accepted, digest("hook", h.name, string(b)))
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
		out = append(out, hook{e.Name(), path})
	}
	return out, nil
}

// hookStart begins every wrapper. The variables that pin the repository would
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
	id := make([]string, 0, 2*len(hooks))
	for _, h := range hooks {
		id = append(id, h.name, h.path)
	}
	dir := filepath.Join(store, "hooks", digest(id...)[:16])
	for _, h := range hooks {
		script := hookStart + "exec '" + strings.ReplaceAll(h.path, "'", `'\''`) + "' \"$@\"\n"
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
