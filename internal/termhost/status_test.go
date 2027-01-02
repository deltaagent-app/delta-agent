package termhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/vt"
)

// renderFixture feeds a herdr capture through the emulator and returns the
// plain screen, as the host would classify it.
func renderFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r", "")
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	term := vt.New(len(lines)+2, 160, vt.Options{})
	_, _ = term.Write([]byte(strings.Join(lines, "\r\n")))
	return term.Visible(false)
}

func TestClassifyFixtures(t *testing.T) {
	cases := []struct {
		file, kind, want string
	}{
		{"claude_idle_prompt.ansi", "claude", statusIdle},
		{"claude_bash.ansi", "claude", statusBlocked},
		{"claude_external_imports.ansi", "claude", statusBlocked},
		{"claude_session_account.ansi", "claude", statusBlocked},
		{"claude_session_copy.ansi", "claude", statusBlocked},
		{"claude_trust.ansi", "claude", statusBlocked},
		{"claude_plan.ansi", "claude", statusBlocked},
		{"claude_plan_again.ansi", "claude", statusBlocked},
		{"claude_question_single.ansi", "claude", statusBlocked},
		{"claude_question_multi.ansi", "claude", statusBlocked},
		{"claude_question_review.ansi", "claude", statusBlocked},
		{"claude_358_bash.ansi", "claude", statusBlocked},
		{"claude_358_plan.ansi", "claude", statusBlocked},
		{"claude_358_question_multi.ansi", "claude", statusBlocked},
		{"claude_358_question_multi_cursor_submit.ansi", "claude", statusBlocked},
		{"claude_358_question_multi_typing.ansi", "claude", statusBlocked},
		{"claude_358_question_review.ansi", "claude", statusBlocked},
		{"claude_358_question_single.ansi", "claude", statusBlocked},
		{"claude_358_question_single_typing.ansi", "claude", statusBlocked},
		{"claude_358_question_steps_q1.ansi", "claude", statusBlocked},
		{"claude_358_question_steps_q2.ansi", "claude", statusBlocked},
		{"claude_358_question_steps_q2_cursor_next.ansi", "claude", statusBlocked},
		{"claude_358_question_steps_q2_toggled.ansi", "claude", statusBlocked},
		{"codex_command.ansi", "codex", statusBlocked},
		{"codex_mcp_tool.ansi", "codex", statusBlocked},
		{"codex_mcp_tool_http.ansi", "codex", statusBlocked},
		{"codex_trust.ansi", "codex", statusBlocked},
		{"codex_idle.ansi", "codex", statusIdle},
		{"codex_idle_footer.ansi", "codex", statusIdle},
		{"codex_179_trust.ansi", "codex", statusBlocked},
		{"codex_179_working.ansi", "codex", statusWorking},
		{"codex_180_command.ansi", "codex", statusBlocked},
		{"codex_180_edit.ansi", "codex", statusBlocked},
		{"codex_180_mcp_form.ansi", "codex", statusBlocked},
		{"codex_180_mcp_tool.ansi", "codex", statusBlocked},
		{"codex_180_mcp_tool_question.ansi", "codex", statusBlocked},
		{"codex_180_question.ansi", "codex", statusBlocked},
		{"codex_180_question_moved.ansi", "codex", statusBlocked},
		{"codex_180_question_narrow.ansi", "codex", statusBlocked},
		{"codex_180_question_no_details.ansi", "codex", statusBlocked},
		{"codex_180_question_notes.ansi", "codex", statusBlocked},
		{"codex_180_question_notes_typed.ansi", "codex", statusBlocked},
		{"codex_180_question_steps_q1.ansi", "codex", statusBlocked},
		{"codex_180_question_steps_q1_back.ansi", "codex", statusBlocked},
		{"codex_180_question_steps_q2.ansi", "codex", statusBlocked},
		{"codex_180_question_passing.ansi", "codex", statusWorking},
		{"opencode_26_startup_loading.ansi", "opencode", ""},
		{"opencode_26_startup_ready.ansi", "opencode", statusIdle},
		{"opencode_26_working.ansi", "opencode", statusWorking},
		{"opencode_26_permission.ansi", "opencode", statusBlocked},
		{"opencode_26_edit.ansi", "opencode", statusBlocked},
		{"opencode_26_question.ansi", "opencode", statusBlocked},
		{"opencode_27_startup_loading.ansi", "opencode", ""},
		{"opencode_27_startup_ready.ansi", "opencode", statusIdle},
		{"opencode_27_working.ansi", "opencode", statusWorking},
		{"opencode_27_permission.ansi", "opencode", statusBlocked},
		{"opencode_27_edit.ansi", "opencode", statusBlocked},
		{"opencode_27_write.ansi", "opencode", statusBlocked},
		{"opencode_27_fetch.ansi", "opencode", statusBlocked},
		{"opencode_27_question.ansi", "opencode", statusBlocked},
		{"opencode_27_question_steps_q1.ansi", "opencode", statusBlocked},
		{"opencode_27_question_steps_q2.ansi", "opencode", statusBlocked},
		{"opencode_27_question_review.ansi", "opencode", statusBlocked},
		{"opencode_idle.ansi", "opencode", statusIdle},
		{"opencode_permission.ansi", "opencode", statusBlocked},
		{"opencode_question_single.ansi", "opencode", statusBlocked},
		{"opencode_question_multi.ansi", "opencode", statusBlocked},
		{"opencode_question_review.ansi", "opencode", statusBlocked},
		{"agy_welcome.ansi", "agy", ""},
		{"agy_166_trust.ansi", "agy", statusBlocked},
		{"agy_166_command.ansi", "agy", statusBlocked},
		{"agy_166_question_single.ansi", "agy", statusBlocked},
		{"agy_166_question_steps_q1.ansi", "agy", statusBlocked},
		{"agy_166_question_steps_q2.ansi", "agy", statusBlocked},
		{"agy_166_working.ansi", "agy", statusWorking},
		{"agy_trust.ansi", "agy", statusBlocked},
		{"agy_trust_moved.ansi", "agy", statusBlocked},
		{"agy_trust_narrow.ansi", "agy", statusBlocked},
		{"agy_question_single.ansi", "agy", statusBlocked},
		{"agy_question_single_writein.ansi", "agy", statusBlocked},
		{"agy_question_single_typing.ansi", "agy", statusBlocked},
		{"agy_question_multi.ansi", "agy", statusBlocked},
		{"agy_question_multi_toggled.ansi", "agy", statusBlocked},
		{"agy_question_multi_typing.ansi", "agy", statusBlocked},
		{"agy_question_multi_narrow.ansi", "agy", statusBlocked},
		{"agy_question_steps_q1.ansi", "agy", statusBlocked},
		{"agy_question_steps_q2.ansi", "agy", statusBlocked},
		{"agy_question_steps_q3.ansi", "agy", statusBlocked},
		{"agy_question_steps_answered.ansi", "agy", statusBlocked},
		{"agy_question_steps_writein_answered.ansi", "agy", statusBlocked},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			s := newScreen(renderFixture(t, c.file), "", "", c.kind == "opencode")
			v := classify(c.kind, s)
			if v.skip || v.state != c.want {
				t.Fatalf("classify(%s) = %+v, want %s", c.kind, v, c.want)
			}
		})
	}
}

// TestClassifyCodexStartup follows a Codex 0.177.3 launch in a folder it has
// not trusted. The shell names the window after the command line
// as it runs Codex, Codex draws an input box under a bare "? for shortcuts"
// about 80 ms later, and the folder-trust question replaces that box about a
// second after that. Neither the title nor that box shows Codex can take a
// prompt; the box of a configured session, with more in its footer, does.
func TestClassifyCodexStartup(t *testing.T) {
	const shellTitle = "codex --no-daemon"
	shell := newScreen("repo on main\n❯ codex --no-daemon\n", shellTitle, "", false)
	if v := classify("codex", shell); v.state != "" {
		t.Fatalf("shell prompt under the shell's title = %+v, want no verdict", v)
	}
	for _, file := range []string{"codex_startup_splash.ansi", "codex_179_startup.ansi"} {
		splash := classify("codex", newScreen(renderFixture(t, file), shellTitle, "", true))
		if splash.state != statusIdle || !splash.early {
			t.Fatalf("%s = %+v, want an early idle", file, splash)
		}
	}
	trust := classify("codex", newScreen(renderFixture(t, "codex_trust.ansi"), shellTitle, "", true))
	if trust.state != statusBlocked {
		t.Fatalf("trust question = %+v, want blocked", trust)
	}
	for _, c := range []struct{ file, title string }{
		{"codex_idle.ansi", "sandbox5"},
		{"codex_idle_footer.ansi", shellTitle}, // terminal_title = []
		{"codex_179_idle.ansi", shellTitle},
	} {
		v := classify("codex", newScreen(renderFixture(t, c.file), c.title, "", true))
		if v.state != statusIdle || v.early {
			t.Fatalf("%s = %+v, want idle that is not early", c.file, v)
		}
	}
}

// TestCodexLaunchBoxIsNotReady replays the screens of a Codex launch through
// the host's status: the launch box leaves the agent unknown, so nothing is
// typed into a screen about to turn into the trust question.
func TestCodexLaunchBoxIsNotReady(t *testing.T) {
	const shellTitle = "codex --no-daemon"
	read := func(file, title string) verdict {
		return classify("codex", newScreen(renderFixture(t, file), title, "", true))
	}
	splash := read("codex_startup_splash.ansi", shellTitle)
	trust := read("codex_trust.ansi", shellTitle)
	ready := read("codex_idle.ansi", "sandbox5")

	t.Run("trust question", func(t *testing.T) {
		p, a := verdictPane("codex")
		t0 := time.Now()
		step := func(v verdict, at time.Duration) {
			p.lastOutput = t0.Add(at)
			p.applyVerdictLocked(a, v, t0.Add(at))
		}
		step(splash, 80*time.Millisecond)
		if a.status != statusUnknown || a.uiSeen {
			t.Fatalf("launch box: status %s uiSeen %v, want unknown", a.status, a.uiSeen)
		}
		step(trust, 1150*time.Millisecond)
		if a.status != statusBlocked || a.uiSeen {
			t.Fatalf("trust question: status %s uiSeen %v, want blocked", a.status, a.uiSeen)
		}
		// Answered: Codex draws its box again while the session is set up.
		step(splash, 3*time.Second)
		if a.status != statusWorking || a.uiSeen {
			t.Fatalf("launch box after the answer: status %s uiSeen %v, want working", a.status, a.uiSeen)
		}
		step(ready, 4*time.Second)
		step(ready, 4*time.Second+idleSettle)
		if a.status != statusIdle || !a.uiSeen {
			t.Fatalf("configured session: status %s uiSeen %v, want idle", a.status, a.uiSeen)
		}
	})

	t.Run("trusted folder", func(t *testing.T) {
		p, a := verdictPane("codex")
		t0 := time.Now()
		p.lastOutput = t0
		p.applyVerdictLocked(a, splash, t0)
		if a.status != statusUnknown {
			t.Fatalf("launch box: %s, want unknown", a.status)
		}
		p.lastOutput = t0.Add(1200 * time.Millisecond)
		p.applyVerdictLocked(a, ready, t0.Add(1200*time.Millisecond))
		if a.status != statusIdle || !a.uiSeen {
			t.Fatalf("configured session: status %s uiSeen %v, want idle", a.status, a.uiSeen)
		}
		// From then on the bare box is Codex's own too.
		p.applyVerdictLocked(a, splash, t0.Add(5*time.Second))
		if a.status != statusIdle {
			t.Fatalf("box after the UI was seen: %s, want idle", a.status)
		}
	})

	t.Run("footer the rules miss", func(t *testing.T) {
		p, a := verdictPane("codex")
		t0 := time.Now()
		p.lastOutput = t0
		p.applyVerdictLocked(a, splash, t0.Add(codexQuiet-time.Millisecond))
		if a.status != statusUnknown {
			t.Fatalf("box quiet for less than codexQuiet: %s, want unknown", a.status)
		}
		p.applyVerdictLocked(a, splash, t0.Add(codexQuiet))
		if a.status != statusIdle || !a.uiSeen {
			t.Fatalf("box quiet for codexQuiet: status %s uiSeen %v, want idle", a.status, a.uiSeen)
		}
	})

	t.Run("title alone", func(t *testing.T) {
		p, a := verdictPane("codex")
		t0 := time.Now()
		p.lastOutput = t0
		shell := classify("codex", newScreen("❯ codex --no-daemon\n", shellTitle, "", false))
		p.applyVerdictLocked(a, shell, t0.Add(time.Minute))
		if a.status != statusUnknown || a.uiSeen {
			t.Fatalf("shell screen under the shell's title: status %s uiSeen %v, want unknown", a.status, a.uiSeen)
		}
	})
}

func TestPromptInInput(t *testing.T) {
	prompt := "Fix the flaky retry test.\n\nThen run the package tests."
	idle := newScreen(strings.Join([]string{
		"• Fix the flaky retry test.",
		"",
		"› Ask Codex to do anything",
		"",
		"  ? for shortcuts",
	}, "\n"), "", "", false)
	if promptInInput(idle, prompt) {
		t.Fatal("an empty Codex input box matched the prompt")
	}
	// A completed turn echoes the prompt above the box, which must not count.
	answered := newScreen(strings.Join([]string{
		"› Fix the flaky retry test.",
		"",
		"• Patched the retry logic.",
		"",
		"› Ask Codex to do anything",
	}, "\n"), "", "", false)
	if promptInInput(answered, prompt) {
		t.Fatal("an echoed prompt above an empty input box counted as waiting")
	}
	waiting := newScreen(strings.Join([]string{
		"  >_ OpenAI Codex (v0.174.0)",
		"",
		"› Fix the flaky retry test.",
		"",
		"  Then run the package tests.",
	}, "\n"), "", "", false)
	if !promptInInput(waiting, prompt) {
		t.Fatal("a prompt still in Codex's input box was not recognised")
	}
	pasted := newScreen("› [Pasted text #1 +91 lines]\n", "", "", false)
	if !promptInInput(pasted, prompt) {
		t.Fatal("a paste placeholder in Codex's input box was not recognised")
	}
}

func TestClassifyTitles(t *testing.T) {
	blank := "\n\n\n"
	rule := strings.Repeat("─", 40)
	// A box whose body the prompt rule does not recognise: only the title
	// or the progress report can tell that Claude is idle.
	box := "Claude Code\n" + rule + "\n  (unrecognised input line)\n" + rule + "\n"
	cases := []struct {
		name, kind, text, title, progress, want string
	}{
		{"claude spinner title", "claude", blank, "⠐ Working on it", "", statusWorking},
		{"claude idle title", "claude", box, "✳ Claude Code", "", statusIdle},
		{"claude progress cleared", "claude", box, "", "4;0", statusIdle},
		{"codex action required", "codex", blank, "Action Required", "", statusBlocked},
		{"codex spinner", "codex", blank, "⠋ codex", "", statusWorking},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := classify(c.kind, newScreen(c.text, c.title, c.progress, false))
			if v.skip || v.state != c.want {
				t.Fatalf("got %+v, want %s", v, c.want)
			}
		})
	}
}

func TestClassifyClaudeTitleBeforeUI(t *testing.T) {
	// Claude sets its idle title about a second before it draws: the shell
	// prompt that launched it is still the whole screen.
	shell := "repo on master took 2s\n❯ claude\n"
	for _, c := range []struct{ title, progress string }{
		{"✳ Claude Code", ""},
		{"", "4;0"},
	} {
		v := classify("claude", newScreen(shell, c.title, c.progress, false))
		if v.state != "" {
			t.Fatalf("title %q progress %q over the shell prompt = %+v, want no verdict", c.title, c.progress, v)
		}
	}
}

func TestClassifyUnknownUntilUIRecognized(t *testing.T) {
	// A shell prompt or a banner is not an idle agent: the host must not
	// report idle before the agent's own UI is on screen.
	for _, kind := range []string{"claude", "codex"} {
		v := classify(kind, newScreen("$ claude\nLoading...\n", "", "", false))
		if v.state == statusIdle {
			t.Fatalf("%s: a loading screen classified idle (%+v)", kind, v)
		}
	}
}

func TestClassifyClaudeWorking(t *testing.T) {
	screen := strings.Join([]string{
		"> fix the bug",
		"",
		"✻ Pondering… (12s · ↓ 1.2k tokens · esc to interrupt)",
		"",
		strings.Repeat("─", 60),
		"❯ ",
		strings.Repeat("─", 60),
	}, "\n")
	v := classify("claude", newScreen(screen, "", "", false))
	if v.state != statusWorking {
		t.Fatalf("got %+v, want working", v)
	}
}

func TestClassifyOpenCodeBeforeAgentLoads(t *testing.T) {
	box := func(last string) string {
		return strings.Join([]string{
			"                 /update to install v2.4.3",
			"  ┃",
			"  ┃  Ask anything...",
			"  ┃",
			"  ┃" + last,
			"  ╹" + strings.Repeat("▀", 60),
			"  /tmp/x   shift+tab agents  ctrl+p commands",
		}, "\n")
	}
	if v := classify("opencode", newScreen(box(""), "", "", true)); v.state == statusIdle {
		t.Fatalf("prompt box without the agent line = %+v, want no idle", v)
	}
	ready := box("  Build · DeepSeek V4.1 Flash OpenCode Go")
	if v := classify("opencode", newScreen(ready, "", "", true)); v.state != statusIdle {
		t.Fatalf("prompt box with the agent line = %+v, want idle", v)
	}
	// A new session is set up after the first Enter: its header spins
	// before the interrupt hint shows.
	if v := classify("opencode", newScreen(" ⠙ New session                   +\n"+ready, "", "", true)); v.state != statusWorking {
		t.Fatalf("spinning session header = %+v, want working", v)
	}
	if v := classify("opencode", newScreen(" • Pong                          +\n"+ready, "", "", true)); v.state != statusIdle {
		t.Fatalf("settled session header = %+v, want idle", v)
	}
}

func TestClassifyGeneric(t *testing.T) {
	v := classify("aider", newScreen("anything\n", "", "", false))
	if v.state == statusBlocked || v.state == statusWorking {
		t.Fatalf("generic agent got %+v", v)
	}
}

func TestClassifyAgy(t *testing.T) {
	cases := []struct {
		name, text string
		want       string
	}{
		{"permission", "Allow command?\n↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\n", statusBlocked},
		{"question", "Which option?\n↑/↓ Navigate · enter Select · esc Skip\n", statusBlocked},
		{"question write-in", "  Your answer:\n  Teal\n  enter Submit · esc Back\nesc to cancel\n", statusBlocked},
		{"question narrow multi", "  ↑/↓ Navigate · space Toggle · enter Su\nesc to can\n", statusBlocked},
		{"trust", "Do you trust the contents of this project?\nYes, I trust this folder\n↑/↓ Navigate · enter Confirm\n", statusBlocked},
		{"trust wrapped", "Do you trust the contents of this\nproject?\nYes, I trust this folder\n↑/↓ Navigate · enter Confirm\n", statusBlocked},
		{"file access", "File access\n────────\n\nRead: /tmp/demo-repo/.git\n\nAllow access to this file?\n> 1. Yes, allow access\n  2. No, deny access\n\n  ↑/↓ Navigate\nesc to cancel  auto · Gemini Helium · xhigh · ⚑ 1 needs you\n", statusBlocked},
		{"file access narrow", "Allow access to this file?\n> 1. Yes, allow access\n  2. No, deny access\n  ↑/↓ Navigate\nesc to can  ⚑ 1 needs you\n", statusBlocked},
		{"legacy permission", "Requesting permission for: ls\nDo you want to proceed?\n", statusBlocked},
		{"working footer", "running tool\n────\nEsc to cancel\n", statusWorking},
		{"working spinner", "⠋ Thinking about the problem\n", statusWorking},
		{"idle shortcuts", "> \n? for shortcuts\n", statusIdle},
		{"idle slash menu", "/\n↑/↓ Navigate · enter Select · tab Complete\n", statusIdle},
		{"empty", "Welcome to Antigravity\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := classify("agy", newScreen(c.text, "", "", true))
			if v.skip || v.state != c.want {
				t.Fatalf("classify(agy) = %+v, want %s", v, c.want)
			}
		})
	}
}

// A subagent's request blocks the agent whether its main agent works or idles,
// and however little of it is on screen.
func TestClassifyAgySubagent(t *testing.T) {
	cases := map[string]string{
		"agy_167_subagent_create":        statusBlocked,
		"agy_167_subagent_create_open":   statusBlocked,
		"agy_167_subagent_create_closed": statusBlocked,
		"agy_167_subagent_command":       statusBlocked,
		"agy_167_subagent_command_open":  statusBlocked,
		"agy_167_subagent_narrow":        statusBlocked,
		"agy_167_subagent_narrow_open":   statusBlocked,
		"agy_167_subagent_behind":        statusBlocked,
		"agy_167_subagent_long":          statusBlocked,
		"agy_167_subagent_long_open":     statusBlocked,
		"agy_167_subagent_answered":      "",
	}
	for name, want := range cases {
		text := renderFixture(t, name+".ansi")
		if v := classify("agy", newScreen(text, "", "", true)); v.state != want {
			t.Errorf("%s: classify = %+v, want %q", name, v, want)
		}
		working := strings.Replace(text, "? for shortcuts", "esc to cancel  ", 1)
		if v := classify("agy", newScreen(working, "", "", true)); v.state != want {
			t.Errorf("%s with a working main agent: classify = %+v, want %q", name, v, want)
		}
	}
}

func TestSessionFromArgsAgy(t *testing.T) {
	for _, args := range [][]string{
		{"--conversation", "conv_1"},
		{"--resume", "conv_1"},
		{"-r", "conv_1"},
		{"--conversation=conv_1"},
		{"--resume=conv_1"},
	} {
		got := sessionFromArgs("agy", args)
		if got == nil || got.Value != "conv_1" || got.Agent != "agy" {
			t.Errorf("sessionFromArgs(agy, %v) = %+v", args, got)
		}
	}
}
