package agentadapter

import (
	"fmt"
	"regexp"
)

// Status values matching termhost/herdr conventions.
const (
	StatusIdle    = "idle"
	StatusWorking = "working"
	StatusBlocked = "blocked"
)

// StatusMatcher evaluates compiled declarative status regex rules.
type StatusMatcher struct {
	working      []*regexp.Regexp
	blocked      []*regexp.Regexp
	idle         []*regexp.Regexp
	skip         []*regexp.Regexp
	titleWorking *regexp.Regexp
	titleIdle    *regexp.Regexp
}

// CompileStatus compiles all regexes in spec.
func CompileStatus(spec StatusSpec) (*StatusMatcher, error) {
	m := &StatusMatcher{}
	var err error
	if m.working, err = compileList("status.working", spec.Working); err != nil {
		return nil, err
	}
	if m.blocked, err = compileList("status.blocked", spec.Blocked); err != nil {
		return nil, err
	}
	if m.idle, err = compileList("status.idle", spec.Idle); err != nil {
		return nil, err
	}
	if m.skip, err = compileList("status.skip", spec.Skip); err != nil {
		return nil, err
	}
	if spec.TitleWorking != "" {
		if m.titleWorking, err = regexp.Compile(spec.TitleWorking); err != nil {
			return nil, fmt.Errorf("status.title_working: %w", err)
		}
	}
	if spec.TitleIdle != "" {
		if m.titleIdle, err = regexp.Compile(spec.TitleIdle); err != nil {
			return nil, fmt.Errorf("status.title_idle: %w", err)
		}
	}
	return m, nil
}

// Match classifies a terminal screen in priority order: skip, blocked,
// working, idle. Returns empty state when no rule matches.
func (m *StatusMatcher) Match(lines []string, title string) (state string, skip bool, rule string) {
	if m == nil {
		return "", false, ""
	}
	if anyMatch(m.skip, lines) {
		return "", true, "custom_skip"
	}
	if anyMatch(m.blocked, lines) {
		return StatusBlocked, false, "custom_blocked"
	}
	if m.titleWorking != nil && m.titleWorking.MatchString(title) {
		return StatusWorking, false, "custom_title_working"
	}
	if anyMatch(m.working, lines) {
		return StatusWorking, false, "custom_working"
	}
	if anyMatch(m.idle, lines) {
		return StatusIdle, false, "custom_idle"
	}
	if m.titleIdle != nil && m.titleIdle.MatchString(title) {
		return StatusIdle, false, "custom_title_idle"
	}
	return "", false, ""
}

func compileList(field string, patterns []string) ([]*regexp.Regexp, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	out := make([]*regexp.Regexp, 0, len(patterns))
	for i, pat := range patterns {
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("%s[%d] (%q): %w", field, i, pat, err)
		}
		out = append(out, re)
	}
	return out, nil
}

func anyMatch(res []*regexp.Regexp, lines []string) bool {
	for _, re := range res {
		for _, l := range lines {
			if re.MatchString(l) {
				return true
			}
		}
	}
	return false
}
