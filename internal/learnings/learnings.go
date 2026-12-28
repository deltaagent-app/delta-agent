// Package learnings parses the structured block an agent may add to the end of
// a run to propose reusable memories and skills.
//
// The protocol is deliberately plain text so it works with every agent kind,
// including the terminal fallback, without a tool API or an extra model call:
//
//	```delta-agent:learnings
//	{"memories":[{"content":"…","category":"convention","importance":4}],
//	 "skills":[{"name":"…","instructions":"…","when_to_use":"…","group":"…","tags":["…"]}]}
//	```
//
// Parsing is forgiving: unknown fields are ignored, oversized entries are
// dropped rather than failing the run, and a malformed block simply yields no
// proposals. The orchestrator records what it parsed as reviewable rows; this
// package never writes anything.
package learnings

import (
	"deltaagent.app/delta-agent/internal/fence"
	"encoding/json"
	"strings"
)

// Fence is the opening marker of the proposal block.
const Fence = "```delta-agent:learnings"

const (
	maxMemories     = 8
	maxSkills       = 4
	maxContent      = 2000
	maxInstructions = 6000
	maxName         = 120
	maxSummary      = 500
	maxWhenToUse    = 500
	maxTags         = 8
	maxTag          = 40
	// maxGroup matches the library's cap on a skill group name.
	maxGroup = 64
)

// Proposal is one normalized memory or skill an agent wants to keep.
type Proposal struct {
	Kind       string `json:"kind"` // memory|skill
	Title      string `json:"title"`
	Summary    string `json:"summary"`
	Content    string `json:"content"`
	Category   string `json:"category,omitempty"`
	Importance int    `json:"importance,omitempty"`
	WhenToUse  string `json:"when_to_use,omitempty"`
	// Group is the library heading a skill proposal suggests; empty means
	// ungrouped. Memories never carry one.
	Group string   `json:"group,omitempty"`
	Tags  []string `json:"tags"`
}

type payload struct {
	Memories []struct {
		Content    string   `json:"content"`
		Category   string   `json:"category"`
		Importance int      `json:"importance"`
		WhenToUse  string   `json:"when_to_use"`
		Tags       []string `json:"tags"`
	} `json:"memories"`
	Skills []struct {
		Name         string   `json:"name"`
		Description  string   `json:"description"`
		WhenToUse    string   `json:"when_to_use"`
		Instructions string   `json:"instructions"`
		Group        string   `json:"group"`
		Tags         []string `json:"tags"`
	} `json:"skills"`
}

// Contains reports whether text carries a proposal fence. It is the cheap
// pre-check the transcript tailer runs on every message.
func Contains(text string) bool {
	i := fence.Index(text, Fence)
	return i >= 0
}

// Complete reports whether text carries at least one fence with a closing
// delimiter. The tailer only strips a block it can see in full; a terminal
// capture may catch half of one while it is still being written.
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
	body := rest[nl+1:]
	return strings.Contains(body, "```")
}

// Extract returns the visible text with every proposal block removed and the
// merged proposals. It never fails: a malformed block is stripped and yields no
// proposals. Multiple blocks are supported because a terminal capture can echo
// the delivered prompt's example before the agent's real block.
func Extract(text string) (string, []Proposal) {
	var (
		segments  []string
		proposals []Proposal
		cursor    = text
	)
	for {
		start := fence.Index(cursor, Fence)
		if start < 0 {
			segments = append(segments, cursor)
			break
		}
		segments = append(segments, cursor[:start])
		rest := cursor[start+len(Fence):]
		// The JSON starts after the fence's line break. A one-line fence with
		// no newline is malformed; drop the marker and stop scanning.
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
			// An incomplete block has no visible content to preserve.
			break
		}
		proposals = mergeProposals(proposals, parsePayload(body[:end]))
		cursor = body[end+3:]
	}
	visible := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment = strings.TrimSpace(segment); segment != "" {
			visible = append(visible, segment)
		}
	}
	return strings.Join(visible, "\n\n"), proposals
}

// mergeProposals appends a block's proposals while keeping the per-kind caps
// across multiple blocks.
func mergeProposals(base, extra []Proposal) []Proposal {
	for _, p := range extra {
		switch p.Kind {
		case "memory":
			if countKind(base, "memory") >= maxMemories {
				continue
			}
		case "skill":
			if countKind(base, "skill") >= maxSkills {
				continue
			}
		}
		base = append(base, p)
	}
	return base
}

// Parse returns the proposals in text without stripping it. It is the
// convenience entry point for tests and callers that already have clean text.
func Parse(text string) []Proposal {
	_, proposals := Extract(text)
	return proposals
}

func parsePayload(raw string) []Proposal {
	var p payload
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &p); err != nil {
		return nil
	}
	out := make([]Proposal, 0, len(p.Memories)+len(p.Skills))
	for _, m := range p.Memories {
		if len(out) >= maxMemories+maxSkills {
			break
		}
		content := strings.TrimSpace(m.Content)
		if len([]rune(content)) < 5 {
			// A copied placeholder ("…") is not a memory.
			continue
		}
		p := Proposal{
			Kind:       "memory",
			Content:    clip(content, maxContent),
			Category:   normalizeCategory(m.Category),
			Importance: clampImportance(m.Importance),
			WhenToUse:  clip(strings.TrimSpace(m.WhenToUse), maxWhenToUse),
			Tags:       normalizeTags(m.Tags),
		}
		out = append(out, p)
		if countKind(out, "memory") >= maxMemories {
			break
		}
	}
	skills := 0
	for _, s := range p.Skills {
		if skills >= maxSkills {
			break
		}
		name := strings.TrimSpace(s.Name)
		instructions := strings.TrimSpace(s.Instructions)
		if len([]rune(name)) < 3 || len([]rune(instructions)) < 5 {
			// Placeholders and one-word names are not methods.
			continue
		}
		out = append(out, Proposal{
			Kind:      "skill",
			Title:     clip(name, maxName),
			Summary:   clip(strings.TrimSpace(s.Description), maxSummary),
			Content:   clip(instructions, maxInstructions),
			WhenToUse: clip(strings.TrimSpace(s.WhenToUse), maxWhenToUse),
			Group:     normalizeGroup(s.Group),
			Tags:      normalizeTags(s.Tags),
		})
		skills++
	}
	return out
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max]))
}

// normalizeGroup trims and collapses inner whitespace, as the library stores a
// group, and clips it to the library's cap. A copied placeholder is no group.
func normalizeGroup(group string) string {
	group = strings.Join(strings.Fields(group), " ")
	if group == "…" || group == "..." {
		return ""
	}
	return clip(group, maxGroup)
}

func normalizeCategory(category string) string {
	category = strings.ToLower(strings.TrimSpace(category))
	switch category {
	case "user_fact", "preference", "project", "domain", "people", "active_work",
		"tools", "organization":
		return category
	// The learning prompt uses a small, plain vocabulary. Map its words onto
	// the eight library categories so a proposal lands in a familiar filter.
	case "user":
		return "user_fact"
	case "feedback":
		return "preference"
	case "convention", "decision":
		return "organization"
	case "reference":
		return "domain"
	case "gotcha", "environment":
		return "tools"
	}
	return "project"
}

func clampImportance(n int) int {
	if n < 1 || n > 5 {
		return 3
	}
	return n
}

func normalizeTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "…" || len(out) >= maxTags {
			continue
		}
		tag = clip(tag, maxTag)
		key := strings.ToLower(tag)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, tag)
	}
	return out
}

func countKind(proposals []Proposal, kind string) int {
	n := 0
	for _, p := range proposals {
		if p.Kind == kind {
			n++
		}
	}
	return n
}
