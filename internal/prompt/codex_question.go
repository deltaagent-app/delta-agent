package prompt

import (
	"regexp"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// Codex draws the questions of its request_user_input tool on a panel of their
// own (captured with codex-cli 0.180.0):
//
//	Question 1/2 (2 unanswered)
//	Which colour should the header get?
//
//	› 1. Blue               Choose a blue header.
//	  2. Green              Choose a green header.
//	  3. None of the above  Optionally, add details in notes (tab)
//
//	tab to add notes | enter to submit answer | ←/→ to navigate questions | …
//
// The heading alone proves nothing. With its feature tool_call_mcp_elicitation
// off, Codex asks to approve an MCP tool call under the same heading and with
// the same key hints; and the text of a form an MCP server sends can hold a line
// that reads like the heading. Codex adds the last row to what the model asks
// and to nothing else.
//
// Tab opens a notes field between the options and the key hints, on whichever
// row is highlighted, and Enter then submits that row with the note:
//
//	› 3. None of the above  Optionally, add details in notes (tab)
//
//	› a dark red
//
//	tab or esc to clear notes | enter to submit answer | …

const (
	codexNone     = "None of the above"
	codexNoneNote = "Optionally, add details in notes (tab)"
	codexNoteHint = "tab to add notes | enter to submit "
	// The hint and the placeholder of the notes field.
	codexNotesOpen  = "tab or esc to clear notes"
	codexNotesEmpty = "Add notes"
	// maxHintWrap is how many rows the key hints wrap onto below their first.
	maxHintWrap = 2
)

// codexQuestionRE matches the heading; the count goes down as questions are
// answered.
var codexQuestionRE = regexp.MustCompile(`^(Question \d+/\d+)(?: \(\d+ unanswered\))?$`)

// codexNotesRE matches the first row of the notes field; the rows it wraps onto
// are indented past the mark.
var codexNotesRE = regexp.MustCompile(`^ {0,3}›(?: |$)`)

// takeCodexNotes notes the open notes field of a Codex question and blanks its
// rows, so that what is typed there is never read as part of the dialog, nor
// pushes the options out of reach.
func (p *parser) takeCodexNotes() {
	if p.agent != "codex" {
		return
	}
	hint := len(p.lines) - 1
	for below := 0; hint >= 0 && !strings.HasPrefix(p.text(hint), codexNotesOpen); hint-- {
		if p.text(hint) == "" {
			continue
		}
		if below++; below > maxHintWrap {
			return
		}
	}
	first := hint - 1
	for first >= 0 && !codexNotesRE.MatchString(p.lines[first].String()) {
		if hint-first > maxRegion {
			return
		}
		first--
	}
	if first < 0 {
		return
	}
	p.notesOpen = true
	ln := p.lines[first]
	from := strings.IndexRune(ln.String(), '›') + 1
	own := ln.slice(from, len(ln.text))
	var typed []string
	if text := strings.TrimSpace(own.String()); text != codexNotesEmpty || !own.muted() {
		typed = append(typed, text)
	}
	for i := first; i < hint; i++ {
		if i > first {
			typed = append(typed, p.text(i))
		}
		p.lines[i] = line{bg: p.lines[i].bg}
	}
	p.notes = strings.TrimSpace(strings.Join(typed, "\n"))
}

// codexQuestion marks out as a question Codex's model asks when all of its panel
// says so. A panel whose top is not on screen, one with the notes field open
// and a capture without backgrounds are left to the person.
func (p *parser) codexQuestion(out *model.Dialog, b *block) {
	if p.agent != "codex" || b.layout != LayoutList {
		return
	}
	m := codexQuestionRE.FindStringSubmatch(out.Title)
	if m == nil {
		return
	}
	// The count is no part of what identifies the dialog.
	out.Title = m[1]

	panel := p.lines[b.first].bg
	if panel == "" {
		return
	}
	top := b.first
	for top > 0 && p.lines[top-1].bg == panel {
		top--
	}
	if top == 0 {
		return
	}
	for top < b.first && p.text(top) == "" {
		top++
	}
	hint := b.last + 1
	for hint < len(p.lines) && p.lines[hint].bg == panel && p.text(hint) == "" {
		hint++
	}
	var rows []string
	for i := b.first; i <= b.last; i++ {
		rows = append(rows, strings.Fields(p.text(i))...)
	}
	last := &out.Options[len(out.Options)-1]
	if !codexQuestionRE.MatchString(p.text(top)) ||
		hint >= len(p.lines) || p.lines[hint].bg != panel ||
		!(p.notesOpen || strings.HasPrefix(p.text(hint), codexNoteHint)) ||
		!strings.HasSuffix(strings.Join(rows, " "), " "+strconv.Itoa(last.Number)+". "+codexNone+" "+codexNoneNote) ||
		codexToolAskRE.MatchString(out.Question) {
		return
	}
	// The dialog reads the same with its notes open, so it keeps its id, but
	// then it is the person's.
	out.AgentAsks = !p.notesOpen
	for i := range out.Options {
		// A label like "Other (specify)" is Codex's model's own: its row takes
		// text only as a note, as every row does.
		if o := &out.Options[i]; o.Input {
			o.Input, o.Note = false, out.AgentAsks
		}
	}
	last.Note = out.AgentAsks
	// Without a description on every option the row reads as one label.
	last.Label, last.Detail, last.Hotkey = codexNone, codexNoneNote, ""
	if out.Question == "" {
		// Nothing but the question is on the panel, with a question mark or
		// without.
		out.Question, out.Context = strings.Join(strings.Fields(out.Context), " "), ""
	}
}
