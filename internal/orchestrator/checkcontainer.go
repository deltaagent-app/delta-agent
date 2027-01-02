package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

// With [container] on, a project check runs where the task's agent runs: in
// a one-shot container like the task's, not on the host as the server's
// user. A check such as `make test` or `npm test` runs a Makefile or a
// package.json script the agent could just have written, and checks start
// on their own when a turn settles into review; on the host that would be
// the agent's code running outside its container with no human action.
//
// The container is the task's (oneShotSpec): the check's directory and the
// repository's git directory mounted at their own paths (hooks and config
// read-only), the container home as $HOME, the image of the task's project
// (containerPlan), the configured network, [task_scope]'s memory limits and
// [container] cpus, no capabilities. Its environment is the task container's terminal and locale
// variables, passed by name; never the run's own (DELTA_AGENT_TOKEN, connection
// values). It has no terminal, and stdin is closed.
//
// A check of a run with a sandbox recipe gets that recipe's folders, hosts
// and limits instead (sandbox_check.go).
//
// The engine's client is the check's process, so checkexec.go's timeout and
// cancellation reach it: the client passes SIGTERM into the container, whose
// init hands it to the command. Killing the client does not stop the
// container, so the check removes its container by name once the client has
// ended, and the sweep removes any check container this process is not
// running (one a crash left behind). Anything that keeps the container from
// being prepared fails the check; it never runs on the host instead.

// checkContainerPrefix starts the name of a check's container; the check
// run's id follows. It is within containerNamePrefix, so the sweep's
// listing finds these containers too.
const checkContainerPrefix = containerNamePrefix + "check-"

// checkContainerName is the container of one check execution.
func checkContainerName(checkRunID string) string {
	return checkContainerPrefix + unitSafe(checkRunID)
}

// checkContainerLabels label row's container.
func checkContainerLabels(instance string, row model.CheckRun) map[string]string {
	return map[string]string{
		containerLabelInstance:   instance,
		"dev.platform.task":      row.TaskID,
		"dev.platform.check":     row.CheckID,
		"dev.platform.check_run": row.ID,
	}
}

// containerCheckProcess prepares row's container (runtime, mounts, image)
// and returns the engine's client that runs the check's command in it with
// /bin/sh -c. Every failure is returned: the caller fails the check.
func (o *Orchestrator) containerCheckProcess(ctx context.Context, row model.CheckRun) (checkProcess, error) {
	cfg := o.conf()
	dataDir := strings.TrimSpace(cfg.Storage.DataDir)
	if dataDir == "" {
		return checkProcess{}, errors.New("no data directory")
	}
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return checkProcess{}, err
	}
	spec, relay, err := o.oneShotSpec(ctx, rt, "", row.Dir)
	if err != nil {
		return checkProcess{}, err
	}
	name := checkContainerName(row.ID)
	spec.Name = name
	spec.Labels = checkContainerLabels(containerInstance(dataDir), row)
	spec.Env = append(containerEnv(rt), spec.Env...)
	spec.CPUs = cfg.Container.CPUs
	containerLimits(&spec, cfg.TaskScope)
	// The check runs in the image the task's agent runs in, with the
	// project's toolchain, and as the agent runs: with the groups the
	// image names for it.
	plan, projectID, err := o.containerPlanForTask(ctx, row.TaskID, rt)
	if err != nil {
		return checkProcess{}, fmt.Errorf("image: %w", err)
	}
	spec.AgentGroups = plan.AgentGroups()
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return checkProcess{}, err
	}
	if err := o.ensureContainerImage(ctx, row.TaskID, row.RunID,
		&containerLaunch{Runtime: rt, Plan: plan, ProjectID: projectID}); err != nil {
		return checkProcess{}, err
	}
	command := []string{"/bin/sh", "-c", row.Command}
	if relay {
		command = container.RelayArgv(command...)
	}
	argv := append([]string{rt.Binary}, opts...)
	argv = append(argv, plan.Image)
	argv = append(argv, command...)

	o.trackCheckContainer(name)
	// The client gets the server's environment without DELTA_AGENT_TOKEN,
	// like a check on the host: the engine needs its own variables
	// (DOCKER_HOST, XDG_RUNTIME_DIR), and the --env names copy from it.
	return checkProcess{
		argv:    argv,
		env:     checkEnv(),
		cleanup: func() { o.removeCheckContainer(rt, name) },
	}, nil
}

// removeCheckContainer removes a check's container once its client has
// ended, and stops counting it as live. A container whose command exited
// has usually removed itself (--rm) by then; one whose client was killed
// on timeout or cancel is still running until this. A removal that fails
// leaves the container to the sweep.
func (o *Orchestrator) removeCheckContainer(rt container.Runtime, name string) {
	if err := container.Remove(context.Background(), rt, name); err != nil && !noSuchContainer(err) {
		o.log.Warn("checks: remove container", "container", name, "err", err)
	}
	o.untrackCheckContainer(name)
}

func noSuchContainer(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "no such container")
}

// trackCheckContainer counts the named check container as live: a check of
// this process runs in it, here or on a runner (runRunnerCheck), and the
// sweep leaves it alone.
func (o *Orchestrator) trackCheckContainer(name string) {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	if o.ctr.checks == nil {
		o.ctr.checks = map[string]struct{}{}
	}
	o.ctr.checks[name] = struct{}{}
}

// untrackCheckContainer stops counting the named check container as live.
func (o *Orchestrator) untrackCheckContainer(name string) {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	delete(o.ctr.checks, name)
}

// checkContainerLive reports whether a check of this process runs in the
// named container, here or on a runner.
func (o *Orchestrator) checkContainerLive(name string) bool {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	_, ok := o.ctr.checks[name]
	return ok
}
