package prompt

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

// maxACPContext bounds what a dialog shows of an edit or of a tool's
// arguments. A command is never cut: the person approves all of it.
const maxACPContext = 16 << 10

// FromACPPermission is an ACP session/request_permission as a dialog, whose
// options are those of the request in their order. call is what the agent
// told of the tool call, here and before. nil without an option to choose.
//
// The dialog gets a Request, which a rule may answer for the person, only
// when nothing the agent said about the call is left out of it.
func FromACPPermission(call acp.PermissionCall, options []acp.PermissionOption) *model.Dialog {
	if len(options) == 0 {
		return nil
	}
	d := &model.Dialog{Layout: LayoutList, Cancelable: true}
	allow := -1
	for i, opt := range options {
		d.Options = append(d.Options, model.DialogOption{Index: i, Label: firstWords(opt.Name, opt.Kind, opt.OptionID)})
		if allow < 0 && opt.Kind == acp.PermissionAllowOnce {
			allow = i
		}
	}

	var input map[string]json.RawMessage
	_ = json.Unmarshal(call.RawInput, &input)
	title := strings.TrimSpace(call.Title)
	var parts []string
	var req *model.DialogRequest
	switch strings.ToLower(strings.TrimSpace(call.Kind)) {
	case "execute":
		d.Title, d.Question = "Command", "Would you like to run the following command?"
		command, plain := acpCommand(input)
		if command == "" {
			parts = append(parts, title, arguments(call.RawInput))
			break
		}
		parts = append(parts, "$ "+command, stringOf(input, "description"))
		if dir := firstWords(stringOf(input, "cwd"), stringOf(input, "workdir")); dir != "" {
			parts = append(parts, "In "+dir)
		}
		if plain {
			req = &model.DialogRequest{Kind: model.DialogRequestCommand, Command: command}
		} else {
			parts = append(parts, arguments(call.RawInput))
		}
	case "edit", "delete", "move":
		d.Title, d.Question = "Edit", "Would you like to make the following edits?"
		paths, all := acpPaths(call, input)
		parts = append(parts, title, strings.Join(paths, "\n"))
		diffs := false
		for _, c := range acp.ToolContents(call.Content) {
			if c.Type == "diff" {
				diffs = true
				parts = append(parts, c.Path+"\n"+sides(c.OldText, c.NewText))
			}
		}
		if !diffs {
			parts = append(parts, arguments(call.RawInput))
		}
		if all && !strings.EqualFold(call.Kind, "move") {
			req = &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: paths}
		}
	case "fetch":
		d.Title, d.Question = "Fetch", "Do you want to allow this fetch?"
		url := firstWords(stringOf(input, "url"), stringOf(input, "uri"))
		parts = append(parts, title, arguments(call.RawInput))
		if url != "" && onlyKeys(input, "url", "format", "prompt", "timeout") {
			req = &model.DialogRequest{Kind: model.DialogRequestFetch, URL: url}
		}
	default:
		// The arguments of a tool say nothing certain about whose tool it is,
		// so no rule for a server's tools answers it.
		d.Title, d.Question = firstWords(call.Name, title, call.Kind, "Tool"), "Do you want to proceed?"
		if title != d.Title {
			parts = append(parts, title)
		}
		parts = append(parts, arguments(call.RawInput))
	}
	d.Title = strings.Join(strings.Fields(d.Title), " ")
	parts = slices.DeleteFunc(parts, func(s string) bool { return strings.TrimSpace(s) == "" })
	d.Context = strings.Join(slices.Compact(parts), "\n\n")
	if req != nil && allow >= 0 && validRequest(req) {
		req.Allow = allow
		d.Request = req
	}
	return d
}

// ResolveACPPermissionOutcome is the answer that chooses the option at index;
// any other index is that the turn was cancelled.
func ResolveACPPermissionOutcome(options []acp.PermissionOption, index int) acp.PermissionOutcome {
	if index < 0 || index >= len(options) {
		return acp.PermissionOutcome{Outcome: acp.OutcomeCancelled}
	}
	return acp.PermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: options[index].OptionID}
}

// acpCommand is the command of an execute call. plain reports one that is
// all the call says.
func acpCommand(input map[string]json.RawMessage) (command string, plain bool) {
	command = firstWords(stringOf(input, "command"), stringOf(input, "cmd"))
	if command != "" {
		_, both := input["cmd"]
		if _, ok := input["command"]; !ok {
			both = false
		}
		return command, !both && onlyKeys(input, "command", "cmd", "description", "timeout", "cwd", "workdir")
	}
	var words []string
	if json.Unmarshal(input["command"], &words) == nil {
		return strings.Join(words, " "), false
	}
	return "", false
}

// acpPaths are the files an edit names. all reports that it can name no other.
func acpPaths(call acp.PermissionCall, input map[string]json.RawMessage) (paths []string, all bool) {
	add := func(p string) {
		if p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	for _, l := range call.Locations {
		add(l.Path)
	}
	for _, c := range acp.ToolContents(call.Content) {
		if c.Type == "diff" {
			add(c.Path)
		}
	}
	all = true
	for _, k := range slices.Sorted(maps.Keys(input)) {
		name := strings.ToLower(k)
		switch {
		case strings.Contains(name, "patch"), strings.Contains(name, "diff"), strings.Contains(name, "edits"), strings.Contains(name, "files"), strings.Contains(name, "paths"):
			// It may name files of its own.
			all = false
		case strings.Contains(name, "path"), strings.Contains(name, "dest"), name == "file", name == "filename", name == "target":
			if p := stringOf(input, k); p != "" {
				add(p)
			} else {
				all = false
			}
		}
	}
	return paths, all && len(paths) > 0
}

func stringOf(m map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(m[key], &s)
	return s
}

func onlyKeys(m map[string]json.RawMessage, keys ...string) bool {
	for k := range m {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}

func firstWords(texts ...string) string {
	for _, t := range texts {
		if t = strings.TrimSpace(t); t != "" {
			return t
		}
	}
	return ""
}

// arguments are raw for a person to read.
func arguments(raw json.RawMessage) string {
	var b bytes.Buffer
	if !acp.Given(raw) || json.Indent(&b, raw, "", "  ") != nil {
		return ""
	}
	return cut(b.String(), maxACPContext)
}

// sides shows an edit as what goes and what comes.
func sides(old, new string) string {
	var b strings.Builder
	for _, side := range []struct{ sign, text string }{{"- ", old}, {"+ ", new}} {
		if side.text != "" {
			text := cut(strings.TrimSuffix(side.text, "\n"), maxACPContext/2)
			b.WriteString(side.sign + strings.ReplaceAll(text, "\n", "\n"+side.sign) + "\n")
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "\n…"
}

// declarativeRequest builds a DialogRequest for a custom agent whose
// DialogSpec defines layout, allow labels, and optional context prefixes.
func declarativeRequest(p *parser, spec agentadapter.DialogSpec, out *model.Dialog, b *block) (req *model.DialogRequest, allowIdx int) {
	if len(spec.AllowLabels) == 0 {
		return nil, -1
	}
	if spec.Layout != "" && b.layout != spec.Layout {
		return nil, -1
	}
	for _, label := range spec.AllowLabels {
		if idx := allowOption(out, label); idx >= 0 {
			allowIdx = idx
			break
		}
	}
	if len(spec.AllowLabels) > 0 && allowIdx < 0 {
		return nil, -1
	}
	var lines []string
	if out.Context != "" {
		lines = append(lines, strings.Split(out.Context, "\n")...)
	}
	if out.Question != "" {
		lines = append(lines, strings.Split(out.Question, "\n")...)
	}
	for i := b.first - 1; i >= 0 && i >= b.first-maxRegion; i-- {
		lines = append(lines, pLineText(p, i))
	}
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if spec.CommandPrefix != "" {
			if cmd, ok := strings.CutPrefix(t, spec.CommandPrefix); ok && strings.TrimSpace(cmd) != "" {
				return &model.DialogRequest{Kind: model.DialogRequestCommand, Command: strings.TrimSpace(cmd), Allow: allowIdx}, allowIdx
			}
		}
		if spec.EditPrefix != "" {
			if path, ok := strings.CutPrefix(t, spec.EditPrefix); ok && strings.TrimSpace(path) != "" {
				return &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{strings.TrimSpace(path)}, Allow: allowIdx}, allowIdx
			}
		}
		if spec.MCPPrefix != "" {
			if name, ok := strings.CutPrefix(t, spec.MCPPrefix); ok && strings.TrimSpace(name) != "" {
				return &model.DialogRequest{Kind: model.DialogRequestTool, Name: strings.TrimSpace(name), Allow: allowIdx}, allowIdx
			}
		}
	}
	return nil, allowIdx
}

func pLineText(p *parser, idx int) string {
	if p == nil || idx < 0 || idx >= len(p.lines) {
		return ""
	}
	return string(p.lines[idx].text)
}
