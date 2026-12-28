// Package issues parses the fenced block an agent uses to file follow-up work
// in its project's backlog.
//
// A proposal travels as plain text at the end of a reply, like artifacts,
// learnings and subtasks, so it needs no tool API:
//
//	````delta-agent:issue
//	title: Retry test is flaky under -race
//	priority: high
//	labels: tests, flaky
//	parent: ABC-42
//	---
//	Optional Markdown description.
//	````
//
// Four backticks let the description contain ordinary three-backtick code
// fences. Parsing is forgiving: unknown header lines are ignored and a block
// without a usable title is dropped. This package never writes anything; the
// orchestrator files each proposal as a triage issue.
package issues

import (
	"crypto/sha256"
	"deltaagent.app/delta-agent/internal/fence"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// Fence is the opening marker of an issue block.
	Fence = "````delta-agent:issue"
	// Closing is the line that ends the block.
	Closing = "````"
	// MaxPerMessage bounds how many issues one reply may file. Further blocks
	// are stripped from the reply and counted as dropped.
	MaxPerMessage = 5
	// MaxDescriptionBytes caps one description. A longer one is dropped
	// rather than cut, because a cut description says something else.
	MaxDescriptionBytes = 16 * 1024
	// MaxTitleRunes matches the API's title limit.
	MaxTitleRunes = 200
	// MaxLabels and MaxLabelRunes match the API's label limits.
	MaxLabels     = 12
	MaxLabelRunes = 40
	minTitleRunes = 3
)

// Proposal is one parsed issue block.
type Proposal struct {
	Title string `json:"title"`
	// Priority is 0 none, 1 urgent, 2 high, 3 medium, 4 low.
	Priority int      `json:"priority"`
	Labels   []string `json:"labels,omitempty"`
	// Parent is the identifier the agent named ("ABC-42"), upper-cased. The
	// orchestrator resolves it and drops a parent it cannot find.
	Parent      string `json:"parent,omitempty"`
	Description string `json:"description,omitempty"`
}

// Fingerprint identifies a proposal within one task, so re-reading the same
// reply files nothing twice.
func (p Proposal) Fingerprint() string {
	sum := sha256.Sum256([]byte(strings.ToLower(p.Title) + "\n" + p.Description))
	return hex.EncodeToString(sum[:])
}

// Result is what one reply carried. Dropped counts complete blocks that were
// stripped but not returned: invalid ones and those over MaxPerMessage.
type Result struct {
	Proposals []Proposal
	Dropped   int
}

// Contains reports whether text carries an issue fence.
func Contains(text string) bool {
	i := fence.Index(text, Fence)
	return i >= 0
}

// Complete reports whether text carries at least one issue fence with a
// closing line. The tailer only strips complete blocks, so a half-written
// block is never acted on.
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
	return strings.Contains(rest[nl+1:], "\n"+Closing) || strings.HasPrefix(rest[nl+1:], Closing)
}

// Extract strips every complete issue block from the visible text and
// returns the parsed proposals in reply order. It never fails.
func Extract(text string) (string, Result) {
	var (
		segments []string
		res      Result
		cursor   = text
	)
	from := 0
	for {
		i := fence.Index(cursor[from:], Fence)
		if i < 0 {
			segments = append(segments, cursor)
			break
		}
		start := from + i
		rest := cursor[start+len(Fence):]
		nl := strings.IndexAny(rest, "\r\n")
		if nl < 0 {
			segments = append(segments, cursor)
			break
		}
		// The info string must be exactly delta-agent:issue, so a fence such as
		// ````delta-agent:issues is not mistaken for one.
		if strings.TrimSpace(rest[:nl]) != "" {
			from = start + len(Fence)
			continue
		}
		bodyOffset := nl + 1
		if rest[nl] == '\r' && bodyOffset < len(rest) && rest[bodyOffset] == '\n' {
			bodyOffset++
		}
		body := rest[bodyOffset:]
		end, skip := closingIndex(body)
		if end < 0 {
			segments = append(segments, cursor)
			break
		}
		segments = append(segments, cursor[:start])
		if p, ok := parseBlock(body[:end]); ok && len(res.Proposals) < MaxPerMessage {
			res.Proposals = append(res.Proposals, p)
		} else {
			res.Dropped++
		}
		cursor = body[end+skip:]
		from = 0
	}
	visible := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment = strings.TrimSpace(segment); segment != "" {
			visible = append(visible, segment)
		}
	}
	return strings.Join(visible, "\n\n"), res
}

// closingIndex finds where the block body ends and how many bytes the
// closing fence line takes. The closing fence must be a whole line. A block
// whose body is empty closes on its first line.
func closingIndex(body string) (int, int) {
	if strings.HasPrefix(body, Closing) && lineBlank(body[len(Closing):]) {
		return 0, len(Closing)
	}
	offset := 0
	for {
		i := strings.Index(body[offset:], "\n"+Closing)
		if i < 0 {
			return -1, 0
		}
		at := offset + i
		if lineBlank(body[at+1+len(Closing):]) {
			return at, 1 + len(Closing)
		}
		offset = at + 1
	}
}

func lineBlank(after string) bool {
	lineEnd := strings.IndexByte(after, '\n')
	if lineEnd < 0 {
		lineEnd = len(after)
	}
	return strings.TrimSpace(after[:lineEnd]) == ""
}

func parseBlock(raw string) (Proposal, bool) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	head, description := splitHeader(raw)
	fields := parseHeader(head)
	p := Proposal{
		Title:       oneLine(fields["title"]),
		Priority:    ParsePriority(fields["priority"]),
		Labels:      ParseLabels(fields["labels"]),
		Parent:      strings.ToUpper(oneLine(fields["parent"])),
		Description: strings.TrimSpace(description),
	}
	n := utf8.RuneCountInString(p.Title)
	if n < minTitleRunes || n > MaxTitleRunes {
		return Proposal{}, false
	}
	// The protocol's own example uses an ellipsis; a copied example is not a
	// proposal.
	if strings.Trim(p.Title, ".… ") == "" {
		return Proposal{}, false
	}
	if len(p.Description) > MaxDescriptionBytes {
		return Proposal{}, false
	}
	return p, true
}

// splitHeader separates the header from the description at the first line
// that is exactly '---'. Without the separator the whole block is header.
func splitHeader(raw string) (string, string) {
	offset := 0
	for offset <= len(raw) {
		next := strings.IndexByte(raw[offset:], '\n')
		lineEnd := len(raw)
		if next >= 0 {
			lineEnd = offset + next
		}
		if strings.TrimSpace(raw[offset:lineEnd]) == "---" {
			bodyStart := lineEnd
			if bodyStart < len(raw) && raw[bodyStart] == '\n' {
				bodyStart++
			}
			return raw[:offset], raw[bodyStart:]
		}
		if next < 0 {
			break
		}
		offset = lineEnd + 1
	}
	return raw, ""
}

func parseHeader(head string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(head, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		switch key {
		case "title", "priority", "labels", "parent":
			if _, seen := fields[key]; !seen {
				fields[key] = strings.TrimSpace(line[colon+1:])
			}
		case "label":
			if _, seen := fields["labels"]; !seen {
				fields["labels"] = strings.TrimSpace(line[colon+1:])
			}
		}
	}
	return fields
}

// ParsePriority reads urgent|high|medium|low|none or 0-4. Anything else is
// no priority.
func ParsePriority(raw string) int {
	raw = strings.ToLower(strings.TrimSpace(raw))
	switch raw {
	case "urgent", "p1":
		return 1
	case "high", "p2":
		return 2
	case "medium", "normal", "p3":
		return 3
	case "low", "p4":
		return 4
	}
	if n, err := strconv.Atoi(raw); err == nil && n >= 0 && n <= 4 {
		return n
	}
	return 0
}

// ParseLabels splits a comma-separated list, trims and collapses spaces,
// drops empty and over-long labels and duplicates (case-insensitively) and
// keeps at most MaxLabels.
func ParseLabels(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return NormalizeLabels(strings.Split(raw, ","))
}

// NormalizeLabels applies the label rules to a list.
func NormalizeLabels(labels []string) []string {
	seen := make(map[string]bool, len(labels))
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		label = oneLine(label)
		if label == "" || utf8.RuneCountInString(label) > MaxLabelRunes {
			continue
		}
		key := strings.ToLower(label)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, label)
		if len(out) == MaxLabels {
			break
		}
	}
	return out
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
