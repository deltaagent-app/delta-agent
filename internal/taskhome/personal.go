package taskhome

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
)

// The person's own instructions and skills, which an admin can bring into a
// project's sandbox. They are copied beside the task's home and mounted
// read-only, so the agent changes neither the copy nor the original, and the
// home gets a link to each. Only the files listed here are taken, never a
// whole settings folder: that is where the sign-ins are.

// personalFiles are an agent's instruction files and its folders with skills
// and the like, in the person's home. A folder's entries are linked one by
// one: the agent adds its own beside them.
type personalFiles struct{ files, dirs []string }

var personal = map[string]personalFiles{
	"claude": {
		files: []string{".claude/CLAUDE.md"},
		dirs:  []string{".claude/rules", ".claude/skills", ".claude/commands"},
	},
	"codex": {
		files: []string{".codex/AGENTS.md", ".codex/AGENTS.override.md"},
		dirs:  []string{".codex/skills", ".codex/prompts", ".agents/skills"},
	},
	"opencode": {
		files: []string{".config/opencode/AGENTS.md", ".claude/CLAUDE.md"},
		dirs: []string{".config/opencode/skill", ".config/opencode/skills", ".config/opencode/command",
			".config/opencode/commands", ".claude/skills", ".agents/skills"},
	},
	"agy": {
		files: []string{".gemini/GEMINI.md"},
		dirs:  []string{".gemini/config/skills", ".gemini/skills", ".agents/skills"},
	},
}

// What one copy takes. Variables for the tests.
var (
	maxPersonalFiles = 2000
	maxPersonalBytes = int64(32 << 20)
)

// maxPersonalDepth bounds the folders in a skill, and with them a link that
// leads to a folder above it.
const maxPersonalDepth = 12

// knownSignIns are the files in a person's home that hold a sign-in, which a
// hard link can give another name.
var knownSignIns = []string{
	".claude.json", ".claude/.credentials.json", ".codex/auth.json",
	".local/share/opencode/auth.json", ".local/share/opencode/opencode.db",
	".gemini/antigravity-cli/antigravity-oauth-token",
	".netrc", ".npmrc", ".git-credentials", ".config/gh/hosts.yml",
}

// maySignIn reports whether a file or folder of this name can hold a
// sign-in or another secret.
func maySignIn(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "auth.json", "auth.lock", ".credentials.json", "credentials", "credentials.json", "credentials.toml",
		"credentials.yaml", "credentials.yml", "secrets.json", "secrets.toml", "secrets.yaml", "secrets.yml",
		".claude.json", ".netrc", "_netrc", ".npmrc", ".pypirc", ".git-credentials", ".envrc", "hosts.yml",
		"token", "token.json", "token.txt", "tokens.json", "secret", "secrets", "secret.json",
		"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", ".git", ".ssh", ".aws", ".gnupg":
		return true
	}
	if name == ".env" || strings.HasPrefix(name, ".env.") || strings.Contains(name, "oauth") && strings.Contains(name, "token") {
		return true
	}
	switch filepath.Ext(name) {
	case ".pem", ".key", ".p12", ".pfx", ".kdbx", ".keystore", ".jks", ".env":
		return true
	}
	return false
}

// TakesPersonal reports whether an agent can be given the person's files.
func TakesPersonal(agent string) bool {
	_, ok := personal[agent]
	return ok
}

// personalCopy is one copy being made.
type personalCopy struct {
	// from is the person's home with its links resolved, to the copy.
	from, to string
	allowed  []string
	known    []fs.FileInfo
	files    int
	bytes    int64
	skipped  []model.SandboxSkipped
}

// preparePersonal copies the person's files for agent out of userHome to
// PersonalDir(home) and links them into home.
func preparePersonal(home, userHome, agent string) ([]model.SandboxSkipped, error) {
	to := PersonalDir(home)
	if err := homefs.MkdirAll(to, 0o700); err != nil {
		return nil, err
	}
	if userHome == "" {
		return nil, errors.New("the home of the person Delta Agent runs as is not known")
	}
	from, err := filepath.EvalSymlinks(userHome)
	if err != nil {
		return nil, err
	}
	p := personal[agent]
	c := &personalCopy{from: from, to: to}
	for _, rel := range append(append([]string(nil), p.files...), p.dirs...) {
		c.allowed = append(c.allowed, filepath.Join(from, filepath.FromSlash(rel)))
	}
	for _, rel := range knownSignIns {
		if info, err := os.Stat(filepath.Join(from, filepath.FromSlash(rel))); err == nil {
			c.known = append(c.known, info)
		}
	}
	for _, rel := range p.files {
		rel = filepath.FromSlash(rel)
		copied, err := c.take(filepath.Join(from, rel), rel, 0)
		if err != nil {
			return nil, err
		}
		if copied {
			if err := link(home, rel, filepath.Join(to, rel)); err != nil {
				return nil, err
			}
		}
	}
	for _, rel := range p.dirs {
		rel = filepath.FromSlash(rel)
		// A link here is refused like any other that leads out: only what
		// resolves into the folders taken is read.
		if !c.reachable(filepath.Join(from, rel), rel) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(from, rel))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Name() == ".system" {
				// Codex's own bundle, which it puts in every home.
				continue
			}
			entry := filepath.Join(rel, e.Name())
			copied, err := c.take(filepath.Join(from, entry), entry, 0)
			if err != nil {
				return nil, err
			}
			if copied {
				if err := link(home, entry, filepath.Join(to, entry)); err != nil {
					return nil, err
				}
			}
		}
	}
	return c.skipped, nil
}

func (c *personalCopy) skip(rel, reason string) {
	c.skipped = append(c.skipped, model.SandboxSkipped{Path: filepath.ToSlash(rel), Reason: reason})
}

// reachable reports whether path is there and, with its links resolved, still
// in the folders taken; one that leads out is noted as skipped.
func (c *personalCopy) reachable(path, rel string) bool {
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, lerr := os.Lstat(path); lerr == nil {
			c.skip(rel, model.SandboxSkipLink)
		}
		return false
	}
	if err != nil {
		c.skip(rel, model.SandboxSkipLink)
		return false
	}
	for _, root := range c.allowed {
		if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
			continue
		}
		// The name it really has counts as much as the link's.
		for _, part := range strings.Split(strings.TrimPrefix(real, root), string(filepath.Separator)) {
			if maySignIn(part) {
				c.skip(rel, model.SandboxSkipSignIn)
				return false
			}
		}
		return true
	}
	c.skip(rel, model.SandboxSkipLink)
	return false
}

// take copies the file or folder path, known in the home as rel. It reports
// whether there is anything to link to.
func (c *personalCopy) take(path, rel string, depth int) (bool, error) {
	if maySignIn(filepath.Base(rel)) {
		c.skip(rel, model.SandboxSkipSignIn)
		return false, nil
	}
	if !c.reachable(path, rel) {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, nil
	}
	for _, known := range c.known {
		if os.SameFile(info, known) {
			c.skip(rel, model.SandboxSkipSignIn)
			return false, nil
		}
	}
	switch {
	case info.IsDir():
		// Folders count as files do: a link back up multiplies them.
		if depth == maxPersonalDepth || c.files >= maxPersonalFiles {
			c.skip(rel, model.SandboxSkipSize)
			return false, nil
		}
		c.files++
		entries, err := os.ReadDir(path)
		if err != nil {
			c.skip(rel, model.SandboxSkipKind)
			return false, nil
		}
		if err := homefs.MkdirAll(filepath.Join(c.to, rel), 0o700); err != nil {
			return false, err
		}
		for _, e := range entries {
			if _, err := c.take(filepath.Join(path, e.Name()), filepath.Join(rel, e.Name()), depth+1); err != nil {
				return false, err
			}
		}
		return true, nil
	case !info.Mode().IsRegular():
		c.skip(rel, model.SandboxSkipKind)
		return false, nil
	}
	if c.files >= maxPersonalFiles || c.bytes+info.Size() > maxPersonalBytes {
		c.skip(rel, model.SandboxSkipSize)
		return false, nil
	}
	return c.copyFile(path, rel, info)
}

// copyFile copies a file that passed take's checks.
func (c *personalCopy) copyFile(path, rel string, info fs.FileInfo) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		c.skip(rel, model.SandboxSkipKind)
		return false, nil
	}
	defer f.Close()
	// What was opened must be what was looked at.
	if opened, err := f.Stat(); err != nil || !os.SameFile(opened, info) {
		c.skip(rel, model.SandboxSkipLink)
		return false, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPersonalBytes-c.bytes+1))
	if err != nil {
		c.skip(rel, model.SandboxSkipKind)
		return false, nil
	}
	if c.bytes+int64(len(data)) > maxPersonalBytes {
		c.skip(rel, model.SandboxSkipSize)
		return false, nil
	}
	c.files++
	c.bytes += int64(len(data))
	to := filepath.Join(c.to, rel)
	if err := homefs.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return false, err
	}
	return true, homefs.WriteFile(to, data, 0o600|info.Mode().Perm()&0o100)
}

// removePersonal removes the copy beside home and the links to it, those of a
// former agent of the task too.
func removePersonal(home string) error {
	to := PersonalDir(home)
	unlink := func(rel string) error {
		path := filepath.Join(home, rel)
		target, err := homefs.Readlink(path)
		if err != nil || target != to && !strings.HasPrefix(target, to+string(filepath.Separator)) {
			return nil
		}
		return homefs.Remove(path)
	}
	for _, p := range personal {
		for _, rel := range p.files {
			if err := unlink(filepath.FromSlash(rel)); err != nil {
				return err
			}
		}
		for _, rel := range p.dirs {
			rel = filepath.FromSlash(rel)
			entries, err := homefs.ReadDir(filepath.Join(home, rel))
			if err != nil {
				continue
			}
			for _, e := range entries {
				if err := unlink(filepath.Join(rel, e.Name())); err != nil {
					return err
				}
			}
		}
	}
	return homefs.RemoveAll(to)
}
