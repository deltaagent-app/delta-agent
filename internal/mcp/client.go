package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
)

// conn carries messages to one server and back.
type conn interface {
	// call sends a request and waits for its answer.
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
	// notify sends what has no answer.
	notify(ctx context.Context, method string, params any) error
	// speaks is told the version the server chose.
	speaks(version string)
	close() error
}

// Client is a connection with one MCP server.
type Client struct {
	conn conn
	// Instructions are what the server tells the model about itself.
	Instructions string
	// changed is set once the server says that its tools are others now.
	changed atomic.Bool
}

// start opens the protocol on c.
func (c *Client) start(ctx context.Context) error {
	raw, err := c.conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "delta-agent", "version": "1"},
	})
	if err != nil {
		return err
	}
	var hello struct {
		ProtocolVersion string `json:"protocolVersion"`
		Instructions    string `json:"instructions"`
	}
	if err := json.Unmarshal(raw, &hello); err != nil || hello.ProtocolVersion == "" {
		return errors.New("the MCP server gave no usable answer to the first request")
	}
	c.conn.speaks(hello.ProtocolVersion)
	c.Instructions = cut(hello.Instructions, maxInstructions)
	return c.conn.notify(ctx, "notifications/initialized", nil)
}

// Changed reports, once, that the server announced other tools.
func (c *Client) Changed() bool { return c.changed.Swap(false) }

// noted is a notification of the server's.
func (c *Client) noted(method string) {
	if method == "notifications/tools/list_changed" {
		c.changed.Store(true)
	}
}

// Tools lists the server's tools. One without a usable name or input, one that
// is too large and every one of a name that comes twice is left out, and
// counted in dropped.
func (c *Client) Tools(ctx context.Context) (tools []Tool, dropped int, err error) {
	c.changed.Store(false)
	count := map[string]int{}
	cursor := ""
	for page := 0; ; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.conn.call(ctx, "tools/list", params)
		if err != nil {
			return nil, 0, err
		}
		var list struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, 0, fmt.Errorf("the MCP server's list of tools cannot be read: %w", err)
		}
		for _, one := range list.Tools {
			var t Tool
			if len(one) > maxToolSize || json.Unmarshal(one, &t) != nil || !toolName.MatchString(t.Name) || !isObject(t.InputSchema) {
				dropped++
				continue
			}
			count[t.Name]++
			tools = append(tools, t)
		}
		cursor = list.NextCursor
		if cursor == "" {
			break
		}
		if page+1 >= maxPages || len(tools) > MaxTools {
			dropped++
			break
		}
	}
	kept := tools[:0]
	for _, t := range tools {
		if count[t.Name] > 1 || len(kept) >= MaxTools {
			dropped++
			continue
		}
		kept = append(kept, t)
	}
	return kept, dropped, nil
}

func isObject(raw json.RawMessage) bool {
	v, err := decode(raw)
	_, ok := v.(map[string]any)
	return err == nil && ok
}

// Call calls a tool with arguments that Arguments made.
func (c *Client) Call(ctx context.Context, tool string, arguments json.RawMessage) (json.RawMessage, error) {
	raw, err := c.conn.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": arguments})
	if err != nil {
		return nil, err
	}
	if !isObject(raw) {
		return nil, errors.New("the MCP server gave no usable result")
	}
	return raw, nil
}

// Close ends the connection, and the program behind it if there is one.
func (c *Client) Close() error { return c.conn.close() }

// answerServer is the reply to a request of the server's: it may check that the
// other side is there, and nothing else.
func answerServer(m message) message {
	out := message{JSONRPC: "2.0", ID: m.ID}
	if m.Method == "ping" {
		out.Result = json.RawMessage("{}")
	} else {
		out.Error = &RPCError{Code: codeMethod, Message: "not available"}
	}
	return out
}
