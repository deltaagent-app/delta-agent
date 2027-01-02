package orchestrator

import (
	"context"

	"deltaagent.app/delta-agent/internal/model"
)

// SetProjectSandbox switches a test's project without the plan that an admin
// sees (MoveProjectSandbox).
func (o *Orchestrator) SetProjectSandbox(ctx context.Context, id string, on bool) (*model.Project, error) {
	if err := o.st.SetProjectSandbox(ctx, id, on); err != nil {
		return nil, err
	}
	return o.GetProject(ctx, id)
}
