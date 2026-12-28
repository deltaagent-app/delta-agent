package prompt

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

// The permission requests Delta Agent can answer by rule (model.DialogRequest)
// are read from the screen, so each agent's approval is recognised only in
// the exact shape it draws it, verified against real captures in testdata.
// Anything else (a header the agent does not draw, a second command line in
// the reason text above it, an address cut short) yields no request: a person
// answers such a dialog. Reading too little errs towards asking, reading too
// much would let a rule allow what it does not name.
//
//	Claude Code   ─── rule                    Codex                         OpenCode
//	              Bash command                Would you like to run the     △ Permission required
//	              <description>               following command?
//	              ╌╌╌ rule                    Environment: …                $ go test ./...
//	              go test ./...               Reason: …
//	              ╌╌╌ rule                    $ go test ./...               Allow once  Always allow  Reject
//	              Do you want to proceed?     › 1. Yes, proceed (y)
//	              ❯ 1. Yes
//
// A command too long for one line, or with newlines of its own, is drawn on
// several: behind Claude's "│" gutter, on the lines after Codex's or
// OpenCode's "$ " line. The screen cannot tell where the agent wrapped it
// from where the command breaks, so such a request carries the lines
// (DialogRequest.Lines) and no command; the orchestrator names the command
// only when a pending call in the agent's transcript is the one these lines
// show (ShowsCommand).
//
// Edits are Claude's "Edit file", "Create file" or "Overwrite file" with the
// path under the title, Codex's "Would you like to make the following
// edits?" with one "Destination: <path>" line per file, and OpenCode's
// "→ Edit <path>". Fetches are Claude's "Fetch" dialog, which names the host
// in its header and the address on the body's "url:" line, and OpenCode's
// "% WebFetch <url>". MCP tool calls are Claude's "Tool use" dialog for a
// "<server> — <title> (MCP)" tool, which names the server but only a title
// made from the tool's name, Codex's "Allow the <server> MCP server to run
// tool "<tool>"?", and OpenCode's "⚙ Call tool <server>_<tool>". That name
// cannot be split when either part holds a "_", so OpenCode's request
// carries it whole (DialogRequest.Name) and no server: the orchestrator
// names the server and the tool only when the agent's log holds the call
// (transcript.PendingTools), splitting a direct call's name by the
// run's configured MCP servers. Claude's carries the server and
// the title (DialogRequest.Title): the orchestrator names the tool only
// from the record Delta Agent's hook made of the call
// (transcript.ClaudePendingTools).

const (
	claudeBashTitle      = "Bash command"
	claudeEditTitle      = "Edit file"
	claudeCreateTitle    = "Create file"
	claudeOverwriteTitle = "Overwrite file"
	claudeFetchTitle     = "Fetch"
	claudeToolTitle      = "Tool use"
	claudeEditAsk        = "Do you want to make this edit to "
	claudeCreateAsk      = "Do you want to create "
	claudeOverwriteAsk   = "Do you want to overwrite "
	claudeFetchAsk       = "Do you want to allow Claude to fetch this content?"
	claudeFetchFrom      = "Claude wants to fetch content from "
	claudeFetchURL       = "url: "
	claudeFetchPrompt    = "prompt: "
	claudeMCPSuffix      = " (MCP)"
	claudeServerSep      = " — "
	claudeAbout          = "About the "
	// claudeThisTool names the tool on the row above an MCP approval's
	// question where the "don't ask again" option, which names it, would
	// not fit on one row and says "this tool" instead.
	claudeThisTool = "│ This tool: "
	// claudeGutter marks each line of a value Claude draws on several.
	claudeGutter = "│"

	codexCommandAsk = "Would you like to run the following command?"
	codexEditsAsk   = "Would you like to make the following edits?"
	codexDest       = "Destination: "

	opencodeHeader   = "△ Permission required"
	opencodeEdit     = "→ Edit "
	opencodeFetch    = "% WebFetch "
	opencodeFetchURL = "URL: "
	opencodeTool     = "⚙ Call tool "
	opencodeToolLine = "Tool: "

	commandPrompt = "$ "
)

var (
	// codexToolAskRE is Codex's MCP tool approval question.
	codexToolAskRE = regexp.MustCompile(`^Allow the (\S+) MCP server to run tool "([^"\s]+)"\?$`)
	// claudeSubagentRE is the note Claude appends to the title of a dialog a
	// subagent raised ("Fetch · from the web-fetch agent").
	claudeSubagentRE = regexp.MustCompile(` · from the [\w.:-]+ agent$`)
	// toolNameRE is an MCP server or tool name as a dialog can name it.
	toolNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	// joinedToolRE is OpenCode's name for an MCP tool, "<server>_<tool>"
	// with every other character of either made a "_".
	joinedToolRE = regexp.MustCompile(`^[A-Za-z0-9_-]+_[A-Za-z0-9_-]+$`)
	// asideGapRE separates a line's text from a hint drawn right-aligned on
	// the same row.
	asideGapRE = regexp.MustCompile(` {2,}`)
)

// allowLabels is the label of each agent's allow-once option: it allows the
// one request and leaves the agent's own remembered permissions alone.
var allowLabels = map[string]string{
	"claude":   "Yes",
	"codex":    "Yes, proceed",
	"opencode": "Allow once",
}

// allowLabel is the allow-once label of an agent's dialog for r. Codex's MCP
// tool approval is a form of its own, whose first option is "Allow".
func allowLabel(agent string, r *model.DialogRequest) string {
	if agent == "codex" && r.Kind == model.DialogRequestTool {
		return "Allow"
	}
	return allowLabels[agent]
}

// request sets out.Request when the dialog is a permission request this
// agent draws in a shape the reader knows.
func (p *parser) request(out *model.Dialog, b *block) {
	if out.Multi || len(out.Steps) > 0 || b.layout == LayoutConfirm {
		return
	}
	var req *model.DialogRequest
	switch p.agent {
	case "claude":
		if b.layout == LayoutList {
			req = p.claudeRequest(out, b)
		}
	case "codex":
		if b.layout == LayoutList {
			req = p.codexRequest(out, b)
		}
	case "opencode":
		if b.layout == LayoutButtons {
			req = p.opencodeRequest(b)
		}
	default:
		if spec, ok := agentadapter.LookupDialog(p.agent); ok {
			dreq, allowIdx := declarativeRequest(p, spec, out, b)
			if dreq != nil && validRequest(dreq) {
				dreq.Allow = allowIdx
				out.Request = dreq
			}
			return
		}
	}
	if req == nil || !validRequest(req) {
		return
	}
	req.Allow = allowOption(out, allowLabel(p.agent, req))
	if req.Allow < 0 {
		return
	}
	out.Request = req
}

// allowOption returns the index of the only option labelled label that is
// chosen as is, or -1.
func allowOption(d *model.Dialog, label string) int {
	found := -1
	for _, opt := range d.Options {
		if opt.Label != label {
			continue
		}
		if found >= 0 || opt.Input || opt.Submit || opt.Checked != nil {
			return -1
		}
		found = opt.Index
	}
	return found
}

// validRequest refuses a request whose text cannot be what the agent runs,
// edits, fetches or calls: empty, or holding a character the screen cannot
// show faithfully.
func validRequest(r *model.DialogRequest) bool {
	switch r.Kind {
	case model.DialogRequestCommand:
		if len(r.Lines) == 0 {
			return r.Command != "" && plainText(r.Command)
		}
		if r.Command != "" {
			return false
		}
		for _, l := range r.Lines {
			if l == "" || !plainText(l) {
				return false
			}
		}
		return true
	case model.DialogRequestEdit:
		if len(r.Paths) == 0 {
			return false
		}
		for _, p := range r.Paths {
			if p == "" || !plainText(p) || strings.HasSuffix(p, "…") {
				return false
			}
		}
		return true
	case model.DialogRequestFetch:
		return FetchHost(r.URL) != ""
	case model.DialogRequestTool:
		if r.Name != "" {
			// Named apart only by the agent's log, never off the screen.
			return joinedToolRE.MatchString(r.Name) && r.Server == "" && r.Tool == "" && r.Title == ""
		}
		if r.Title != "" {
			// Named only by the agent's record of the call.
			return toolNameRE.MatchString(r.Server) && r.Tool == "" && plainText(r.Title)
		}
		return toolNameRE.MatchString(r.Server) && (r.Tool == "" || toolNameRE.MatchString(r.Tool))
	}
	return false
}

// plainText reports whether s holds no control character and no ellipsis,
// which an agent draws in place of text it cut.
func plainText(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '…' {
			return false
		}
	}
	return true
}

// FetchHost returns the host a fetch request's address names, lower-cased,
// or "" when raw is not an http or https URL with a host name and nothing
// that could hide which host it is (spaces, credentials, a cut-off end).
func FetchHost(raw string) string {
	if raw == "" || !plainText(raw) || strings.ContainsFunc(raw, unicode.IsSpace) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Opaque != "" || u.User != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || strings.ContainsAny(host, "%[]:") {
		return ""
	}
	return host
}

// ShowsCommand reports whether lines, a command as a dialog draws it over
// several lines (DialogRequest.Lines), show command: its text is the lines'
// text in order, with nothing but whitespace where one line ends and the next
// begins (a wrap at a space, a newline of the command's own, the indentation
// the dialog trims) or nothing at all (a wrap inside a word). Within a line
// the text must agree exactly.
func ShowsCommand(lines []string, command string) bool {
	rest := command
	seen := false
	for _, l := range lines {
		if l == "" {
			continue
		}
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		after, ok := strings.CutPrefix(rest, l)
		if !ok {
			return false
		}
		rest, seen = after, true
	}
	return seen && strings.TrimSpace(rest) == ""
}

// text is line i trimmed, or "" outside the capture.
func (p *parser) text(i int) string {
	if i < 0 || i >= len(p.lines) {
		return ""
	}
	return strings.TrimSpace(p.lines[i].String())
}

// above returns the nearest non-blank line above i, or -1 within maxRegion.
func (p *parser) above(i int) int {
	for j := i - 1; j >= 0 && i-j <= maxRegion; j-- {
		if p.text(j) != "" {
			return j
		}
	}
	return -1
}

// claudeRequest reads Claude Code's Bash, Edit, Create, Overwrite, Fetch
// and MCP tool approvals: a header under a solid rule, a body between two
// dashed rules, and the question on the line above the options. Only an MCP
// tool's "About the …" note may stand between the body and the question.
func (p *parser) claudeRequest(out *model.Dialog, b *block) *model.DialogRequest {
	q := p.above(b.first)
	if q < 0 {
		return nil
	}
	var about []string
	if p.text(q) != out.Question {
		// The narrow MCP approval's "│ This tool: …" row, right above the
		// question, joins the question's paragraph; claudeTool checks it.
		note := p.above(q)
		if note < 0 || !strings.HasPrefix(p.text(note), claudeThisTool) ||
			out.Question != spacesRE.ReplaceAllString(p.text(note)+" "+p.text(q), " ") {
			return nil
		}
		about, q = []string{p.text(note)}, note
	}
	closeRule := p.above(q)
	for closeRule >= 0 && !frameRule(p.text(closeRule)) {
		about = append([]string{p.text(closeRule)}, about...)
		closeRule = p.above(closeRule)
	}
	if closeRule < 0 || !isDashed(p.text(closeRule)) {
		return nil
	}
	var body []string
	openRule := -1
	for j := closeRule - 1; j >= 0 && closeRule-j <= maxRegion; j-- {
		t := p.text(j)
		if frameRule(t) {
			if isDashed(t) {
				openRule = j
			}
			break
		}
		body = append([]string{t}, body...)
	}
	if openRule < 0 {
		return nil
	}
	var header []string
	top := -1
	for j := openRule - 1; j >= 0 && openRule-j <= maxRegion; j-- {
		t := p.text(j)
		if frameRule(t) {
			if !isDashed(t) {
				top = j
			}
			break
		}
		if t != "" && !strings.HasPrefix(t, "Tip:") {
			header = append([]string{t}, header...)
		}
	}
	if top < 0 || len(header) == 0 {
		return nil
	}
	title := claudeTitle(header[0])
	if len(about) > 0 && title != claudeToolTitle {
		return nil
	}

	switch title {
	case claudeToolTitle:
		return claudeTool(header, about)
	case claudeFetchTitle:
		return claudeFetch(out, header, nonBlank(body))
	case claudeBashTitle:
		return claudeCommand(nonBlank(body))
	case claudeEditTitle, claudeCreateTitle, claudeOverwriteTitle:
		// The path is the header's only line under the title, and the
		// question names its file.
		if len(header) != 2 {
			return nil
		}
		file := header[1]
		ask := map[string]string{
			claudeEditTitle:      claudeEditAsk,
			claudeCreateTitle:    claudeCreateAsk,
			claudeOverwriteTitle: claudeOverwriteAsk,
		}[title]
		if out.Question != ask+path.Base(file)+"?" {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{file}}
	}
	return nil
}

// claudeTitle is a dialog title without the hint Claude may draw
// right-aligned on its row and without the note naming the subagent that
// raised it.
func claudeTitle(t string) string {
	t = asideGapRE.Split(t, 2)[0]
	return claudeSubagentRE.ReplaceAllString(t, "")
}

// claudeCommand reads a Bash approval's command: the body's only line, or
// every line behind the "│" gutter Claude draws a command on when it takes
// more than one.
func claudeCommand(lines []string) *model.DialogRequest {
	if len(lines) == 1 && !strings.HasPrefix(lines[0], claudeGutter) {
		return &model.DialogRequest{Kind: model.DialogRequestCommand, Command: lines[0]}
	}
	var shown []string
	for _, l := range lines {
		rest, ok := strings.CutPrefix(l, claudeGutter)
		if !ok {
			return nil
		}
		if rest = strings.TrimSpace(rest); rest != "" {
			shown = append(shown, rest)
		}
	}
	if len(shown) == 0 {
		return nil
	}
	return &model.DialogRequest{Kind: model.DialogRequestCommand, Lines: shown}
}

// claudeFetch reads a Fetch approval: the host in the header, the address
// on the body's first line, and the prompt for the fetched page after it.
// Claude writes the host from the address, so the two must agree.
func claudeFetch(out *model.Dialog, header, body []string) *model.DialogRequest {
	if out.Question != claudeFetchAsk || len(header) != 2 || len(body) == 0 {
		return nil
	}
	host, ok := strings.CutPrefix(header[1], claudeFetchFrom)
	if !ok {
		return nil
	}
	raw, ok := strings.CutPrefix(body[0], claudeFetchURL)
	if !ok {
		return nil
	}
	for i, l := range body[1:] {
		if strings.HasPrefix(l, claudeGutter) {
			if i == 0 && !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(l, claudeGutter)), claudeFetchPrompt) {
				return nil
			}
			continue
		}
		if i != 0 || !strings.HasPrefix(l, claudeFetchPrompt) {
			return nil
		}
	}
	raw = strings.TrimSpace(raw)
	if FetchHost(raw) == "" || FetchHost(raw) != strings.ToLower(strings.TrimSpace(host)) {
		return nil
	}
	return &model.DialogRequest{Kind: model.DialogRequestFetch, URL: raw}
}

// claudeTool reads an MCP tool approval: "<server> — <title> (MCP)" under
// the title, and the "About the <server> — <title>:" note with the tool's
// description, if any, between the arguments and the question. Where its
// "don't ask again" option would not fit on one row, Claude also draws
// "│ This tool: <server> — <title>" (without the title's " Tool:") last,
// above the question; it must name the same tool. The title is made from
// the tool's name, so it is read as the title and the tool is left
// unnamed.
func claudeTool(header, about []string) *model.DialogRequest {
	if len(header) != 2 {
		return nil
	}
	named, ok := strings.CutSuffix(header[1], claudeMCPSuffix)
	if !ok {
		return nil
	}
	server, title, ok := strings.Cut(named, claudeServerSep)
	if !ok || strings.TrimSpace(title) == "" {
		return nil
	}
	if n := len(about); n > 0 && strings.HasPrefix(about[n-1], claudeThisTool) {
		if about[n-1] != claudeThisTool+strings.TrimSuffix(named, " Tool:") {
			return nil
		}
		about = about[:n-1]
	}
	if len(about) > 0 {
		if about[0] != claudeAbout+named {
			return nil
		}
		for _, l := range about[1:] {
			if !strings.HasPrefix(l, claudeGutter) {
				return nil
			}
		}
	}
	return &model.DialogRequest{Kind: model.DialogRequestTool, Server: server, Title: strings.TrimSpace(title)}
}

// codexRequest reads Codex's command, edit and MCP tool approvals: the
// question, then the lines that describe the request, the last of them right
// above the options. The question must be the only one of its kind on
// screen: lines the agent wrote (a reason, a tool's arguments) cannot add a
// second.
func (p *parser) codexRequest(out *model.Dialog, b *block) *model.DialogRequest {
	q := -1
	for j := b.first - 1; j >= 0 && b.first-j <= maxRegion; j-- {
		t := p.text(j)
		if t != codexCommandAsk && t != codexEditsAsk && !codexToolAskRE.MatchString(t) {
			continue
		}
		if q >= 0 {
			return nil
		}
		q = j
	}
	if q < 0 || p.text(q) != out.Question {
		return nil
	}
	if m := codexToolAskRE.FindStringSubmatch(out.Question); m != nil {
		// The form's "Field 1/1" heads the question.
		if !codexFieldRE.MatchString(p.text(p.above(q))) {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestTool, Server: m[1], Tool: m[2]}
	}
	var lines []string
	for j := q + 1; j < b.first; j++ {
		if t := p.text(j); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if out.Question == codexCommandAsk {
		// One "$ " line: the command, which continues on the lines after
		// it when it is drawn on several.
		at := -1
		for i, l := range lines {
			if strings.HasPrefix(l, commandPrompt) {
				if at >= 0 {
					return nil
				}
				at = i
			}
		}
		if at < 0 {
			return nil
		}
		first := strings.TrimSpace(strings.TrimPrefix(lines[at], commandPrompt))
		if at == len(lines)-1 {
			return &model.DialogRequest{Kind: model.DialogRequestCommand, Command: first}
		}
		return &model.DialogRequest{Kind: model.DialogRequestCommand, Lines: append([]string{first}, lines[at+1:]...)}
	}
	// One "Destination: " line per file, all of them last.
	var paths []string
	for i := len(lines) - 1; i >= 0 && strings.HasPrefix(lines[i], codexDest); i-- {
		paths = append([]string{strings.TrimSpace(strings.TrimPrefix(lines[i], codexDest))}, paths...)
	}
	if len(paths) == 0 || countPrefixed(lines, codexDest) != len(paths) {
		return nil
	}
	return &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: paths}
}

// opencodeRequest reads OpenCode's permission panel: its header, then the
// command, which continues on the lines after its "$ " line when it is
// drawn on several, or right under the header "→ Edit <path>",
// "% WebFetch <url>" or "⚙ Call tool <name>", above the row of buttons.
func (p *parser) opencodeRequest(b *block) *model.DialogRequest {
	h := -1
	for j := b.first - 1; j >= 0 && b.first-j <= maxRegion; j-- {
		if p.text(j) == opencodeHeader {
			h = j
			break
		}
	}
	if h < 0 {
		return nil
	}
	if t := p.text(h + 1); strings.HasPrefix(t, opencodeEdit) {
		file := strings.TrimSpace(strings.TrimPrefix(t, opencodeEdit))
		return &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{file}}
	}
	var lines []string
	for j := h + 1; j < b.first; j++ {
		if t := p.text(j); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if raw, ok := strings.CutPrefix(p.text(h+1), opencodeFetch); ok {
		// The address under the header and on the panel's "URL:" line,
		// which is all the panel holds besides.
		raw = strings.TrimSpace(raw)
		if len(lines) != 2 || lines[1] != opencodeFetchURL+raw {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestFetch, URL: raw}
	}
	if name, ok := strings.CutPrefix(p.text(h+1), opencodeTool); ok {
		// The tool's name under the header and on the panel's "Tool:"
		// line, which is all the panel holds besides. OpenCode draws the
		// same panel for any tool a permission rule makes ask, an MCP tool
		// or not: the agent's log tells them apart.
		name = strings.TrimSpace(name)
		if len(lines) != 2 || lines[1] != opencodeToolLine+name {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestTool, Name: name}
	}
	if !strings.HasPrefix(lines[0], commandPrompt) {
		return nil
	}
	first := strings.TrimSpace(strings.TrimPrefix(lines[0], commandPrompt))
	if len(lines) == 1 {
		return &model.DialogRequest{Kind: model.DialogRequestCommand, Command: first}
	}
	if countPrefixed(lines, commandPrompt) != 1 {
		return nil
	}
	return &model.DialogRequest{Kind: model.DialogRequestCommand, Lines: append([]string{first}, lines[1:]...)}
}

// frameRule reports whether t is one of the rules that frame a Claude
// dialog. A line of a multi-line command is drawn behind a "│" gutter and is
// the command's text, whatever it holds.
func frameRule(t string) bool {
	return isRule(t) && !strings.HasPrefix(t, claudeGutter)
}

func nonBlank(lines []string) []string {
	var out []string
	for _, l := range lines {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func countPrefixed(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}
