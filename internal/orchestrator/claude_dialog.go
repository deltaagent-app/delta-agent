package orchestrator

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// What Claude Code asks over stream-json becomes the dialog its terminal app
// would draw, as codex_dialog.go does for Codex. Nothing here talks to Claude.

const (
	claudeAskTool = "can_use_tool"

	claudeQuestionTool = "AskUserQuestion"
	claudePlanTool     = "ExitPlanMode"

	// maxClaudeContext bounds what a dialog shows of an edit or of a tool's
	// arguments. A command is never cut: the person approves all of it.
	maxClaudeContext = 16 << 10

	// claudeRejected is what the terminal app tells Claude when the person
	// says no and adds what to do instead.
	claudeRejected = "The user doesn't want to proceed with this tool use. The tool use was rejected " +
		"(eg. if it was a file edit, the new_string was NOT written to the file). " +
		"To tell you how to proceed, the user said:\n"
	claudeStopped = "The user doesn't want to proceed with this tool use. The tool use was rejected. " +
		"STOP what you are doing and wait for the user to tell you how to proceed."
)

type claudeToolAsk struct {
	Tool        string             `json:"tool_name"`
	DisplayName string             `json:"display_name"`
	Input       json.RawMessage    `json:"input"`
	Description string             `json:"description"`
	Reason      string             `json:"decision_reason"`
	Suggestions []claudeSuggestion `json:"permission_suggestions"`
	// NeedsPerson marks a tool whose answer is more than yes or no.
	NeedsPerson bool   `json:"requires_user_interaction"`
	AutoMode    bool   `json:"auto_mode_offered"`
	AgentID     string `json:"agent_id"`
	Server      struct {
		Name string `json:"name"`
	} `json:"mcp_server"`
}

// claudeSuggestion is a change of permissions Claude offers with a request.
// raw is sent back when the person takes it.
type claudeSuggestion struct {
	raw  json.RawMessage
	Type string `json:"type"`
	// Rules, with Behavior, are of addRules.
	Rules []struct {
		Tool    string `json:"toolName"`
		Content string `json:"ruleContent"`
	} `json:"rules"`
	Behavior    string   `json:"behavior"`
	Directories []string `json:"directories"`
	Mode        string   `json:"mode"`
	Destination string   `json:"destination"`
}

func (s *claudeSuggestion) UnmarshalJSON(raw []byte) error {
	type plain claudeSuggestion
	if err := json.Unmarshal(raw, (*plain)(s)); err != nil {
		return err
	}
	s.raw = slices.Clone(raw)
	return nil
}

// claudeAskOf is req as a dialog, and nil for a request no person can answer.
func claudeAskOf(req agentbridge.Request, pages *askPages) *agentAsk {
	var p claudeToolAsk
	if req.Method != claudeAskTool || json.Unmarshal(req.Params, &p) != nil || p.Tool == "" {
		return nil
	}
	a := &agentAsk{id: req.ID, cancel: askReply{result: claudeDeny(claudeStopped, true)}}
	a.dialog.Layout, a.dialog.Cancelable = prompt.LayoutList, true
	ok := true
	switch {
	case p.Tool == claudeQuestionTool:
		ok = a.claudePage(req, p, pages)
	case p.Tool == claudePlanTool:
		ok = a.claudePlan(p)
	case p.NeedsPerson:
		// Yes alone would answer it with nothing.
		ok = false
	default:
		a.claudeApproval(p)
	}
	if !ok {
		return nil
	}
	if p.AgentID != "" {
		a.dialog.Title += " · from a subagent"
	}
	a.dialog.ID = a.fingerprint(req)
	return a
}

// claudeAllow lets the tool run with input, and takes over the permissions
// offered with the request.
func claudeAllow(input any, permissions ...any) map[string]any {
	r := map[string]any{"behavior": "allow", "updatedInput": input}
	if len(permissions) > 0 {
		r["updatedPermissions"] = permissions
	}
	return r
}

// claudeDeny refuses the tool. stop ends the turn as well, as "No" does in the
// terminal app.
func claudeDeny(message string, stop bool) map[string]any {
	r := map[string]any{"behavior": "deny", "message": message}
	if stop {
		r["interrupt"] = true
	}
	return r
}

func claudeDenyWith(text string) any { return claudeDeny(claudeRejected+text, false) }

func (a *agentAsk) claudeApproval(p claudeToolAsk) {
	d := &a.dialog
	d.Question = "Do you want to proceed?"
	var in struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		Unsandboxed bool   `json:"dangerouslyDisableSandbox"`
		Background  bool   `json:"run_in_background"`

		Path         string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Content      string `json:"content"`
		claudeEdit
		Edits []claudeEdit `json:"edits"`

		URL    string `json:"url"`
		Prompt string `json:"prompt"`
	}
	valid := json.Unmarshal(p.Input, &in) == nil
	// A rule answers only what it reads in full.
	knows := func(members ...string) bool { return valid && p.Reason == "" && onlyMembers(p.Input, members...) }
	var parts []string
	switch {
	case p.Tool == "Bash" && in.Command != "":
		d.Title = "Bash command"
		if in.Unsandboxed {
			d.Title = "Bash command (outside the sandbox)"
		}
		parts = append(parts, "$ "+in.Command, in.Description)
		if in.Background {
			parts = append(parts, "It runs in the background.")
		}
		if knows("command", "description", "timeout", "run_in_background", "dangerouslyDisableSandbox") &&
			!in.Unsandboxed && !strings.ContainsFunc(in.Command, unicode.IsControl) {
			d.Request = &model.DialogRequest{Kind: model.DialogRequestCommand, Command: in.Command}
		}
	case (p.Tool == "Edit" || p.Tool == "MultiEdit") && in.Path != "":
		d.Title, d.Question = "Edit file", "Do you want to make this edit to "+oneLine(in.Path)+"?"
		parts = append(parts, in.Path)
		for _, e := range append([]claudeEdit{in.claudeEdit}, in.Edits...) {
			parts = append(parts, e.text())
		}
		if knows("file_path", "old_string", "new_string", "replace_all", "edits") {
			d.Request = &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{in.Path}}
		}
	case p.Tool == "Write" && in.Path != "":
		d.Title, d.Question = "Write file", "Do you want to write "+oneLine(in.Path)+"?"
		parts = append(parts, in.Path, clipText(in.Content, maxClaudeContext))
		if knows("file_path", "content") {
			d.Request = &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{in.Path}}
		}
	case p.Tool == "NotebookEdit" && in.NotebookPath != "":
		d.Title, d.Question = "Edit notebook", "Do you want to make this edit to "+oneLine(in.NotebookPath)+"?"
		parts = append(parts, clipText(readableParams(p.Input), maxClaudeContext))
		if p.Reason == "" {
			d.Request = &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{in.NotebookPath}}
		}
	case p.Tool == "WebFetch" && in.URL != "":
		d.Title, d.Question = "Fetch", "Do you want to allow Claude to fetch this content?"
		parts = append(parts, in.URL, in.Prompt)
		if knows("url", "prompt") {
			d.Request = &model.DialogRequest{Kind: model.DialogRequestFetch, URL: in.URL}
		}
	default:
		d.Title = oneLine(firstNonEmpty(p.DisplayName, p.Tool))
		if p.Server.Name != "" {
			d.Title = "Tool use: " + oneLine(p.Server.Name+" — "+d.Title) + " (MCP)"
			tool, ok := strings.CutPrefix(p.Tool, transcript.ClaudeToolName(p.Server.Name, ""))
			if ok && tool != "" && p.Reason == "" {
				d.Request = &model.DialogRequest{Kind: model.DialogRequestTool, Server: p.Server.Name, Tool: tool}
			}
		}
		parts = append(parts, clipText(readableParams(p.Input), maxClaudeContext), p.Description)
	}
	if p.Reason != "" {
		parts = append([]string{"Reason: " + p.Reason}, parts...)
	}
	parts = slices.DeleteFunc(parts, func(s string) bool { return strings.TrimSpace(s) == "" })
	d.Context = strings.Join(parts, "\n\n")

	a.option("Yes", "", askReply{result: claudeAllow(p.Input)})
	for _, s := range p.Suggestions {
		if label, detail := s.words(); label != "" {
			a.option(label, "", askReply{result: claudeAllow(p.Input, s.raw)})
			a.detail(detail)
		}
	}
	a.option("No", "esc", askReply{result: claudeDeny(claudeStopped, true), note: claudeDenyWith})
	a.detail("Add what Claude should do instead, or stop here.")
	d.Options[len(d.Options)-1].Note = true
}

type claudeEdit struct {
	Old string `json:"old_string"`
	New string `json:"new_string"`
	All bool   `json:"replace_all"`
}

func (e claudeEdit) text() string {
	var b strings.Builder
	for _, side := range []struct{ sign, text string }{{"- ", e.Old}, {"+ ", e.New}} {
		if side.text == "" {
			continue
		}
		text := clipText(strings.TrimSuffix(side.text, "\n"), maxClaudeContext/2)
		b.WriteString(side.sign + strings.ReplaceAll(text, "\n", "\n"+side.sign) + "\n")
	}
	if e.All {
		b.WriteString("(every occurrence)")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// onlyMembers reports whether raw is an object with no members but these.
func onlyMembers(raw json.RawMessage, members ...string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for k := range m {
		if !slices.Contains(members, k) {
			return false
		}
	}
	return true
}

// words are the option that takes s over; "" for one this version does not
// know, which is then not offered.
func (s claudeSuggestion) words() (label, detail string) {
	switch s.Destination {
	case "session":
		detail = "Until this conversation ends."
	case "localSettings":
		detail = "Kept in Claude's own settings for this project, on this machine."
	case "projectSettings":
		detail = "Kept in Claude's settings in the repository."
	case "userSettings":
		detail = "Kept in your own Claude settings, for every project."
	default:
		return "", ""
	}
	switch {
	case s.Type == "addRules" && s.Behavior == "allow" && len(s.Rules) > 0:
		var rules []string
		for _, r := range s.Rules {
			rule := r.Tool
			if r.Content != "" {
				rule += "(" + r.Content + ")"
			}
			rules = append(rules, oneLine(rule))
		}
		return "Yes, and don't ask again for " + strings.Join(rules, ", "), detail
	case s.Type == "addDirectories" && len(s.Directories) > 0:
		return "Yes, and allow access to " + oneLine(strings.Join(s.Directories, ", ")), detail
	case s.Type == "setMode" && s.Mode == "acceptEdits":
		return "Yes, and accept every edit from now on", detail
	}
	return "", ""
}

func (a *agentAsk) claudePlan(p claudeToolAsk) bool {
	var in struct {
		Plan string `json:"plan"`
	}
	if json.Unmarshal(p.Input, &in) != nil {
		return false
	}
	d := &a.dialog
	d.Title, d.Question = "Ready to code?", "Claude has written up a plan and is ready to execute. Would you like to proceed?"
	d.Context = in.Plan
	mode := func(name string) askReply {
		return askReply{result: claudeAllow(p.Input, map[string]any{"type": "setMode", "mode": name, "destination": "session"})}
	}
	if p.AutoMode {
		a.option("Yes, and use auto mode", "", mode("auto"))
	}
	a.option("Yes, and accept every edit from now on", "", mode("acceptEdits"))
	a.option("Yes, manually approve edits", "", askReply{result: claudeAllow(p.Input)})
	a.option("Tell Claude what to change", "", askReply{result: claudeDeny(claudeStopped, true), note: claudeDenyWith})
	d.Options[len(d.Options)-1].Input = true
	return true
}

// claudePage is the first question of the request that has no answer yet.
func (a *agentAsk) claudePage(req agentbridge.Request, p claudeToolAsk, pages *askPages) bool {
	var in struct {
		Questions []struct {
			Question string `json:"question"`
			Header   string `json:"header"`
			Multi    bool   `json:"multiSelect"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	var input map[string]any
	if json.Unmarshal(p.Input, &in) != nil || json.Unmarshal(p.Input, &input) != nil || len(in.Questions) == 0 {
		return false
	}
	given := map[string]askAnswer{}
	if pages != nil && pages.Request == string(req.ID) {
		given = pages.Answers
	}
	// Claude takes the answers by the text of their question.
	at := len(in.Questions) - 1
	for i, q := range in.Questions {
		if _, done := given[q.Question]; !done {
			at = i
			break
		}
	}
	q := in.Questions[at]
	a.question, a.last = &askQuestion{
		ID: q.Question,
		words: func(labels []string, text string) []string {
			if text != "" {
				labels = append(labels, text)
			}
			if len(labels) == 0 {
				labels = []string{"(none of the options)"}
			}
			return labels
		},
		reply: func(answers map[string]askAnswer) any {
			texts := map[string]string{}
			for question, answer := range answers {
				texts[question] = strings.Join(answer.Answers, ", ")
			}
			input["answers"] = texts
			return claudeAllow(input)
		},
	}, at == len(in.Questions)-1

	d := &a.dialog
	d.Title, d.Question, d.Multi = q.Header, q.Question, q.Multi
	if len(in.Questions) > 1 {
		d.Title = fmt.Sprintf("Question %d/%d", at+1, len(in.Questions))
		for i, other := range in.Questions {
			d.Steps = append(d.Steps, model.DialogStep{Label: other.Header, Done: i < at})
		}
	}
	for _, opt := range q.Options {
		a.option(opt.Label, "", askReply{})
		a.detail(opt.Description)
	}
	a.option("Type something", "", askReply{})
	d.Options[len(d.Options)-1].Input = true
	if q.Multi {
		for i := range d.Options {
			d.Options[i].Checked = new(bool)
		}
	}
	return true
}
