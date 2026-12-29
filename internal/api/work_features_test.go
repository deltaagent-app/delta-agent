package api

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// serverRegisteredRoutes returns the exact "METHOD /api/..." strings server.go
// registers, keeping {param} names intact so every route must be listed
// explicitly without wildcards.
func serverRegisteredRoutes(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range routePattern.FindAllStringSubmatch(string(src), -1) {
		out = append(out, m[1]+" "+m[2])
	}
	if len(out) < 100 {
		t.Fatalf("found only %d routes in server.go", len(out))
	}
	return out
}

// checkWorkFeatureCoverage verifies that every registered route is classified
// in features and returns actionable failure messages for any gap or malformed
// entry.
func checkWorkFeatureCoverage(routes []string, features []workFeature, builtTools []string) []string {
	var problems []string
	registered := make(map[string]bool, len(routes))
	for _, r := range routes {
		registered[r] = true
	}
	builtSet := make(map[string]bool, len(builtTools))
	for _, name := range builtTools {
		builtSet[name] = true
	}
	usedBuilt := make(map[string]bool, len(builtTools))

	covered := make(map[string][]workFeatureGroup, len(routes))
	for _, f := range features {
		if strings.TrimSpace(f.feature) == "" {
			problems = append(problems, "workFeatures entry has an empty feature description")
		}
		if len(f.routes) == 0 {
			problems = append(problems, fmt.Sprintf("workFeatures %q lists no routes", f.feature))
		}
		switch f.group {
		case groupAgentTool:
			if len(f.tools) == 0 && strings.TrimSpace(f.planned) == "" {
				problems = append(problems, fmt.Sprintf("workFeatures %q (%s) must name at least one built tool in tools or a planned issue in planned", f.feature, f.group))
			}
			if f.reason != "" {
				problems = append(problems, fmt.Sprintf("workFeatures %q (%s) must not set reason (reason is only for %s)", f.feature, f.group, groupNoTool))
			}
		case groupAlwaysCard:
			if len(f.tools) == 0 && strings.TrimSpace(f.planned) == "" {
				problems = append(problems, fmt.Sprintf("workFeatures %q (%s) must name at least one built tool in tools or a planned issue in planned", f.feature, f.group))
			}
			if f.reason != "" {
				problems = append(problems, fmt.Sprintf("workFeatures %q (%s) must not set reason (reason is only for %s)", f.feature, f.group, groupNoTool))
			}
		case groupNoTool:
			if strings.TrimSpace(f.reason) == "" {
				problems = append(problems, fmt.Sprintf("workFeatures %q (%s) must give a written reason why no tool is offered", f.feature, f.group))
			}
			if len(f.tools) > 0 || f.planned != "" {
				problems = append(problems, fmt.Sprintf("workFeatures %q (%s) must not set tools or planned", f.feature, f.group))
			}
		default:
			problems = append(problems, fmt.Sprintf("workFeatures %q has unknown group %q", f.feature, f.group))
		}
		if f.planned != "" && !slices.Contains(plannedFeatureIssues, f.planned) {
			problems = append(problems, fmt.Sprintf("workFeatures %q names unknown planned issue %q; add its constant to plannedFeatureIssues in internal/api/work_features.go", f.feature, f.planned))
		}
		for _, tool := range f.tools {
			if !builtSet[tool] {
				problems = append(problems, fmt.Sprintf("workFeatures %q names unknown built tool %q (not in orchestrator.AgentActionNames())", f.feature, tool))
			}
			usedBuilt[tool] = true
		}
		seenInEntry := make(map[string]bool, len(f.routes))
		for _, r := range f.routes {
			if strings.Contains(r, "*") {
				problems = append(problems, fmt.Sprintf("workFeatures %q uses wildcard %q; list exact routes from server.go so new routes cannot slip past unchecked", f.feature, r))
			}
			if seenInEntry[r] {
				problems = append(problems, fmt.Sprintf("workFeatures %q lists %s twice", f.feature, r))
			}
			seenInEntry[r] = true
			if !registered[r] {
				problems = append(problems, fmt.Sprintf("workFeatures %q lists %s, which is not registered in internal/api/server.go; remove or rename it in internal/api/work_features.go", f.feature, r))
			}
			covered[r] = append(covered[r], f.group)
		}
	}

	for _, r := range routes {
		groups := covered[r]
		if len(groups) == 0 {
			problems = append(problems, fmt.Sprintf(
				"%s is in none of the Work feature groups in internal/api/work_features.go: "+
					"classify it under groupAgentTool (with its built tools or planned issue), "+
					"groupAlwaysCard (sensitive feature that always needs the person's approval card, with its tools or planned issue), "+
					"or groupNoTool (with the written reason why no agent tool can propose it)",
				r,
			))
			continue
		}
		if slices.Contains(groups, groupNoTool) && (slices.Contains(groups, groupAgentTool) || slices.Contains(groups, groupAlwaysCard)) {
			problems = append(problems, fmt.Sprintf("%s is listed under both %s and a tool/card group in internal/api/work_features.go; keep %s only for routes with no tool at all", r, groupNoTool, groupNoTool))
		}
	}

	for _, name := range builtTools {
		if !usedBuilt[name] {
			problems = append(problems, fmt.Sprintf("built Agent-mode action %q (in internal/orchestrator) is missing from internal/api/work_features.go; add it to its Work feature entry", name))
		}
	}
	return problems
}

func TestWorkFeaturesCoverEveryRoute(t *testing.T) {
	routes := serverRegisteredRoutes(t)
	built := orchestrator.AgentActionNames()
	for _, problem := range checkWorkFeatureCoverage(routes, workFeatures, built) {
		t.Error(problem)
	}
}

func TestMissingRouteFailsWorkFeatureCheck(t *testing.T) {
	baseRoutes := serverRegisteredRoutes(t)
	built := orchestrator.AgentActionNames()

	routes := append(slices.Clone(baseRoutes), "POST /api/unclassified-feature")
	problems := checkWorkFeatureCoverage(routes, workFeatures, built)
	if len(problems) != 1 {
		t.Fatalf("expected 1 failure for missing route, got %d: %v", len(problems), problems)
	}
	msg := problems[0]
	for _, want := range []string{
		"POST /api/unclassified-feature",
		"internal/api/work_features.go",
		"groupAgentTool",
		"groupAlwaysCard",
		"groupNoTool",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("failure message %q does not mention %q", msg, want)
		}
	}

	// Malformed entries and overlaps are caught too.
	bad := append(slices.Clone(workFeatures),
		workFeature{feature: "No reason given", group: groupNoTool, routes: []string{"GET /api/health"}},
		workFeature{feature: "Unbuilt without issue", group: groupAgentTool, routes: []string{"GET /api/projects"}},
		workFeature{feature: "Overlap no_tool with tool", group: groupNoTool, routes: []string{"GET /api/projects"}, reason: "overlap"},
		workFeature{feature: "Wildcard route", group: groupNoTool, routes: []string{"GET /api/new/*"}, reason: "wildcard"},
	)
	got := strings.Join(checkWorkFeatureCoverage(baseRoutes, bad, append(slices.Clone(built), "unlisted_action")), "\n")
	for _, want := range []string{
		"must give a written reason",
		"must name at least one built tool",
		"is listed under both no_tool and a tool/card group",
		"uses wildcard",
		`built Agent-mode action "unlisted_action"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected check output to contain %q, got:\n%s", want, got)
		}
	}
}

// The group promises that only a signed-in session accepts its cards, so the
// engine has to ask for that. recommend_answer makes no card: it stands on the
// request that the person answers.
//
// run_automation follows the agent's level, so it is not in the group, but a
// run that does wait needs the session too. Pausing one starts nothing.
func TestAlwaysCardToolsNeedASignedInSession(t *testing.T) {
	if !orchestrator.ActionNeedsSession("run_automation") {
		t.Error("run_automation: an API token could accept its card")
	}
	if orchestrator.ActionNeedsSession("pause_automation") {
		t.Error("pause_automation: its card needs a session, though it only stops work")
	}
	for _, f := range workFeatures {
		if f.group != groupAlwaysCard {
			continue
		}
		for _, tool := range f.tools {
			if tool != "recommend_answer" && !orchestrator.ActionNeedsSession(tool) {
				t.Errorf("%s: an API token could accept its card; set session or sensitive on the action, or move %q out of %s", tool, f.feature, groupAlwaysCard)
			}
		}
	}
}
