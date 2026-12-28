// Package agentsetup parses the roster proposal a project-setup run ends with.
//
// Project setup is an ordinary Claude Code task: the agent reads the project,
// works out what it is for, and proposes specialist agent profiles. The
// proposal travels as plain text in its reply, like learnings and artifacts,
// so it needs no tool API:
//
//	```delta-agent:agents
//	{"summary":"…","agents":[{"name":"…","role":"…","emoji":"…","accent":"blue",
//	  "why":"…","instructions":"…","skills":["…"]}]}
//	```
//
// Parsing is forgiving: unknown fields are ignored, placeholder entries are
// dropped, and a malformed block yields nothing. When a reply carries several
// blocks the last valid one wins, because a revision replaces the proposal.
// This package never writes anything; the orchestrator stores what it parsed
// and creates profiles only after a human approves.
package agentsetup

import (
	"deltaagent.app/delta-agent/internal/fence"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Fence is the opening marker of the proposal block.
const Fence = "```delta-agent:agents"

const (
	// MaxAgents caps one proposal. A roster bigger than this is a sign the
	// agent listed generic roles instead of choosing.
	MaxAgents       = 8
	maxSummary      = 1500
	maxName         = 60
	minName         = 3
	maxRole         = 160
	maxWhy          = 500
	maxInstructions = 8000
	minInstructions = 20
	maxEmoji        = 16 // bytes; one emoji with modifiers fits
	maxSkills       = 8
	maxSkillName    = 120
)

// Accents are the avatar colours a profile can carry. Anything else is
// dropped so the UI falls back to its default.
var Accents = []string{"amber", "blue", "green", "violet", "red", "slate"}

// Agent is one normalized proposed profile.
type Agent struct {
	// Key is a stable slug of the name. The UI uses it to keep selection and
	// edits across a refresh of the same revision.
	Key          string `json:"key"`
	Name         string `json:"name"`
	Role         string `json:"role"`
	Emoji        string `json:"emoji,omitempty"`
	Accent       string `json:"accent,omitempty"`
	Why          string `json:"why,omitempty"`
	Instructions string `json:"instructions"`
	// Skills are library skill names as the agent wrote them. The
	// orchestrator resolves them against the project library.
	Skills []string `json:"skills"`
}

// Proposal is a parsed block: the project intent and the roster.
type Proposal struct {
	Summary string  `json:"summary"`
	Agents  []Agent `json:"agents"`
}

type payload struct {
	Summary string `json:"summary"`
	Agents  []struct {
		Name         string   `json:"name"`
		Role         string   `json:"role"`
		Emoji        string   `json:"emoji"`
		Accent       string   `json:"accent"`
		Why          string   `json:"why"`
		Instructions string   `json:"instructions"`
		Skills       []string `json:"skills"`
	} `json:"agents"`
}

// Contains reports whether text carries a proposal fence. It is the cheap
// pre-check the transcript tailer runs on every message.
func Contains(text string) bool {
	i := fence.Index(text, Fence)
	return i >= 0
}

// Complete reports whether text carries at least one fence with a closing
// delimiter, so a half-written block is never stripped or parsed.
func Complete(text string) bool {
	start := fence.Index(text, Fence)
	if start < 0 {
		return false
	}
	rest := text[start+len(Fence):]
	nl := strings.IndexAny(rest, "\r\n")
	if nl < 0 {
		return false
	}
	return strings.Contains(rest[nl+1:], "```")
}

// Extract returns the visible text with every proposal block removed and the
// last valid proposal. ok is false when no block parsed into at least one
// agent; the blocks are stripped either way.
func Extract(text string) (visible string, proposal Proposal, ok bool) {
	var segments []string
	cursor := text
	for {
		start := fence.Index(cursor, Fence)
		if start < 0 {
			segments = append(segments, cursor)
			break
		}
		segments = append(segments, cursor[:start])
		rest := cursor[start+len(Fence):]
		nl := strings.IndexAny(rest, "\r\n")
		if nl < 0 {
			break
		}
		jsonOffset := nl + 1
		if rest[nl] == '\r' && jsonOffset < len(rest) && rest[jsonOffset] == '\n' {
			jsonOffset++
		}
		body := rest[jsonOffset:]
		end := strings.Index(body, "```")
		if end < 0 {
			break
		}
		if parsed, valid := parsePayload(body[:end]); valid {
			proposal, ok = parsed, true
		}
		cursor = body[end+3:]
	}
	parts := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment = strings.TrimSpace(segment); segment != "" {
			parts = append(parts, segment)
		}
	}
	return strings.Join(parts, "\n\n"), proposal, ok
}

func parsePayload(raw string) (Proposal, bool) {
	var p payload
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &p); err != nil {
		return Proposal{}, false
	}
	out := Proposal{Summary: clip(strings.TrimSpace(p.Summary), maxSummary)}
	seen := make(map[string]bool)
	for _, a := range p.Agents {
		if len(out.Agents) >= MaxAgents {
			break
		}
		name := clip(oneLine(a.Name), maxName)
		instructions := strings.TrimSpace(a.Instructions)
		// The prompt's example uses "…" placeholders; a copied example is
		// not a proposal.
		if utf8.RuneCountInString(name) < minName || utf8.RuneCountInString(instructions) < minInstructions {
			continue
		}
		key := Slug(name)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out.Agents = append(out.Agents, Agent{
			Key:          key,
			Name:         name,
			Role:         clip(oneLine(a.Role), maxRole),
			Emoji:        normalizeEmoji(a.Emoji),
			Accent:       NormalizeAccent(a.Accent),
			Why:          clip(oneLine(a.Why), maxWhy),
			Instructions: clip(instructions, maxInstructions),
			Skills:       normalizeSkills(a.Skills),
		})
	}
	return out, len(out.Agents) > 0
}

// NormalizeAccent returns a known accent or "".
func NormalizeAccent(accent string) string {
	accent = strings.ToLower(strings.TrimSpace(accent))
	for _, known := range Accents {
		if accent == known {
			return accent
		}
	}
	return ""
}

// Slug lowercases a name into letters, digits and single dashes. Two names
// with the same slug are the same agent for duplicate checks.
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			dash = false
			continue
		}
		if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}

func normalizeEmoji(emoji string) string {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" || len(emoji) > maxEmoji || strings.ContainsAny(emoji, " \t\r\n") {
		return ""
	}
	// An ASCII string is a word or a placeholder, not an emoji.
	for _, r := range emoji {
		if r >= utf8.RuneSelf {
			return emoji
		}
	}
	return ""
}

func normalizeSkills(skills []string) []string {
	out := make([]string, 0, len(skills))
	seen := make(map[string]bool)
	for _, skill := range skills {
		skill = clip(oneLine(skill), maxSkillName)
		key := strings.ToLower(skill)
		if utf8.RuneCountInString(skill) < 3 || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, skill)
		if len(out) >= maxSkills {
			break
		}
	}
	return out
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clip truncates to max runes without splitting one.
func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:max]))
}
