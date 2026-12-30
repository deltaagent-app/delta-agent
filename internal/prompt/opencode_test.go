package prompt

import (
	"regexp"
	"testing"
)

// sgrRE matches the styling escapes of a capture; removing them leaves what a
// text read of the same screen returns.
var sgrRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

// The opencode_startup_* and opencode_location_* fixtures are herdr 0.9.5
// captures (agent read --source visible --format ansi) of OpenCode 2.0.32
// opening a --standalone session in a git worktree, with local paths replaced
// by a placeholder padded to the same width. The location screens were
// brought up by removing the session's worktree before the TUI started; a
// slow plugin activation (a 503 from the TUI's first sync) draws the same
// screen. In opencode_location_picker the worktree was added back before
// Enter, so the picker lists it under "Current"; in
// opencode_location_picker_other it was not, so only other checkouts are
// offered.
//
// The opencode24_* fixtures are the same screens from OpenCode 2.4.3 under
// herdr 0.9.5 (2 Dec 2026), in a wider pane. Before the composer, 2.4 can
// show "Connection lost… Reconnecting" while its standalone server starts.
// Its picker marks the session's own directory "▪ " instead of "● " and draws
// the selection as a "┃" bar; in opencode24_location_picker_moved the bar was
// moved down to another entry. opencode24_location_move_failed is the
// "Failed to move session" toast over the location screen after Enter on a
// "Current" entry whose directory is gone: 2.4 lists the stale entry until
// its refresh drops it (opencode24_location_picker_other).
func TestOpenCodeStartupScreen(t *testing.T) {
	cases := []struct {
		fixture string
		want    OpenCodeStartup
	}{
		{"opencode_startup_loading", OpenCodeLoading},
		{"opencode_startup_ready", OpenCodeReady},
		{"opencode_idle", OpenCodeReady},
		{"opencode_location_unavailable", OpenCodeLocationLost},
		{"opencode_location_picker", OpenCodePickerCurrent},
		{"opencode_location_picker_other", OpenCodePicker},
		// A permission or question panel replaces the composer's agent row.
		{"opencode_permission", OpenCodeLoading},
		{"opencode_question_single", OpenCodeLoading},
		{"opencode24_connection_lost", OpenCodeLoading},
		{"opencode24_startup_loading", OpenCodeLoading},
		{"opencode24_startup_ready", OpenCodeReady},
		{"opencode24_location_unavailable", OpenCodeLocationLost},
		{"opencode24_location_picker", OpenCodePickerCurrent},
		{"opencode24_location_picker_moved", OpenCodePicker},
		{"opencode24_location_picker_other", OpenCodePicker},
		{"opencode24_location_move_failed", OpenCodeLocationLost},
		{"opencode_26_startup_loading", OpenCodeLoading},
		{"opencode_26_startup_ready", OpenCodeReady},
		{"opencode_26_permission", OpenCodeLoading},
		{"opencode_26_question", OpenCodeLoading},
		{"opencode_27_startup_loading", OpenCodeLoading},
		{"opencode_27_startup_unavailable", OpenCodeLoading},
		{"opencode_27_startup_ready", OpenCodeReady},
		{"opencode_27_permission", OpenCodeLoading},
		{"opencode_27_question", OpenCodeLoading},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			raw := fixture(t, c.fixture)
			if got := OpenCodeStartupScreen(raw); got != c.want {
				t.Errorf("styled: got %d, want %d", got, c.want)
			}
			if got := OpenCodeStartupScreen(sgrRE.ReplaceAllString(raw, "")); got != c.want {
				t.Errorf("text: got %d, want %d", got, c.want)
			}
		})
	}
}

func TestOpenCodeStartupScreenText(t *testing.T) {
	edge := "  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀"
	status := "  ~/repo:main  shift+tab agents  ctrl+p commands"
	cases := []struct {
		name, screen string
		want         OpenCodeStartup
	}{
		{"empty", "", OpenCodeLoading},
		{"box without agent row", "  ┃\n  ┃\n" + edge + "\n" + status, OpenCodeLoading},
		{"agent row", "  ┃\n  ┃  Build · Step 5 OpenCode Go\n" + edge + "\n" + status, OpenCodeReady},
		{"agent row without status bar", "  ┃\n  ┃  Build · Step 5 OpenCode Go\n" + edge, OpenCodeLoading},
		// The footer under a reply also has " · " but is not inside the box.
		{"reply footer above an empty box",
			"     OK\n     Build · Step 5 · 1.9s\n  ┃\n  ┃\n" + edge + "\n" + status, OpenCodeLoading},
		{"older box with an agent row",
			"  ┃\n  ┃  Build · Step 5\n" + edge + "\n     text\n  ┃\n  ┃\n" + edge + "\n" + status, OpenCodeLoading},
		{"location title without its action", "  ┃  △ Session location unavailable\n  ┃", OpenCodeLoading},
		{"picker still loading",
			"      Worktrees    esc\n      Search\n      move ctrl+m  new ctrl+a\n" +
				"  ┃  △ Session location unavailable\n  ┃   Choose directory    enter confirm", OpenCodePicker},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := OpenCodeStartupScreen(c.screen); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

// opencode24_server_lost is the screen of an OpenCode 2.4 run on 3 Dec 2026,
// a day after a global OOM kill took its `opencode serve`, with the brief
// and paths replaced: the "Connection lost" toast over the conversation, the
// spinner still turning and herdr still reporting the agent working.
// opencode24_connection_lost is the same notice on a TUI whose standalone
// server is still starting.
func TestOpenCodeServerLost(t *testing.T) {
	cases := []struct {
		fixture string
		want    bool
	}{
		{"opencode24_server_lost", true},
		{"opencode24_connection_lost", true},
		{"opencode24_startup_ready", false},
		{"opencode24_startup_loading", false},
		{"opencode24_location_unavailable", false},
		{"opencode_idle", false},
		{"opencode_permission", false},
		{"opencode_question_single", false},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			raw := fixture(t, c.fixture)
			if got := OpenCodeServerLost(raw); got != c.want {
				t.Errorf("styled: got %v, want %v", got, c.want)
			}
			if got := OpenCodeServerLost(sgrRE.ReplaceAllString(raw, "")); got != c.want {
				t.Errorf("text: got %v, want %v", got, c.want)
			}
		})
	}
}

// The words alone are not the notice: an agent's reply or a tool's output
// that quotes them, without the spinner in front or the second line under
// it, leaves the run alone.
func TestOpenCodeServerLostNeedsTheToast(t *testing.T) {
	for name, screen := range map[string]string{
		"quoted in the reply": "  ┃  The log says: Connection lost… then\n  ┃  Reconnecting to the server automatically.\n",
		"no second line":      "  ┃  text                ⠸ Connection lost…\n  ┃\n  ┃\n  ┃\n  ┃\n  ┃  Reconnecting to the server automatically.\n",
		"spinner elsewhere":   "  ┃  ⠋ 8 commands  and later Connection lost…\n  ┃  Reconnecting to the server automatically.\n",
	} {
		if OpenCodeServerLost(screen) {
			t.Errorf("%s: read as the server-lost notice:\n%s", name, screen)
		}
	}
	toast := "  ┃  some reply text      ⠦ Connection lost…\n  ┃  more reply text      Reconnecting to the server automatically.\n"
	if !OpenCodeServerLost(toast) {
		t.Errorf("the toast itself was not read as the notice:\n%s", toast)
	}
}
