//go:build unix

package orchestrator

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
)

// A command beside a sandboxed agent that gets the home tasks share does not
// see the tokens that other projects' runs left there. One of a project without
// the sandbox keeps its mounts.
func TestCommandBesideTheAgentSeesNoTokens(t *testing.T) {
	o, _, _, _ := checkContainerSetup(t, newCheckEngine(t))
	ctx, home := context.Background(), o.conf().Container.Home
	covered := func(spec container.Spec) bool {
		return slices.ContainsFunc(spec.Mounts, func(m container.Mount) bool {
			return m.ReadOnly && m.Target == filepath.Join(home, ".local", "state", "platform", "connections")
		})
	}
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_x", TaskID: "tsk_cc", Sandbox: &model.SandboxRecipe{}}
	if spec, err := o.sandboxShotSpec(ctx, rt, run, gitguard.TaskSpec{}, home, ""); err != nil || !covered(spec) {
		t.Errorf("with a recipe: %v, %+v", err, spec.Mounts)
	}
	if spec, err := o.baseOneShotSpec(ctx, rt, "", ""); err != nil || covered(spec) {
		t.Errorf("without one: %v, %+v", err, spec.Mounts)
	}
}
