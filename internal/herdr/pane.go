package herdr

import (
	"context"
	"fmt"
)

// PaneProcessInfo reports the pane's shell and its foreground process group.
// Delta Agent reads it to learn which shell will receive agent.start's typed
// command line.
func (c *Client) PaneProcessInfo(ctx context.Context, paneID string) (*ProcessInfo, error) {
	if paneID == "" {
		return nil, fmt.Errorf("herdr: pane.process_info: pane_id is required")
	}
	params := struct {
		PaneID string `json:"pane_id"`
	}{PaneID: paneID}
	var res struct {
		ProcessInfo *ProcessInfo `json:"process_info"`
	}
	if err := c.call(ctx, "pane.process_info", params, &res); err != nil {
		return nil, err
	}
	if res.ProcessInfo == nil {
		return nil, fmt.Errorf("herdr: pane.process_info: missing process_info")
	}
	return res.ProcessInfo, nil
}

// PaneSize is a pane's terminal size in character cells.
type PaneSize struct {
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

// PaneSetSize sets a pane's terminal size, so a client that shows the pane
// can match its own, and returns the size the pane now has. Only Delta Agent's
// built-in terminal host serves pane.set_size; herdr answers unknown_method
// (its pane.resize moves a split instead).
func (c *Client) PaneSetSize(ctx context.Context, paneID string, size PaneSize) (*PaneSize, error) {
	if paneID == "" {
		return nil, fmt.Errorf("herdr: pane.set_size: pane_id is required")
	}
	params := struct {
		PaneID string `json:"pane_id"`
		PaneSize
	}{PaneID: paneID, PaneSize: size}
	var res PaneSize
	if err := c.call(ctx, "pane.set_size", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// PaneRun types a command line into a pane and presses Enter, the way
// `herdr pane run` does.
func (c *Client) PaneRun(ctx context.Context, paneID, line string) error {
	if paneID == "" {
		return fmt.Errorf("herdr: pane.send_input: pane_id is required")
	}
	params := struct {
		PaneID string   `json:"pane_id"`
		Text   string   `json:"text"`
		Keys   []string `json:"keys"`
	}{PaneID: paneID, Text: line, Keys: []string{"enter"}}
	return c.call(ctx, "pane.send_input", params, nil)
}
