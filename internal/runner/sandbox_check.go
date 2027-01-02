package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// What runs beside the agent of a run with a sandbox recipe, as the server
// does it for its own (internal/orchestrator's sandbox_check.go): the recipe's
// folders with the task's Git folder read-only, its limits, its hosts through
// a gateway, and for a check a home and a gateway of its own.

// sandboxShotSpec is oneShotSpec for a run with a recipe, without its
// gateway. p holds the recipe's network and limits.
func (r *Runner) sandboxShotSpec(ctx context.Context, rt container.Runtime, p runnerapi.ContainerPolicy, shot *runnerapi.SandboxShot, home, dir string) (container.Spec, error) {
	if shot.Recipe == nil {
		return container.Spec{}, errors.New("the run's sandbox recipe is missing")
	}
	if want := recipeMode(shot.Recipe); gatewayMode(p.Network) != want {
		return container.Spec{}, fmt.Errorf("a sandbox recipe like this one needs the %s network", want)
	}
	if err := container.EnsureHome(home); err != nil {
		return container.Spec{}, err
	}
	spec := container.Spec{
		Workdir: home, Home: home, Mounts: []container.Mount{{Source: home}},
		Network: specNetwork(p.Network), UID: os.Getuid(), GID: os.Getgid(),
	}
	if p.Home != "" && home == filepath.Clean(p.Home) && !shot.Recipe.OwnHome() {
		over, err := sandbox.HideConnections(home, filepath.Join(r.containerDir(), "empty"))
		if err != nil {
			return container.Spec{}, err
		}
		spec.Mounts = append(spec.Mounts, over...)
	}
	if dir != "" {
		dir = filepath.Clean(dir)
		own := gitguard.TaskSpec{View: true}
		if shot.Recipe.OwnGit() && (shot.RunID == "" || r.guard.HasTask(shot.TaskID)) {
			own.Key = shot.TaskID
		}
		mounts, err := r.containerMounts(ctx, dir, own)
		if err != nil {
			return container.Spec{}, err
		}
		if mounts, err = sandbox.Mounts(shot.Recipe, sandbox.ReadOnlyGit(mounts, dir), dir); err != nil {
			return container.Spec{}, err
		}
		spec.Workdir, spec.Mounts = dir, append(mounts, spec.Mounts...)
	}
	policyLimits(&spec, p)
	if rt.NeedsPasswd() {
		userFile, groupFile, err := container.WriteUserFiles(taskhome.PasswdDir(home, r.containerDir()), home)
		if err != nil {
			return container.Spec{}, err
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	return spec, nil
}

// joinGateway gives spec the way out through gw; relay says its command must
// run behind the relay.
func (r *Runner) joinGateway(ctx context.Context, rt container.Runtime, spec *container.Spec, gw *runnerGateway, p runnerapi.ContainerPolicy, logins []runnerapi.RegistryCredential) (relay bool, err error) {
	if err := r.ensureRelay(ctx, rt, gw, p, logins); err != nil {
		return false, fmt.Errorf("container gateway: %w", err)
	}
	spec.Mounts = append(spec.Mounts, r.gatewayMount(gw))
	if gw.mode != "allowlist" {
		return false, nil
	}
	spec.Env = append(spec.Env, container.ProxyEnv()...)
	return true, nil
}

// sandboxRunSpec is the container of a command beside the agent of shot's
// run, in that run's home and behind its gateway.
func (r *Runner) sandboxRunSpec(ctx context.Context, rt container.Runtime, in runnerapi.ContainerRunRequest) (container.Spec, bool, error) {
	shot := in.Sandbox
	if !safeKeyRE.MatchString(shot.RunID) || shot.RunID == sharedGatewayKey || container.IsCheckGatewayKey(shot.RunID) {
		return container.Spec{}, false, fmt.Errorf("run id %q is not usable", shot.RunID)
	}
	spec, err := r.sandboxShotSpec(ctx, rt, in.Policy, shot, filepath.Clean(in.Policy.Home), in.Dir)
	if err != nil {
		return container.Spec{}, false, err
	}
	gw, err := r.openRunGateway(shot.RunID, recipeMode(shot.Recipe), container.Transport(rt), in.Policy, shot.AgentKind, shot.Recipe, shot.Opened...)
	if err != nil {
		return container.Spec{}, false, fmt.Errorf("container gateway: %w", err)
	}
	relay, err := r.joinGateway(ctx, rt, &spec, gw, in.Policy, in.Logins)
	return spec, relay, err
}

// sandboxCheckSpec is the container of a check of a run with a recipe. note
// says which hosts it was refused and done closes its gateway; both are nil on
// a direct network, which has none.
func (r *Runner) sandboxCheckSpec(ctx context.Context, rt container.Runtime, c *runnerapi.CheckContainer, dir string) (spec container.Spec, relay bool, note func() string, done func(), err error) {
	home, err := taskhome.MakeCheckHome(r.opts.DataDir, c.Sandbox.TaskID)
	if err != nil {
		return spec, false, nil, nil, err
	}
	if spec, err = r.sandboxShotSpec(ctx, rt, c.Policy, c.Sandbox, home, dir); err != nil {
		return spec, false, nil, nil, err
	}
	policy, err := sandbox.CheckPolicy(c.Sandbox.Recipe, c.Sandbox.Opened)
	if err != nil || policy == nil {
		return spec, false, nil, nil, err
	}
	key := container.CheckGatewayKey(c.Name)
	gw, err := r.openGateway(key, "allowlist", false, container.Transport(rt), policy, false)
	if err != nil {
		return spec, false, nil, nil, fmt.Errorf("container gateway: %w", err)
	}
	done = func() {
		ctx, cancel := context.WithTimeout(context.Background(), containerRunTimeout)
		defer cancel()
		// What stays behind goes with the server's next sweep.
		if err := r.removeGateway(ctx, key, c.Policy); err != nil {
			r.log.Debug("checks: remove the gateway", "key", key, "err", err)
		}
	}
	if relay, err = r.joinGateway(ctx, rt, &spec, gw, c.Policy, c.Logins); err != nil {
		done()
		return spec, false, nil, nil, err
	}
	return spec, relay, gw.refused.String, done, nil
}

// noteRefusedCheck keeps a destination that a check's gateway refused for the
// check's output, and reports whether gw is such a gateway.
func (gw *runnerGateway) noteRefusedCheck(host string, port int, reason string) bool {
	if !container.IsCheckGatewayKey(gw.key) {
		return false
	}
	gw.refused.Note(host, port, strings.TrimSpace(reason))
	return true
}
