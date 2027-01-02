package herdr

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// agentNameRE is Herdr's rule for live agent names.
var agentNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// AgentStart starts an agent of the given kind in an existing pane and waits
// until it is ready. On a startup timeout the server returns an APIError with
// code "agent_not_ready".
func (c *Client) AgentStart(ctx context.Context, p AgentStartParams) (*Agent, error) {
	if !agentNameRE.MatchString(p.Name) {
		return nil, fmt.Errorf("herdr: agent.start: name %q must match [a-z][a-z0-9_-]{0,31}", p.Name)
	}
	if p.Kind == "" {
		return nil, fmt.Errorf("herdr: agent.start: kind is required")
	}
	if p.PaneID == "" {
		return nil, fmt.Errorf("herdr: agent.start: pane id is required")
	}
	if p.TimeoutMS < 0 {
		return nil, fmt.Errorf("herdr: agent.start: timeout must not be negative")
	}
	var res agentStartedResult
	if err := c.call(ctx, "agent.start", p, &res); err != nil {
		return nil, err
	}
	return &res.Agent, nil
}

// AgentPrompt submits text to an agent.
//
// When p.Wait is non-nil the server holds the response until the agent reaches
// one of the requested states or the wait times out. The client honours the
// full server-side wait: the call deadline becomes Wait.TimeoutMS plus a 60s
// margin instead of Config.CallTimeout. An earlier context deadline still wins.
func (c *Client) AgentPrompt(ctx context.Context, p AgentPromptParams) error {
	if p.Target == "" {
		return fmt.Errorf("herdr: agent.prompt: target is required")
	}
	var hard time.Duration
	if p.Wait != nil && p.Wait.TimeoutMS > 0 {
		hard = time.Duration(p.Wait.TimeoutMS)*time.Millisecond + 60*time.Second
	}
	return c.callWithTimeout(ctx, "agent.prompt", p, nil, hard)
}

// AgentList lists the live agents in the session.
func (c *Client) AgentList(ctx context.Context) ([]Agent, error) {
	var res agentListResult
	if err := c.call(ctx, "agent.list", struct{}{}, &res); err != nil {
		return nil, err
	}
	return res.Agents, nil
}

// AgentGet returns one agent. Target may be a unique live agent name or a pane
// id.
func (c *Client) AgentGet(ctx context.Context, target string) (*Agent, error) {
	if target == "" {
		return nil, fmt.Errorf("herdr: agent.get: target is required")
	}
	params := struct {
		Target string `json:"target"`
	}{Target: target}
	var res agentInfoResult
	if err := c.call(ctx, "agent.get", params, &res); err != nil {
		return nil, err
	}
	return &res.Agent, nil
}

// AgentRead reads a pane's terminal buffer through agent.read.
//
// Target may be a unique live agent name or a pane id. Source defaults to
// "recent_unwrapped". This also works for panes without a detected agent,
// because agent.read resolves to the underlying pane read.
func (c *Client) AgentRead(ctx context.Context, p AgentReadParams) (*ReadResult, error) {
	if p.Target == "" {
		return nil, fmt.Errorf("herdr: agent.read: target is required")
	}
	if p.Lines < 0 {
		return nil, fmt.Errorf("herdr: agent.read: lines must not be negative")
	}
	if p.Source == "" {
		p.Source = "recent_unwrapped"
	}
	var res paneReadResult
	if err := c.call(ctx, "agent.read", p, &res); err != nil {
		return nil, err
	}
	return &res.Read, nil
}

// PaneRead reads the terminal buffer of a pane whatever runs in it, where
// agent.read wants an agent herdr knows. p.Target is the pane id.
func (c *Client) PaneRead(ctx context.Context, p AgentReadParams) (*ReadResult, error) {
	if p.Target == "" {
		return nil, fmt.Errorf("herdr: pane.read: pane_id is required")
	}
	params := struct {
		PaneID string `json:"pane_id"`
		Source string `json:"source"`
		Lines  int    `json:"lines,omitempty"`
	}{PaneID: p.Target, Source: cmp.Or(p.Source, "recent_unwrapped"), Lines: p.Lines}
	var res paneReadResult
	if err := c.call(ctx, "pane.read", params, &res); err != nil {
		return nil, err
	}
	return &res.Read, nil
}

// AgentSendKeys sends key combinations (for example "enter", "esc" or
// "ctrl+c") to an agent. Keys are validated by the server.
func (c *Client) AgentSendKeys(ctx context.Context, target string, keys []string) error {
	if target == "" {
		return fmt.Errorf("herdr: agent.send_keys: target is required")
	}
	params := struct {
		Target string   `json:"target"`
		Keys   []string `json:"keys"`
	}{Target: target, Keys: keys}
	return c.call(ctx, "agent.send_keys", params, nil)
}

// PaneSendText types literal text into a pane without pressing Enter. It is
// how free-text answers reach an agent's inline input field.
func (c *Client) PaneSendText(ctx context.Context, paneID, text string) error {
	if paneID == "" {
		return fmt.Errorf("herdr: pane.send_text: pane_id is required")
	}
	params := struct {
		PaneID string `json:"pane_id"`
		Text   string `json:"text"`
	}{PaneID: paneID, Text: text}
	return c.call(ctx, "pane.send_text", params, nil)
}

// AgentWait blocks until the agent reaches one of the requested states and
// returns its current record.
//
// The full server-side wait is honoured: TimeoutMS plus a 60s margin replaces
// Config.CallTimeout, while an earlier context deadline still wins. If the
// agent disappears between the wait and the follow-up inspection, the agent
// state carried by the wait event is returned instead.
func (c *Client) AgentWait(ctx context.Context, p AgentWaitParams) (*Agent, error) {
	if p.Target == "" {
		return nil, fmt.Errorf("herdr: agent.wait: target is required")
	}
	var hard time.Duration
	if p.TimeoutMS > 0 {
		hard = time.Duration(p.TimeoutMS)*time.Millisecond + 60*time.Second
	}
	var res waitMatchedResult
	if err := c.callWithTimeout(ctx, "agent.wait", p, &res, hard); err != nil {
		return nil, err
	}

	agent, err := c.AgentGet(ctx, p.Target)
	if err == nil {
		return agent, nil
	}
	var ev AgentStatusEvent
	if len(res.Event.Data) > 0 && json.Unmarshal(res.Event.Data, &ev) == nil && ev.PaneID != "" {
		return &Agent{
			PaneID:      ev.PaneID,
			WorkspaceID: ev.WorkspaceID,
			Agent:       ev.Agent,
			AgentStatus: ev.AgentStatus,
		}, nil
	}
	return nil, err
}
