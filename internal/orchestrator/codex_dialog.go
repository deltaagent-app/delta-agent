package orchestrator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// What `codex app-server` asks becomes the dialog its terminal app would
// draw, in the same words, so that the question cards, auto-answer rules and
// notifications need not know which route a run uses. Nothing here talks to
// Codex.

// Requests of app-server a person answers.
const (
	codexAskCommand     = "item/commandExecution/requestApproval"
	codexAskEdit        = "item/fileChange/requestApproval"
	codexAskPermissions = "item/permissions/requestApproval"
	codexAskQuestion    = "item/tool/requestUserInput"
	codexAskTool        = "mcpServer/elicitation/request"
)

// askPages are the answers given so far to a request of several questions,
// which are asked one at a time and sent together.
type askPages struct {
	Request string               `json:"request"`
	Answers map[string]askAnswer `json:"answers"`
}

type askAnswer struct {
	Answers []string `json:"answers"`
}

// askReply is what choosing an option does: it answers the request with
// result, or ends the turn.
type askReply struct {
	result    any
	interrupt bool
	// note is the result for an option chosen with a text.
	note func(text string) any
}

// with is the reply of an option chosen with text, "" for none.
func (r askReply) with(text string) askReply {
	if text != "" && r.note != nil {
		r.result, r.interrupt = r.note(text), false
	}
	return r
}

// agentAsk is a request as a dialog, with what each of its options does.
type agentAsk struct {
	id      json.RawMessage
	dialog  model.Dialog
	choices []askReply
	// cancel is what dismissing the dialog does.
	cancel askReply
	// question is set for a page of questions, whose choices are made by
	// answerPage.
	question *askQuestion
	last     bool
}

// askQuestion is one question of a request that asks several.
type askQuestion struct {
	ID     string
	Secret bool
	// words are the answer in the agent's terms.
	words func(labels []string, text string) []string
	// reply answers the request with every answer given.
	reply func(map[string]askAnswer) any
}

// pick checks an answer against the dialog and returns the options chosen.
func (a *agentAsk) pick(ans DialogAnswer) ([]int, error) {
	picked := ans.Selected
	if picked == nil {
		picked = []int{*ans.Option}
	} else if !a.dialog.Multi {
		return nil, fmt.Errorf("%w: selected is only valid for a multi-select dialog", ErrInvalid)
	}
	takesText := false
	for _, i := range picked {
		if i < 0 || i >= len(a.dialog.Options) {
			return nil, fmt.Errorf("%w: option %d does not exist", ErrInvalid, i)
		}
		opt := a.dialog.Options[i]
		switch {
		case ans.Selected == nil && opt.Checked != nil:
			return nil, fmt.Errorf("%w: use selected to check options of a multi-select dialog", ErrInvalid)
		case ans.Selected != nil && opt.Checked == nil:
			return nil, fmt.Errorf("%w: option %d is not a checkbox", ErrInvalid, i)
		case opt.Input && ans.Text == "":
			return nil, fmt.Errorf("%w: %q needs text", ErrInvalid, opt.Label)
		}
		takesText = takesText || opt.Input || opt.Note
	}
	if ans.Text != "" && !takesText {
		return nil, fmt.Errorf("%w: what was chosen takes no text", ErrInvalid)
	}
	return picked, nil
}

// summary is the answer in words, for the conversation.
func (a *agentAsk) summary(picked []int, text string) string {
	if a.question != nil && a.question.Secret {
		return "(not shown)"
	}
	var parts []string
	for _, i := range picked {
		part := a.dialog.Options[i].Label
		if text != "" && (a.dialog.Options[i].Input || a.dialog.Options[i].Note) {
			part += ": " + text
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "(nothing selected)"
	}
	return strings.Join(parts, ", ")
}

type codexQuestion struct {
	ID       string `json:"id"`
	Header   string `json:"header"`
	Question string `json:"question"`
	IsOther  bool   `json:"isOther"`
	IsSecret bool   `json:"isSecret"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
}

const (
	codexNoLabel    = "No, and tell Codex what to do differently"
	codexOtherLabel = "None of the above"
)

// codexAskOf is req as a dialog, and nil for a request no person can answer.
func codexAskOf(req agentbridge.Request, pages *askPages) *agentAsk {
	a := &agentAsk{id: req.ID}
	a.dialog.Layout, a.dialog.Cancelable = prompt.LayoutList, true
	ok := false
	switch req.Method {
	case codexAskCommand:
		ok = a.command(req)
	case codexAskEdit:
		ok = a.edit(req)
	case codexAskPermissions:
		ok = a.permissions(req)
	case codexAskQuestion:
		ok = a.page(req, pages)
	case codexAskTool:
		ok = a.elicitation(req)
	}
	if !ok {
		return nil
	}
	a.dialog.ID = a.fingerprint(req)
	return a
}

// fingerprint names this one request: the same command asked for again is
// another dialog, which the terminal app's screen could not tell.
func (a *agentAsk) fingerprint(req agentbridge.Request) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(req.Method), req.ID, req.Params} {
		h.Write(part)
		h.Write([]byte{0})
	}
	if a.question != nil {
		h.Write([]byte(a.question.ID))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (a *agentAsk) option(label, hotkey string, c askReply) {
	a.dialog.Options = append(a.dialog.Options, model.DialogOption{
		Index: len(a.dialog.Options), Label: label, Hotkey: hotkey,
	})
	a.choices = append(a.choices, c)
}

// text is the dialog in plain text, for where its options cannot be shown.
func (a *agentAsk) text() string {
	var b strings.Builder
	for _, part := range []string{a.dialog.Title, a.dialog.Question, a.dialog.Context} {
		if part != "" {
			b.WriteString(part + "\n\n")
		}
	}
	for _, opt := range a.dialog.Options {
		b.WriteString("- " + opt.Label + "\n")
	}
	return strings.TrimSpace(tail(b.String(), pendingPromptChars))
}

func (a *agentAsk) command(req agentbridge.Request) bool {
	var p struct {
		Kind        string          `json:"kind"`
		ApprovalID  *string         `json:"approvalId"`
		Command     string          `json:"command"`
		Reason      string          `json:"reason"`
		Additional  json.RawMessage `json:"additionalPermissions"`
		Network     *codexNetwork   `json:"networkApprovalContext"`
		ExecPolicy  []string        `json:"proposedExecpolicyAmendment"`
		NetPolicies []codexHostRule `json:"proposedNetworkPolicyAmendments"`
	}
	if json.Unmarshal(req.Params, &p) != nil {
		return false
	}
	var raw struct {
		Available []json.RawMessage `json:"availableDecisions"`
	}
	_ = json.Unmarshal(req.Params, &raw)
	available := raw.Available
	if len(available) == 0 {
		// A Codex that does not list them takes these.
		offer := []any{"accept"}
		if len(p.ExecPolicy) > 0 && p.Network == nil {
			offer = append(offer, map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": p.ExecPolicy}})
		}
		for _, v := range append(offer, "cancel") {
			line, _ := json.Marshal(v)
			available = append(available, line)
		}
	}

	command, plain := codexShellCommand(p.Command)
	d := &a.dialog
	d.Question = "Would you like to run the following command?"
	context := "$ " + command
	switch {
	case p.Network != nil:
		d.Question = fmt.Sprintf("Do you want to approve network access to %q?", p.Network.Host)
	case p.Kind == "writeStdin":
		d.Question = "Would you like to send this input to the running command?"
		context = p.Command
	case p.Command == "":
		context = ""
	}
	if extra := readableJSON(p.Additional); extra != "" {
		context = strings.TrimSpace("It asks for more permissions:\n" + extra + "\n\n" + context)
	}
	if p.Reason != "" {
		context = strings.TrimSpace("Reason: " + p.Reason + "\n\n" + context)
	}
	d.Context = context

	allow := -1
	a.cancel = askReply{result: codexDecision("cancel")}
	for _, decision := range available {
		label, hotkey := codexDecisionLabel(decision, p.Network != nil)
		if label == "" {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(decision), []byte(`"accept"`)) {
			allow = len(d.Options)
		}
		a.option(label, hotkey, askReply{result: map[string]any{"decision": decision}})
	}
	// A rule reads the command, so it may answer only where the command is
	// all that is asked, and known for certain.
	if plain && allow >= 0 && (p.Kind == "" || p.Kind == "command") && p.ApprovalID == nil &&
		p.Network == nil && len(p.NetPolicies) == 0 && readableJSON(p.Additional) == "" {
		d.Request = &model.DialogRequest{Kind: model.DialogRequestCommand, Command: command, Allow: allow}
	}
	return len(d.Options) > 0
}

type codexNetwork struct {
	Host string `json:"host"`
}

type codexHostRule struct {
	Action string `json:"action"`
	Host   string `json:"host"`
}

func codexDecision(name string) map[string]any { return map[string]any{"decision": name} }

// codexDecisionLabel words a decision on a command as Codex's terminal app
// does; "" for one this version does not know.
func codexDecisionLabel(raw json.RawMessage, network bool) (label, hotkey string) {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		switch name {
		case "accept":
			if network {
				return "Yes, just this once", "y"
			}
			return "Yes, proceed", "y"
		case "acceptForSession":
			if network {
				return "Yes, and allow this host for this conversation", "a"
			}
			return "Yes, and don't ask again for this command in this session", "a"
		case "decline":
			return "No, continue without running it", "d"
		case "cancel":
			return codexNoLabel, "esc"
		}
		return "", ""
	}
	var keyed struct {
		Exec *struct {
			Prefix []string `json:"execpolicy_amendment"`
		} `json:"acceptWithExecpolicyAmendment"`
		Network *struct {
			Rule codexHostRule `json:"network_policy_amendment"`
		} `json:"applyNetworkPolicyAmendment"`
	}
	if json.Unmarshal(raw, &keyed) != nil {
		return "", ""
	}
	switch {
	case keyed.Exec != nil && len(keyed.Exec.Prefix) > 0:
		return fmt.Sprintf("Yes, and don't ask again for commands that start with `%s`", oneLine(strings.Join(keyed.Exec.Prefix, " "))), "p"
	case keyed.Network != nil && keyed.Network.Rule.Action == "allow":
		return fmt.Sprintf("Yes, and allow %s in the future", keyed.Network.Rule.Host), "p"
	case keyed.Network != nil && keyed.Network.Rule.Action == "deny":
		return fmt.Sprintf("No, and block %s in the future", keyed.Network.Rule.Host), "d"
	}
	return "", ""
}

// codexShellRE matches the system's own shells. The agent can name another
// binary as the shell; that one stays in sight, and out of reach of a rule.
var codexShellRE = regexp.MustCompile(`^(?:/bin/|/usr/bin/|/usr/local/bin/|/opt/homebrew/bin/)?(?:ba|z)?sh$`)

// codexShellCommand is the command of an approval without the shell Codex
// runs it in (`/bin/zsh -lc '…'`), as its terminal app shows it. plain
// reports a command on one line that is certainly what runs: a rule may match
// it.
func codexShellCommand(command string) (text string, plain bool) {
	command = strings.TrimSpace(command)
	words, ok := splitShellWords(command)
	if !ok || len(words) == 0 {
		return command, false
	}
	if len(words) == 3 && words[1] == "-lc" && codexShellRE.MatchString(words[0]) {
		command = strings.TrimSpace(words[2])
	}
	return command, command != "" && !strings.ContainsFunc(command, unicode.IsControl)
}

// splitShellWords splits a command line quoted for a POSIX shell. ok is false
// when a quote stays open.
func splitShellWords(s string) (words []string, ok bool) {
	var b strings.Builder
	in, quote := false, rune(0)
	escaped := false
	for _, r := range s {
		switch {
		case escaped:
			if quote == '"' && !strings.ContainsRune("$`\"\\\n", r) {
				b.WriteRune('\\')
			}
			b.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped, in = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case unicode.IsSpace(r):
			if in {
				words = append(words, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(r)
			in = true
		}
	}
	if in {
		words = append(words, b.String())
	}
	return words, quote == 0 && !escaped
}

func (a *agentAsk) edit(req agentbridge.Request) bool {
	var p struct {
		Reason    string `json:"reason"`
		GrantRoot string `json:"grantRoot"`
	}
	if json.Unmarshal(req.Params, &p) != nil {
		return false
	}
	d := &a.dialog
	d.Question = "Would you like to make the following edits?"
	var parts, paths []string
	if p.Reason != "" {
		parts = append(parts, "Reason: "+p.Reason)
	}
	if p.GrantRoot != "" {
		parts = append(parts, "It asks to write anywhere under "+p.GrantRoot+" from now on.")
	}
	for _, c := range req.Changes {
		paths = append(paths, c.Path)
		head := c.Path + " (" + c.Kind + ")"
		if c.Moved != "" {
			paths = append(paths, c.Moved)
			head = c.Path + " → " + c.Moved
		}
		if diff := strings.TrimRight(c.Diff, "\n"); diff != "" {
			head += "\n" + diff
		}
		if c.Cut {
			head += "\n…"
		}
		parts = append(parts, head)
	}
	if len(req.Changes) == 0 {
		parts = append(parts, "Codex did not say which files.")
	}
	d.Context = strings.Join(parts, "\n\n")
	a.option("Yes, proceed", "y", askReply{result: codexDecision("accept")})
	a.option("Yes, and don't ask again for these files", "a", askReply{result: codexDecision("acceptForSession")})
	a.option(codexNoLabel, "esc", askReply{result: codexDecision("cancel")})
	a.cancel = askReply{result: codexDecision("cancel")}
	if len(paths) > 0 && p.GrantRoot == "" && !slices.Contains(paths, "") {
		d.Request = &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: paths, Allow: 0}
	}
	return true
}

func (a *agentAsk) permissions(req agentbridge.Request) bool {
	var p struct {
		Reason      string          `json:"reason"`
		Permissions json.RawMessage `json:"permissions"`
	}
	if json.Unmarshal(req.Params, &p) != nil || readableJSON(p.Permissions) == "" {
		return false
	}
	d := &a.dialog
	d.Question = "Would you like to grant these permissions?"
	d.Context = readableJSON(p.Permissions)
	if p.Reason != "" {
		d.Context = "Reason: " + p.Reason + "\n\n" + d.Context
	}
	grant := func(permissions any, scope string) askReply {
		return askReply{result: map[string]any{"permissions": permissions, "scope": scope}}
	}
	none := grant(map[string]any{}, "turn")
	a.option("Yes, grant these permissions for this turn", "y", grant(p.Permissions, "turn"))
	a.option("Yes, grant these permissions for this session", "a", grant(p.Permissions, "session"))
	a.option("No, continue without permissions", "n", none)
	a.cancel = none
	return true
}

func (a *agentAsk) elicitation(req agentbridge.Request) bool {
	var p struct {
		Server  string `json:"serverName"`
		Mode    string `json:"mode"`
		Message string `json:"message"`
		URL     string `json:"url"`
		Schema  struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"requestedSchema"`
		Meta struct {
			Kind    string          `json:"codex_approval_kind"`
			Persist json.RawMessage `json:"persist"`
			Tool    string          `json:"tool_name"`
			Params  json.RawMessage `json:"tool_params"`
		} `json:"_meta"`
	}
	if json.Unmarshal(req.Params, &p) != nil {
		return false
	}
	act := func(action string, meta any) askReply {
		r := map[string]any{"action": action, "content": nil, "_meta": meta}
		if action == "accept" {
			r["content"] = map[string]any{}
		}
		return askReply{result: r}
	}
	d := &a.dialog
	d.Question = p.Message
	a.cancel = act("cancel", nil)
	if p.Meta.Kind != "mcp_tool_call" {
		// A question of the MCP server itself.
		d.Title = "The MCP server " + p.Server + " asks"
		switch {
		case p.Mode == "url":
			d.Context = p.URL
			a.option("Done", "", act("accept", nil))
		case len(p.Schema.Properties) == 0:
			a.option("Accept", "", act("accept", nil))
		default:
			d.Context = "It asks for a form, which cannot be filled in here:\n" + readableJSON(req.Params)
		}
		a.option("Decline", "", act("decline", nil))
		a.option("Cancel", "esc", a.cancel)
		return true
	}
	d.Context = readableParams(p.Meta.Params)
	a.option("Allow", "", act("accept", nil))
	a.detail("Run the tool and continue.")
	// persist is one name or a list of them.
	var persist []string
	if json.Unmarshal(p.Meta.Persist, &persist) != nil {
		var one string
		if json.Unmarshal(p.Meta.Persist, &one) == nil {
			persist = []string{one}
		}
	}
	if slices.Contains(persist, "session") {
		a.option("Allow for this session", "", act("accept", map[string]any{"persist": "session"}))
		a.detail("Run the tool and remember this choice for this session.")
	}
	if slices.Contains(persist, "always") {
		a.option("Always allow", "", act("accept", map[string]any{"persist": "always"}))
		a.detail("Run the tool and remember this choice for future tool calls.")
	}
	a.option("Cancel", "esc", a.cancel)
	a.detail("Cancel this tool call")
	if p.Server != "" && p.Meta.Tool != "" {
		d.Request = &model.DialogRequest{Kind: model.DialogRequestTool, Server: p.Server, Tool: p.Meta.Tool, Allow: 0}
	}
	return true
}

func (a *agentAsk) detail(text string) {
	a.dialog.Options[len(a.dialog.Options)-1].Detail = text
}

// page is the first question of the request that has no answer yet.
func (a *agentAsk) page(req agentbridge.Request, pages *askPages) bool {
	var p struct {
		Questions []codexQuestion `json:"questions"`
	}
	if json.Unmarshal(req.Params, &p) != nil || len(p.Questions) == 0 {
		return false
	}
	given := map[string]askAnswer{}
	if pages != nil && pages.Request == string(req.ID) {
		given = pages.Answers
	}
	at := slices.IndexFunc(p.Questions, func(q codexQuestion) bool { _, done := given[q.ID]; return !done })
	if at < 0 {
		// Every page is answered and the answer itself did not go through:
		// the last one is asked again.
		at = len(p.Questions) - 1
	}
	q := p.Questions[at]
	a.question, a.last = &askQuestion{
		ID: q.ID, Secret: q.IsSecret,
		words: func(labels []string, text string) []string {
			if text != "" {
				labels = append(labels, "user_note: "+text)
			}
			return labels
		},
		reply: func(answers map[string]askAnswer) any { return map[string]any{"answers": answers} },
	}, at == len(p.Questions)-1
	d := &a.dialog
	d.AgentAsks = true
	d.Title, d.Question = fmt.Sprintf("Question %d/%d", at+1, len(p.Questions)), q.Question
	if len(p.Questions) > 1 {
		for i, other := range p.Questions {
			d.Steps = append(d.Steps, model.DialogStep{Label: other.Header, Done: i < at})
		}
	}
	for _, opt := range q.Options {
		a.option(opt.Label, "", askReply{})
		a.detail(opt.Description)
	}
	switch {
	case len(q.Options) == 0:
		a.option("Type an answer", "", askReply{})
		d.Options[0].Input = true
	case q.IsOther:
		a.option(codexOtherLabel, "", askReply{})
		a.detail("Optionally, add details")
		d.Options[len(d.Options)-1].Note = true
	}
	a.cancel = askReply{interrupt: true}
	return true
}

// answerPage takes the answer to the question shown into the pages given so
// far.
func (a *agentAsk) answerPage(pages *askPages, picked []int, text string) *askPages {
	next := &askPages{Request: string(a.id), Answers: map[string]askAnswer{}}
	if pages != nil && pages.Request == next.Request {
		for k, v := range pages.Answers {
			next.Answers[k] = v
		}
	}
	labels := []string{}
	for _, i := range picked {
		if opt := a.dialog.Options[i]; !opt.Input {
			labels = append(labels, opt.Label)
		}
	}
	next.Answers[a.question.ID] = askAnswer{Answers: a.question.words(labels, text)}
	return next
}

// readableJSON is raw indented, without the members that are null; "" when
// nothing is left.
func readableJSON(raw json.RawMessage) string {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return ""
	}
	v = withoutNulls(v)
	if v == nil {
		return ""
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return string(out)
}

func withoutNulls(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for k, member := range m {
		if member = withoutNulls(member); member == nil {
			delete(m, k)
		} else {
			m[k] = member
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// readableParams lists a tool call's arguments one to a line.
func readableParams(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return readableJSON(raw)
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	slices.Sort(names)
	lines := make([]string, 0, len(names))
	for _, k := range names {
		var s string
		if json.Unmarshal(m[k], &s) != nil {
			s = string(m[k])
		}
		lines = append(lines, k+": "+s)
	}
	return strings.Join(lines, "\n")
}
