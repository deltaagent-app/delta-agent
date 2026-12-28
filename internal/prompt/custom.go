package prompt

import (
	"encoding/json"
	"strings"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

// FromACPPermission converts a structured ACP session/request_permission
// request into a model.Dialog with a typed DialogRequest, bypassing terminal
// screen scraping entirely.
func FromACPPermission(p acp.RequestPermissionParams) *model.Dialog {
	if len(p.Options) == 0 {
		return nil
	}
	opts := make([]model.DialogOption, 0, len(p.Options))
	allowIdx := -1
	for i, opt := range p.Options {
		label := strings.TrimSpace(opt.Name)
		if label == "" {
			label = opt.Kind
		}
		if label == "" {
			label = opt.OptionID
		}
		opts = append(opts, model.DialogOption{
			Index: i,
			Label: label,
		})
		if allowIdx < 0 && opt.Kind == acp.PermissionAllowOnce {
			allowIdx = i
		}
	}
	title := strings.TrimSpace(p.ToolCall.Title)
	if title == "" {
		title = strings.TrimSpace(p.ToolCall.Kind)
	}
	if title == "" {
		title = "Permission requested"
	}
	d := &model.Dialog{
		ID:         "acp-" + p.ToolCall.ToolCallID,
		Title:      title,
		Question:   title,
		Context:    string(p.ToolCall.RawInput),
		Cancelable: true,
		Layout:     LayoutButtons,
		Options:    opts,
	}
	if req := acpDialogRequest(p.ToolCall); req != nil && allowIdx >= 0 && validRequest(req) {
		req.Allow = allowIdx
		d.Request = req
	}
	return d
}

// ResolveACPPermissionOutcome translates a chosen DialogOption index back into
// an ACP RequestPermissionOutcome. An out-of-range index yields cancelled.
func ResolveACPPermissionOutcome(p acp.RequestPermissionParams, optionIndex int) acp.RequestPermissionOutcome {
	if optionIndex < 0 || optionIndex >= len(p.Options) {
		return acp.RequestPermissionOutcome{Outcome: acp.OutcomeCancelled}
	}
	return acp.RequestPermissionOutcome{
		Outcome:  acp.OutcomeSelected,
		OptionID: p.Options[optionIndex].OptionID,
	}
}

func acpDialogRequest(tc acp.ToolCallSummary) *model.DialogRequest {
	var raw map[string]any
	if len(tc.RawInput) > 0 {
		_ = json.Unmarshal(tc.RawInput, &raw)
	}
	kind := strings.ToLower(strings.TrimSpace(tc.Kind))
	switch kind {
	case "execute":
		cmd := firstString(raw, "command", "cmd")
		if cmd == "" {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestCommand, Command: cmd}
	case "edit", "delete", "move":
		var paths []string
		for _, loc := range tc.Locations {
			if loc.Path != "" {
				paths = append(paths, loc.Path)
			}
		}
		if len(paths) == 0 {
			if p := firstString(raw, "path", "file_path", "filePath"); p != "" {
				paths = append(paths, p)
			}
		}
		if len(paths) == 0 {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: paths}
	case "fetch":
		u := firstString(raw, "url", "uri")
		if u == "" {
			return nil
		}
		return &model.DialogRequest{Kind: model.DialogRequestFetch, URL: u}
	default:
		server := firstString(raw, "server")
		tool := firstString(raw, "tool", "name")
		if server != "" && tool != "" {
			return &model.DialogRequest{Kind: model.DialogRequestTool, Server: server, Tool: tool}
		}
		return nil
	}
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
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
