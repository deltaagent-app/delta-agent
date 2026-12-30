package prompt

import (
	"strings"
	"unicode/utf8"
)

// OpenCodeStartup is what an OpenCode 2 TUI shows while it opens a session.
type OpenCodeStartup int

const (
	// OpenCodeLoading is any other screen: the TUI is still starting, or it
	// shows something these rules do not know.
	OpenCodeLoading OpenCodeStartup = iota
	// OpenCodeReady is the composer with its agent and model row
	// ("Build · <model>") under the input. The box and its status bar are
	// drawn seconds before that row, and input typed in between is lost.
	// OpenCode 2.7 first draws the row with the model "(unavailable)", until
	// its provider is loaded, and a prompt sent then stays in the composer:
	// that is still loading.
	OpenCodeReady
	// OpenCodeLocationLost is the "Session location unavailable" screen the
	// TUI shows in place of the composer when its first sync of the session's
	// directory fails. OpenCode 2.0 shows it for any failure of that sync,
	// including a 503 when the server's plugins take longer than its 5 s
	// wait to activate. Enter on it opens the worktree picker.
	OpenCodeLocationLost
	// OpenCodePickerCurrent is that picker with the session's own directory
	// listed first under "Current" (marked ● in 2.0, or ▪ with the "┃"
	// selection bar on it in 2.4), where the picker starts.
	// Enter there moves the session onto the directory it already has, which
	// syncs it again and brings the composer back.
	OpenCodePickerCurrent
	// OpenCodePicker is the picker without that entry: still loading its
	// list, or the session's directory is gone. Enter would move the session
	// somewhere else.
	OpenCodePicker
)

// OpenCodeStartupScreen classifies a capture of an OpenCode TUI that is
// opening a session (agent.read, visible, with or without ANSI styling).
func OpenCodeStartupScreen(capture string) OpenCodeStartup {
	lines, _ := splitStyled(capture)
	if picker, current := opencodePicker(lines); picker {
		if current {
			return OpenCodePickerCurrent
		}
		return OpenCodePicker
	}
	if opencodeLocationLost(lines) {
		return OpenCodeLocationLost
	}
	if opencodeComposerReady(lines) {
		return OpenCodeReady
	}
	return OpenCodeLoading
}

// opencodePicker finds the worktree picker: its "Worktrees" title and its key
// hint row. current reports that the first entry, under "Current", is marked
// as the session's own directory.
func opencodePicker(lines []line) (picker, current bool) {
	title, hints := -1, -1
	for i, l := range lines {
		text := strings.TrimSpace(l.String())
		switch {
		case title < 0 && strings.HasPrefix(text, "Worktrees"):
			title = i
		case title >= 0 && strings.Contains(text, "move ctrl+m"):
			hints = i
		}
	}
	if title < 0 || hints < 0 {
		return false, false
	}
	entries := []line{}
	for _, l := range lines[title+1 : hints] {
		if text := strings.TrimSpace(l.String()); text != "" && text != "Search" {
			entries = append(entries, l)
		}
	}
	if len(entries) < 2 || strings.TrimSpace(entries[0].String()) != "Current" {
		return true, false
	}
	own := strings.TrimSpace(entries[1].String())
	// OpenCode 2.0 marks the session's own directory "● " and shows the
	// selection by colour only; the picker opens on that entry. OpenCode 2.4
	// marks it "▪ " and draws the selection as a "┃" bar in front of the
	// entry, so the entry counts only while that bar is on it.
	return true, strings.HasPrefix(own, "● ") || (entries[1].gutter && strings.HasPrefix(own, "▪ "))
}

// opencodeLocationLost finds the recovery screen by its title and its only
// action.
func opencodeLocationLost(lines []line) bool {
	title := false
	for _, l := range lines {
		text := strings.TrimSpace(l.String())
		switch {
		case strings.Contains(text, "Session location unavailable"):
			title = true
		case title && strings.HasPrefix(text, "Choose directory"):
			return true
		}
	}
	return false
}

// opencodeComposerReady reports whether the last prompt box (its bottom edge
// "╹▀▀…") has the agent and model row above that edge, inside the box's "┃"
// gutter, and the status bar under it names the command palette.
func opencodeComposerReady(lines []line) bool {
	for i := len(lines) - 1; i > 0; i-- {
		if !strings.Contains(lines[i].String(), "╹▀") {
			continue
		}
		above := lines[i-1]
		row := strings.TrimSpace(above.String())
		if !above.gutter || !strings.Contains(row, " · ") || strings.Contains(row, " (unavailable)") {
			return false
		}
		for _, l := range lines[i+1:] {
			lower := strings.ToLower(l.String())
			if strings.Contains(lower, "ctrl+p commands") || strings.Contains(lower, "ctrl+x commands") {
				return true
			}
		}
		return false
	}
	return false
}

// OpenCodeServerLost reports whether an OpenCode TUI shows its notice that it
// lost its server: a spinner and "Connection lost…", with "Reconnecting to
// the server automatically." under it. OpenCode 2.4 draws it as a toast over
// the conversation. A TUI whose standalone server is still starting shows it
// for a few seconds; one whose server is gone shows it for good and never
// exits. The spinner must sit right before the words, so the same
// words in the conversation do not count.
func OpenCodeServerLost(capture string) bool {
	lines, _ := splitStyled(capture)
	for i, l := range lines {
		if !spinnerBefore(l.String(), "Connection lost") {
			continue
		}
		for _, next := range lines[i+1 : min(len(lines), i+4)] {
			if strings.Contains(next.String(), "Reconnecting to the server automatically") {
				return true
			}
		}
	}
	return false
}

// spinnerBefore reports whether phrase occurs in text right after a braille
// spinner frame (U+2800 to U+28FF) and blanks.
func spinnerBefore(text, phrase string) bool {
	for from := 0; ; {
		at := strings.Index(text[from:], phrase)
		if at < 0 {
			return false
		}
		at += from
		r, _ := utf8.DecodeLastRuneInString(strings.TrimRight(text[:at], " "))
		if r >= 0x2800 && r <= 0x28ff {
			return true
		}
		from = at + len(phrase)
	}
}
