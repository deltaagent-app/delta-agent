package orchestrator

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/modelcatalog"
)

// Which Claude models an account may run.
//
// Claude Code drops a --model its settings do not allow and starts on its
// default model instead (code.claude.com/docs/en/model-config, "Restrict
// model selection"), so a family must resolve to a version they do allow.
// The rules read here are the ones in files:
//
//   - availableModels, an allowlist: a family (opus), a version prefix
//     (claude-opus-5 also allows 5.5) or a full id. An entry that names a
//     model of a family turns that family's own entry off. The managed file's
//     list stands alone; otherwise the account's, the project's and the
//     project's local lists add up.
//   - deniedModels, in managed settings only: a family, or an id that also
//     blocks later minor versions when it names none.
//   - availableModelsMatch "exact", in managed settings only: an id allows
//     just the version it names.
//
// What the claude.ai admin console sets (organization model restrictions,
// server-managed settings) and what a plan includes reach Claude Code when it
// signs in and are not in a file. Such a model is still resolved to; Claude
// Code then runs another one, and the run's usage names it.

// claudeModelRules are the restrictions that apply to one launch. The zero
// value allows every model.
type claudeModelRules struct {
	restricted bool
	available  []string
	denied     []string
	exact      bool
}

// claudeModelSettings are the keys of a Claude settings file read here.
type claudeModelSettings struct {
	AvailableModels      *[]string `json:"availableModels"`
	AvailableModelsMatch string    `json:"availableModelsMatch"`
	DeniedModels         []string  `json:"deniedModels"`
}

// claudeModelRules reads the rules Claude Code applies at p. A file that is
// missing, unreadable or broken sets none: Claude Code itself decides then.
func (o *Orchestrator) claudeModelRules(ctx context.Context, p modelPlace) claudeModelRules {
	read := func(path string) (s claudeModelSettings) {
		raw, err := p.h.readFile(ctx, path, claudeSettingsMax)
		if err != nil || json.Unmarshal(raw, &s) != nil {
			return claudeModelSettings{}
		}
		return s
	}
	var rules claudeModelRules
	add := func(s claudeModelSettings) {
		if s.AvailableModels != nil {
			rules.restricted = true
			rules.available = append(rules.available, *s.AvailableModels...)
		}
	}
	for _, path := range o.claudeManagedFiles(ctx, p.h) {
		s := read(path)
		add(s)
		rules.denied = append(rules.denied, s.DeniedModels...)
		if s.AvailableModelsMatch != "" {
			rules.exact = s.AvailableModelsMatch == "exact"
		}
	}
	if rules.restricted {
		return rules
	}
	if p.claudeDir != "" {
		add(read(filepath.Join(p.claudeDir, "settings.json")))
	}
	if p.dir != "" {
		add(read(filepath.Join(p.dir, ".claude", "settings.json")))
		add(read(filepath.Join(p.dir, ".claude", "settings.local.json")))
	}
	return rules
}

// claudeManagedFiles are the managed settings files on h, in the order Claude
// Code merges them. A container has its image's own, which are not read.
func (o *Orchestrator) claudeManagedFiles(ctx context.Context, h *host) []string {
	dir := o.claudeManagedDir
	if dir == "" {
		if o.containerEnabled() {
			return nil
		}
		switch h.goos() {
		case "darwin":
			dir = "/Library/Application Support/ClaudeCode"
		case "windows":
			dir = `C:\Program Files\ClaudeCode`
		default:
			dir = "/etc/claude-code"
		}
	}
	files := []string{filepath.Join(dir, "managed-settings.json")}
	entries, err := h.readDir(ctx, filepath.Join(dir, "managed-settings.d"))
	if err != nil {
		return files
	}
	var parts []string
	for _, e := range entries {
		if !e.dir && strings.HasSuffix(e.name, ".json") && !strings.HasPrefix(e.name, ".") {
			parts = append(parts, e.name)
		}
	}
	sort.Strings(parts)
	for _, name := range parts {
		files = append(files, filepath.Join(dir, "managed-settings.d", name))
	}
	return files
}

// allow reports whether Claude Code would run m when asked for it by id.
func (r claudeModelRules) allow(m modelcatalog.Model) bool {
	line := strings.TrimPrefix(m.Family, "claude-")
	for _, entry := range r.denied {
		if entry = claudeModelEntry(entry); entry == line {
			return false
		}
		if family, version, ok := claudeEntryVersion(entry); ok && family == m.Family {
			// An id without a minor version blocks the later ones too.
			major, _, _ := strings.Cut(m.Version, ".")
			if modelcatalog.Compare(version, m.Version) == 0 || version == major {
				return false
			}
		}
	}
	if !r.restricted {
		return true
	}
	family, named := false, false
	for _, entry := range r.available {
		entry = claudeModelEntry(entry)
		if entry == line {
			family = true
			continue
		}
		if !strings.Contains(entry, m.Family) {
			continue
		}
		named = true
		if entry == m.ID || (!r.exact && strings.HasPrefix(m.ID, entry+"-")) {
			return true
		}
	}
	return family && !named
}

// claudeModelEntry is a settings entry without case, spaces and the context
// suffix ("opus[1m]").
func claudeModelEntry(entry string) string {
	entry, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(entry)), "[")
	return entry
}

// claudeEntryVersion reads the family and version a model id names, in any
// spelling: dated, or behind a cloud provider's prefix.
func claudeEntryVersion(entry string) (family, version string, ok bool) {
	i := strings.Index(entry, "claude-")
	if i < 0 {
		return "", "", false
	}
	parts := strings.Split(entry[i:], "-")
	if len(parts) < 3 {
		return "", "", false
	}
	var numbers []string
	for _, part := range parts[2:] {
		if len(numbers) == 2 || part == "" || len(part) > 3 || strings.Trim(part, "0123456789") != "" {
			break
		}
		numbers = append(numbers, part)
	}
	if len(numbers) == 0 {
		return "", "", false
	}
	return "claude-" + parts[1], strings.Join(numbers, "."), true
}
