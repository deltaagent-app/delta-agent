package termhost

import (
	"bufio"
	"encoding/json"
	"net"
	"time"

	"deltaagent.app/delta-agent/internal/vt"
)

// attachInterval is how often an attached client's screen is brought up to
// date while the pane draws.
const attachInterval = 30 * time.Millisecond

// AttachParams are the parameters of pane.attach.
type AttachParams struct {
	// Target is a live agent name, a pane id or a workspace label.
	Target string `json:"target"`
	// Rows and Cols are the size of the client's terminal. A pane larger
	// than that is clipped (see Frame).
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

// Attached is the answer to pane.attach.
type Attached struct {
	Type        string `json:"type"`
	PaneID      string `json:"pane_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Rows        int    `json:"rows"`
	Cols        int    `json:"cols"`
}

// AttachInput is one line an attached client sends after the answer: bytes
// for the pane's input, a new terminal size, or both.
type AttachInput struct {
	Input []byte `json:"input,omitempty"`
	Rows  int    `json:"rows,omitempty"`
	Cols  int    `json:"cols,omitempty"`
}

// Frame is the part of a pane's screen that fits the client's terminal, sent
// as the data of a pane.frame event whenever it changes. A screen taller than
// the client shows its bottom: the rows down to the cursor or the last row
// drawn, whichever is lower, which is where every agent keeps its input.
type Frame struct {
	// Rows are the screen rows shown, from pane row Top on, rendered with
	// SGR styling and clipped to the client's columns.
	Rows []string `json:"rows"`
	Top  int      `json:"top"`
	// CursorRow and CursorCol are the cursor's position within Rows.
	// CursorVisible is false when the program hides it or it is outside them.
	CursorRow     int  `json:"cursor_row"`
	CursorCol     int  `json:"cursor_col"`
	CursorVisible bool `json:"cursor_visible"`
	// AppCursor and BracketedPaste are the input modes the program asked
	// for, which the client's terminal must use to encode keys and pastes.
	AppCursor      bool   `json:"app_cursor"`
	BracketedPaste bool   `json:"bracketed_paste"`
	PaneRows       int    `json:"pane_rows"`
	PaneCols       int    `json:"pane_cols"`
	Agent          string `json:"agent,omitempty"`
	AgentName      string `json:"agent_name,omitempty"`
	AgentStatus    string `json:"agent_status,omitempty"`
}

// PaneClosed is the data of the pane.closed event that ends an attach.
type PaneClosed struct {
	PaneID string `json:"pane_id"`
	Reason string `json:"reason"`
}

// attach serves pane.attach. After the answer the connection carries
// pane.frame events to the client and AttachInput lines from it, until
// either side closes it, the pane goes, or the host stops. Input goes to
// the pane as typed, through the same lock as prompts and key presses.
func (h *Host) attach(conn net.Conn, br *bufio.Reader, req request) {
	defer conn.Close()
	var p AttachParams
	if err := decode(req.Params, &p); err != nil {
		writeFrame(conn, map[string]any{"id": req.ID, "error": err})
		return
	}
	pn, label, err := h.resolveAttach(p.Target)
	if err != nil {
		writeFrame(conn, map[string]any{"id": req.ID, "error": err})
		return
	}
	pn.mu.Lock()
	gone := pn.closing || pn.exited
	pn.mu.Unlock()
	if gone {
		writeFrame(conn, map[string]any{"id": req.ID, "error": errorf("pane_not_found", "pane %s has exited", pn.id)})
		return
	}
	writeFrame(conn, map[string]any{"id": req.ID, "result": Attached{
		Type: "pane_attached", PaneID: pn.id, WorkspaceID: pn.workspaceID, Label: label,
		Rows: h.opts.Rows, Cols: h.opts.Cols,
	}})
	h.log.Info("client attached", "pane", pn.id, "label", label)
	defer h.log.Info("client detached", "pane", pn.id, "label", label)

	sizes := make(chan [2]int, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			line, err := readFrame(br)
			if err != nil {
				return
			}
			var in AttachInput
			if json.Unmarshal(line, &in) != nil {
				continue
			}
			if in.Rows > 0 && in.Cols > 0 {
				// Only the latest size matters.
				select {
				case <-sizes:
				default:
				}
				sizes <- [2]int{in.Rows, in.Cols}
			}
			if len(in.Input) > 0 {
				if err := pn.write(in.Input); err != nil {
					return
				}
			}
		}
	}()

	rows, cols := p.Rows, p.Cols
	tick := time.NewTicker(attachInterval)
	defer tick.Stop()
	type sent struct {
		revision   int64
		agent      *agent
		status     string
		rows, cols int
	}
	var last sent
	first := true
	var syncSince time.Time
	for {
		pn.mu.Lock()
		if pn.closing || pn.exited {
			// A closed pane's shell exits on the hangup; the close is the news.
			reason := "the pane's shell exited"
			if pn.closing {
				reason = "the pane was closed"
			}
			pn.mu.Unlock()
			sendEvent(conn, "pane.closed", PaneClosed{PaneID: pn.id, Reason: reason})
			return
		}
		cur := sent{revision: pn.revision, agent: pn.agent, rows: rows, cols: cols}
		if pn.agent != nil {
			cur.status = pn.agent.status
		}
		var frame *Frame
		switch {
		case !first && cur == last:
			syncSince = time.Time{}
		case pn.term.Synchronized() && (syncSince.IsZero() || time.Since(syncSince) < syncTimeout):
			// Half a frame: wait for the program to finish drawing it.
			if syncSince.IsZero() {
				syncSince = time.Now()
			}
		default:
			syncSince = time.Time{}
			f := buildFrame(pn.term, rows, cols)
			if a := pn.agent; a != nil {
				f.Agent, f.AgentName, f.AgentStatus = a.kind, a.name, a.status
			}
			frame, last, first = &f, cur, false
		}
		pn.mu.Unlock()
		if frame != nil && !sendEvent(conn, "pane.frame", frame) {
			return
		}

		select {
		case <-tick.C:
		case sz := <-sizes:
			rows, cols = sz[0], sz[1]
		case <-done:
			return
		case <-h.ctx.Done():
			return
		}
	}
}

// sendEvent writes one notification frame and reports whether it went out.
func sendEvent(conn net.Conn, event string, data any) bool {
	b, err := json.Marshal(map[string]any{"event": event, "data": data})
	if err != nil {
		return false
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = conn.Write(append(b, '\n'))
	return err == nil
}

// resolveAttach finds the pane a pane.attach target names: a live agent
// name, a pane id, or a workspace label. Of several workspaces with the
// label, the newest one running an agent wins, then the newest.
func (h *Host) resolveAttach(target string) (*pane, string, error) {
	if pn, err := h.resolve(target); err == nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, ws := range h.workspaces {
			if ws.pane == pn {
				return pn, ws.label, nil
			}
		}
		return pn, "", nil
	}
	h.mu.Lock()
	wss := append([]*workspace(nil), h.workspaces...)
	h.mu.Unlock()
	var best *workspace
	bestAgent := false
	for _, ws := range wss {
		if ws.label != target {
			continue
		}
		ws.pane.mu.Lock()
		hasAgent := ws.pane.agent != nil
		ws.pane.mu.Unlock()
		if best == nil || (hasAgent && !bestAgent) || (hasAgent == bestAgent && ws.number > best.number) {
			best, bestAgent = ws, hasAgent
		}
	}
	if best == nil {
		return nil, "", errorf("agent_not_found", "no agent, pane or workspace named %s", target)
	}
	return best.pane, best.label, nil
}

// buildFrame renders the part of t that fits a client of rows by cols (the
// whole screen where the client is as large or larger).
func buildFrame(t *vt.Terminal, rows, cols int) Frame {
	paneRows, paneCols := t.Size()
	if rows <= 0 || rows > paneRows {
		rows = paneRows
	}
	if cols <= 0 || cols > paneCols {
		cols = paneCols
	}
	all := t.Rows(cols)
	cy, cx := t.Cursor()
	end := cy + 1
	for i := len(all) - 1; i > cy; i-- {
		if all[i] != "" {
			end = i + 1
			break
		}
	}
	top := max(end-rows, 0)
	f := Frame{
		Rows: all[top : top+rows], Top: top,
		CursorRow: cy - top, CursorCol: cx,
		AppCursor: t.AppCursorKeys(), BracketedPaste: t.BracketedPaste(),
		PaneRows: paneRows, PaneCols: paneCols,
	}
	f.CursorVisible = t.CursorVisible() && f.CursorRow >= 0 && f.CursorRow < rows && cx < cols
	return f
}
