package prompt

import (
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// OrdinaryQuestion is a question an agent put to the person about its work,
// with fixed answers of its own making.
type OrdinaryQuestion struct {
	// Picks are the indexes of the options that answer it as it was asked.
	Picks []int
	// Write is the index of the option that takes own words, -1 without one.
	Write int
	// Review is the page that hands in the answers given before it.
	Review bool
}

// claudeOwnWords is the row Claude Code 2.1.358 and later close a question with.
const claudeOwnWords = "Type something else"

// agyQuestion starts the line of every question Antigravity asks.
var agyQuestion = regexp.MustCompile(`^Question \d+/\d+:`)

// Question returns d as an ordinary question of the agent, nil for anything
// else the agent waits on: a permission prompt, a plan to approve, a folder to
// trust, a sign-in. An agent of Agent mode answers the first and never the
// others, so only the exact form each CLI draws its questions in counts, as
// recorded in testdata. A CLI without a recorded question (a custom one) has
// none.
func Question(agent string, d *model.Dialog) *OrdinaryQuestion {
	if d == nil || d.Request != nil || len(d.Options) == 0 {
		return nil
	}
	switch agent {
	case "claude":
		if d.Layout != "list" {
			return nil
		}
		if d.Title == claudeReviewTitle && claudeReview(d) {
			return &OrdinaryQuestion{Picks: []int{0}, Write: -1, Review: true}
		}
		chat := -1
		for i, o := range d.Options {
			if o.Label == "Chat about this" {
				chat = i
			}
		}
		// Both rows close every question and no other dialog.
		if q := answers(d, chat, "Type something"); chat >= 0 && q != nil {
			return q
		}
		// Since 2.1.358 there is no chat row. The heading, or the tabs of
		// several questions, and the exact row for own words tell a question
		// from every other dialog: neither is text the agent can write.
		if last := len(d.Options) - 1; chat < 0 && (strings.HasPrefix(d.Title, claudeAsk+" · ") || (d.Title == "" && len(d.Steps) > 1)) {
			if d.Multi {
				last--
			}
			if last > 0 && d.Options[last].Label == claudeOwnWords && (!d.Multi || d.Options[last+1].Submit) {
				return answers(d, -1, claudeOwnWords)
			}
		}
	case "opencode":
		if d.Title != "Questions" {
			return nil
		}
		if d.Layout == "confirm" && len(d.Steps) > 0 && len(d.Options) == 1 && d.Options[0].Submit {
			return &OrdinaryQuestion{Picks: []int{0}, Write: -1, Review: true}
		}
		if d.Layout == "list" {
			return answers(d, -1, "Type your own answer")
		}
	case "agy":
		if d.Layout == "list" && d.Title == "" && agyQuestion.MatchString(d.Question) {
			return answers(d, -1, "Write-in")
		}
	case "codex":
		if !d.AgentAsks || d.Layout != LayoutList || d.Multi || len(d.Options) < 2 {
			return nil
		}
		// The last row is Codex's own and takes own words as a note. Without
		// one it answers nothing, so only the person picks it like that.
		last := len(d.Options) - 1
		if !d.Options[last].Note {
			return nil
		}
		q := &OrdinaryQuestion{Write: last}
		for i := range d.Options[:last] {
			q.Picks = append(q.Picks, i)
		}
		return q
	}
	return nil
}

// answers are the options of d that answer it, nil unless exactly one takes
// own words and says so with write. other is an option that is no answer.
func answers(d *model.Dialog, other int, write string) *OrdinaryQuestion {
	q := &OrdinaryQuestion{Write: -1}
	for i, o := range d.Options {
		switch {
		case o.Input:
			if q.Write >= 0 || !strings.HasPrefix(o.Label, write) {
				return nil
			}
			q.Write = i
		case o.Submit, i == other:
		case d.Multi && o.Checked == nil:
			return nil
		default:
			q.Picks = append(q.Picks, i)
		}
	}
	if q.Write < 0 || len(q.Picks) == 0 {
		return nil
	}
	return q
}
