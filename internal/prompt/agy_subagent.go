package prompt

import (
	"regexp"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/model"
)

// Antigravity CLI does not ask for a subagent's action in its usual numbered
// dialog. It draws a card above the input box, which stays open for typing:
//
//	┃ self: Writer needs approval for Create
//	┃ ───────────────────────────────────────
//	┃
//	┃ Write: /tmp/demo-repo/a.txt
//	┃
//	┃ ctrl+k approve · alt+j manage
//	─────────────────────────────────────────
//	>
//
// The card holds the oldest request only and offers no way to refuse. The
// second key opens the subagent's own view, which draws the same request with
// its options:
//
//	main › self: Writer
//	…
//	⚠ Approval Required
//	  > Create
//	    Write: /tmp/demo-repo/a.txt
//	    > 1. Yes, approve
//	      2. No, deny
//	──────────────────────
//	Trajectory — self: Writer (3 steps)
//	…
//	↑/↓ navigate · 1/2 select · enter confirm · esc cancel
//
// Esc there puts the options away and a second one leaves the view. While an
// approval of the main agent is open the card loses its second key, and that
// approval is the dialog.
//
// The two are read as one dialog (model.Dialog.Subagent). Both wrap a long
// command at a width of their own, so SameSubagentRequest compares them. A
// request too tall for the screen loses its heading or its options and is not
// read at all; SubagentWaiting still tells that it is there.

const (
	agyCardGutter  = "┃"
	agyApproval    = "⚠ Approval Required"
	agyTrajectory  = "Trajectory — "
	agyCrumb       = " › "
	agyAsksFor     = " needs approval for "
	agyApproveOnce = "Yes, approve"
	agyDeny        = "No, deny"
	// agyFooterLines is how many rows at the bottom a wrapped footer of the
	// subagent's view and the status line take.
	agyFooterLines = 4
)

var (
	agyCardHeadRE = regexp.MustCompile(`^(\S.*)` + agyAsksFor + `(\S.*)$`)
	agyCardKeysRE = regexp.MustCompile(`^\S+ approve · ((?:(?:ctrl|alt|shift)\+)*[a-z0-9]) manage$`)
	agyAskingRE   = regexp.MustCompile(`↑/↓ navigate · 1/\d+ select · enter confirm · esc cancel`)
	agyViewRE     = regexp.MustCompile(`↑/↓ scroll · .*esc back`)
	agyRespondRE  = regexp.MustCompile(` · ([a-z0-9]) respond · `)
)

// SubagentScreen is what Antigravity CLI shows of a subagent.
type SubagentScreen int

const (
	// SubagentNone is any screen but a subagent's view.
	SubagentNone SubagentScreen = iota
	// SubagentOpen is a subagent's view without options to choose from.
	SubagentOpen
	// SubagentAsking is a subagent's view with the options of its request.
	SubagentAsking
)

// SubagentView tells which view of a subagent capture shows.
func SubagentView(agent, capture string) SubagentScreen {
	if agent != "agy" {
		return SubagentNone
	}
	p := newParser(agent, capture)
	return p.agyView()
}

// SubagentWaiting reports whether capture shows that a subagent waits for an
// approval, also when too little of the request is on screen to read it.
func SubagentWaiting(agent, capture string) bool {
	if agent != "agy" {
		return false
	}
	p := newParser(agent, capture)
	if _, _, _, ok := p.agyCard(); ok {
		return true
	}
	return p.agyView() == SubagentAsking || p.agyView() == SubagentOpen && agyRespondRE.MatchString(p.agyFooter())
}

// SameSubagentRequest reports whether a and b are one request of a subagent,
// drawn at two widths.
func SameSubagentRequest(a, b *model.Dialog) bool {
	return a != nil && b != nil && a.Subagent && b.Subagent && a.Title == b.Title &&
		sameWrapped(a.Body, b.Body)
}

// sameWrapped reports whether a and b are the same text with its lines broken
// in other places. A break stands for nothing or for the spaces at it; within a
// line the two must agree exactly.
func sameWrapped(a, b []string) bool {
	x, y := []rune(strings.Join(a, "\n")), []rune(strings.Join(b, "\n"))
	skip := func(s []rune, i int) int {
		for i < len(s) && unicode.IsSpace(s[i]) {
			i++
		}
		return i
	}
	i, j := 0, 0
	for i < len(x) && j < len(y) {
		switch {
		case x[i] == '\n' || y[j] == '\n':
			i, j = skip(x, i), skip(y, j)
		case x[i] == y[j]:
			i, j = i+1, j+1
		default:
			return false
		}
	}
	return i == len(x) && j == len(y) && len(x) > 0
}

// agySubagent reads a subagent's request off its card or its view. ok is true
// on either, also with a nil dialog: no other reading of that screen counts.
func (p *parser) agySubagent() (d *model.Dialog, ok bool) {
	if first, last, key, ok := p.agyCard(); ok {
		// A card that starts on the top row may have lost its heading there,
		// and a line of the command could pass for one.
		m := agyCardHeadRE.FindStringSubmatch(p.text(first))
		if first == 0 || m == nil || !isRule(p.text(first+1)) {
			return nil, true
		}
		return p.agyRequest(m[1], m[2], first+2, last, key, nil), true
	}

	view := p.agyView()
	if view == SubagentNone {
		return nil, false
	}
	return p.agyViewRequest(view), true
}

// agyViewRequest reads the request in a subagent's view, nil when it has none
// or not all of it is on screen.
func (p *parser) agyViewRequest(view SubagentScreen) *model.Dialog {
	top := p.below(-1)
	crumbs := strings.Split(p.text(top), agyCrumb)
	at := -1
	for i := range p.lines {
		if p.text(i) != agyApproval {
			continue
		}
		if at >= 0 {
			// The subagent's prompt is on this screen too and can hold
			// anything: two headings cannot be told apart.
			return nil
		}
		at = i
	}
	if len(crumbs) < 2 || at < 0 {
		return nil
	}
	tool := strings.TrimPrefix(p.text(at+1), "> ")
	end := at + 2
	for end < len(p.lines) && !isRule(p.text(end)) {
		end++
	}
	if end == len(p.lines) || !strings.HasPrefix(p.text(p.below(end)), agyTrajectory) {
		return nil
	}
	who := crumbs[len(crumbs)-1]
	if view == SubagentOpen {
		m := agyRespondRE.FindStringSubmatch(p.agyFooter())
		if m == nil {
			return nil
		}
		return p.agyRequest(who, tool, at+2, end, m[1], nil)
	}
	// The options are the last rows, counting down to 1.
	from, want := end, 0
	for i := p.above(end); i > at+1; i-- {
		m := numberedRE.FindStringSubmatch(p.lines[i].String())
		if m == nil {
			return nil
		}
		n := int(m[3][0] - '0')
		if len(m[3]) != 1 || want != 0 && n != want {
			return nil
		}
		if from, want = i, n-1; want == 0 {
			break
		}
	}
	if want != 0 || from == end {
		return nil
	}
	var options []model.DialogOption
	cursor := -1
	for i := from; i < end; i++ {
		m := numberedRE.FindStringSubmatch(p.lines[i].String())
		if m == nil {
			continue
		}
		if m[2] != "" {
			cursor = len(options)
		}
		options = append(options, model.DialogOption{
			Index: len(options), Number: len(options) + 1, Label: strings.TrimSpace(m[4]),
		})
	}
	d := p.agyRequest(who, tool, at+2, from, "", options)
	if d != nil {
		d.Cursor = cursor
	}
	return d
}

// agyRequest builds the dialog of who's request to use tool, whose text is on
// the lines from first up to end. Without options it has those of the view that
// key opens. Esc never refuses a request, so it cannot be dismissed.
func (p *parser) agyRequest(who, tool string, first, end int, key string, options []model.DialogOption) *model.Dialog {
	var body []string
	for i := first; i < end; i++ {
		if t := p.text(i); t != "" {
			body = append(body, t)
		}
	}
	if len(body) == 0 || who == "" || tool == "" {
		return nil
	}
	if options == nil {
		options = []model.DialogOption{
			{Index: 0, Number: 1, Label: agyApproveOnce},
			{Index: 1, Number: 2, Label: agyDeny},
		}
	}
	d := &model.Dialog{
		Title:   who + agyAsksFor + tool,
		Context: strings.Join(body, "\n"),
		Options: options, Layout: LayoutList,
		Subagent: true, OpenKey: key, Body: body,
	}
	// Of the whole text, which the context shown may cut.
	d.ID = fingerprint(p.agent, d)
	d.Context = truncate(d.Context, maxContext)
	return d
}

// agyCard finds the card above the input box: its first row, the row with its
// keys and the key that opens the subagent's view.
func (p *parser) agyCard() (first, last int, key string, ok bool) {
	for last = len(p.lines) - 1; last >= 0 && !p.lines[last].gutter; last-- {
	}
	if last < 0 || last+2 >= len(p.lines) || !isRule(p.text(last+1)) || !strings.HasPrefix(p.text(last+2), ">") {
		return 0, 0, "", false
	}
	m := agyCardKeysRE.FindStringSubmatch(p.text(last))
	if m == nil {
		return 0, 0, "", false
	}
	for first = last; first > 0 && p.lines[first-1].gutter; first-- {
	}
	return first, last, m[1], true
}

// agyInputBelow reports whether the input box is drawn below line i. A dialog
// of the main agent takes the box's place, so options above one are a list in a
// reply. The footer of a working agent, "esc to cancel", would pass for their
// key hint.
func (p *parser) agyInputBelow(i int) bool {
	for i++; i+1 < len(p.lines); i++ {
		if isRule(p.text(i)) && strings.HasPrefix(p.text(i+1), ">") {
			return true
		}
	}
	return false
}

// agyView tells a subagent's view by the keys at its bottom: its heading
// scrolls away.
func (p *parser) agyView() SubagentScreen {
	switch footer := p.agyFooter(); {
	case agyAskingRE.MatchString(footer):
		return SubagentAsking
	case agyViewRE.MatchString(footer):
		return SubagentOpen
	}
	return SubagentNone
}

// agyFooter is the text of the last rows on one line.
func (p *parser) agyFooter() string {
	var rows []string
	for i := len(p.lines) - 1; i >= 0 && len(rows) < agyFooterLines; i-- {
		if t := p.text(i); t != "" {
			rows = append([]string{t}, rows...)
		}
	}
	return strings.Join(rows, " ")
}

// below returns the nearest non-blank line below i, or -1.
func (p *parser) below(i int) int {
	for j := i + 1; j < len(p.lines); j++ {
		if p.text(j) != "" {
			return j
		}
	}
	return -1
}
