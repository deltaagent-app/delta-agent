package orchestrator

import (
	"context"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// A task's context is the agent's own text (role, delegation note, rubric,
// unattended note, skills, memories, learning capture) followed by Delta Agent's
// (project agents, work tracking, replies, network, connections, secrets, the
// API and artifact guide pointers). When the whole is over maxTaskContextBytes,
// fitTaskContext leaves Delta Agent sections out whole first, then cuts the
// agent's skills short, and only then cuts the end. A marker line at the end
// says what was trimmed; the run's conversation repeats it as a status line.

// contextSection is one "## " block of a task's context.
type contextSection struct {
	// name is how the trim marker names the section.
	name string
	text string
	// drop is 0 for the agent's own text. A Delta Agent section has a drop rank:
	// over the cap the highest rank is left out first, and among equal ranks
	// the later section.
	drop int
}

// Drop ranks of Delta Agent's sections: the subtask protocol goes first
// (few tasks delegate), the issue the task works on last.
const (
	dropWorkTracking = 1
	dropReplies      = 2
	dropReach        = 3 // network, connections, secrets
	dropPlatformAPI  = 4
	dropArtifacts    = 5
	dropSubtasks     = 6
)

// skillsSectionName is the agent's skills, which are cut short only after
// every Delta Agent section is left out.
const skillsSectionName = "Skills"

const (
	// contextTrimPrefix starts the marker line fitTaskContext appends.
	contextTrimPrefix = "[context trimmed to fit 16 KiB: "
	// legacyTruncatedMarker ended a context cut before the trim marker.
	legacyTruncatedMarker = "\n\n[context truncated]"
	// skillsCutNote ends a skills section cut short.
	skillsCutNote = "\n[…]"
	trimLeftOut   = "left out "
	trimSkillsCut = "cut Skills short"
	trimEndCut    = "cut the end"
)

// contextTrim is what fitTaskContext took out of a context.
type contextTrim struct {
	leftOut   []string
	skillsCut bool
	endCut    bool
}

func (t contextTrim) empty() bool {
	return len(t.leftOut) == 0 && !t.skillsCut && !t.endCut
}

// detail is the English summary in the marker and the status line, e.g.
// "left out Project agents, Delta Agent API; cut Skills short".
func (t contextTrim) detail() string {
	var parts []string
	if len(t.leftOut) > 0 {
		parts = append(parts, trimLeftOut+strings.Join(t.leftOut, ", "))
	}
	if t.skillsCut {
		parts = append(parts, trimSkillsCut)
	}
	if t.endCut {
		parts = append(parts, trimEndCut)
	}
	return strings.Join(parts, "; ")
}

func (t contextTrim) marker() string {
	if t.empty() {
		return ""
	}
	return "\n\n" + contextTrimPrefix + t.detail() + "]"
}

func joinSections(sections []contextSection) string {
	texts := make([]string, len(sections))
	for i, s := range sections {
		texts[i] = s.text
	}
	return strings.Join(texts, "\n\n")
}

// fitTaskContext joins the sections and, over maxTaskContextBytes, trims them
// as the comment at the top of this file describes. The result is always
// within the cap and valid UTF-8.
func fitTaskContext(sections []contextSection) string {
	kept := make([]contextSection, 0, len(sections))
	for _, s := range sections {
		if strings.TrimSpace(s.text) != "" {
			kept = append(kept, s)
		}
	}
	text := joinSections(kept)
	if len(text) <= maxTaskContextBytes {
		return text
	}
	var trim contextTrim
	fits := func() bool { return len(text)+len(trim.marker()) <= maxTaskContextBytes }

	// 1. Delta Agent's sections, whole.
	for !fits() {
		at := -1
		for i, s := range kept {
			if s.drop > 0 && (at < 0 || s.drop >= kept[at].drop) {
				at = i
			}
		}
		if at < 0 {
			break
		}
		trim.leftOut = append(trim.leftOut, kept[at].name)
		kept = append(kept[:at], kept[at+1:]...)
		text = joinSections(kept)
	}

	// 2. The agent's skills, from their end, so its memories and the learning
	// capture after them stay whole.
	if !fits() {
		for i, s := range kept {
			if s.name != skillsSectionName {
				continue
			}
			trim.skillsCut = true
			over := len(text) + len(trim.marker()) - maxTaskContextBytes
			keep := len(s.text) - over - len(skillsCutNote)
			header := strings.Index(s.text, "\n")
			if header < 0 || keep <= header {
				trim.skillsCut = false
				trim.leftOut = append(trim.leftOut, s.name)
				kept = append(kept[:i], kept[i+1:]...)
			} else {
				kept[i].text = cutAtRune(s.text, keep) + skillsCutNote
			}
			text = joinSections(kept)
			break
		}
	}

	// 3. The end, as a last resort.
	if !fits() {
		trim.endCut = true
		text = cutAtRune(text, maxTaskContextBytes-len(trim.marker()))
	}
	return text + trim.marker()
}

// cutAtRune returns at most n bytes of s, cut on a UTF-8 boundary, without
// trailing whitespace.
func cutAtRune(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return strings.TrimRight(s, " \t\r\n")
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n")
}

// parseContextTrim reads the trim marker at the end of a stored context. ok
// is false for a context that was not trimmed.
func parseContextTrim(text string) (contextTrim, bool) {
	// A context cut before the trim marker existed lost its end.
	if strings.HasSuffix(text, legacyTruncatedMarker) {
		return contextTrim{endCut: true}, true
	}
	if !strings.HasSuffix(text, "]") {
		return contextTrim{}, false
	}
	at := strings.LastIndex(text, "\n\n"+contextTrimPrefix)
	if at < 0 {
		return contextTrim{}, false
	}
	detail := strings.TrimSuffix(text[at+2+len(contextTrimPrefix):], "]")
	if strings.Contains(detail, "\n") {
		return contextTrim{}, false
	}
	var trim contextTrim
	for _, part := range strings.Split(detail, "; ") {
		switch {
		case strings.HasPrefix(part, trimLeftOut):
			trim.leftOut = strings.Split(strings.TrimPrefix(part, trimLeftOut), ", ")
		case part == trimSkillsCut:
			trim.skillsCut = true
		case part == trimEndCut:
			trim.endCut = true
		}
	}
	return trim, !trim.empty()
}

var msgContextTrimmed = i18n.Define("server.status.contextTrimmed",
	"Delta Agent trimmed this task's context to fit 16 KiB: {detail}.",
	"Status line in a task's conversation when its agent starts. {detail} says, in English, what was taken out, for example \"left out Project agents, Delta Agent API; cut Skills short\".")

// eventContextTrimmed is the timeline event of a context rendered over the cap.
const eventContextTrimmed = "task.context_trimmed"

// recordContextTrim writes the timeline event of a task whose freshly
// rendered context had to be trimmed.
func (o *Orchestrator) recordContextTrim(ctx context.Context, taskID, contextText string) {
	trim, ok := parseContextTrim(contextText)
	if !ok {
		return
	}
	payload := map[string]any{"detail": trim.detail(), "bytes": len(contextText)}
	if len(trim.leftOut) > 0 {
		payload["left_out"] = trim.leftOut
	}
	if trim.skillsCut {
		payload["skills_cut"] = true
	}
	if trim.endCut {
		payload["end_cut"] = true
	}
	o.timeline(ctx, taskID, "", eventContextTrimmed, payload)
}

// noteContextTrim tells the human, on a run that delivers the task's context,
// what was trimmed from it.
func (o *Orchestrator) noteContextTrim(ctx context.Context, task model.Task, run model.Run) {
	if run.Resumed {
		return
	}
	if trim, ok := parseContextTrim(task.Context); ok {
		o.appendRunStatus(ctx, task.ID, run.ID, msgContextTrimmed, i18n.Args{"detail": trim.detail()})
	}
}
