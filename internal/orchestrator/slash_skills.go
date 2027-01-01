package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/agentskills"
	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// maxSkillRefs bounds the skills one message may name.
const maxSkillRefs = 8

// skillRefsHeading starts the list appended to a message that names skills.
// The web UI splits a user message on it to render the skills as chips, so
// the heading and the line format in renderSkillRefs are a contract with
// web/src/lib/skills.ts.
const skillRefsHeading = "## Requested skills"

// SourceLibrary marks a skill from the project's Delta Agent library.
const SourceLibrary = "library"

// SlashSkill is one entry of a task's slash menu: a skill or command a CLI
// loads from disk, or a skill from the project's library.
type SlashSkill struct {
	// Name is what follows the slash.
	Name        string `json:"name"`
	Description string `json:"description"`
	// Kind is skill or command.
	Kind string `json:"kind"`
	// Source is library, claude, codex, opencode or agy.
	Source string `json:"source"`
	// Scope is project, user, plugin or system for a file on disk, library
	// for a library skill.
	Scope string `json:"scope"`
	// Agents are the CLIs that load the entry by themselves.
	Agents []string `json:"agents"`
	// Native reports whether this task's agent loads it by itself. Anything
	// else reaches the agent as a file to read.
	Native bool `json:"native"`
	// Location is the folder it was found in, for display.
	Location string `json:"location"`
	// Path is the absolute file on disk; empty for a library skill.
	Path string `json:"path,omitempty"`
	// SkillID is the library skill's id.
	SkillID string `json:"skill_id,omitempty"`
}

// TaskSkills lists what a human can name with /name in the task's
// conversation: the skills and commands the CLIs load for the task's working
// directory and agent account, and the project's library skills. Every name
// appears once; the entry the task's own agent loads wins.
func (o *Orchestrator) TaskSkills(ctx context.Context, taskID string) ([]SlashSkill, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	cwd, run := task.RepoPath, model.Run{}
	if latest, err := o.st.LatestRun(ctx, taskID); err == nil && latest != nil {
		cwd, run = workspaceCwd(*task, *latest), *latest
	}
	return o.slashCatalog(ctx, *task, cwd, run)
}

// slashCatalog scans disk and the library for one task, its working folder and
// the home that run, the zero Run before the first, has.
func (o *Orchestrator) slashCatalog(ctx context.Context, task model.Task, cwd string, run model.Run) ([]SlashSkill, error) {
	var library []model.Skill
	if strings.TrimSpace(task.ProjectID) != "" {
		rows, err := o.st.ListSkills(ctx, store.SkillFilter{ProjectID: task.ProjectID})
		if err != nil {
			return nil, err
		}
		library = rows
	}
	if onRunner(task) {
		// The CLIs' own skill folders are on the runner, which does not
		// list them yet: the menu offers the library.
		return skillCatalog(task.AgentKind, nil, library), nil
	}
	home := o.runHome(run)
	roots := agentskills.Roots{Cwd: cwd, ClaudeDir: o.claudeRunReadDir(run, task.AgentConfigDir), Home: home}
	if run.Sandbox != nil {
		// Its agent sees nothing of this machine beside the checkout, and a
		// link there that leads out is the agent's own work.
		roots.Checkout = cwd
		if home != "" {
			roots.CodexHome = filepath.Join(home, ".codex")
		}
	}
	entries := agentskills.Discover(roots)
	if run.Sandbox.OwnHome() {
		// The person's own are links out of the home, which are not followed
		// there: they are read from the copy the links lead to.
		personal := taskhome.PersonalDir(home)
		entries = append(entries, agentskills.Discover(agentskills.Roots{
			ClaudeDir: filepath.Join(personal, ".claude"), CodexHome: filepath.Join(personal, ".codex"), Home: personal,
		})...)
	}
	return skillCatalog(task.AgentKind, entries, library), nil
}

// skillCatalog orders and de-duplicates the menu for one agent kind. When two
// entries share a name the first tier wins:
//
//  1. loaded by the agent itself, from the project
//  2. loaded by the agent itself, from the user, a plugin or the system
//  3. the project's library
//  4. another CLI's project skill, read by file
//  5. another CLI's user or system skill, read by file
func skillCatalog(kind string, entries []agentskills.Entry, library []model.Skill) []SlashSkill {
	type ranked struct {
		tier int
		item SlashSkill
	}
	var all []ranked
	for _, e := range entries {
		native := e.LoadedBy(kind)
		tier := 4
		switch {
		case native && e.Scope == agentskills.ScopeProject:
			tier = 0
		case native:
			tier = 1
		case e.Scope == agentskills.ScopeProject:
			tier = 3
		}
		all = append(all, ranked{tier: tier, item: SlashSkill{
			Name:        e.Name,
			Description: e.Description,
			Kind:        e.Kind,
			Source:      e.Source,
			Scope:       e.Scope,
			Agents:      e.Agents,
			Native:      native,
			Location:    e.Location,
			Path:        e.Path,
		}})
	}
	for _, s := range library {
		if s.Archived {
			continue
		}
		slug := librarySlug(s.Name)
		if slug == "" {
			continue
		}
		description := strings.TrimSpace(s.Description)
		if description == "" {
			description = strings.TrimSpace(s.WhenToUse)
		}
		all = append(all, ranked{tier: 2, item: SlashSkill{
			Name:        slug,
			Description: truncate(strings.Join(strings.Fields(description), " "), 320),
			Kind:        agentskills.KindSkill,
			Source:      SourceLibrary,
			Scope:       SourceLibrary,
			Agents:      []string{},
			Location:    "Delta Agent library",
			SkillID:     s.ID,
		}})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].tier < all[j].tier })
	seen := make(map[string]bool, len(all))
	out := make([]SlashSkill, 0, len(all))
	for _, r := range all {
		if seen[r.item.Name] {
			continue
		}
		seen[r.item.Name] = true
		if r.item.Agents == nil {
			r.item.Agents = []string{}
		}
		out = append(out, r.item)
	}
	return out
}

// librarySlug turns a library skill's name into a slash name: lower case,
// runs of anything but letters and digits become one dash. "Artifact: HTML"
// becomes artifact-html.
func librarySlug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			if b.Len() >= 64 {
				break
			}
			continue
		}
		dash = true
	}
	return b.String()
}

// slashToken is one /name in a message.
type slashToken struct {
	start, end int // byte offsets of the slash and the end of the name
	name       string
}

// findSlashTokens finds /name tokens the way the CLIs' menus do: the slash
// starts the message or follows whitespace, and the name runs to whitespace,
// the end, or punctuation. A path such as /usr/bin is not a token: the name
// may not be followed by another slash.
func findSlashTokens(text string) []slashToken {
	var out []slashToken
	for i := 0; i < len(text); i++ {
		if text[i] != '/' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if !isSpace(prev) {
				continue
			}
		}
		j := i + 1
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if !agentskills.IsNameChar(r) {
				break
			}
			j += size
		}
		// Trailing punctuation ends a sentence, not the name: "run /review."
		end := j
		for end > i+1 && strings.ContainsRune(".:_-", rune(text[end-1])) {
			end--
		}
		if j < len(text) && text[j] == '/' {
			i = j
			continue
		}
		name := text[i+1 : end]
		if agentskills.ValidName(name) {
			out = append(out, slashToken{start: i, end: end, name: name})
		}
		i = j - 1
	}
	return out
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}

// requestedSkill is a skill named in a message, resolved for one agent.
type requestedSkill struct {
	SlashSkill
	// token is how the message names it to the agent: /name when the agent
	// runs it from a leading slash, $name otherwise.
	token string
	// file is where the agent reads it: the absolute file on disk, or the
	// library skill's export relative to the working directory.
	file string
}

// resolveSlashSkills finds the /name tokens of a message that match the
// catalog and rewrites each for the task's agent. A name the agent runs from
// a leading slash keeps it (Claude skills and commands, OpenCode commands).
// Anything else becomes $name: Codex resolves that as an explicit skill
// mention, and no CLI rejects it the way Claude Code rejects a leading
// /name it does not know. Names outside the catalog are left alone.
func resolveSlashSkills(text, kind string, catalog []SlashSkill) (string, []requestedSkill) {
	tokens := findSlashTokens(text)
	if len(tokens) == 0 || len(catalog) == 0 {
		return text, nil
	}
	byName := make(map[string]SlashSkill, len(catalog))
	for _, s := range catalog {
		byName[s.Name] = s
	}
	var (
		b     strings.Builder
		refs  []requestedSkill
		index = map[string]int{}
		last  = 0
	)
	for _, t := range tokens {
		s, ok := byName[t.name]
		if !ok {
			continue
		}
		i, seen := index[t.name]
		if !seen {
			if len(refs) >= maxSkillRefs {
				continue
			}
			prefix := "$"
			if s.Source != SourceLibrary && slashNative(s, kind) {
				prefix = "/"
			}
			i = len(refs)
			index[t.name] = i
			refs = append(refs, requestedSkill{SlashSkill: s, token: prefix + s.Name, file: s.Path})
		}
		b.WriteString(text[last:t.start])
		b.WriteString(refs[i].token)
		last = t.end
	}
	if len(refs) == 0 {
		return text, nil
	}
	b.WriteString(text[last:])
	return b.String(), refs
}

// slashNative mirrors agentskills.Entry.SlashNative for a catalog row.
func slashNative(s SlashSkill, kind string) bool {
	return agentskills.Entry{Kind: s.Kind, Agents: s.Agents}.SlashNative(kind)
}

// withSkillRefs appends the requested-skills list to a message.
func withSkillRefs(text string, refs []requestedSkill) string {
	if len(refs) == 0 {
		return text
	}
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + renderSkillRefs(refs)
}

// renderSkillRefs is the list the agent reads. One line per skill:
//
//   - <token> (<source> <scope> <kind>) → <file>
func renderSkillRefs(refs []requestedSkill) string {
	var b strings.Builder
	b.WriteString(skillRefsHeading)
	b.WriteString("\nThe human named these skills in the message above. Load each one before you act on it:")
	b.WriteString(" use your own skill mechanism when it lists the name, otherwise read the file and follow it.")
	b.WriteString(" A skill your CLI already expanded into this turn needs no second load.")
	for _, ref := range refs {
		fmt.Fprintf(&b, "\n- %s (%s) → %s", ref.token, skillRefLabel(ref.SlashSkill), ref.file)
	}
	return b.String()
}

func skillRefLabel(s SlashSkill) string {
	if s.Source == SourceLibrary {
		return "Delta Agent library skill"
	}
	return s.Source + " " + s.Scope + " " + s.Kind
}

// applySlashSkills resolves the skills a message names for the task's agent,
// writes the library skills among them into the working directory, and
// returns the text to deliver with the requested-skills list appended. A
// message without a known /name is returned unchanged and costs no scan.
func (o *Orchestrator) applySlashSkills(ctx context.Context, task model.Task, run model.Run, text string) (string, []requestedSkill, error) {
	if len(findSlashTokens(text)) == 0 {
		return text, nil, nil
	}
	cwd := workspaceCwd(task, run)
	catalog, err := o.slashCatalog(ctx, task, cwd, run)
	if err != nil {
		return "", nil, err
	}
	kind := run.AgentKind
	if kind == "" {
		kind = task.AgentKind
	}
	rewritten, refs := resolveSlashSkills(text, kind, catalog)
	if len(refs) == 0 {
		return text, nil, nil
	}
	err = o.writeWorkdir(ctx, run.RunnerID, cwd, func(dir string) error {
		for i := range refs {
			if refs[i].Source != SourceLibrary {
				continue
			}
			skill, err := o.st.GetSkill(ctx, refs[i].SkillID)
			if err != nil {
				return err
			}
			if err := artifactspkg.ExportLibrarySkill(dir, refs[i].Name, renderSkillFile(*skill)); err != nil {
				return fmt.Errorf("export skill %s: %w", refs[i].Name, err)
			}
			if skill.FileCount > 0 {
				if err := o.exportSkillFiles(ctx, task.ProjectID, skill.ID, dir); err != nil {
					return fmt.Errorf("export skill %s files: %w", refs[i].Name, err)
				}
			}
			refs[i].file = artifactspkg.LibrarySkillPath(refs[i].Name)
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return withSkillRefs(rewritten, refs), refs, nil
}

func skillNames(refs []requestedSkill) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Name)
	}
	return out
}
