package orchestrator

import (
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// The approved table of modes. A change here changes what a mode means.
func TestSandboxRecipeTable(t *testing.T) {
	held := func(w string) model.SandboxRule { return model.SandboxRule{Want: w, Now: w} }
	for _, tc := range []struct {
		mode      string
		workspace string
		list      []string
		commits   model.SandboxRule
		hosts     model.SandboxRule
		secrets   model.SandboxRule
		tools     model.SandboxRule
		push      model.SandboxRule
		api       model.SandboxRule
	}{
		{
			mode: model.PermissionReadOnly, workspace: "read", list: []string{},
			commits: held("none"), hosts: held("refuse"), secrets: held("none"),
			tools: model.SandboxRule{Want: "read", Now: "agent"}, push: held("none"), api: held("read"),
		},
		{
			mode: model.PermissionAsk, workspace: "write", list: []string{"github.com"},
			commits: model.SandboxRule{Want: "own_branch", Now: "any_branch"},
			hosts:   model.SandboxRule{Want: "ask", Now: "refuse"}, secrets: held("ask"),
			tools: model.SandboxRule{Want: "allowed_ask", Now: "agent"},
			push:  model.SandboxRule{Want: "ask", Now: "agent"}, api: held("task"),
		},
		{
			mode: model.PermissionSandbox, workspace: "write", list: []string{"github.com"},
			commits: model.SandboxRule{Want: "own_branch", Now: "any_branch"},
			hosts:   held("refuse"), secrets: model.SandboxRule{Want: "refuse", Now: "ask"},
			tools: model.SandboxRule{Want: "allowed", Now: "agent"},
			push:  model.SandboxRule{Want: "none", Now: "agent"}, api: held("task"),
		},
		{
			mode: model.PermissionFull, workspace: "write", list: []string{"github.com"},
			commits: model.SandboxRule{Want: "own_branch", Now: "any_branch"},
			hosts:   model.SandboxRule{Want: "public", Now: "any"}, secrets: held("ask"),
			tools: model.SandboxRule{Want: "all_but_ask", Now: "agent"},
			push:  model.SandboxRule{Want: "own_branch", Now: "agent"}, api: held("task"),
		},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			limits := model.SandboxLimits{CPUs: "2", MemoryMax: "8G"}
			r, err := sandboxRecipe(tc.mode, sandboxProject{Hosts: []string{"github.com"}, Limits: limits}, sandboxTask{AgentKind: "claude"})
			if err != nil {
				t.Fatal(err)
			}
			if err := sandbox.Check(r); err != nil {
				t.Errorf("a container cannot carry it out: %v", err)
			}
			if r.Mode != tc.mode || r.TaskMode != "" || r.Version != model.SandboxRecipeVersion || r.Limits != limits {
				t.Errorf("recipe = %+v", r)
			}
			for part, want := range map[string]string{
				model.SandboxWorkspace: tc.workspace, model.SandboxGit: tc.workspace,
				model.SandboxArtifacts: "write", model.SandboxTemp: "write", model.SandboxHome: "write",
			} {
				if got := r.Access(part); got != want {
					t.Errorf("%s is %q, want %q", part, got, want)
				}
			}
			if !slices.Equal(r.Hosts.Model, egress.AgentHosts("claude")) || !slices.Equal(r.Hosts.List, tc.list) {
				t.Errorf("hosts = %+v", r.Hosts)
			}
			for name, rule := range map[string][2]model.SandboxRule{
				"commits": {r.Commits, tc.commits}, "hosts": {r.Hosts.Other, tc.hosts}, "secrets": {r.AskSecrets, tc.secrets},
				"tools": {r.Tools, tc.tools}, "push": {r.Push, tc.push}, "api": {r.API, tc.api},
			} {
				if rule[0] != rule[1] {
					t.Errorf("%s = %+v, want %+v", name, rule[0], rule[1])
				}
			}
		})
	}
}

// Auto-edit and the agent's own settings follow Ask first, and the recipe
// says which mode the task has.
func TestSandboxRecipeModesThatFollowAskFirst(t *testing.T) {
	project := sandboxProject{Hosts: []string{"github.com"}}
	ask, err := sandboxRecipe(model.PermissionAsk, project, sandboxTask{AgentKind: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	for mode, said := range map[string]string{
		model.PermissionEdit: model.PermissionEdit, model.PermissionCLI: model.PermissionCLI, "": model.PermissionCLI,
	} {
		r, err := sandboxRecipe(mode, project, sandboxTask{AgentKind: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		if r.TaskMode != said {
			t.Errorf("%q: task mode %q, want %q", mode, r.TaskMode, said)
		}
		r.TaskMode = ""
		if !sameJSON(r, ask) {
			t.Errorf("%q resolves to another recipe than ask: %+v", mode, r)
		}
	}
	if _, err := sandboxRecipe("yolo", project, sandboxTask{}); err == nil {
		t.Error("an unknown mode has a recipe")
	}
	// A question reads: there is nowhere to write an artifact.
	q, err := sandboxRecipe(model.PermissionReadOnly, project, sandboxTask{AgentKind: "claude", Question: true})
	if err != nil || q.Access(model.SandboxArtifacts) != "" {
		t.Errorf("question: %+v, %v", q, err)
	}
}

func TestModeWithinASandboxedProject(t *testing.T) {
	for _, tc := range []struct {
		m, own string
		want   bool
	}{
		{model.PermissionReadOnly, model.PermissionReadOnly, true},
		// Outside the sandbox an agent in Read only may hand out Ask first;
		// here that task would write.
		{model.PermissionAsk, model.PermissionReadOnly, false},
		{model.PermissionEdit, model.PermissionReadOnly, false},
		{model.PermissionCLI, model.PermissionReadOnly, false},
		{model.PermissionAsk, model.PermissionSandbox, true},
		{model.PermissionSandbox, model.PermissionAsk, true},
		{model.PermissionEdit, model.PermissionAsk, true},
		{model.PermissionCLI, model.PermissionSandbox, true},
		{model.PermissionFull, model.PermissionSandbox, false},
		{model.PermissionFull, model.PermissionCLI, false},
		{model.PermissionSandbox, model.PermissionFull, true},
		{"yolo", model.PermissionFull, false},
		{model.PermissionReadOnly, "yolo", false},
	} {
		if got := modeWithin(true, tc.m, tc.own); got != tc.want {
			t.Errorf("sandboxed: %q within %q = %v, want %v", tc.m, tc.own, got, tc.want)
		}
	}
	for _, m := range model.PermissionModes {
		for _, own := range model.PermissionModes {
			if modeWithin(false, m, own) != permissionWithin(m, own) {
				t.Errorf("without the switch %s within %s is ranked otherwise", m, own)
			}
		}
	}
}
