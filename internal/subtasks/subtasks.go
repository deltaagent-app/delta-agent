// Package subtasks parses the fenced block an agent uses to hand part of its
// task to another agent of the same project.
//
// A delegation travels as plain text at the end of a reply, like artifacts and
// learnings, so it needs no tool API:
//
//	````delta-agent:subtask
//	agent: backend-engineer
//	key: export-endpoint
//	title: Add the export endpoint
//	after: schema-change
//	issue: ABC-43
//	worktree: yes
//	model: sonnet
//	effort: high
//	---
//	The brief the subtask starts with.
//	````
//
// model and effort are the delegating agent's choice for the subtask; model is
// an id, an alias or a family (claude-opus,newest). The
// orchestrator decides whether they apply: the subtask always runs on the
// delegating task's agent kind and account.
//
// Four backticks let the brief contain ordinary three-backtick code fences.
// Parsing is forgiving: unknown header lines are ignored and a block without
// an agent or a brief is dropped. This package never writes anything; the
// orchestrator resolves the agent and creates the task.
package subtasks

import (
	"crypto/sha256"
	"deltaagent.app/delta-agent/internal/fence"
	"encoding/hex"
	"strings"
	"unicode/utf8"
)

const (
	// Fence is the opening marker of a subtask block.
	Fence = "````delta-agent:subtask"
	// Closing is the line that ends the block.
	Closing = "````"
	// MaxBriefBytes caps one brief. A longer brief is dropped rather than
	// silently truncated, because a cut brief is a different instruction.
	MaxBriefBytes = 16 * 1024
	minBriefRunes = 10
	maxAgentRunes = 120
	maxTitleRunes = 120
	maxKeyLength  = 60
	maxIssueRunes = 60
	// maxModelRunes bounds the model and effort lines. The orchestrator
	// validates them for the agent kind; this only keeps nonsense short.
	maxModelRunes = 160
)

// Proposal is one parsed subtask block. Key is always set: an explicit key is
// normalized to a slug, and a block without one gets a key derived from its
// agent and brief, so re-reading the same reply names the same subtask.
type Proposal struct {
	Agent string `json:"agent"`
	Key   string `json:"key"`
	Title string `json:"title,omitempty"`
	// After is the key of another subtask of the same task that must be
	// marked done before this one is admitted.
	After string `json:"after,omitempty"`
	// Issue is the sub-issue the subtask works on, by identifier. The
	// orchestrator checks that it belongs to the delegating task's issue.
	Issue string `json:"issue,omitempty"`
	// Worktree is nil when the block does not say; the agent profile or the
	// global default then decides.
	Worktree *bool `json:"worktree,omitempty"`
	// Model and Effort are the model and reasoning effort the delegating
	// agent chose. Empty means the block did not say.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Brief  string `json:"brief"`
}

// Result is what one reply carried. A reply may carry any number of blocks.
// Dropped counts complete blocks that were stripped but not returned because
// they were invalid.
type Result struct {
	Proposals []Proposal
	Dropped   int
}

// Contains reports whether text carries a subtask fence.
func Contains(text string) bool {
	i := fence.Index(text, Fence)
	return i >= 0
}

// Complete reports whether text carries at least one subtask fence with a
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
	return strings.Contains(rest[nl+1:], "\n"+Closing)
}

// Extract strips every complete subtask block from the visible text and
// returns the parsed proposals in reply order. It never fails.
func Extract(text string) (string, Result) {
	var (
		segments []string
		res      Result
		cursor   = text
	)
	for {
		start := fence.Index(cursor, Fence)
		if start < 0 {
			segments = append(segments, cursor)
			break
		}
		rest := cursor[start+len(Fence):]
		nl := strings.IndexAny(rest, "\r\n")
		if nl < 0 {
			// An unterminated header: keep it visible as written.
			segments = append(segments, cursor)
			break
		}
		bodyOffset := nl + 1
		if rest[nl] == '\r' && bodyOffset < len(rest) && rest[bodyOffset] == '\n' {
			bodyOffset++
		}
		body := rest[bodyOffset:]
		end := closingIndex(body)
		if end < 0 {
			segments = append(segments, cursor)
			break
		}
		segments = append(segments, cursor[:start])
		if p, ok := parseBlock(body[:end]); ok {
			res.Proposals = append(res.Proposals, p)
		} else {
			res.Dropped++
		}
		cursor = body[end+1+len(Closing):]
	}
	visible := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment = strings.TrimSpace(segment); segment != "" {
			visible = append(visible, segment)
		}
	}
	return strings.Join(visible, "\n\n"), res
}

// closingIndex finds the newline that precedes a closing fence line. The
// closing fence must start a line and be the whole line, so a brief may quote
// four backticks with an info string of its own.
func closingIndex(body string) int {
	offset := 0
	for {
		i := strings.Index(body[offset:], "\n"+Closing)
		if i < 0 {
			return -1
		}
		at := offset + i
		after := body[at+1+len(Closing):]
		lineEnd := strings.IndexByte(after, '\n')
		if lineEnd < 0 {
			lineEnd = len(after)
		}
		if strings.TrimSpace(after[:lineEnd]) == "" {
			return at
		}
		offset = at + 1
	}
}

func parseBlock(raw string) (Proposal, bool) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	head, brief, ok := splitHeader(raw)
	if !ok {
		return Proposal{}, false
	}
	fields := parseHeader(head)
	p := Proposal{
		Agent:  oneLine(fields["agent"]),
		Title:  clip(oneLine(fields["title"]), maxTitleRunes),
		After:  NormalizeKey(fields["after"]),
		Issue:  clip(oneLine(fields["issue"]), maxIssueRunes),
		Model:  clip(oneLine(fields["model"]), maxModelRunes),
		Effort: clip(oneLine(fields["effort"]), maxModelRunes),
		Brief:  strings.TrimSpace(brief),
	}
	if p.Agent == "" || utf8.RuneCountInString(p.Agent) > maxAgentRunes {
		return Proposal{}, false
	}
	// The protocol's own example uses an ellipsis for the brief; a copied
	// example is not a delegation.
	if utf8.RuneCountInString(p.Brief) < minBriefRunes || len(p.Brief) > MaxBriefBytes {
		return Proposal{}, false
	}
	if v, ok := parseBool(fields["worktree"]); ok {
		p.Worktree = &v
	}
	p.Key = NormalizeKey(fields["key"])
	if p.Key == "" {
		p.Key = derivedKey(p.Agent, p.Brief)
	}
	if p.After == p.Key {
		p.After = ""
	}
	return p, true
}

// splitHeader separates the header from the brief at the first line that is
// exactly '---'. A block without the separator has no brief and is invalid.
func splitHeader(raw string) (string, string, bool) {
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
			return raw[:offset], raw[bodyStart:], true
		}
		if next < 0 {
			break
		}
		offset = lineEnd + 1
	}
	return "", "", false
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
		case "agent", "key", "title", "after", "issue", "worktree", "model", "effort":
			fields[key] = strings.TrimSpace(line[colon+1:])
		}
	}
	return fields
}

func parseBool(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yes", "true", "on", "1":
		return true, true
	case "no", "false", "off", "0":
		return false, true
	}
	return false, false
}

// NormalizeKey lowercases a key into ASCII letters, digits and single dashes.
func NormalizeKey(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		if b.Len() >= maxKeyLength {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func derivedKey(agent, brief string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(agent) + "\n" + brief))
	return "subtask-" + hex.EncodeToString(sum[:])[:10]
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:max]))
}
