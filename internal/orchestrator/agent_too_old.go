package orchestrator

import (
	"context"
	"fmt"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// StartRefusedError is a start that cannot work as things are set up, for a
// reason a person can solve. Its message says what and how.
type StartRefusedError struct{ Message string }

func (e *StartRefusedError) Error() string { return e.Message }
func (e *StartRefusedError) Unwrap() error { return ErrConflict }

// openCodeTooOld explains a failed OpenCode command by the version of the
// OpenCode that ran it: nil when Delta Agent can start that one, or when it
// does not say. It asks where the command ran, so in a container or the
// sandbox it is that one's OpenCode and not this machine's.
func (o *Orchestrator) openCodeTooOld(ctx context.Context, h *host, task model.Task, dir string) error {
	ask := o.openCodeVersion
	if ask == nil {
		ask = func(ctx context.Context, h *host, dir string) ([]byte, error) {
			return o.runOpenCodeCommandOn(ctx, h, dir, nil, "--version")
		}
	}
	out, err := ask(ctx, h, dir)
	if err != nil {
		return nil
	}
	version := agentcheck.ParseVersion(string(out))
	least := agentcheck.TooOldToStart(transcript.AgentOpenCode, version)
	if least == "" {
		return nil
	}
	where, remedy := o.agentCopy(ctx, task)
	return &StartRefusedError{Message: fmt.Sprintf("OpenCode %s%s is too old for Delta Agent to start: %s or later is needed. %s",
		version, where, least, remedy)}
}

// agentCopy says which copy of its agent a task starts, and how to update that
// one.
func (o *Orchestrator) agentCopy(ctx context.Context, task model.Task) (where, remedy string) {
	on := ""
	if task.RunnerID != "" {
		on = " on runner " + o.runnerName(ctx, task.RunnerID)
	}
	cfg := o.conf()
	if !cfg.Container.Enabled {
		command, _ := agentcheck.Update(task.AgentKind)
		return on, "Update it there with `" + command + "`"
	}
	if o.projectBuildsImage(ctx, task) {
		if on != "" {
			return " in the project's container image" + on,
				"Remove that image and the container engine's build cache on the runner's machine; the next start builds it with the newest agents"
		}
		return " in the project's container image",
			"Build that image again with the newest agents: `delta-agent container build --project " + task.ProjectID + " --pull`"
	}
	if cfg.Container.Image != "" {
		return " in the container image " + cfg.Container.Image + on,
			"Update it in that image, or take [container] image out of the configuration to use Delta Agent's own"
	}
	remedy = "Build the image again with the newest agents: `delta-agent container build --pull`"
	if on != "" {
		remedy += ", on the runner's machine"
	}
	return " in the container image" + on, remedy
}

// projectBuildsImage reports whether the task's project has an image of its
// own with the agents added, and not the default one. A devcontainer in a
// repository on a runner is not seen from here.
func (o *Orchestrator) projectBuildsImage(ctx context.Context, task model.Task) bool {
	if task.RunnerID != "" {
		p, err := o.st.GetProject(ctx, task.ProjectID)
		return err == nil && p.ContainerImageSource == model.ContainerImageNamed
	}
	plan, err := o.containerPlan(ctx, task.ProjectID, container.Runtime{})
	return err == nil && plan.Layered()
}
