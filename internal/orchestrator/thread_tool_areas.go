package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// How the tools of an Agent turn stay manageable as Work grows.
//
// Everyday tools (listing projects, issues, tasks and notes) are offered
// directly in tools/list, so ordinary turns call them in one step. Specialized
// or heavy areas (plans, creating and configuring projects, usage, and later
// Git, checks, bake-offs, automations, the library, operational controls and
// access settings) sit behind two small gateway tools:
//
//   - load_tools returns the tool descriptions and JSON input schemas of one
//     on-demand area, or of one named tool in it.
//   - call_tool runs a loaded tool through the same checks, limits, taint
//     rules, action keys and approval cards as a direct call.
//
// That keeps the per-turn tool surface bounded while letting every area keep
// full input schemas when the model actually asks for it.

type toolArea string

const (
	areaIssues      toolArea = "issues"
	areaTasks       toolArea = "tasks"
	areaNotes       toolArea = "notes"
	areaPlans       toolArea = "plans"
	areaProjects    toolArea = "projects"
	areaGit         toolArea = "git"
	areaChecks      toolArea = "checks"
	areaBakeOffs    toolArea = "bake_offs"
	areaAutomations toolArea = "automations"
	areaLibrary     toolArea = "library"
	areaControl     toolArea = "control"
	areaAccess      toolArea = "access"

	loadToolsName = "load_tools"
	callToolName  = "call_tool"
)

type toolAreaDef struct {
	name    toolArea
	summary string
	// core offers the area's tools directly in tools/list unless an action sets
	// deferred. Non-core areas are loaded on demand unless an action sets direct.
	core bool
}

var toolAreas = []toolAreaDef{
	{name: areaIssues, summary: "Issues, triage, views and trackers", core: true},
	{name: areaTasks, summary: "Starting, following and steering coding tasks", core: true},
	{name: areaNotes, summary: "Notes remembered across conversations", core: true},
	{name: areaPlans, summary: "Multi-step plans of a parent issue and ordered sub-issues"},
	{name: areaProjects, summary: "Creating projects, project settings, spend policies, usage and insights"},
	{name: areaGit, summary: "Merge requests, branches, checkout status, fetch, pull and cleanup"},
	{name: areaChecks, summary: "Running checks and managing project checks and rubrics"},
	{name: areaBakeOffs, summary: "Comparing agents or models on the same brief"},
	{name: areaAutomations, summary: "Recurring schedules and event triggers"},
	{name: areaLibrary, summary: "Skills, memories, templates, learnings and artifacts"},
	{name: areaControl, summary: "Waiting items, subscription limits, search, watching tasks and stopping work"},
	{name: areaAccess, summary: "Members, connections, secrets, runners, server settings, backups and agent rules"},
}

func findToolArea(name toolArea) (toolAreaDef, bool) {
	for _, d := range toolAreas {
		if d.name == name {
			return d, true
		}
	}
	return toolAreaDef{}, false
}

// isDirect reports whether a is offered directly in tools/list rather than
// loaded on demand through load_tools.
func (a agentAction) isDirect() bool {
	if a.direct {
		return true
	}
	if a.deferred {
		return false
	}
	def, ok := findToolArea(a.area)
	return ok && def.core
}

// AgentActionNames returns the names of every built Work action an Agent turn
// has, direct or loaded by area, in registration order.
func AgentActionNames() []string {
	out := make([]string, len(agentActions))
	for i, a := range agentActions {
		out[i] = a.name
	}
	return out
}

// activeDeferredAreas lists the areas that hold at least one on-demand action
// available for autopilot, with the action names in each.
func activeDeferredAreas(autopilot bool) (defs []toolAreaDef, byArea map[toolArea][]agentAction) {
	byArea = make(map[toolArea][]agentAction)
	for _, a := range agentActions {
		if a.isDirect() || (a.autopilot && !autopilot) {
			continue
		}
		byArea[a.area] = append(byArea[a.area], a)
	}
	for _, d := range toolAreas {
		if len(byArea[d.name]) > 0 {
			defs = append(defs, d)
		}
	}
	return defs, byArea
}

// gatewayTools returns load_tools and call_tool when at least one on-demand
// area has actions available for autopilot.
func gatewayTools(autopilot bool) []TurnTool {
	defs, byArea := activeDeferredAreas(autopilot)
	if len(defs) == 0 {
		return nil
	}
	areaNames := make([]string, len(defs))
	parts := make([]string, len(defs))
	for i, d := range defs {
		areaNames[i] = string(d.name)
		actions := byArea[d.name]
		names := make([]string, len(actions))
		for j, a := range actions {
			names[j] = a.name
		}
		parts[i] = fmt.Sprintf("%s: %s (%s)", d.name, d.summary, strings.Join(names, ", "))
	}
	loadDesc := "Loads the tool definitions and input schemas of an area when a request needs them, so that you can call one with " +
		callToolName + ". Available areas — " + strings.Join(parts, "; ") + "."
	callDesc := "Calls a tool loaded with " + loadToolsName + ", passing the arguments its input_schema asks for. Load the area with " +
		loadToolsName + " first when you have not read that tool's input_schema in this reply."
	return []TurnTool{
		{
			Name:        loadToolsName,
			Description: loadDesc,
			InputSchema: toolInput([]string{"area"}, map[string]any{
				"area": toolEnum("The area whose tools and input schemas to load.", areaNames...),
				"name": toolText("Optional name of one tool in that area, when you only need its input_schema."),
			}),
			ReadOnly: true,
		},
		{
			Name:        callToolName,
			Description: callDesc,
			InputSchema: toolInput([]string{"name"}, map[string]any{
				"name":      toolText("The tool's name, from " + loadToolsName + "."),
				"arguments": map[string]any{"type": "object", "description": "Arguments for that tool, matching its input_schema."},
			}),
		},
	}
}

type loadedToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	ReadOnly    bool           `json:"read_only,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

func (t *TurnTools) loadTools(ctx context.Context, input json.RawMessage) (any, error) {
	if _, err := t.o.actionPerson(ctx, t.owner, t.thread); err != nil {
		return nil, err
	}
	var in struct {
		Area string `json:"area"`
		Name string `json:"name"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	area := toolArea(strings.TrimSpace(in.Area))
	want := strings.TrimSpace(in.Name)
	_, byArea := activeDeferredAreas(t.autopilot)
	actions := byArea[area]
	if len(actions) == 0 {
		return nil, fmt.Errorf("%w: there is no tool area %q", ErrInvalid, truncate(in.Area, 80))
	}
	var out []loadedToolDef
	for _, a := range actions {
		if want != "" && a.name != want {
			continue
		}
		out = append(out, loadedToolDef{
			Name:        a.name,
			Description: a.description,
			ReadOnly:    a.read != nil && !a.moves,
			InputSchema: a.input,
		})
	}
	if want != "" && len(out) == 0 {
		return nil, fmt.Errorf("%w: area %q has no tool %q", ErrInvalid, area, truncate(want, 80))
	}
	if t.loadedAreas == nil {
		t.loadedAreas = make(map[toolArea]bool)
	}
	t.loadedAreas[area] = true
	return struct {
		Area  toolArea        `json:"area"`
		Tools []loadedToolDef `json:"tools"`
	}{Area: area, Tools: out}, nil
}

func (t *TurnTools) callLoadedTool(ctx context.Context, input json.RawMessage) (string, any, error) {
	var in struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := decodeAction(input, &in); err != nil {
		return callToolName, nil, err
	}
	target := strings.TrimSpace(in.Name)
	if target == "" || target == loadToolsName || target == callToolName {
		return callToolName, nil, fmt.Errorf("%w: name a Work tool from %s", ErrInvalid, loadToolsName)
	}
	args := bytes.TrimSpace(in.Arguments)
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		args = json.RawMessage("{}")
	} else if args[0] != '{' {
		return target, nil, fmt.Errorf("%w: arguments must be a JSON object", ErrInvalid)
	}
	out, err := t.runAction(ctx, target, args)
	if err != nil && errors.Is(err, ErrInvalid) {
		if a := findAgentAction(target); a != nil && !a.isDirect() && !t.loadedAreas[a.area] {
			err = fmt.Errorf("%w (call %s for area %q to read its input_schema)", err, loadToolsName, a.area)
		}
	}
	return target, out, err
}
