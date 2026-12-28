package prompt

import (
	"regexp"
	"strings"
)

var (
	// codexPassing is the row Codex shows above its input box while a
	// request_user_input_async question is open, with the seconds left once
	// it is about to expire.
	codexPassing = regexp.MustCompile(`^\s*\? \d+ questions?(?: · \d+s)?$`)
	// codexInput starts Codex's input box; a menu's marked row has a number.
	codexInput  = regexp.MustCompile(`^›(?:\s|$)`)
	codexMarked = regexp.MustCompile(`^› \d+\. `)
)

// codexPassingRows is how far above the input box the row can be: its key
// hint, a notice about limits and blank rows come between.
const codexPassingRows = 8

// InPassing reports whether the question open on screen, plain text, is one
// its agent does not wait on. Codex can ask something in passing and works on.
// It then titles its window "Action Required", as for an approval, so the
// status detectors read it blocked although its turn runs. The question is
// dropped when that turn ends, so the row that counts the open ones means that
// the agent works. An approval or a menu takes the place of the input box, and
// then the agent does wait.
func InPassing(agent, screen string) bool {
	if agent != "codex" {
		return false
	}
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !codexInput.MatchString(lines[i]) {
			continue
		}
		if codexMarked.MatchString(lines[i]) {
			return false
		}
		for _, l := range lines[max(0, i-codexPassingRows):i] {
			if codexPassing.MatchString(strings.TrimRight(l, " \t")) {
				return true
			}
		}
		return false
	}
	return false
}
