package agentbridge

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxDiff is how much of one file's diff a request carries.
	maxDiff = 4 << 10
	// maxItems bounds the edits remembered while they are in progress.
	maxItems = 64
)

// codex speaks `codex app-server`: JSON-RPC, a message to a line. What a
// client calls and answers is passed on as it is.
type codex struct {
	*bridge
	items map[string][]Change // guarded by mu
	order []string            // items, oldest first
}

func (c *codex) names() (string, string) { return "Codex", "codex app-server" }

func (c *codex) direct(Command, func(json.RawMessage, *RPCError)) bool { return false }

func (c *codex) request(id int64, method string, params json.RawMessage) any {
	return rpcMessage{ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: method, Params: params}
}

func (c *codex) reply(cmd Command) any {
	return rpcMessage{ID: cmd.Answer, Result: cmd.Result, Error: cmd.Error}
}

func (c *codex) begin(spec Spec) {
	params, _ := json.Marshal(map[string]any{
		"clientInfo": map[string]string{
			"name": spec.ClientName, "title": spec.ClientTitle, "version": spec.ClientVersion,
		},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	c.call("initialize", params, func(m rpcMessage) {
		if m.Error != nil {
			c.say("Codex refused the connection: %s", m.Error.Message)
			_ = c.stdin.Close()
			return
		}
		c.send(rpcMessage{Method: "initialized"})
		c.change(func(s *State) { s.Ready = true })
	})
}

func (c *codex) receive(line []byte) {
	var m rpcMessage
	if json.Unmarshal(line, &m) != nil {
		return
	}
	switch {
	case m.Method != "" && len(m.ID) > 0:
		c.change(func(s *State) {
			s.Requests = append(s.Requests, Request{
				ID: m.ID, Method: m.Method, Params: m.Params, Changes: c.itemOf(m.Params),
			})
		})
		c.say("Codex asks something (%s).", m.Method)
	case m.Method != "":
		c.notified(m.Method, m.Params)
	default:
		if id, err := strconv.ParseInt(string(m.ID), 10, 64); err == nil {
			c.answer(id, m)
		}
	}
}

// itemOf is the edit a request's params name. c.mu is held.
func (c *codex) itemOf(params json.RawMessage) []Change {
	var p struct {
		ItemID string `json:"itemId"`
	}
	_ = json.Unmarshal(params, &p)
	return c.items[p.ItemID]
}

// notified takes in what the state depends on and drops the rest: the
// conversation is read from Codex's own log.
func (c *codex) notified(method string, params json.RawMessage) {
	switch method {
	case "thread/status/changed":
		var p struct {
			ThreadID string       `json:"threadId"`
			Status   threadStatus `json:"status"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		c.change(func(s *State) {
			if p.ThreadID == s.Thread {
				p.Status.apply(s)
			}
		})
	case "turn/started", "turn/completed":
		var p struct {
			ThreadID string     `json:"threadId"`
			Turn     threadTurn `json:"turn"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		ours := false
		c.change(func(s *State) {
			ours = p.ThreadID == s.Thread
			if method == "turn/started" {
				if ours {
					s.Turn = p.Turn.ID
				}
				return
			}
			// What a turn asked ends with it, a subagent's too.
			s.Requests = slices.DeleteFunc(s.Requests, func(r Request) bool {
				var q struct {
					TurnID string `json:"turnId"`
				}
				return json.Unmarshal(r.Params, &q) == nil && q.TurnID != "" && q.TurnID == p.Turn.ID
			})
			if !ours {
				return
			}
			s.Last = p.Turn.ended()
			if s.Turn == p.Turn.ID {
				s.Turn = ""
			}
		})
		if ours && method == "turn/started" {
			c.say("Turn started.")
		} else if ours {
			c.say("Turn %s.", p.Turn.Status)
		}
	case "serverRequest/resolved":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		c.change(func(s *State) { removeRequest(s, p.RequestID) })
	case "item/started", "item/completed":
		var p struct {
			Item struct {
				Type    string `json:"type"`
				ID      string `json:"id"`
				Changes []struct {
					Path string `json:"path"`
					Kind struct {
						Type     string `json:"type"`
						MovePath string `json:"move_path"`
					} `json:"kind"`
					Diff string `json:"diff"`
				} `json:"changes"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) != nil || p.Item.Type != "fileChange" {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.order = slices.DeleteFunc(c.order, func(id string) bool { return id == p.Item.ID })
		delete(c.items, p.Item.ID)
		if method == "item/completed" {
			return
		}
		changes := make([]Change, 0, len(p.Item.Changes))
		for _, c := range p.Item.Changes {
			diff, cut := c.Diff, false
			if len(diff) > maxDiff {
				diff, cut = strings.ToValidUTF8(diff[:maxDiff], ""), true
			}
			changes = append(changes, Change{Path: c.Path, Kind: c.Kind.Type, Moved: c.Kind.MovePath, Diff: diff, Cut: cut})
		}
		c.items[p.Item.ID] = changes
		if c.order = append(c.order, p.Item.ID); len(c.order) > maxItems {
			delete(c.items, c.order[0])
			c.order = c.order[1:]
		}
	}
}

type threadStatus struct {
	Type  string   `json:"type"`
	Flags []string `json:"activeFlags"`
}

func (t threadStatus) apply(s *State) {
	s.Active, s.Flags = t.Type == "active", t.Flags
}

type threadTurn struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string          `json:"message"`
		Info    json.RawMessage `json:"codexErrorInfo"`
	} `json:"error"`
}

func (t threadTurn) ended() *Turn {
	out := &Turn{ID: t.ID, Status: t.Status}
	if t.Error != nil {
		out.Error = t.Error.Message
		// A name, or an object keyed by the name.
		var name string
		var keyed map[string]json.RawMessage
		if json.Unmarshal(t.Error.Info, &name) == nil {
			out.ErrorKind = name
		} else if json.Unmarshal(t.Error.Info, &keyed) == nil {
			for k := range keyed {
				out.ErrorKind = k
			}
		}
	}
	return out
}

// answered has the state name the thread or the turn before the client reads
// of it.
func (c *codex) answered(method string, m rpcMessage) {
	if m.Error != nil {
		return
	}
	switch method {
	case "thread/start", "thread/resume":
		var r struct {
			Thread struct {
				ID     string       `json:"id"`
				Status threadStatus `json:"status"`
			} `json:"thread"`
		}
		if json.Unmarshal(m.Result, &r) == nil && r.Thread.ID != "" {
			c.change(func(s *State) {
				s.Thread = r.Thread.ID
				r.Thread.Status.apply(s)
			})
		}
	case "turn/start":
		var r struct {
			Turn threadTurn `json:"turn"`
		}
		if json.Unmarshal(m.Result, &r) == nil && r.Turn.Status == "inProgress" {
			c.change(func(s *State) {
				if s.Last == nil || s.Last.ID != r.Turn.ID {
					s.Turn = r.Turn.ID
				}
			})
		}
	}
}

func (c *codex) ended() {}
