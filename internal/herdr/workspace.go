package herdr

import (
	"context"
	"fmt"
	"path/filepath"
)

// WorkspaceCreate creates a workspace and returns it together with its root
// pane. The root pane is where an agent can be started.
func (c *Client) WorkspaceCreate(ctx context.Context, p WorkspaceCreateParams) (*Workspace, *Pane, error) {
	if p.Cwd != "" && !filepath.IsAbs(p.Cwd) {
		return nil, nil, fmt.Errorf("herdr: workspace.create: cwd %q must be absolute", p.Cwd)
	}
	var res workspaceCreatedResult
	if err := c.call(ctx, "workspace.create", p, &res); err != nil {
		return nil, nil, err
	}
	return &res.Workspace, &res.RootPane, nil
}

// WorkspaceClose closes a workspace and all of its panes.
func (c *Client) WorkspaceClose(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("herdr: workspace.close: workspace id is required")
	}
	params := struct {
		WorkspaceID string `json:"workspace_id"`
	}{WorkspaceID: id}
	return c.call(ctx, "workspace.close", params, nil)
}

// WorkspaceList lists the live workspaces in the session.
func (c *Client) WorkspaceList(ctx context.Context) ([]Workspace, error) {
	var res workspaceListResult
	if err := c.call(ctx, "workspace.list", struct{}{}, &res); err != nil {
		return nil, err
	}
	return res.Workspaces, nil
}

// WorkspaceRename sets a workspace's label.
func (c *Client) WorkspaceRename(ctx context.Context, id, label string) error {
	if id == "" {
		return fmt.Errorf("herdr: workspace.rename: workspace id is required")
	}
	params := struct {
		WorkspaceID string `json:"workspace_id"`
		Label       string `json:"label"`
	}{WorkspaceID: id, Label: label}
	var res workspaceInfoResult
	if err := c.call(ctx, "workspace.rename", params, &res); err != nil {
		return err
	}
	return nil
}

// RetireHost asks Delta Agent's built-in terminal host to exit because it runs
// nothing. The host refuses with code "busy" while it has a workspace, or is
// creating one, and with "unknown_method" when it predates the request; herdr
// itself has no such method. The host stops listening once it has answered.
func (c *Client) RetireHost(ctx context.Context) error {
	return c.call(ctx, "host.retire", struct{}{}, nil)
}
