package orchestrator

import (
	"regexp"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/model"
)

// The report parser reads a model's Markdown answer into the five report
// sections. It is forgiving and pure: it never writes, never fails on a
// shape it did not expect, and leaves a section empty rather than guess.

var (
	headingRE = regexp.MustCompile(`^(#{1,4})[ \t]+(.+?)[ \t#]*$`)
	// A line that is only bold text stands in for a heading: **Evidence**.
	boldHeadingRE = regexp.MustCompile(`^\*\*([^*]+?):?\*\*:?[ \t]*$`)
	fenceRE       = regexp.MustCompile("^[ \t]*(```|~~~)")
	numberingRE   = regexp.MustCompile(`^(\d{1,2}[.)]|[ivx]{1,4}[.)])\s+`)
)

// sectionNames are the headings that name a section exactly.
var sectionNames = map[string]string{
	"summary": model.ReportSummary, "executive summary": model.ReportSummary, "tl;dr": model.ReportSummary,
	"tldr": model.ReportSummary, "overview": model.ReportSummary,
	"evidence": model.ReportEvidence, "findings": model.ReportEvidence, "key findings": model.ReportEvidence,
	"tables": model.ReportTables, "table": model.ReportTables, "data": model.ReportTables, "key figures": model.ReportTables,
	"uncertainties": model.ReportUncertainties, "uncertainty": model.ReportUncertainties,
	"limitations": model.ReportUncertainties, "caveats": model.ReportUncertainties, "open questions": model.ReportUncertainties,
	"recommended actions": model.ReportActions, "recommendations": model.ReportActions, "next steps": model.ReportActions,
	"actions": model.ReportActions, "recommended next steps": model.ReportActions,
}

// sectionOf maps a heading to the section it names, or "" for any other
// heading. A loose match takes any heading mentioning a section's words;
// missing evidence and open questions are uncertainties, so they are
// matched before evidence. A strict match takes the exact names only: a
// sub-heading such as "Data sources" inside a section stays in it.
func sectionOf(heading string, loose bool) string {
	h := strings.ToLower(strings.TrimSpace(heading))
	h = numberingRE.ReplaceAllString(strings.Trim(h, "*_:. "), "")
	h = strings.Trim(h, "*_:. ")
	if key, ok := sectionNames[h]; ok || !loose {
		return key
	}
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(h, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("uncertain", "limitation", "caveat", "gaps", "missing", "open question", "unknown", "assumption", "risk"):
		return model.ReportUncertainties
	case has("recommend", "next step", "action"):
		return model.ReportActions
	case has("summary", "tl;dr", "tldr", "overview", "bottom line"):
		return model.ReportSummary
	case has("evidence", "finding"):
		return model.ReportEvidence
	case has("table", "figures", "key numbers", "data"):
		return model.ReportTables
	}
	return ""
}

// sectionHeading reads a line as a heading that starts a section: a level
// 1 or 2 heading loosely, a deeper one or a bold line only by exact name.
func sectionHeading(line string) (string, int, string) {
	level, h := heading(line)
	if level == 0 {
		return "", 0, ""
	}
	return sectionOf(h, level <= 2 && !boldHeadingRE.MatchString(strings.TrimSpace(line))), level, h
}

// unfence takes off a code fence wrapping the whole answer, as models
// sometimes send Markdown inside ```markdown.
func unfence(text string) string {
	text = strings.TrimSpace(text)
	lines := strings.Split(text, "\n")
	if len(lines) >= 2 && fenceRE.MatchString(lines[0]) && strings.TrimSpace(lines[len(lines)-1]) == strings.TrimSpace(fenceRE.FindString(lines[0])) {
		return strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
	}
	return text
}

// heading reads a line as a heading: its level (bold lines count as 2) and
// text, or 0.
func heading(line string) (int, string) {
	if m := headingRE.FindStringSubmatch(strings.TrimRight(line, " \t")); m != nil {
		return len(m[1]), m[2]
	}
	if m := boldHeadingRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
		return 2, m[1]
	}
	return 0, ""
}

// reportTitle cleans a title the answer gave: one line, no Markdown
// emphasis or control characters, at most 200 bytes.
func reportTitle(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "*_`"))
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	return s
}

// parseReport reads a generation's answer. Text before the first known
// section belongs to the summary; a heading the parser does not know stays
// in the section it appears in; a section named twice is joined. ok is
// false only when no section has any text.
func parseReport(text string) (title string, sections []model.ReportSection, ok bool) {
	bodies := map[string]*strings.Builder{}
	for _, key := range model.ReportSectionKeys {
		bodies[key] = &strings.Builder{}
	}
	current := model.ReportSummary
	fenced := false
	for _, line := range strings.Split(unfence(strings.ReplaceAll(text, "\r\n", "\n")), "\n") {
		if fenceRE.MatchString(line) {
			fenced = !fenced
		}
		if !fenced {
			if key, level, h := sectionHeading(line); level > 0 {
				// The first top heading before any text is the title,
				// unless it is exactly a section's name.
				if level == 1 && title == "" && current == model.ReportSummary &&
					strings.TrimSpace(bodies[current].String()) == "" && sectionOf(h, false) == "" {
					title = reportTitle(h)
					continue
				}
				if key != "" {
					current = key
					continue
				}
			}
		}
		b := bodies[current]
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, key := range model.ReportSectionKeys {
		body := strings.TrimSpace(bodies[key].String())
		ok = ok || body != ""
		sections = append(sections, model.ReportSection{Key: key, Body: body})
	}
	return title, sections, ok
}

// parseSection reads a refine's answer: the one section's Markdown body.
// When a heading names the section asked for, its text is taken and the
// rest (a preamble, other sections) dropped; otherwise the whole answer
// is the body. "" means the answer had no text for it.
func parseSection(text, key string) string {
	text = unfence(strings.ReplaceAll(text, "\r\n", "\n"))
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		if fenceRE.MatchString(line) {
			fenced = !fenced
		}
		if found, _, _ := sectionHeading(line); !fenced && found == key {
			_, sections, _ := parseReport(text)
			for _, s := range sections {
				if s.Key == key {
					return s.Body
				}
			}
		}
	}
	return strings.TrimSpace(text)
}

// reportMarkdown renders a revision as the person copies or exports it,
// and as a refine shows it to the model.
func reportMarkdown(title string, sections []model.ReportSection) string {
	var b strings.Builder
	if title != "" {
		b.WriteString("# " + title + "\n\n")
	}
	for _, s := range sections {
		b.WriteString("## " + reportSectionTitle(s.Key) + "\n\n")
		body := strings.TrimSpace(s.Body)
		if body == "" {
			body = "(empty)"
		}
		b.WriteString(body + "\n\n")
	}
	return strings.TrimSpace(b.String())
}

func reportSectionTitle(key string) string {
	switch key {
	case model.ReportSummary:
		return "Summary"
	case model.ReportEvidence:
		return "Evidence"
	case model.ReportTables:
		return "Tables"
	case model.ReportUncertainties:
		return "Uncertainties"
	case model.ReportActions:
		return "Recommended actions"
	}
	return key
}
