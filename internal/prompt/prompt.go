// Package prompt reads the dialog a coding agent draws at the bottom of its
// terminal (a permission request, a question, a plan approval) and returns
// the options the agent itself offers, so a human can answer it by picking
// one instead of sending keys.
//
// Parsing is structural rather than tied to known wording: numbered option
// lists, a cursor-marked unnumbered list, or a row of buttons. The parser
// accepts captures with ANSI styling, which it uses to tell an option's
// description from a wrapped label and to find a highlighted option when the
// agent draws no cursor glyph. Fixtures captured from real agents live in
// testdata.
package prompt

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// LayoutList options are navigated with up/down.
	LayoutList = "list"
	// LayoutButtons options sit on one row and are navigated with left/right.
	LayoutButtons = "buttons"
	// LayoutConfirm is a screen whose only action is Enter.
	LayoutConfirm = "confirm"

	// maxTrailing is how many non-empty lines (footer, hints) may follow the
	// options. More than that means the list is history, not a live dialog.
	maxTrailing = 6
	// maxRegion bounds how far above the options the dialog text is read.
	maxRegion = 30
	// maxContext caps the context text handed to the UI.
	maxContext = 1500
	// maxHintLines is how many non-empty lines below the options Asking reads
	// for the key hint.
	maxHintLines = 3
)

var (
	numberedRE = regexp.MustCompile(`^(\s*)([❯›>▶]\s*)?(\d{1,2})[.)]\s+(\S.*)$`)
	markerRE   = regexp.MustCompile(`^(\s*)([❯›>▶])\s+(\S.*)$`)
	checkboxRE = regexp.MustCompile(`^\[([ xX✔✓■])\]\s*(.*)$`)
	hotkeyRE   = regexp.MustCompile(`^(.*\S)\s+\(((?:shift|ctrl|alt)\+[a-z]+|esc|tab|[a-z])\)$`)
	inputRE    = regexp.MustCompile(`(?i)^(type something|type your own|type an? (own|custom|other)|tell \S+ what to change|other\b.*specify|write-in\b)`)
	labelRE    = regexp.MustCompile(`^[A-Z][A-Za-z ]{0,20}: `)
	escRE      = regexp.MustCompile(`(?i)\besc\b`)
	submitRE   = regexp.MustCompile(`(?i)\benter( to)? submit\b`)
	keyHintRE  = regexp.MustCompile(`(?i)\b(enter|esc)\b`)
	spacesRE   = regexp.MustCompile(`\s+`)
	segmentRE  = regexp.MustCompile(`\S+(?: \S+)*`)
	// asideRE finds the second, column-aligned text on an option row; its
	// first group starts at that text.
	asideRE = regexp.MustCompile(`^\S+(?: \S+)* {2,}(\S)`)
	// codexFieldRE matches the progress line above a Codex form ("Field 1/1",
	// then "Field 1/1 (1 required unanswered)" once the cursor moves).
	codexFieldRE = regexp.MustCompile(`^Field \d+/\d+\b`)
	// agyQuestionRE matches Antigravity CLI's question heading so a wrapped
	// line such as "Question 1/1: Which toppings do you\nwant?" stays a single
	// question instead of splitting its first line off as the title.
	agyQuestionRE = regexp.MustCompile(`^Question \d+/\d+:`)
)

const (
	ruleRunes          = "─━═╌┄┈╍┅┉▀▄▔▁"
	dashedRunes        = "╌┄┈╍┅┉"
	bulletRunes        = "•●⏺■✗⎿✻→"
	spinnerRune        = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠄⠈⠐⠠⡀⢀"
	agyFileAccessTitle = "File access"
	agyEditHint        = "shift+tab to auto-approve file edits"

	// Claude Code 2.1.358 heads a question "Ask · <header>", and the tabs of
	// several in one call with "Ask". Its page to hand the answers in has no
	// heading of its own any more and gets the one it had.
	claudeAsk         = "Ask"
	claudeNext        = "Next"
	claudeReviewTitle = "Review your answers"
	claudeSubmit      = "Submit answers"
)

// Parse returns the dialog at the bottom of capture, or nil when no options
// can be recognised. agent is the kind ("claude", "codex", "opencode", …); it
// only adjusts where the dialog's text is taken to begin.
func Parse(agent, capture string) *model.Dialog {
	p := newParser(agent, capture)
	if agent == "agy" {
		if d, ok := p.agySubagent(); ok {
			return d
		}
	}
	return p.build(p.locate())
}

// Asking is Parse for a screen whose agent the status detector reports idle.
// It returns the dialog only when a key hint naming Enter or Esc follows its
// options, as it does under most questions an agent waits on; a numbered list
// in a reply or a stray marked row has none. herdr has no rule for some
// questions, such as the one Claude asks at startup before it loads CLAUDE.md
// imports from outside the working directory, and reports the agent idle while
// it waits on one: a prompt typed then would answer it. A dialog drawn without
// such a hint (Claude's plan approval) is missed, which errs towards typing.
func Asking(agent, capture string) *model.Dialog {
	p := newParser(agent, capture)
	if agent == "agy" {
		if d, ok := p.agySubagent(); ok {
			return d
		}
	}
	b := p.locate()
	if b == nil || !p.hinted(b) || agent == "agy" && p.agyInputBelow(b.last) {
		return nil
	}
	return p.build(b)
}

type parser struct {
	agent  string
	lines  []line
	styled bool
	// notesOpen and notes are the notes field takeCodexNotes took off lines.
	notesOpen bool
	notes     string
}

func newParser(agent, capture string) *parser {
	lines, styled := splitStyled(capture)
	p := &parser{agent: agent, lines: lines, styled: styled}
	p.takeCodexNotes()
	return p
}

// block is the located option list: the options, the line span they cover
// and the line the dialog text ends above.
type block struct {
	options []model.DialogOption
	cursor  int
	layout  string
	first   int // first line of the options
	last    int // last line of the options
}

// locate finds the option block of the dialog at the bottom of the capture.
func (p *parser) locate() *block {
	b := p.numbered()
	if b == nil {
		b = p.unnumbered()
	}
	if b == nil {
		b = p.buttons()
	}
	if b == nil {
		b = p.confirm()
	}
	return b
}

// build turns a located option block into the dialog, or nil without one.
func (p *parser) build(b *block) *model.Dialog {
	if b == nil {
		return nil
	}
	out := &model.Dialog{
		Options: b.options,
		Cursor:  b.cursor,
		Layout:  b.layout,
		// In open notes Esc clears them and dismisses nothing.
		Cancelable: !p.notesOpen && p.cancelable(b),
		NotesOpen:  p.notesOpen,
		Notes:      p.notes,
	}
	for _, opt := range b.options {
		if opt.Checked != nil {
			out.Multi = true
		}
	}
	p.describe(out, b.first)
	p.request(out, b)
	p.codexQuestion(out, b)
	out.ID = fingerprint(p.agent, out)
	return out
}

// numbered finds the last "1. … 2. …" list near the bottom of the capture.
func (p *parser) numbered() *block {
	type raw struct {
		line     int
		labelCol int
		number   int
		numCol   int
		marker   bool
		label    string
		cont     []line
		submit   string // the "Submit" or "Next" row that followed this option
		submitAt bool   // the cursor is on that row
	}
	var (
		best, cur    []raw
		bestEnd, end int
		open         bool
		numCol       int
		checkboxSeen bool
	)
	closeBlock := func() {
		if len(cur) >= 2 {
			best, bestEnd = cur, end
		}
		cur, open = nil, false
	}
	for i, ln := range p.lines {
		s := ln.String()
		if m := numberedRE.FindStringSubmatch(s); m != nil {
			n, _ := strconv.Atoi(m[3])
			col := utf8.RuneCountInString(m[1]) + utf8.RuneCountInString(m[2])
			if n == 1 {
				closeBlock()
				cur = []raw{{line: i, labelCol: runes(s) - runes(m[4]), number: 1, numCol: col, marker: m[2] != "", label: m[4]}}
				open, numCol, end = true, col, i
				checkboxSeen = checkboxRE.MatchString(m[4])
				continue
			}
			if open && n == cur[len(cur)-1].number+1 && abs(col-numCol) <= 1 {
				cur = append(cur, raw{line: i, labelCol: runes(s) - runes(m[4]), number: n, numCol: col, marker: m[2] != "", label: m[4]})
				end = i
				checkboxSeen = checkboxSeen || checkboxRE.MatchString(m[4])
				continue
			}
			closeBlock()
			continue
		}
		if !open {
			continue
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			closeBlock()
			continue
		}
		if isRule(trimmed) {
			continue
		}
		// A continuation row: indented past the option numbers, possibly
		// carrying the cursor (Claude's multi-select "❯    Submit").
		text, col, marker := s, indent(s), false
		if m := markerRE.FindStringSubmatch(s); m != nil {
			text = m[3]
			col = runes(s) - runes(m[3])
			marker = true
		}
		if col <= numCol {
			closeBlock()
			continue
		}
		last := &cur[len(cur)-1]
		switch text := strings.TrimSpace(text); {
		case checkboxSeen && strings.EqualFold(text, "submit"):
			last.submit, last.submitAt = "Submit", marker
		case checkboxSeen && p.agent == "claude" && text == claudeNext && col == last.labelCol:
			// More questions follow this one. The row lines up with the
			// checkboxes; the text of an option is indented past them.
			last.submit, last.submitAt = claudeNext, marker
		default:
			last.cont = append(last.cont, ln)
		}
		end = i
	}
	closeBlock()
	if best == nil || p.trailing(bestEnd) > maxTrailing {
		return nil
	}

	b := &block{cursor: -1, layout: LayoutList, first: best[0].line, last: bestEnd}
	rows := make([]int, len(best))
	cols := make([]int, len(best))
	for i, r := range best {
		rows[i], cols[i] = r.line, r.labelCol
	}
	asideCol := p.alignedAside(rows, cols)
	for _, r := range best {
		label, aside := r.label, ""
		if asideCol >= 0 {
			rs := []rune(label)
			cut := min(asideCol-r.labelCol, len(rs))
			label, aside = string(rs[:cut]), strings.TrimSpace(string(rs[cut:]))
			// The rows that text wraps onto are under it. The highlighted
			// option's are not muted, so their colour cannot tell.
			for aside != "" && len(r.cont) > 0 && indent(r.cont[0].String()) >= asideCol {
				aside += "\n" + strings.TrimSpace(r.cont[0].String())
				r.cont = r.cont[1:]
			}
		}
		opt := p.option(p.lines[r.line], r.labelCol, label, r.number, r.cont)
		if aside != "" {
			opt.Detail = strings.TrimSpace(aside + "\n" + opt.Detail)
		}
		opt.Index = len(b.options)
		if r.marker {
			b.cursor = opt.Index
		}
		b.options = append(b.options, opt)
		if r.submit != "" {
			idx := len(b.options)
			b.options = append(b.options, model.DialogOption{Index: idx, Label: r.submit, Submit: true})
			if r.submitAt {
				b.cursor = idx
			}
		}
	}
	if b.cursor < 0 && p.styled {
		// No cursor glyph (OpenCode): the highlighted row is the one whose
		// number is drawn differently from all the others.
		var numStyles, labelStyles []style
		var rows []int
		for _, r := range best {
			ln := p.lines[r.line]
			numStyles = append(numStyles, ln.styleAt(r.numCol))
			labelStyles = append(labelStyles, ln.styleAt(r.numCol+len(strconv.Itoa(r.number))+2))
			rows = append(rows, r.line)
		}
		odd := oddOneOut(numStyles)
		if odd < 0 {
			odd = oddOneOut(labelStyles)
		}
		if odd >= 0 {
			// Map the numbered row back to its option index (Submit rows
			// shift indexes).
			for _, opt := range b.options {
				if opt.Number == best[odd].number {
					b.cursor = opt.Index
					break
				}
			}
		}
	}
	return b
}

// alignedAside returns the column at which every numbered row (rows, with
// labels starting at labelCols) continues with a second text after a gap of
// two or more spaces, as in Codex's MCP tool approval:
//
//	› 1. Allow                   Run the tool and continue
//	  2. Allow for this session  Run the tool and remember this choice …
//
// That text describes the option rather than naming it. An option can go
// without one, as in Codex's menu near a usage limit, when two others have it.
// It returns -1 unless the rows share the column and, with styling, at least
// one of those texts is drawn muted (the highlighted row may not be).
func (p *parser) alignedAside(rows, labelCols []int) int {
	col := -1
	muted := false
	described, longest := 0, 0
	for i, row := range rows {
		ln := p.lines[row]
		rest := ln.slice(labelCols[i], len(ln.text)).String()
		loc := asideRE.FindStringSubmatchIndex(rest)
		if loc == nil {
			longest = max(longest, labelCols[i]+runes(strings.TrimRight(rest, " ")))
			continue
		}
		described++
		c := labelCols[i] + runes(rest[:loc[2]])
		if col >= 0 && c != col {
			return -1
		}
		col = c
		muted = muted || ln.slice(c, len(ln.text)).muted()
	}
	if p.styled && !muted {
		return -1
	}
	if described < len(rows) && (described < 2 || longest >= col) {
		return -1
	}
	return col
}

// option builds one option from its label and continuation rows. ln and
// labelCol locate the label on screen when it came from a list row (ln is the
// zero line otherwise); they let a gray " · explanation" suffix move into the
// detail.
func (p *parser) option(ln line, labelCol int, label string, number int, cont []line) model.DialogOption {
	opt := model.DialogOption{Number: number}
	label = strings.TrimSpace(label)
	var details []string
	if i := strings.LastIndex(label, " · "); i > 0 && p.styled && len(ln.text) > 0 {
		from := labelCol + runes(label[:i]) + 3
		if ln.slice(from, len(ln.text)).muted() {
			details = append(details, strings.TrimSpace(label[i+len(" · "):]))
			label = strings.TrimSpace(label[:i])
		}
	}
	if m := checkboxRE.FindStringSubmatch(label); m != nil {
		checked := m[1] != " "
		opt.Checked = &checked
		label = strings.TrimSpace(m[2])
	}
	for _, c := range cont {
		text := strings.TrimSpace(c.String())
		if text == "" {
			continue
		}
		// With styling, a gray/dim row is a description and anything else
		// continues a wrapped label. Without styling, assume a description.
		if p.styled && !c.muted() && len(details) == 0 {
			label += " " + text
			continue
		}
		details = append(details, text)
	}
	if m := hotkeyRE.FindStringSubmatch(label); m != nil {
		label, opt.Hotkey = m[1], m[2]
	}
	opt.Label = strings.TrimSpace(label)
	opt.Detail = strings.Join(details, "\n")
	opt.Input = inputRE.MatchString(opt.Label)
	return opt
}

// unnumbered finds a cursor-marked list without numbers, such as Claude's
// folder-trust dialog ("❯ No, exit / Yes, I trust this folder").
func (p *parser) unnumbered() *block {
	lo := max(0, len(p.lines)-maxRegion)
	for i := len(p.lines) - 1; i >= lo; i-- {
		m := markerRE.FindStringSubmatch(p.lines[i].String())
		if m == nil {
			continue
		}
		if p.trailing(i) > maxTrailing {
			return nil
		}
		col := runes(p.lines[i].String()) - runes(m[3])
		sibling := func(j int) (string, bool) {
			s := p.lines[j].String()
			if indent(s) != col || numberedRE.MatchString(s) {
				return "", false
			}
			text := strings.TrimSpace(s)
			if text == "" || isRule(text) || utf8.RuneCountInString(text) > 80 {
				return "", false
			}
			return text, true
		}
		first, last := i, i
		for first > 0 {
			if _, ok := sibling(first - 1); !ok {
				break
			}
			first--
		}
		for last+1 < len(p.lines) {
			if _, ok := sibling(last + 1); !ok {
				break
			}
			last++
		}
		if first == last || !p.footerNear(last, 3) {
			return nil
		}
		b := &block{layout: LayoutList, first: first, last: last}
		for j := first; j <= last; j++ {
			text := strings.TrimSpace(m[3])
			if j != i {
				text, _ = sibling(j)
			}
			opt := p.option(line{}, 0, text, 0, nil)
			opt.Index = len(b.options)
			if j == i {
				b.cursor = opt.Index
			}
			b.options = append(b.options, opt)
		}
		return b
	}
	return nil
}

// buttons finds a row of buttons with a selection hint, such as OpenCode's
// "Allow once   Always allow   Reject   ⇆ select  enter confirm".
func (p *parser) buttons() *block {
	lo := max(0, len(p.lines)-12)
	for i := len(p.lines) - 1; i >= lo; i-- {
		s := p.lines[i].String()
		if !strings.Contains(s, "⇆") && !strings.Contains(strings.ToLower(s), "enter confirm") {
			continue
		}
		row := i
		segs := buttonSegments(s)
		if len(segs) < 2 {
			// The hints wrapped onto their own line: the buttons are the
			// nearest non-empty row above.
			for row = i - 1; row >= lo && strings.TrimSpace(p.lines[row].String()) == ""; row-- {
			}
			if row < lo {
				return nil
			}
			segs = buttonSegments(p.lines[row].String())
			if len(segs) < 2 {
				return nil
			}
		}
		b := &block{cursor: -1, layout: LayoutButtons, first: row, last: row}
		var styles []style
		for _, seg := range segs {
			opt := p.option(line{}, 0, seg.text, 0, nil)
			opt.Index = len(b.options)
			b.options = append(b.options, opt)
			styles = append(styles, p.lines[row].styleAt(seg.col))
		}
		if p.styled {
			b.cursor = oddOneOut(styles)
		}
		return b
	}
	return nil
}

// confirm recognises a screen whose only action is Enter, such as OpenCode's
// answer review ("⇆ tab  enter submit  esc dismiss").
func (p *parser) confirm() *block {
	lo := max(0, len(p.lines)-8)
	for i := len(p.lines) - 1; i >= lo; i-- {
		if submitRE.MatchString(p.lines[i].String()) {
			return &block{
				options: []model.DialogOption{{Index: 0, Label: "Submit", Submit: true}},
				cursor:  0, layout: LayoutConfirm, first: i, last: i,
			}
		}
	}
	return nil
}

type segment struct {
	text string
	col  int
}

// buttonSegments splits a row on runs of two or more spaces and drops the
// navigation hints that share it.
func buttonSegments(s string) []segment {
	var out []segment
	for _, loc := range segmentRE.FindAllStringIndex(s, -1) {
		text := s[loc[0]:loc[1]]
		lower := strings.ToLower(text)
		if strings.ContainsAny(text, "⇆↑↓←→") || strings.Contains(lower, "ctrl+") ||
			strings.HasPrefix(lower, "enter ") || strings.HasPrefix(lower, "esc ") ||
			strings.HasPrefix(lower, "tab ") || strings.Contains(lower, "fullscreen") {
			continue
		}
		col := runes(s[:loc[0]])
		out = append(out, segment{text: text, col: col})
	}
	return out
}

// trailing counts the non-empty, non-rule lines after line i.
func (p *parser) trailing(i int) int {
	n := 0
	for _, ln := range p.lines[i+1:] {
		t := strings.TrimSpace(ln.String())
		if t != "" && !isRule(t) {
			n++
		}
	}
	return n
}

// footerNear reports whether a key hint mentioning Enter or Esc follows line i
// within n non-empty lines.
func (p *parser) footerNear(i, n int) bool {
	seen := 0
	for _, ln := range p.lines[i+1:] {
		t := strings.ToLower(strings.TrimSpace(ln.String()))
		if t == "" {
			continue
		}
		if strings.Contains(t, "enter") || escRE.MatchString(t) {
			return true
		}
		if seen++; seen >= n {
			return false
		}
	}
	return false
}

// hinted reports whether a key hint naming Enter or Esc follows the options
// within maxHintLines non-empty lines. A row of buttons or a confirm screen may
// carry it on the options row itself.
func (p *parser) hinted(b *block) bool {
	from := b.last + 1
	if b.layout != LayoutList {
		from = b.last
	}
	seen := 0
	for _, ln := range p.lines[min(from, len(p.lines)):] {
		t := strings.TrimSpace(ln.String())
		if t == "" || isRule(t) {
			continue
		}
		if keyHintRE.MatchString(t) {
			return true
		}
		if seen++; seen >= maxHintLines {
			return false
		}
	}
	return false
}

// cancelable reports whether the hints below the options mention Esc.
func (p *parser) cancelable(b *block) bool {
	for i := b.last; i < len(p.lines) && i <= b.last+maxTrailing+2; i++ {
		s := p.lines[i].String()
		if i == b.last && b.layout != LayoutButtons && b.layout != LayoutConfirm {
			continue
		}
		if escRE.MatchString(s) {
			return true
		}
	}
	return false
}

// describe fills the title, question, context and steps from the dialog text
// above the options.
func (p *parser) describe(out *model.Dialog, first int) {
	gutter := first < len(p.lines) && p.lines[first].gutter
	// A Codex dialog drawn on its own background panel (the MCP tool
	// approval) ends where the panel does, blank rows included. OpenCode
	// shades parts of one dialog differently, so this is Codex-only. The row
	// above the options tells the panel's colour: since 0.180 the highlight of
	// a command or edit approval fills its row from the first column.
	panel := ""
	if p.agent == "codex" && first > 0 {
		panel = p.lines[first-1].bg
	}
	start := first
	for j := first - 1; j >= 0 && first-j <= maxRegion; j-- {
		ln := p.lines[j]
		t := strings.TrimSpace(ln.String())
		if panel != "" && t != "" && ln.styleAt(0).bg != panel {
			break
		}
		if t != "" {
			if isRule(t) && !isDashed(t) {
				// Antigravity CLI draws the "File access" heading above the
				// rule separating it from the "Read: <path>" body.
				if p.agent == "agy" && out.Layout == LayoutList && p.text(j-1) == agyFileAccessTitle {
					start = j - 1
				}
				break
			}
			if gutter && !ln.gutter {
				break
			}
			r, _ := utf8.DecodeRuneInString(t)
			if strings.ContainsRune(spinnerRune, r) {
				break
			}
			// OpenCode's "→ Edit <path>" belongs to the permission
			// panel. Treating it as a reply bullet drops the path and
			// makes the first line of the diff the dialog title.
			if p.agent == "opencode" && out.Layout == LayoutButtons &&
				strings.HasPrefix(t, opencodeEdit) && p.text(j-1) == opencodeHeader {
				start = j - 1
				break
			}
			if p.agent != "claude" && strings.ContainsRune(bulletRunes, r) {
				break
			}
		}
		start = j
	}

	var paragraphs [][]string
	var para []string
	flush := func() {
		if len(para) > 0 {
			paragraphs = append(paragraphs, para)
			para = nil
		}
	}
	for _, ln := range p.lines[start:first] {
		t := strings.TrimSpace(ln.String())
		switch {
		case t == "" || isRule(t):
			flush()
		case strings.HasPrefix(t, "Tip:"):
		case p.agent == "agy" && t == agyEditHint:
			// A key hint drawn right above the question of a file edit.
		case p.agent == "codex" && codexFieldRE.MatchString(t):
			// Form progress, not the question. Its wording changes as the
			// cursor moves, which would also change the dialog's id.
		case isStepsLine(t):
			flush()
			out.Steps = parseSteps(p.agent, t)
		default:
			para = append(para, strings.TrimSpace(strings.TrimPrefix(t, "△")))
		}
	}
	flush()
	if len(paragraphs) == 0 {
		return
	}

	if p.agent == "claude" && claudeReview(out) && paragraphs[0][0] != claudeReviewTitle {
		// The answers given, one a line: neither a title nor a question,
		// whatever they say.
		var given []string
		for _, para := range paragraphs {
			given = append(given, strings.Join(para, "\n"))
		}
		out.Title, out.Context = claudeReviewTitle, truncate(strings.Join(given, "\n\n"), maxContext)
		return
	}

	// A short first line without a question mark heads the dialog. What Claude
	// asks under its own heading may have one in it.
	if len(paragraphs) >= 2 || len(paragraphs[0]) >= 2 {
		head := paragraphs[0][0]
		asks := !strings.Contains(head, "?") || (p.agent == "claude" && strings.HasPrefix(head, claudeAsk+" · "))
		if utf8.RuneCountInString(head) <= 60 && asks && !(p.agent == "agy" && agyQuestionRE.MatchString(head)) {
			out.Title = strings.TrimSuffix(head, ":")
			paragraphs[0] = paragraphs[0][1:]
			if len(paragraphs[0]) == 0 {
				paragraphs = paragraphs[1:]
			}
		}
	}

	q := -1
	for i := len(paragraphs) - 1; i >= 0; i-- {
		last := paragraphs[i][len(paragraphs[i])-1]
		if strings.HasSuffix(last, "?") && !labelRE.MatchString(paragraphs[i][0]) && !startsWithBullet(paragraphs[i][0]) {
			q = i
			break
		}
	}
	if q < 0 {
		for i := len(paragraphs) - 1; i >= 0; i-- {
			if strings.Contains(strings.Join(paragraphs[i], " "), "?") {
				q = i
				break
			}
		}
	}
	var context []string
	for i, para := range paragraphs {
		if i == q {
			out.Question = spacesRE.ReplaceAllString(strings.Join(para, " "), " ")
			continue
		}
		context = append(context, strings.Join(para, "\n"))
	}
	out.Context = truncate(strings.Join(context, "\n\n"), maxContext)
}

// claudeReview reports whether d is the page on which Claude hands in the
// answers to several questions.
func claudeReview(d *model.Dialog) bool {
	return d.Layout == LayoutList && !d.Multi && len(d.Steps) > 0 && len(d.Options) == 2 &&
		d.Options[0].Label == claudeSubmit && d.Options[1].Label == "Cancel"
}

// isStepsLine recognises a question-tab bar: Claude's "← ☐ Color ☒ Extras
// ✔ Submit →", since 2.1.358 "Ask  Color ✔   Extras   Submit", or OpenCode's
// "Color  Extras  Submit".
func isStepsLine(t string) bool {
	if strings.ContainsAny(t, "☐☒☑") {
		return true
	}
	segs := segmentRE.FindAllString(t, -1)
	return len(segs) >= 2 && strings.EqualFold(strings.TrimLeft(segs[len(segs)-1], "✔✓ "), "submit") &&
		utf8.RuneCountInString(t) <= 120
}

var stepRE = regexp.MustCompile(`([☐☒☑✔✓])?\s*([^☐☒☑✔✓←→]+)`)

func parseSteps(agent, t string) []model.DialogStep {
	var out []model.DialogStep
	if strings.ContainsAny(t, "☐☒☑") {
		for _, m := range stepRE.FindAllStringSubmatch(t, -1) {
			label := strings.TrimSpace(m[2])
			if label == "" || strings.EqualFold(label, "submit") {
				continue
			}
			out = append(out, model.DialogStep{Label: label, Done: m[1] == "☒" || m[1] == "☑"})
		}
		return out
	}
	for i, seg := range segmentRE.FindAllString(t, -1) {
		if strings.EqualFold(seg, "submit") || (agent == "claude" && i == 0 && seg == claudeAsk) {
			continue
		}
		// The mark comes and goes while boxes are ticked, so it is no part
		// of the name, which identifies the dialog.
		label := strings.TrimRight(seg, " ✔✓")
		out = append(out, model.DialogStep{Label: label, Done: label != seg})
	}
	return out
}

// fingerprint hashes what identifies a dialog: not the cursor or checkbox
// state, which change while it is being answered, and not the text typed into
// an input row.
func fingerprint(agent string, p *model.Dialog) string {
	h := sha256.New()
	write := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	write(agent)
	write(p.Layout)
	write(p.Title)
	write(p.Question)
	// The context is what a permission dialog asks about (the command, the
	// folder): two requests with the same buttons are different dialogs.
	write(strings.Join(strings.Fields(p.Context), " "))
	for _, s := range p.Steps {
		write(s.Label)
	}
	for _, o := range p.Options {
		label := o.Label
		if o.Input {
			label = "<input>"
		}
		write(strconv.Itoa(o.Number) + "|" + label + "|" + strconv.FormatBool(o.Submit))
	}
	// Keep the exact request even when the displayed context is truncated
	// or its whitespace normalised. An answer must not land on a request
	// for another command or file.
	if r := p.Request; r != nil {
		write(r.Kind)
		write(r.Command)
		for _, l := range r.Lines {
			write(l)
		}
		for _, path := range r.Paths {
			write(path)
		}
		write(r.URL)
		write(r.Server)
		write(r.Tool)
		if r.Name != "" {
			write(r.Name)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// oddOneOut returns the index of the only style that differs from the rest,
// or -1. With two entries it prefers a reversed or non-gray one.
func oddOneOut(styles []style) int {
	if len(styles) < 2 {
		return -1
	}
	if len(styles) == 2 {
		a, b := styles[0], styles[1]
		if a == b {
			return -1
		}
		switch {
		case a.reverse && !b.reverse:
			return 0
		case b.reverse && !a.reverse:
			return 1
		case isGray(a.fg) && !isGray(b.fg):
			return 1
		case isGray(b.fg) && !isGray(a.fg):
			return 0
		}
		return -1
	}
	counts := map[style]int{}
	for _, s := range styles {
		counts[s]++
	}
	odd := -1
	for i, s := range styles {
		if counts[s] == 1 {
			if odd >= 0 {
				return -1
			}
			odd = i
		}
	}
	if odd >= 0 && len(counts) == 2 {
		return odd
	}
	return -1
}

func isRule(t string) bool {
	rules, other := 0, 0
	for _, r := range t {
		switch {
		case r == ' ':
		case strings.ContainsRune(ruleRunes, r):
			rules++
		default:
			other++
		}
	}
	return rules >= 8 && rules*10 >= (rules+other)*7
}

func isDashed(t string) bool {
	for _, r := range t {
		if strings.ContainsRune(dashedRunes, r) {
			return true
		}
	}
	return false
}

func startsWithBullet(t string) bool {
	r, _ := utf8.DecodeRuneInString(t)
	return strings.ContainsRune(bulletRunes, r)
}

func indent(s string) int {
	n := 0
	for _, r := range s {
		if r != ' ' {
			break
		}
		n++
	}
	return n
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)
	return string(rs[:n]) + "…"
}

func runes(s string) int { return utf8.RuneCountInString(s) }

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
