package termhost

import (
	"regexp"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/prompt"
)

// Agent statuses, as herdr reports them.
const (
	statusUnknown = "unknown"
	statusIdle    = "idle"
	statusWorking = "working"
	statusBlocked = "blocked"
)

// screen is what the status rules read: the visible screen as plain text,
// the window title and the last progress report the agent set.
type screen struct {
	lines    []string // visible rows, trailing blanks trimmed
	lower    []string // lines, lower-cased
	title    string
	progress string // payload of the last OSC 9;4, e.g. "4;0"
	alt      bool   // the alternate screen is active
}

func newScreen(text, title, progress string, alt bool) screen {
	lines := strings.Split(text, "\n")
	lower := make([]string, len(lines))
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
		lower[i] = strings.ToLower(lines[i])
	}
	return screen{lines: lines, lower: lower, title: title, progress: progress, alt: alt}
}

// verdict is one classification. skip means the screen is one the status
// cannot be read from (a transcript viewer, a model picker): the previous
// status stands. state is "" when no rule recognised the screen.
//
// early marks an idle read from an input box the agent also draws before it
// can take input. It counts once the agent's UI has been recognised; before
// that it is no verdict (applyVerdictLocked), and only fallbackReady may take
// it as ready.
type verdict struct {
	state string
	skip  bool
	rule  string
	early bool
}

// classify reads an agent's status from its screen. The rules follow what
// each agent draws: a busy spinner or an interrupt hint while it works, a
// dialog footer while it waits on an answer and its input box while idle.
// Rules are tried in priority order and the first match wins.
func classify(kind string, s screen) verdict {
	switch kind {
	case "claude":
		return classifyClaude(s)
	case "codex":
		return classifyCodex(s)
	case "opencode":
		return classifyOpenCode(s)
	case "agy":
		return classifyAgy(s)
	default:
		if state, skip, rule, ok := agentadapter.MatchStatus(kind, s.lines, s.title); ok {
			return verdict{state: state, skip: skip, rule: rule}
		}
	}
	return classifyGeneric(s)
}

// ---- Claude Code ----

var (
	// The title carries a braille spinner (half circles since 2.1.228) while a
	// turn runs and "✳ " once it is idle.
	claudeTitleBusyRE = regexp.MustCompile(`^[\x{2800}-\x{28FF}\x{25D0}-\x{25D3}] `)
	claudeTurnRE      = []*regexp.Regexp{
		regexp.MustCompile(`^\s*[⏸⏵].*esc to interrupt(?:\s|·|$)`),
		regexp.MustCompile(`^\s*[*·✢✳✶✻✽]\s+\S.*…(?:\s+\(\d+[smh](?:\s|·)|\s*$)`),
		regexp.MustCompile(`^\s*[*·✢✶✻✽]\s+Waiting for [1-9]\d* background agents? to finish\s*$`),
	}
	claudeYesNoRE = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^\s*❯?\s*yes\b`),
		regexp.MustCompile(`(?i)^\s*❯?\s*1\.\s*yes\b`),
		regexp.MustCompile(`(?i)^\s*❯?\s*2\.\s*yes\b`),
		regexp.MustCompile(`(?i)^\s*❯?\s*2\.\s*no\b`),
		regexp.MustCompile(`(?i)^\s*❯?\s*3\.\s*no\b`),
	}
	claudeMCPInputRE   = regexp.MustCompile(`(?i)^\s*MCP server ["\x{201C}].+["\x{201D}] requests your input\s*$`)
	claudeAcceptRE     = regexp.MustCompile(`^\s*\x{276F}?\s*(?:Accept|Decline)\b`)
	claudePromptRE     = regexp.MustCompile(`^\s*❯`)
	claudeEmptyCaretRE = regexp.MustCompile(`^\s*❯\s*$`)
	claudeTaskPanelRE  = regexp.MustCompile(`^\s+(?:\d+ tasks? \(|[◻◼✔]\s|…\s+\+\d+\s+pending)`)
	// /btw opens a side question over a running turn.
	claudeBtwRE      = regexp.MustCompile(`^\s*/btw(?:\s|$)`)
	claudeEscCloseRE = regexp.MustCompile(`(?i)esc to close\s*$`)
)

// claudeFormKeys are what a dialog's footer offers beside moving around: to
// pick a row, to tick one (the checkboxes of a question since 2.1.358) or to
// hand in the own words being typed.
var claudeFormKeys = []string{"enter to select", "space to toggle", "enter to submit"}

var claudeNavHints = []string{"tab/arrow keys to navigate", "arrow keys to navigate", "arrows to navigate", "↑/↓ to navigate", "↑↓ to navigate"}

func classifyClaude(s screen) verdict {
	if claudeTitleBusyRE.MatchString(s.title) {
		return verdict{state: statusWorking, rule: "title_working"}
	}
	bottom3 := joinLower(s.bottom(3))
	if strings.Contains(bottom3, "showing detailed transcript") {
		return verdict{skip: true, rule: "transcript_viewer"}
	}
	form := s.claudeFormRegion()
	if strings.Contains(form, "esc to cancel") &&
		(strings.Contains(form, "enter to confirm") ||
			(containsAny(form, claudeFormKeys...) && containsAny(form, claudeNavHints...))) {
		return verdict{state: statusBlocked, rule: "blocked_form"}
	}
	whole := s.wholeLower()
	if strings.Contains(whole, "run a dynamic workflow?") && strings.Contains(whole, "esc to cancel") {
		return verdict{state: statusBlocked, rule: "dynamic_workflow"}
	}
	if strings.Contains(whole, "esc to cancel") && s.anyLine(claudeMCPInputRE) && s.anyLine(claudeAcceptRE) {
		return verdict{state: statusBlocked, rule: "mcp_elicitation"}
	}
	// Claude asks before it loads CLAUDE.md imports from outside the working
	// directory, at startup, with "No" highlighted. The footer names Enter
	// and Esc but not "esc to cancel".
	after := joinLower(s.afterLastRule())
	if strings.Contains(after, "allow external claude.md file imports?") &&
		containsAny(after, "enter to confirm", "esc to disable") {
		return verdict{state: statusBlocked, rule: "external_imports"}
	}
	// A resumed session of another account: Claude asks before it goes on,
	// and its footer says "esc to exit".
	if strings.Contains(after, "this session belongs to another account") && strings.Contains(after, "enter to confirm") {
		return verdict{state: statusBlocked, rule: "session_account"}
	}
	bottom5 := s.bottom(5)
	if anyLineRE(bottom5, claudeBtwRE) && anyLineRE(bottom5, claudeEscCloseRE) {
		return verdict{state: statusWorking, rule: "btw_overlay"}
	}
	for _, l := range s.bottom(12) {
		for _, re := range claudeTurnRE {
			if re.MatchString(l) {
				return verdict{state: statusWorking, rule: "turn_working"}
			}
		}
	}
	if body := s.promptBoxBody(); body != nil {
		text := joinLower(body)
		if anyLineRE(body, claudePromptRE) && !strings.Contains(text, "enter to select") &&
			!strings.Contains(text, "esc to cancel") && !containsAny(text, claudeNavHints...) {
			return verdict{state: statusIdle, rule: "prompt_box"}
		}
	}
	if strings.Contains(whole, "select model") && strings.Contains(whole, "enter to set as default") &&
		strings.Contains(whole, "esc to cancel") && !strings.Contains(whole, "do you want to proceed?") {
		return verdict{skip: true, rule: "model_picker"}
	}
	if strings.Contains(whole, "do you want to proceed?") &&
		containsAny(whole, "bash command", "bash(", "contains expansion", "tab to amend", "ctrl+e to explain") &&
		s.anyLine(claudeYesNoRE...) {
		return verdict{state: statusBlocked, rule: "bash_permission"}
	}
	if strings.Contains(after, "do you want to proceed?") && strings.Contains(after, "esc to cancel") &&
		s.anyLine(claudeYesNoRE...) {
		return verdict{state: statusBlocked, rule: "permission"}
	}
	if !s.anyLine(claudeEmptyCaretRE) && legacyBlocker(whole) {
		return verdict{state: statusBlocked, rule: "legacy_blocker"}
	}
	// Claude sets its idle title and clears its progress before it draws
	// anything, while the shell's prompt is still on screen; input typed
	// then can land in a startup dialog. Neither counts until the input box
	// (a pair of rules) is drawn.
	if len(s.ruleIndexes()) >= 2 {
		if strings.HasPrefix(s.title, "✳ ") {
			return verdict{state: statusIdle, rule: "title_idle"}
		}
		if strings.HasPrefix(s.progress, "4;0") {
			return verdict{state: statusIdle, rule: "progress_idle"}
		}
	}
	return verdict{}
}

// claudeFormRegion is where Claude draws a dialog's footer: below the last
// horizontal rule, or above it when the rule only separates a task panel.
func (s screen) claudeFormRegion() string {
	rules := s.ruleIndexes()
	if len(rules) == 0 {
		return s.wholeLower()
	}
	last := rules[len(rules)-1]
	after := s.lower[last+1:]
	if len(rules) >= 2 && onlyTaskPanel(s.lines[last+1:]) {
		return joinLower(s.lower[rules[len(rules)-2]+1 : last])
	}
	return joinLower(after)
}

func onlyTaskPanel(lines []string) bool {
	seen := false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if !claudeTaskPanelRE.MatchString(l) {
			return false
		}
		seen = true
	}
	return seen
}

func legacyBlocker(whole string) bool {
	yes := func() bool { return strings.Contains(whole, "yes") || strings.Contains(whole, "❯") }
	switch {
	case strings.Contains(whole, "do you want to") && yes(),
		strings.Contains(whole, "would you like to") && yes(),
		strings.Contains(whole, "waiting for permission"),
		strings.Contains(whole, "do you want to allow this connection?"),
		strings.Contains(whole, "tab to amend"),
		strings.Contains(whole, "ctrl+e to explain"),
		strings.Contains(whole, "do you want to proceed?") && strings.Contains(whole, "esc to cancel"),
		strings.Contains(whole, "review your answers"),
		strings.Contains(whole, "skip interview and plan immediately"):
		return true
	}
	return false
}

// ---- Codex ----

var (
	codexSpinnerRE  = regexp.MustCompile(`(?:^| )[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏](?: |$)`)
	codexYouAreInRE = regexp.MustCompile(`^> You are in \S`)
	codexTrustRE    = regexp.MustCompile(`(?s)Do\s+you\s+trust\s+the\s+contents\s+of\s+this\s+directory\?`)
	codexUpdateRE   = regexp.MustCompile(`(?m)^\s*Update\s+available\s+·`)
	codexUpdateFtRE = regexp.MustCompile(`enter\s+continue\s+·\s+esc\s+skip\s*$`)
	codexTimerRE    = regexp.MustCompile(`^(?:[•◦][ \t]+)?[^\s›•◦■✗✓─].* \((?:[0-9]+[hm] )*[0-9]+s(?: • .+? to interrupt)?\)(?: · .*)?$`)
	codexReconnRE   = regexp.MustCompile(`^(?:[•◦][ \t]+)?Reconnect failed`)
	codexPromptRE   = regexp.MustCompile(`^›`)
)

func classifyCodex(s screen) verdict {
	if prompt.InPassing("codex", strings.Join(s.lines, "\n")) {
		return verdict{state: statusWorking, rule: "question_in_passing"}
	}
	if strings.Contains(s.title, "Action Required") {
		return verdict{state: statusBlocked, rule: "title_blocked"}
	}
	if codexSpinnerRE.MatchString(s.title) {
		return verdict{state: statusWorking, rule: "title_working"}
	}
	tail := s.afterLastPrompt()
	tailText := joinLower(tail)
	if containsAll(tailText, "↑/↓ to scroll", "pgup/pgdn to", "home/end to jump", "q to quit") &&
		containsAny(tailText, "esc to edit prev", "esc/← to edit prev") {
		return verdict{skip: true, rule: "transcript_viewer"}
	}
	top := s.top(20)
	topText := strings.Join(top, "\n")
	if (anyLineRE(top, codexYouAreInRE) || strings.Contains(topText, "Folder access")) &&
		(codexTrustRE.MatchString(topText) ||
			(strings.Contains(topText, "Trust this folder?") && strings.Contains(topText, "Codex can read, edit, and run files here") &&
				containsAny(topText, "Trust and continue", "enter continue"))) {
		return verdict{state: statusBlocked, rule: "trust_directory"}
	}
	bottom := strings.Join(s.bottom(20), "\n")
	if (strings.Contains(bottom, "Update available!") && strings.Contains(bottom, "Update now") &&
		strings.Contains(bottom, "Skip until next version") && strings.HasSuffix(strings.TrimSpace(bottom), "Press enter to continue")) ||
		(codexUpdateRE.MatchString(bottom) && codexUpdateFtRE.MatchString(bottom)) {
		return verdict{state: statusBlocked, rule: "startup_update"}
	}
	if containsAny(tailText, "press enter to confirm or esc to cancel", "enter to submit answer", "enter to submit all", "allow command?") ||
		containsAll(tailText, "enter to submit", "esc to cancel") ||
		containsAll(strings.Join(tail, "\n"), "All Results", "Filesystem Only", "Plugins") {
		return verdict{state: statusBlocked, rule: "strong_blocker"}
	}
	weak := joinLower(s.bottom(12))
	if containsAny(weak, "[y/n]", "yes (y)") ||
		(containsAny(weak, "do you want to", "would you like to") && containsAny(weak, "yes", "❯")) {
		return verdict{state: statusBlocked, rule: "weak_blocker"}
	}
	for _, l := range s.beforeLastPrompt(15) {
		if codexTimerRE.MatchString(l) && !codexReconnRE.MatchString(l) {
			return verdict{state: statusWorking, rule: "timer_working"}
		}
	}
	// The window title is no sign of idle: the shell names it after the
	// command line as it runs Codex, before Codex draws anything, and Codex
	// leaves it that way when its terminal_title is empty. Once the UI has
	// been seen, a screen without a verdict reads idle anyway.
	if anyLineRE(s.lines, codexPromptRE) {
		if codexComposerReady(s) {
			return verdict{state: statusIdle, rule: "composer_idle"}
		}
		return verdict{state: statusIdle, rule: "prompt_idle", early: true}
	}
	return verdict{}
}

// codexBareHint is the whole footer of the input box Codex draws at launch.
const codexBareHint = "? for shortcuts"

// codexComposerReady reports whether Codex's input box belongs to a session
// that can take a prompt. Codex 0.177 draws the box about 80 ms after launch
// with only "? for shortcuts" under it, then spends up to a second deciding
// whether to replace it with its folder-trust question. Once the session is
// configured the footer says more: "← for agents", the context left or the
// configured status line.
func codexComposerReady(s screen) bool {
	rows := s.afterLastPrompt()
	if len(rows) == 0 || !codexPromptRE.MatchString(rows[0]) {
		return false
	}
	hint, more := false, false
	for _, l := range rows[1:] {
		switch t := strings.TrimSpace(l); {
		case t == "":
		case t == codexBareHint:
			hint = true
		case strings.Contains(t, "for shortcuts"):
			hint, more = true, true
		default:
			more = true
		}
	}
	return hint && more
}

// afterLastPrompt returns the rows from Codex's last input marker ("›") on,
// or the whole screen when there is none.
func (s screen) afterLastPrompt() []string {
	for i := len(s.lines) - 1; i >= 0; i-- {
		if codexPromptRE.MatchString(s.lines[i]) {
			return s.lines[i:]
		}
	}
	return s.lines
}

// promptInInput reports whether text still waits in Codex's input box: the
// rows after its last "›" marker hold the end of the prompt, or Codex draws a
// paste placeholder there. A submitted prompt is echoed above the input box,
// so only those rows count; an empty composer says "Ask Codex to do anything"
// and does not match.
func promptInInput(s screen, text string) bool {
	if !anyLineRE(s.lines, codexPromptRE) {
		return false
	}
	tail := strings.Join(s.afterLastPrompt(), "\n")
	if strings.Contains(strings.ToLower(tail), "[pasted") {
		return true
	}
	last := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			last = line
		}
	}
	needle := []rune(withoutSpace(last))
	if len(needle) > 32 {
		needle = needle[len(needle)-32:]
	}
	if len(needle) == 0 {
		return false
	}
	return strings.Contains(withoutSpace(tail), string(needle))
}

// withoutSpace drops every whitespace rune from s.
func withoutSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// beforeLastPrompt returns up to n non-empty rows above Codex's last input
// marker, where its working status line sits.
func (s screen) beforeLastPrompt(n int) []string {
	end := len(s.lines)
	for i := len(s.lines) - 1; i >= 0; i-- {
		if codexPromptRE.MatchString(s.lines[i]) {
			end = i
			break
		}
	}
	return lastNonEmpty(s.lines[:end], n)
}

// ---- OpenCode ----

var (
	opencodeInterruptRE = regexp.MustCompile(`(?i)opencode.*esc (again to )?interrupt`)
	opencodeProgressRE  = regexp.MustCompile(`(■|⬝){4,}`)
	// The session header spins while a new session is set up, before the
	// turn shows its interrupt hint.
	opencodeHeaderBusyRE = regexp.MustCompile(`^\s?[\x{2801}-\x{28FF}] \S`)
)

func classifyOpenCode(s screen) verdict {
	whole := strings.Join(s.lines, "\n")
	lower := s.wholeLower()
	if strings.Contains(whole, "△ Permission required") ||
		(strings.Contains(lower, "esc dismiss") && containsAny(lower, "enter confirm", "enter submit", "enter toggle") &&
			containsAny(lower, "↑↓ select", "⇆ tab")) {
		return verdict{state: statusBlocked, rule: "permission_required"}
	}
	if containsAny(lower, "esc to interrupt", "ctrl+c to interrupt", "press esc to interrupt", "esc interrupt") ||
		anyLineRE(s.lines, opencodeInterruptRE) {
		return verdict{state: statusWorking, rule: "interrupt_hint"}
	}
	if opencodeProgressRE.MatchString(whole) {
		return verdict{state: statusWorking, rule: "progress_bar"}
	}
	if top := s.top(1); len(top) == 1 && opencodeHeaderBusyRE.MatchString(top[0]) {
		return verdict{state: statusWorking, rule: "session_spinner"}
	}
	// The status bar under the prompt names the command palette whenever
	// the prompt takes input, but the box is drawn a few seconds before
	// OpenCode can read from it: until its last row names the agent and the
	// model ("Build · <model>"), Enter is swallowed.
	if containsAny(lower, "ctrl+p commands", "ctrl+x commands") && opencodeAgentLine(s.lines) {
		return verdict{state: statusIdle, rule: "prompt_idle"}
	}
	return verdict{}
}

// opencodeAgentLine reports whether the row above the bottom edge of the
// last prompt box names the agent and its model.
func opencodeAgentLine(lines []string) bool {
	for i := len(lines) - 1; i > 0; i-- {
		if !strings.Contains(lines[i], "╹▀") {
			continue
		}
		row := strings.TrimSpace(lines[i-1])
		row, ok := strings.CutPrefix(row, "┃")
		return ok && strings.Contains(strings.TrimSpace(row), " · ")
	}
	return false
}

// ---- Antigravity CLI ----

var (
	agyWorkingFooterRE = regexp.MustCompile(`^\s*─{3,}\s*esc to cancel\b`)
	agySpinnerRE       = regexp.MustCompile(`^\s*[\x{2801}-\x{28FF}]+\s+\S`)
)

// classifyAgy follows herdr's agy rules: permission, question and trust
// dialogs are detected by their footer rows, working turns by a braille
// spinner or an "esc to cancel" row under the prompt's bottom border, and
// idle by the shortcut footer or the open slash menu.
func classifyAgy(s screen) verdict {
	bottom2 := joinLower(s.bottom(2))
	if containsAll(bottom2, "navigate", "tab amend") {
		return verdict{state: statusBlocked, rule: "permission_prompt"}
	}
	if containsAll(bottom2, "navigate", "esc skip") {
		return verdict{state: statusBlocked, rule: "question_prompt"}
	}
	if containsAll(bottom2, "enter submit", "esc back") {
		return verdict{state: statusBlocked, rule: "question_writein_prompt"}
	}
	if containsAll(bottom2, "navigate", "space toggle", "enter su") {
		return verdict{state: statusBlocked, rule: "question_prompt"}
	}
	bottom10 := strings.ReplaceAll(joinLower(s.bottom(10)), "\n", " ")
	if containsAll(bottom10, "do you trust the contents of this project?", "yes, i trust this folder", "enter confirm") {
		return verdict{state: statusBlocked, rule: "trust_prompt"}
	}
	if containsAll(bottom10, "yes, allow access", "no, deny access") &&
		containsAll(bottom2, "navigate", "esc to can") {
		return verdict{state: statusBlocked, rule: "file_access_prompt"}
	}
	whole := s.wholeLower()
	if strings.Contains(whole, "requesting permission for:") &&
		(strings.Contains(whole, "do you want to proceed?") ||
			containsAll(whole, "tab amend", "edit command")) {
		return verdict{state: statusBlocked, rule: "legacy_permission_prompt"}
	}
	// A subagent's request leaves the main agent's footer as it is, working
	// or idle.
	if prompt.SubagentWaiting("agy", strings.Join(s.lines, "\n")) {
		return verdict{state: statusBlocked, rule: "subagent_approval"}
	}
	if agyWorkingFooterRE.MatchString(joinLower(s.bottom(2))) {
		return verdict{state: statusWorking, rule: "esc_cancel_footer_working"}
	}
	if anyLineRE(s.bottom(12), agySpinnerRE) {
		return verdict{state: statusWorking, rule: "spinner_working"}
	}
	if containsAll(bottom2, "navigate", "enter select", "tab complete") {
		return verdict{state: statusIdle, rule: "slash_menu_idle"}
	}
	if containsAny(s.wholeLower(), "? for shortcuts") {
		return verdict{state: statusIdle, rule: "shortcuts_footer_idle"}
	}
	return verdict{}
}

// ---- other agents ----

// classifyGeneric covers agent kinds without rules of their own: a common
// approval wording is a dialog, an interrupt hint is a turn.
func classifyGeneric(s screen) verdict {
	bottom := joinLower(s.bottom(12))
	if containsAny(bottom, "[y/n]", "do you want to proceed?", "allow command?") {
		return verdict{state: statusBlocked, rule: "generic_blocker"}
	}
	if containsAny(bottom, "esc to interrupt", "ctrl+c to interrupt", "esc to cancel") {
		return verdict{state: statusWorking, rule: "generic_working"}
	}
	return verdict{}
}

// ---- screen regions ----

func (s screen) wholeLower() string { return strings.Join(s.lower, "\n") }

// bottom returns the last n non-empty rows.
func (s screen) bottom(n int) []string { return lastNonEmpty(s.lines, n) }

// top returns the first n non-empty rows.
func (s screen) top(n int) []string {
	out := make([]string, 0, n)
	for _, l := range s.lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
		if len(out) == n {
			break
		}
	}
	return out
}

func lastNonEmpty(lines []string, n int) []string {
	out := make([]string, 0, n)
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			out = append(out, lines[i])
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// ruleIndexes returns the rows that are horizontal rules: mostly box-drawing
// line characters, at least ten of them.
func (s screen) ruleIndexes() []int {
	var out []int
	for i, l := range s.lines {
		if isRule(l) {
			out = append(out, i)
		}
	}
	return out
}

func isRule(l string) bool {
	rule, other := 0, 0
	for _, r := range l {
		switch {
		case strings.ContainsRune("─━═╌┄┈╍┅┉", r):
			rule++
		case r == ' ':
		default:
			other++
		}
	}
	return rule >= 10 && rule >= 2*other
}

// afterLastRule returns the rows below the last horizontal rule, or every
// row when there is none.
func (s screen) afterLastRule() []string {
	rules := s.ruleIndexes()
	if len(rules) == 0 {
		return s.lower
	}
	return s.lower[rules[len(rules)-1]+1:]
}

// promptBoxBody returns the rows between the last two horizontal rules,
// where Claude draws its input box, or nil.
func (s screen) promptBoxBody() []string {
	rules := s.ruleIndexes()
	if len(rules) < 2 {
		return nil
	}
	return s.lines[rules[len(rules)-2]+1 : rules[len(rules)-1]]
}

func (s screen) anyLine(res ...*regexp.Regexp) bool {
	return anyLineRE(s.lines, res...)
}

func anyLineRE(lines []string, res ...*regexp.Regexp) bool {
	for _, l := range lines {
		for _, re := range res {
			if re.MatchString(l) {
				return true
			}
		}
	}
	return false
}

func joinLower(lines []string) string { return strings.ToLower(strings.Join(lines, "\n")) }

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
