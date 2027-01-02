package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Sandbox or host, which whoever creates a project chooses. There is no
// default: every way to create one ends in createProject, which makes nothing
// without the choice. Where a person is not the one who asks (an Agent
// thread), the one who accepts it chooses (planCreateProject). Changing it
// later is a move (sandbox_move.go).

// checkRunsIn is the choice in a request.
func checkRunsIn(choice string) (string, error) {
	switch choice = strings.TrimSpace(choice); choice {
	case model.SandboxStateOn, model.SandboxStateHost:
		return choice, nil
	case "":
		return "", fmt.Errorf("%w: choose where the project's tasks run: runs_in must be %q (Delta Agent's sandbox) or %q (this machine, with each agent's own permission flags)",
			ErrInvalid, model.SandboxStateOn, model.SandboxStateHost)
	}
	return "", fmt.Errorf("%w: runs_in must be %q or %q, not %q", ErrInvalid, model.SandboxStateOn, model.SandboxStateHost, choice)
}

// canRunIn checks the choice, and for the sandbox that it can start at place.
// not says what a refusal left undone.
func (o *Orchestrator) canRunIn(ctx context.Context, choice string, place sandboxPlace, not string) (string, error) {
	choice, err := checkRunsIn(choice)
	if err != nil || choice != model.SandboxStateOn {
		return choice, err
	}
	if check := o.sandboxEngineCheck(ctx, place); check.Status == health.Fail {
		return "", sandboxEngineRefusal(check, not)
	}
	return choice, nil
}

// startInSandbox has a new project run its tasks in the sandbox. A mode the
// sandbox does not have becomes the one it stands for there.
func startInSandbox(p *model.Project) {
	p.Sandbox = true
	for _, mode := range []*string{&p.PermissionMode, &p.UnattendedPermissionMode} {
		if column, err := sandboxMode(*mode); err == nil {
			*mode = column
		}
	}
}

// sandboxPlace is where a project's tasks start, as far as it decides whether
// the sandbox can.
type sandboxPlace struct {
	runnerID string
	pool     bool
	labels   []string
	// network is the project's own (model.SandboxSettings.Network).
	network string
}

func placeOf(p *model.Project) sandboxPlace {
	return sandboxPlace{runnerID: p.RunnerID, pool: p.RunnerPool, labels: p.RunnerLabels, network: p.SandboxSettings.Network}
}

// PlaceInput names where a new project would run: a runner, any runner that
// carries every label, or without both this machine.
type PlaceInput struct {
	RunnerID     string
	RunnerPool   bool
	RunnerLabels []string
}

// PlaceOptions is what a person should know before they choose sandbox or
// host for a new project.
type PlaceOptions struct {
	// Engine is the finding whether the sandbox can start there. Blocked says
	// that it cannot, so the sandbox cannot be chosen.
	Engine  health.Check `json:"engine"`
	Blocked bool         `json:"blocked"`
	// AgentUser is the account that agents on this machine run as on the host
	// ([agent_user] name), "" for the server's own.
	AgentUser string `json:"agent_user,omitempty"`
	// Containers is set when [container] is on: tasks on the host then run in
	// a container as well, with each agent's own permission flags.
	Containers bool `json:"containers"`
}

// ProjectPlaces answers that, for a project that does not exist yet. Like
// creating one it is for a person only.
func (o *Orchestrator) ProjectPlaces(ctx context.Context, c Caller, in PlaceInput) (*PlaceOptions, error) {
	if c.Agent {
		return nil, humanGate("only an admin chooses whether a project runs in the sandbox or on the host; an agent cannot")
	}
	place := sandboxPlace{runnerID: strings.TrimSpace(in.RunnerID), pool: in.RunnerPool}
	if place.pool && place.runnerID != "" {
		return nil, fmt.Errorf("%w: give runner_id or runner_pool, not both", ErrInvalid)
	}
	if place.runnerID != "" {
		if _, err := o.st.GetRunner(ctx, place.runnerID); errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: runner %s not found", ErrInvalid, place.runnerID)
		} else if err != nil {
			return nil, err
		}
	}
	if place.pool {
		labels, err := cleanRunnerLabels(in.RunnerLabels)
		if err != nil {
			return nil, err
		}
		place.labels = labels
	}
	cfg := o.conf()
	check := o.sandboxEngineCheck(ctx, place)
	out := &PlaceOptions{Engine: check, Blocked: check.Status == health.Fail, Containers: cfg.Container.Enabled}
	if place.runnerID == "" && !place.pool && cfg.AgentUser.Enabled() {
		out.AgentUser = cfg.AgentUser.Name
	}
	return out, nil
}
