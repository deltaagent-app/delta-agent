package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Project setup proposed named agents for a project. It makes none any more:
// agents are proposed and approved in Agent mode (thread_agent_setup.go). What
// stays is the record: a session can be read, and its task is an ordinary one.

// maxFingerprints bounds the messages a session remembers having read.
const maxFingerprints = 50

// projectSetupMovedMsg answers a request to start or apply a session.
const projectSetupMovedMsg = "project setup no longer makes named agents, which were archived; Agent mode proposes agents for a project"

// CurrentAgentSetup returns a project's newest setup session, or nil when the
// project has never run one.
func (o *Orchestrator) CurrentAgentSetup(ctx context.Context, projectID string) (*model.AgentSetup, error) {
	project, err := o.setupProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	setup, err := o.st.LatestAgentSetup(ctx, project.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return o.agentSetupView(ctx, setup)
}

// GetAgentSetup returns one session with its task and resolved proposals.
func (o *Orchestrator) GetAgentSetup(ctx context.Context, id string) (*model.AgentSetup, error) {
	setup, err := o.loadAgentSetup(ctx, id)
	if err != nil {
		return nil, err
	}
	return o.agentSetupView(ctx, setup)
}

// RefuseAgentSetup answers a client that still starts or applies a session.
func (o *Orchestrator) RefuseAgentSetup() error {
	return fmt.Errorf("%w: %s", ErrInvalid, projectSetupMovedMsg)
}

// DiscardAgentSetup abandons a session and stops its agent. Profiles an
// earlier apply created are kept.
func (o *Orchestrator) DiscardAgentSetup(ctx context.Context, id string) (*model.AgentSetup, error) {
	o.setupMu.Lock()
	defer o.setupMu.Unlock()

	setup, err := o.loadAgentSetup(ctx, id)
	if err != nil {
		return nil, err
	}
	if setup.Status != model.AgentSetupDiscarded {
		setup.Status = model.AgentSetupDiscarded
		if setup, err = o.st.UpdateAgentSetup(ctx, *setup); err != nil {
			return nil, err
		}
		o.timeline(ctx, setup.TaskID, "", "agent_setup.discarded", nil)
	}
	if task, err := o.st.GetTask(ctx, setup.TaskID); err == nil && task != nil && !task.Status.Terminal() {
		if _, err := o.StopTask(ctx, task.ID); err != nil {
			o.log.Warn("agent setup: stop task on discard", "task", task.ID, "err", err)
		}
	}
	o.publish(events.AgentSetupUpdated, setup.TaskID, "", 0)
	return o.agentSetupView(ctx, setup)
}

// isAgentSetupTask reports whether a task is a project-setup run. The tailer
// only strips a delta-agent:agents block from setup tasks, so an agent that
// discusses the protocol in an ordinary task keeps its reply intact.
func (o *Orchestrator) isAgentSetupTask(ctx context.Context, taskID string) bool {
	_, err := o.st.AgentSetupByTask(ctx, taskID)
	return err == nil
}

var msgAgentProposalMoved = i18n.Define("server.status.agentProposalMoved",
	"Nothing was made from this proposal: named agents were archived. Agent mode proposes agents for a project.",
	"Status line in a task's conversation, after the agent proposed named agents. Agent mode is a part of the app.")

// captureAgentSetup answers a proposal in an old setup task: the block is taken
// out of the reply, and the conversation says that nothing comes of it. It is
// idempotent per message: the fingerprint covers the run, the transcript's own
// message key and the content, so a re-read transcript says nothing twice.
func (o *Orchestrator) captureAgentSetup(ctx context.Context, taskID, runID, sourceKey, content string) {
	o.setupMu.Lock()
	defer o.setupMu.Unlock()

	setup, err := o.st.AgentSetupByTask(ctx, taskID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			o.log.Debug("agent setup: load by task", "task", taskID, "err", err)
		}
		return
	}
	fingerprint := setupFingerprint(runID, sourceKey, content)
	if slices.Contains(setup.Fingerprints, fingerprint) {
		return
	}
	setup.Fingerprints = append(setup.Fingerprints, fingerprint)
	if len(setup.Fingerprints) > maxFingerprints {
		setup.Fingerprints = setup.Fingerprints[len(setup.Fingerprints)-maxFingerprints:]
	}
	if _, err := o.st.UpdateAgentSetup(ctx, *setup); err != nil {
		o.log.Warn("agent setup: record fingerprint", "task", taskID, "err", err)
		return
	}
	o.appendRunStatus(ctx, taskID, runID, msgAgentProposalMoved, nil)
}

// agentSetupView attaches the task view and resolves each proposal's skill
// names against the project as it is now.
func (o *Orchestrator) agentSetupView(ctx context.Context, setup *model.AgentSetup) (*model.AgentSetup, error) {
	out := *setup
	if task, err := o.GetTask(ctx, setup.TaskID); err == nil {
		out.Task = task
	} else if !errors.Is(err, ErrNotFound) && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	skills, err := o.st.ListSkills(ctx, store.SkillFilter{ProjectID: setup.ProjectID})
	if err != nil {
		return nil, err
	}
	byName := make(map[string]string, len(skills))
	for _, skill := range skills {
		byName[strings.ToLower(strings.TrimSpace(skill.Name))] = skill.ID
	}
	out.Proposals = make([]model.AgentProposal, len(setup.Proposals))
	for i, p := range setup.Proposals {
		p.SkillIDs = []string{}
		p.MissingSkills = []string{}
		for _, name := range p.Skills {
			if id, ok := byName[strings.ToLower(strings.TrimSpace(name))]; ok {
				p.SkillIDs = append(p.SkillIDs, id)
			} else {
				p.MissingSkills = append(p.MissingSkills, name)
			}
		}
		if p.Skills == nil {
			p.Skills = []string{}
		}
		out.Proposals[i] = p
	}
	return &out, nil
}

func (o *Orchestrator) loadAgentSetup(ctx context.Context, id string) (*model.AgentSetup, error) {
	setup, err := o.st.GetAgentSetup(ctx, strings.TrimSpace(id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: agent setup %s", ErrNotFound, id)
	}
	return setup, err
}

func (o *Orchestrator) setupProject(ctx context.Context, projectID string) (*model.Project, error) {
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, fmt.Errorf("%w: select a project to read its project setup", ErrInvalid)
	}
	return project, nil
}

func setupFingerprint(runID, sourceKey, content string) string {
	sum := sha256.Sum256([]byte(runID + "\x00" + sourceKey + "\x00" + content))
	return hex.EncodeToString(sum[:12])
}
