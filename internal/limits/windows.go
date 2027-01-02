package limits

import "strings"

// ModelLines knows Claude's model lines ("opus", "sonnet"). The model
// catalogue is one; this package asks for it instead of importing it.
type ModelLines interface {
	// OutsideClaudeLine reports that work on modelID certainly runs no model
	// of line. It is false when the model or the line is not known.
	OutsideClaudeLine(modelID, line string) bool
}

// WindowsForModel returns the provider's windows that work on modelID draws
// on. It is the one rule for which limits apply to a model: whatever judges a
// plan as full, or weighs what it has left, takes its windows from here.
//
//   - Antigravity CLI has separate allowances for its Gemini and its Claude
//     and GPT models. An unset model is the provider's configured default.
//   - Claude has the session and weekly limits every model draws on. Claude
//     Code's /usage also names weekly limits for one line of models
//     ("weekly-opus"), and so can its message for a reached limit; its status
//     line does not.
//   - The other providers share one allowance.
//
// When in doubt a window counts: for a model that is unset or not known, and
// for a window whose name says something else than a known line.
func (p Provider) WindowsForModel(modelID string, lines ModelLines) []Window {
	var applies func(Window) bool
	switch p.Kind {
	case KindAgy:
		if strings.TrimSpace(modelID) == "" {
			modelID = p.DefaultModel
		}
		group := AgyModelGroup(modelID)
		if group == "" {
			return p.Windows
		}
		applies = func(w Window) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(w.Key)), group+"-")
		}
	case KindClaude:
		if lines == nil {
			return p.Windows
		}
		applies = func(w Window) bool { return !otherClaudeLine(w.Key, modelID, lines) }
	default:
		return p.Windows
	}
	out := make([]Window, 0, len(p.Windows))
	for _, w := range p.Windows {
		if applies(w) {
			out = append(out, w)
		}
	}
	return out
}

// otherClaudeLine reports whether key is the weekly limit of a line modelID
// is certainly not of. The part after "weekly-" is the name Anthropic shows
// (ParseClaudeUsageReport): "opus", or with a version "opus-4-8". A name with any other
// word in it is not read as a line's.
func otherClaudeLine(key, modelID string, lines ModelLines) bool {
	name, ok := strings.CutPrefix(key, "weekly-")
	if !ok {
		return false
	}
	other := false
	for _, word := range strings.Split(name, "-") {
		if word == "claude" || strings.Trim(word, "0123456789") == "" {
			continue
		}
		if !lines.OutsideClaudeLine(modelID, word) {
			return false
		}
		other = true
	}
	return other
}
