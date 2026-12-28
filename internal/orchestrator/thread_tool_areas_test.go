package orchestrator

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Every action belongs to a known area, no area load overflows maxActionResult,
// and deferred schemas obey the same field restrictions as direct ones.
func TestToolAreasAndDeferredSchemas(t *testing.T) {
	seen := make(map[string]bool, len(agentActions))
	for _, a := range agentActions {
		if a.name == "" || a.name == loadToolsName || a.name == callToolName {
			t.Errorf("reserved or empty action name %q", a.name)
		}
		if seen[a.name] {
			t.Errorf("duplicate action %q", a.name)
		}
		seen[a.name] = true
		if _, ok := findToolArea(a.area); !ok {
			t.Errorf("action %s has unknown area %q", a.name, a.area)
		}
		if a.direct && a.deferred {
			t.Errorf("action %s cannot be both direct and deferred", a.name)
		}
		fields := mustJSON(t, a.input)
		if a.name == changeAgentRulesName {
			continue // it proposes just these, and only on a sensitive card (TestNoRuleSkipsASensitiveCard)
		}
		for _, forbidden := range []string{"autonomy", `"level"`, "close_tasks", "agent_id", "close_issues", "push_branches", "pull_branches", `"shown"`, "tasks_per_day", "kept_free_percent", "turns_unlimited"} {
			if strings.Contains(fields, forbidden) {
				t.Errorf("action %s schema contains %s: %s", a.name, forbidden, fields)
			}
		}
	}

	for _, autopilot := range []bool{false, true} {
		tools := (&TurnTools{autopilot: autopilot}).List()
		adv := advertised(autopilot)
		if len(tools) != len(adv.Tools) {
			t.Fatalf("autopilot=%v: List has %d tools, advertised has %d", autopilot, len(tools), len(adv.Tools))
		}
		for i, tool := range tools {
			if tool.Name != adv.Tools[i] {
				t.Errorf("autopilot=%v: tool %d = %s, advertised %s", autopilot, i, tool.Name, adv.Tools[i])
			}
		}
		raw, err := json.Marshal(tools)
		if err != nil {
			t.Fatal(err)
		}
		type apiTool struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"input_schema"`
		}
		apiList := make([]apiTool, len(tools))
		for i, item := range tools {
			apiList[i] = apiTool{Name: "mcp__" + turnToolsServer + "__" + item.Name, Description: item.Description, InputSchema: item.InputSchema}
		}
		apiRaw, err := json.Marshal(apiList)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("autopilot=%v: %d direct tools, TurnTool JSON=%d B, Messages API tools JSON=%d B, prompt=%d B",
			autopilot, len(tools), len(raw), len(apiRaw), len(stepFor(&TurnTools{autopilot: autopilot}).instructions))
		// Direct tools plus load_tools and call_tool stay compact in every turn.
		if len(apiRaw) > 30<<10 {
			t.Errorf("autopilot=%v: direct tools/list is %d bytes (> 30 KiB)", autopilot, len(apiRaw))
		}
		defs, byArea := activeDeferredAreas(autopilot)
		for _, d := range defs {
			b, err := turnJSON(byArea[d.name])
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > maxActionResult-512 {
				t.Errorf("area %s definitions are %d bytes, near maxActionResult (%d)", d.name, len(b), maxActionResult)
			}
		}
	}
}

func TestLoadAndCallDeferredTools(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.atlas.ID)
	turn, _, err := o.st.StartThreadTurn(ctx, chatOwner, thread, "k", "plan and project", 0)
	if err != nil {
		t.Fatal(err)
	}
	tools := must(o.openTurnTools(ctx, chatOwner, thread, turn.Seq, turnTaint{}))(t)
	t.Cleanup(tools.end)

	// Calling an unloaded area tool with wrong arguments points the model to load_tools.
	bad := callTool(t, tools, toolCall{callToolName, map[string]any{
		"name":      "get_usage",
		"arguments": map[string]any{"unknown_field": true},
	}})
	if !bad.failed || !strings.Contains(bad.text, loadToolsName) || !strings.Contains(bad.text, string(areaProjects)) {
		t.Fatalf("expected load_tools hint before loading area, got: %s", bad.text)
	}

	// Loading an unknown area or unknown tool name fails cleanly without counting as a change.
	if res := callTool(t, tools, toolCall{loadToolsName, map[string]any{"area": "nonexistent"}}); !res.failed {
		t.Errorf("unknown area succeeded: %s", res.text)
	}
	if res := callTool(t, tools, toolCall{loadToolsName, map[string]any{"area": "plans", "name": "create_issue"}}); !res.failed {
		t.Errorf("wrong area tool succeeded: %s", res.text)
	}

	// Load the full plans area and one tool of projects.
	plansLoaded := callTool(t, tools, toolCall{loadToolsName, map[string]any{"area": "plans"}})
	if plansLoaded.failed {
		t.Fatalf("load plans: %s", plansLoaded.text)
	}
	var planDefs struct {
		Area  string          `json:"area"`
		Tools []loadedToolDef `json:"tools"`
	}
	if err := json.Unmarshal([]byte(plansLoaded.text), &planDefs); err != nil {
		t.Fatal(err)
	}
	var gotPlanNames []string
	for _, item := range planDefs.Tools {
		gotPlanNames = append(gotPlanNames, item.Name)
	}
	if planDefs.Area != "plans" || !slices.Equal(gotPlanNames, []string{"draft_plan", "revise_plan", "get_plan"}) {
		t.Fatalf("loaded plans = %+v", planDefs)
	}

	oneLoaded := callTool(t, tools, toolCall{loadToolsName, map[string]any{"area": "projects", "name": "create_project"}})
	if oneLoaded.failed || !strings.Contains(oneLoaded.text, `"name":"create_project"`) || strings.Contains(oneLoaded.text, `"name":"get_usage"`) {
		t.Fatalf("single tool load = %s", oneLoaded.text)
	}
	if tools.changes != 0 {
		t.Fatalf("load_tools counted as %d changes", tools.changes)
	}

	// Recursive or non-object gateway calls are rejected.
	for _, invalid := range []toolCall{
		{callToolName, map[string]any{"name": loadToolsName}},
		{callToolName, map[string]any{"name": callToolName}},
		{callToolName, map[string]any{"name": "no_such_tool"}},
	} {
		if res := callTool(t, tools, invalid); !res.failed {
			t.Errorf("%v succeeded: %s", invalid, res.text)
		}
	}
	if rawText, failed := tools.Call(ctx, callToolName, json.RawMessage(`{"name":"list_projects","arguments":["bad"]}`)); !failed {
		t.Errorf("non-object arguments succeeded: %s", rawText)
	}

	// Read, draft and mutating card actions all run through call_tool under their real action names.
	usageRes := callTool(t, tools, toolCall{callToolName, map[string]any{
		"name":      "get_usage",
		"arguments": map[string]any{"project_id": w.atlas.ID, "range": "today"},
	}})
	if usageRes.failed || !strings.Contains(usageRes.text, "Atlas") {
		t.Fatalf("call_tool get_usage: %s", usageRes.text)
	}

	draftRes := callTool(t, tools, toolCall{callToolName, map[string]any{
		"name": "draft_plan",
		"arguments": map[string]any{
			"project_id": w.atlas.ID,
			"parent":     map[string]any{"title": "Roll out area tools", "description": "Done when: verified."},
			"items": []map[string]any{{
				"id": "step-1", "title": "First step", "description": "Done when: tests pass.",
				"difficulty": "small", "reason": "One isolated check.",
			}},
		},
	}})
	if draftRes.failed || !strings.Contains(draftRes.text, `"state":"draft"`) {
		t.Fatalf("call_tool draft_plan: %s", draftRes.text)
	}

	folder := filepath.Join(t.TempDir(), "harbour")
	projRes := callTool(t, tools, toolCall{callToolName, map[string]any{
		"name":      "create_project",
		"arguments": map[string]any{"start": "new_folder", "name": "Harbour", "folder": folder},
	}})
	if projRes.failed || projRes.State != model.ActionWaiting {
		t.Fatalf("call_tool create_project on Ask first: %s", projRes.text)
	}
	acts, err := o.st.AgentActions(ctx, chatOwner, thread)
	if err != nil || len(acts) != 1 || acts[0].Name != "create_project" {
		t.Fatalf("stored actions = %+v, err=%v", acts, err)
	}
}
