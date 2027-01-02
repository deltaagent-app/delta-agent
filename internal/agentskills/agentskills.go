// Package agentskills finds the skills and slash commands the agent CLIs load
// from disk, so a human can name one with /name in a Delta Agent conversation.
//
// It knows where each CLI looks (verified on Claude Code 2.1, codex-cli 0.169
// and OpenCode 2.3):
//
//	Claude Code  <config>/skills/*/SKILL.md, <config>/commands/**/*.md,
//	             enabled plugins' skills/ and commands/, and the project's
//	             .claude/skills and .claude/commands. <config> is
//	             CLAUDE_CONFIG_DIR, ~/.claude by default.
//	Codex        $CODEX_HOME/skills (and its .system bundle), ~/.agents/skills
//	             and the project's .agents/skills. Project .codex/skills is
//	             listed too, read by file because Codex does not load it.
//	OpenCode     <config>/skill(s), <config>/command(s), the project's
//	             .opencode/skill(s) and .opencode/command(s), plus the Claude
//	             (.claude/skills, ~/.claude/skills) and agents
//	             (.agents/skills, ~/.agents/skills) folders it also reads.
//	Antigravity  ~/.gemini/config/skills, ~/.gemini/skills, ~/.agents/skills
//	             and the project's .agents/skills.
//
// Project folders are searched from the working directory up to the
// repository root, nearest first. The package only reads: it never writes and
// never fails a scan for one unreadable file.
package agentskills

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// Agent kinds, matching model.Task.AgentKind.
const (
	Claude   = "claude"
	Codex    = "codex"
	OpenCode = "opencode"
	Agy      = "agy"
)

// Kinds of entry.
const (
	KindSkill   = "skill"
	KindCommand = "command"
)

// Scopes of entry.
const (
	ScopeProject = "project"
	ScopeUser    = "user"
	ScopePlugin  = "plugin"
	ScopeSystem  = "system"
)

const (
	// MaxEntries bounds one scan; a home folder full of skills must not turn
	// the slash menu into a multi-megabyte response.
	MaxEntries = 600
	// maxLooked bounds the files and folders one scan looks at: links to a
	// folder above them make a small tree endless.
	maxLooked = 20000
	// maxHeaderBytes is how much of a file is read to find its frontmatter.
	maxHeaderBytes = 32 * 1024
	// maxDescription caps a description shown in the menu.
	maxDescription = 320
	// maxSkillDepth bounds the search below a skills root. Claude reads one
	// level; Codex accepts nested folders.
	maxSkillDepth = 3
	// maxCommandDepth bounds the search below a commands root.
	maxCommandDepth = 3
)

// Entry is one skill or command found on disk.
type Entry struct {
	// Name is what follows the slash: the frontmatter name, else the folder
	// or file name. Claude plugin entries are plugin:name.
	Name        string `json:"name"`
	Description string `json:"description"`
	// Kind is skill (a folder with SKILL.md) or command (a Markdown prompt).
	Kind string `json:"kind"`
	// Source is the CLI whose folder convention holds the file: claude,
	// codex, opencode or agy.
	Source string `json:"source"`
	// Scope is project, user, plugin or system.
	Scope string `json:"scope"`
	// Agents are the CLIs that load the entry by themselves. An entry no CLI
	// loads (project .codex/skills) has none and is read by file.
	Agents []string `json:"agents"`
	// Path is the absolute SKILL.md or command file.
	Path string `json:"path"`
	// Location is the folder it was found in, for display: ".claude/skills",
	// "~/.codex/skills", "plugin frontend-design".
	Location string `json:"location"`

	realPath string
}

// LoadedBy reports whether the agent kind loads the entry natively.
func (e Entry) LoadedBy(kind string) bool {
	for _, a := range e.Agents {
		if a == kind {
			return true
		}
	}
	return false
}

// SlashNative reports whether the agent runs the entry when a message starts
// with /name. Claude runs its skills and commands that way, OpenCode only its
// commands; Codex invokes skills with $name instead, and Antigravity CLI's
// slash support for skills is not confirmed.
func (e Entry) SlashNative(kind string) bool {
	if !e.LoadedBy(kind) {
		return false
	}
	switch kind {
	case Claude:
		return true
	case OpenCode:
		return e.Kind == KindCommand
	}
	return false
}

// Roots are the folders a scan starts from. Empty fields fall back to the
// environment (HOME, CLAUDE_CONFIG_DIR, CODEX_HOME, XDG_CONFIG_HOME).
type Roots struct {
	// Cwd is the agent's working directory (the run's worktree or the
	// project checkout).
	Cwd       string
	Home      string
	ClaudeDir string
	CodexHome string
	// OpenCodeDir is OpenCode's global config folder, ~/.config/opencode.
	OpenCodeDir string
	// Checkout is set for an agent that is kept away from the rest of the
	// machine, to the folder it works in, which holds Cwd. The agent writes
	// in the checkout and in Home, so it can plant links and plugin paths to
	// files it cannot read itself. Project folders are then searched no
	// higher than Checkout and read below it only, every other folder is read
	// below Home only, and the environment, which is the server's, is unused.
	Checkout string
}

// withDefaults fills empty fields from the environment.
func (r Roots) withDefaults() Roots {
	getenv := os.Getenv
	if r.Checkout != "" {
		getenv = func(string) string { return "" }
	} else if r.Home == "" {
		r.Home, _ = os.UserHomeDir()
	}
	if r.ClaudeDir == "" {
		if d := getenv("CLAUDE_CONFIG_DIR"); d != "" {
			r.ClaudeDir = d
		} else if r.Home != "" {
			r.ClaudeDir = filepath.Join(r.Home, ".claude")
		}
	}
	if r.CodexHome == "" {
		if d := getenv("CODEX_HOME"); d != "" {
			r.CodexHome = d
		} else if r.Home != "" {
			r.CodexHome = filepath.Join(r.Home, ".codex")
		}
	}
	if r.OpenCodeDir == "" {
		if d := getenv("XDG_CONFIG_HOME"); d != "" {
			r.OpenCodeDir = filepath.Join(d, "opencode")
		} else if r.Home != "" {
			r.OpenCodeDir = filepath.Join(r.Home, ".config", "opencode")
		}
	}
	return r
}

// Discover lists every skill and command the agent CLIs would load for a run
// in roots.Cwd. Entries found through several folders (a symlink, or a folder
// two CLIs share) are merged, and their Agents combined. The result is in
// discovery order: project folders nearest first, then user, plugin and
// system folders. Two different files may share a name; callers choose.
func Discover(roots Roots) []Entry {
	roots = roots.withDefaults()
	checkout := folder(roots.Checkout)
	s := &scanner{home: roots.Home, byReal: map[string]int{}, in: checkout}

	// Project folders, nearest first.
	dirs := projectDirs(roots.Cwd, roots.Checkout)
	for _, dir := range dirs {
		s.skills(filepath.Join(dir, ".claude", "skills"), Claude, ScopeProject, Claude, OpenCode)
		s.commands(filepath.Join(dir, ".claude", "commands"), Claude, ScopeProject, Claude)
		s.skills(filepath.Join(dir, ".agents", "skills"), Codex, ScopeProject, Codex, OpenCode, Agy)
		s.skills(filepath.Join(dir, ".codex", "skills"), Codex, ScopeProject)
		for _, sub := range []string{"skills", "skill"} {
			s.skills(filepath.Join(dir, ".opencode", sub), OpenCode, ScopeProject, OpenCode)
		}
		for _, sub := range []string{"commands", "command"} {
			s.commands(filepath.Join(dir, ".opencode", sub), OpenCode, ScopeProject, OpenCode)
		}
	}

	// The rest lies in the home.
	if roots.Checkout != "" {
		if roots.Home == "" {
			return s.entries
		}
		s.in = folder(roots.Home)
	}

	// Claude Code: the account's config folder and its enabled plugins.
	// OpenCode reads ~/.claude/skills, not another account's folder.
	claudeSkillAgents := []string{Claude}
	if roots.Home != "" && samePath(roots.ClaudeDir, filepath.Join(roots.Home, ".claude")) {
		claudeSkillAgents = append(claudeSkillAgents, OpenCode)
	}
	if roots.ClaudeDir != "" {
		s.skills(filepath.Join(roots.ClaudeDir, "skills"), Claude, ScopeUser, claudeSkillAgents...)
		s.commands(filepath.Join(roots.ClaudeDir, "commands"), Claude, ScopeUser, Claude)
		for _, p := range claudePlugins(roots.ClaudeDir, dirs, s.in, checkout) {
			s.prefix = p.name + ":"
			s.location = "plugin " + p.name
			s.skills(filepath.Join(p.path, "skills"), Claude, ScopePlugin, Claude)
			s.commands(filepath.Join(p.path, "commands"), Claude, ScopePlugin, Claude)
			s.prefix, s.location = "", ""
		}
	}
	// OpenCode reads ~/.claude/skills even when Claude runs from another
	// config folder.
	if roots.Home != "" && !samePath(roots.ClaudeDir, filepath.Join(roots.Home, ".claude")) {
		s.skills(filepath.Join(roots.Home, ".claude", "skills"), Claude, ScopeUser, OpenCode)
	}

	// Codex: CODEX_HOME/skills, its bundled system skills, ~/.agents/skills.
	if roots.CodexHome != "" {
		s.skills(filepath.Join(roots.CodexHome, "skills"), Codex, ScopeUser, Codex)
		s.skills(filepath.Join(roots.CodexHome, "skills", ".system"), Codex, ScopeSystem, Codex)
	}
	if roots.Home != "" {
		s.skills(filepath.Join(roots.Home, ".agents", "skills"), Codex, ScopeUser, Codex, OpenCode, Agy)
	}

	// OpenCode's global config folder.
	if roots.OpenCodeDir != "" {
		for _, sub := range []string{"skills", "skill"} {
			s.skills(filepath.Join(roots.OpenCodeDir, sub), OpenCode, ScopeUser, OpenCode)
		}
		for _, sub := range []string{"commands", "command"} {
			s.commands(filepath.Join(roots.OpenCodeDir, sub), OpenCode, ScopeUser, OpenCode)
		}
	}

	// Antigravity CLI's global skill folders. ~/.gemini/config/skills takes
	// precedence over ~/.gemini/skills.
	if roots.Home != "" {
		s.skills(filepath.Join(roots.Home, ".gemini", "config", "skills"), Agy, ScopeUser, Agy)
		s.skills(filepath.Join(roots.Home, ".gemini", "skills"), Agy, ScopeUser, Agy)
	}

	return s.entries
}

type scanner struct {
	home     string
	entries  []Entry
	byReal   map[string]int
	prefix   string // plugin name prefix, "frontend-design:"
	location string // overrides the displayed folder
	in       folder // where the scan may read
	looked   int    // files and folders looked at
}

func (s *scanner) full() bool { return len(s.entries) >= MaxEntries || s.looked >= maxLooked }

// skills walks a skills root for folders holding SKILL.md.
func (s *scanner) skills(root, source, scope string, agents ...string) {
	if s.full() || !s.in.isDir(root) {
		return
	}
	location := s.location
	if location == "" {
		location = s.display(root)
	}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > maxSkillDepth || s.full() {
			return
		}
		children, err := s.in.readDir(dir)
		if err != nil {
			return
		}
		for _, child := range children {
			if s.looked++; s.full() {
				return
			}
			name := child.Name()
			// Dot folders are bundles of their own (Codex's .system).
			if strings.HasPrefix(name, ".") {
				continue
			}
			path := filepath.Join(dir, name)
			if !s.in.isDir(path) {
				continue
			}
			file := filepath.Join(path, "SKILL.md")
			if s.in.isFile(file) {
				s.add(file, name, KindSkill, source, scope, location, agents)
				continue
			}
			walk(path, depth+1)
		}
	}
	walk(root, 1)
}

// commands walks a commands root for Markdown prompts. The command name is
// the file name; folders only group files.
func (s *scanner) commands(root, source, scope string, agents ...string) {
	if s.full() || !s.in.isDir(root) {
		return
	}
	location := s.location
	if location == "" {
		location = s.display(root)
	}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > maxCommandDepth || s.full() {
			return
		}
		children, err := s.in.readDir(dir)
		if err != nil {
			return
		}
		for _, child := range children {
			if s.looked++; s.full() {
				return
			}
			name := child.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			path := filepath.Join(dir, name)
			if s.in.isDir(path) {
				walk(path, depth+1)
				continue
			}
			if !strings.HasSuffix(name, ".md") || !s.in.isFile(path) {
				continue
			}
			s.add(path, strings.TrimSuffix(name, ".md"), KindCommand, source, scope, location, agents)
		}
	}
	walk(root, 1)
}

func (s *scanner) add(file, fallback, kind, source, scope, location string, agents []string) {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return
	}
	if i, ok := s.byReal[real]; ok {
		// The same file through another folder: one more CLI loads it.
		s.entries[i].Agents = unionAgents(s.entries[i].Agents, agents)
		return
	}
	head := readHead(s.in, file)
	meta := parseFrontmatter(head)
	if strings.EqualFold(meta["user-invocable"], "false") {
		return
	}
	name := strings.TrimSpace(meta["name"])
	if kind == KindCommand || !ValidName(name) {
		// Commands are always named after their file.
		name = fallback
	}
	name = s.prefix + name
	if !ValidName(name) {
		return
	}
	description := meta["description"]
	if description == "" && kind == KindCommand {
		description = firstLine(bodyOf(head))
	}
	s.byReal[real] = len(s.entries)
	s.entries = append(s.entries, Entry{
		Name:        name,
		Description: clip(description, maxDescription),
		Kind:        kind,
		Source:      source,
		Scope:       scope,
		Agents:      unionAgents(nil, agents),
		Path:        file,
		Location:    location,
		realPath:    real,
	})
}

// display shortens a folder for the menu: relative to home when inside it.
func (s *scanner) display(dir string) string {
	if s.home != "" {
		if rel, err := filepath.Rel(s.home, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(dir)
}

// projectDirs lists cwd and its parents up to the repository root (the first
// folder holding .git). Outside a repository only cwd is searched. checkout,
// when set, is that root, whatever the agent did to its .git.
func projectDirs(cwd, checkout string) []string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return nil
	}
	cwd = filepath.Clean(cwd)
	var dirs []string
	for dir := cwd; ; {
		dirs = append(dirs, dir)
		if checkout != "" {
			if dir == filepath.Clean(checkout) {
				return dirs
			}
		} else if exists(filepath.Join(dir, ".git")) {
			return dirs
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return []string{cwd}
}

type plugin struct {
	name string
	path string
}

// claudePlugins lists the installed plugins Claude Code would load in the
// project folders dirs: a user-scope install, or a project/local install for
// this checkout, enabled in the user, project or local settings. The list and
// the plugins are read in home, the project's settings in checkout.
func claudePlugins(configDir string, dirs []string, home, checkout folder) []plugin {
	raw, err := home.readFile(filepath.Join(configDir, "plugins", "installed_plugins.json"))
	if err != nil {
		return nil
	}
	var installed struct {
		Plugins map[string][]struct {
			Scope       string `json:"scope"`
			InstallPath string `json:"installPath"`
			ProjectPath string `json:"projectPath"`
		} `json:"plugins"`
	}
	if json.Unmarshal(raw, &installed) != nil {
		return nil
	}
	// The nearest setting wins: local over shared project settings, a
	// checkout over its parents, any project over the user's settings.
	enabled := map[string]bool{}
	for _, dir := range dirs {
		mergeEnabled(checkout, enabled, filepath.Join(dir, ".claude", "settings.local.json"))
		mergeEnabled(checkout, enabled, filepath.Join(dir, ".claude", "settings.json"))
	}
	mergeEnabled(home, enabled, filepath.Join(configDir, "settings.json"))

	keys := make([]string, 0, len(installed.Plugins))
	for key := range installed.Plugins {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []plugin
	for _, key := range keys {
		if !enabled[key] {
			continue
		}
		name := key
		if at := strings.IndexByte(key, '@'); at > 0 {
			name = key[:at]
		}
		for _, inst := range installed.Plugins[key] {
			path := strings.TrimSpace(inst.InstallPath)
			if path == "" || !home.isDir(path) {
				continue
			}
			switch inst.Scope {
			case "", "user":
			default:
				if inst.ProjectPath == "" || !withinAny(inst.ProjectPath, dirs) {
					continue
				}
			}
			out = append(out, plugin{name: name, path: path})
			break
		}
	}
	return out
}

// mergeEnabled reads one settings file's enabledPlugins. Keys an earlier,
// nearer file already set are kept.
func mergeEnabled(in folder, into map[string]bool, path string) {
	raw, err := in.readFile(path)
	if err != nil {
		return
	}
	var settings struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return
	}
	for key, on := range settings.EnabledPlugins {
		if _, set := into[key]; !set {
			into[key] = on
		}
	}
}

func withinAny(path string, dirs []string) bool {
	for _, d := range dirs {
		if samePath(path, d) {
			return true
		}
	}
	return false
}

// ValidName reports whether name can follow a slash: letters, digits and
// ._:- , starting and ending with a letter or digit.
func ValidName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i, r := range name {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
		case r == '.' || r == '_' || r == ':' || r == '-':
			if i == 0 || i == len(name)-1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// IsNameChar reports whether r can appear inside a name.
func IsNameChar(r rune) bool {
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) ||
		r == '.' || r == '_' || r == ':' || r == '-'
}

// readHead reads the start of a file, enough for its frontmatter.
func readHead(in folder, path string) string {
	f, err := in.open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, maxHeaderBytes))
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return strings.TrimPrefix(string(buf), "\ufeff")
}

// parseFrontmatter reads the top-level scalar keys of a YAML frontmatter
// block. It understands plain, quoted and folded (>, |) values, which is all
// skill files use; anything else is skipped rather than failing.
func parseFrontmatter(text string) map[string]string {
	out := map[string]string{}
	block, ok := frontmatter(text)
	if !ok {
		return out
	}
	lines := strings.Split(block, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], " \t\r")
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		value := strings.TrimSpace(line[colon+1:])
		if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") || value == "" {
			folded := !strings.HasPrefix(value, "|")
			var parts []string
			for i+1 < len(lines) {
				next := strings.TrimRight(lines[i+1], " \t\r")
				if next != "" && next[0] != ' ' && next[0] != '\t' {
					break
				}
				i++
				parts = append(parts, strings.TrimSpace(next))
			}
			sep := "\n"
			if folded {
				sep = " "
			}
			value = strings.TrimSpace(strings.Join(parts, sep))
		} else {
			value = unquote(value)
		}
		out[strings.ToLower(key)] = value
	}
	return out
}

// frontmatter returns the text between a leading --- line and the next one.
func frontmatter(text string) (string, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", false
	}
	rest := text[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// bodyOf returns the text after the frontmatter, or all of it.
func bodyOf(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	block, ok := frontmatter(text)
	if !ok {
		return text
	}
	rest := text[len("---\n")+len(block)+len("\n---"):]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		return rest[nl+1:]
	}
	return ""
}

func unquote(value string) string {
	if len(value) >= 2 {
		if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
			inner := value[1 : len(value)-1]
			if value[0] == '\'' {
				return strings.ReplaceAll(inner, "''", "'")
			}
			replacer := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, " ")
			return replacer.Replace(inner)
		}
	}
	// A plain scalar ends at a comment.
	if hash := strings.Index(value, " #"); hash >= 0 {
		value = strings.TrimSpace(value[:hash])
	}
	return value
}

// firstLine returns the first non-empty line of a Markdown body, without its
// heading marks.
func firstLine(body string) string {
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(sc.Text()), "#"))
		if line != "" {
			return line
		}
	}
	return ""
}

// clip collapses whitespace and shortens s to at most n bytes on a rune
// boundary.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

func unionAgents(have, add []string) []string {
	out := append([]string(nil), have...)
	for _, a := range add {
		found := false
		for _, h := range out {
			if h == a {
				found = true
				break
			}
		}
		if !found {
			out = append(out, a)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// ParseFrontmatter returns the top-level scalar keys of a Markdown file's
// YAML frontmatter, the same forgiving read the scan uses. Text without
// frontmatter gives an empty map.
func ParseFrontmatter(text string) map[string]string { return parseFrontmatter(text) }

// Body returns a Markdown file's text after its frontmatter, or all of it.
func Body(text string) string { return bodyOf(text) }
