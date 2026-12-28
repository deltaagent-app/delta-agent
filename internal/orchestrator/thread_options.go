package orchestrator

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

// The answers a reply offers to choose from. The page draws them as buttons
// (suggestedReplies in web/src/lib/agentChat.ts) and the thread waits for one
// (thread_state.go), so both have to find the same ones: a change here is a
// change there, and testdata/reply_options.json is what both are tested on.

const (
	maxReplyOptions    = 6
	maxReplyOptionSize = 140 // UTF-16 units, as a browser counts
	maxAfterOptions    = 240

	// jsSpace is what \s matches in a browser.
	jsSpace = `[\s\v\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`
	// jsAny is what . matches there.
	jsAny = `[^\n\r\x{2028}\x{2029}]`
)

var (
	replyFence    = regexp.MustCompile("^" + jsSpace + "{0,3}(`{3,}|~{3,})")
	replyListItem = regexp.MustCompile(`^(` + jsSpace + `{0,3})(?:[-*+]|[0-9]{1,2}[.)])` + jsSpace + `+(` + jsAny + `+)$`)
	replyIndented = regexp.MustCompile(`^` + jsSpace + `+[^\s\v\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`)
	replyDeep     = regexp.MustCompile(`^` + jsSpace + `{4,}[^\s\v\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`)
	replyAsks     = regexp.MustCompile(`\?` + jsSpace + `*(?:(?:\*\*|_)` + jsSpace + `*)?:?$`)

	inlineLink   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	inlineURL    = regexp.MustCompile(`<(https?://[^>\s\v\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+)>`)
	inlineStrong = regexp.MustCompile(`\*\*(` + jsAny + `+?)\*\*|__(` + jsAny + `+?)__|~~(` + jsAny + `+?)~~`)
	inlineCode   = regexp.MustCompile("`([^`]*)`")
	inlineSpaces = regexp.MustCompile(jsSpace + `+`)
)

func jsTrim(s string) string { return strings.Trim(s, jsSpaces) }

const jsSpaces = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func jsLen(s string) int { return len(utf16.Encode([]rune(s))) }

// replyOptions are the answers a reply offers: when its last list, two to six
// short items of one line, is its ending and a question stands right before or
// after it. Anything else offers none.
func replyOptions(reply string) []string {
	lines := proseLines(strings.TrimRight(reply, jsSpaces))
	end := len(lines) - 1
	var after []string // a short closing question or remark
	for ; end >= 0 && !replyListItem.MatchString(lines[end]); end-- {
		if l := jsTrim(lines[end]); l != "" {
			after = append(after, l)
		}
	}
	slices.Reverse(after)
	closing := strings.Join(after, " ")
	if end < 0 || jsLen(closing) > maxAfterOptions {
		return nil
	}
	var items []string
	indent, start := "", end
	for ; start >= 0; start-- {
		line := lines[start]
		if m := replyListItem.FindStringSubmatch(line); m != nil {
			if len(items) > 0 && m[1] != indent {
				return nil // a nested list is prose, not a menu
			}
			indent = m[1]
			items = append(items, m[2])
			continue
		}
		if jsTrim(line) != "" {
			break
		}
	}
	for _, line := range lines[start+1 : end+1] {
		// So is an item that goes on over a next line.
		if replyDeep.MatchString(line) || replyIndented.MatchString(line) && !replyListItem.MatchString(line) {
			return nil
		}
	}
	before := ""
	if start >= 0 {
		before = jsTrim(lines[start])
	}
	if !replyAsks.MatchString(before) && !strings.Contains(closing, "?") || len(items) < 2 || len(items) > maxReplyOptions {
		return nil
	}
	slices.Reverse(items)
	var out []string
	for _, item := range items {
		o := plainInline(item)
		if o == "" || jsLen(o) > maxReplyOptionSize {
			return nil
		}
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// proseLines are the lines outside fenced code, so that a list in code never
// counts. A fence that is still open leaves none.
func proseLines(text string) []string {
	lines := strings.Split(text, "\n")
	fence := byte(0)
	for i, line := range lines {
		if m := replyFence.FindStringSubmatch(line); m != nil {
			switch fence {
			case 0:
				fence = m[1][0]
			case m[1][0]:
				fence = 0
			}
			lines[i] = ""
		} else if fence != 0 {
			lines[i] = ""
		}
	}
	if fence != 0 {
		return nil
	}
	return lines
}

// plainInline is inline Markdown reduced to the words a reader sees.
func plainInline(text string) string {
	text = inlineLink.ReplaceAllString(text, "$1")
	text = inlineURL.ReplaceAllString(text, "$1")
	text = inlineStrong.ReplaceAllString(text, "$1$2$3")
	text = plainEmphasis(text)
	text = inlineCode.ReplaceAllString(text, "$1")
	return jsTrim(inlineSpaces.ReplaceAllString(text, " "))
}

// plainEmphasis drops the marks of *this* and _this_, unless a word touches
// them from outside. It is a scan: Go's expressions have no lookahead.
func plainEmphasis(text string) string {
	mark := func(i int) bool { return text[i] == '*' || text[i] == '_' }
	// A word character or a star.
	joins := func(i int) bool {
		c := text[i]
		return mark(i) || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	var b strings.Builder
	done := 0
	for i := 0; i < len(text); i++ {
		// The character before belongs to this match, so not to the last one.
		if !mark(i) || i > 0 && (i == done || joins(i-1)) {
			continue
		}
		end := i + 1
		for end < len(text) && !mark(end) && text[end] != '\n' {
			end++
		}
		if end == i+1 || end == len(text) || !mark(end) || end+1 < len(text) && joins(end+1) {
			continue
		}
		b.WriteString(text[done:i] + text[i+1:end])
		done, i = end+1, end
	}
	return b.String() + text[done:]
}
