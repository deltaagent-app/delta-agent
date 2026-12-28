package termhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/herdr"
)

// DetachKey ends an attach: Ctrl-], telnet's escape. Every other byte typed
// goes to the pane.
const DetachKey byte = 0x1d

// AttachOptions configures Attach.
type AttachOptions struct {
	Socket string
	// Target is what pane.attach resolves: a live agent name, a pane id or
	// a workspace label.
	Target string
	// In is the keyboard, already in raw mode; Out is the terminal.
	In  io.Reader
	Out io.Writer
	// Size returns the terminal's rows and columns. Resized delivers a value
	// whenever they change; it may be nil.
	Size    func() (rows, cols int)
	Resized <-chan struct{}
	// Resize makes the pane the terminal's size (less the footer row,
	// clamped to MinRows..MaxRows by MinCols..MaxCols) with pane.set_size
	// when the attach starts and on every Resized, so the agent redraws to
	// fit. The size is the pane's for every viewer and stays after the
	// detach; the last client to set it wins.
	Resize bool
}

// AttachEnd says what was attached and why the attach ended.
type AttachEnd struct {
	Attached
	// Reason is "detached" after DetachKey, otherwise why the host or the
	// input ended it.
	Reason string
}

// Attach shows a pane of the host on opts.Socket in the terminal and sends
// what is typed to it, until DetachKey is pressed, the pane goes, the host
// stops or ctx ends. The terminal's alternate screen is used and restored.
// The error is for an attach that never started: no host, or a
// *herdr.APIError from the host (agent_not_found for an unknown target).
func Attach(ctx context.Context, opts AttachOptions) (AttachEnd, error) {
	rows, cols := opts.Size()
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "unix", opts.Socket)
	if err != nil {
		return AttachEnd{}, fmt.Errorf("connect to the terminal host: %w", err)
	}
	defer conn.Close()
	req, err := json.Marshal(map[string]any{
		"id": "attach", "method": "pane.attach",
		"params": AttachParams{Target: opts.Target, Rows: viewRows(rows), Cols: cols},
	})
	if err != nil {
		return AttachEnd{}, err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return AttachEnd{}, fmt.Errorf("send to the terminal host: %w", err)
	}
	br := bufio.NewReaderSize(conn, 64*1024)
	line, err := readFrame(br)
	if err != nil {
		return AttachEnd{}, fmt.Errorf("read the terminal host's answer: %w", err)
	}
	var answer struct {
		Result *Attached       `json:"result"`
		Error  *herdr.APIError `json:"error"`
	}
	if err := json.Unmarshal(line, &answer); err != nil {
		return AttachEnd{}, fmt.Errorf("terminal host answer: %w", err)
	}
	if answer.Error != nil {
		return AttachEnd{}, answer.Error
	}
	if answer.Result == nil {
		return AttachEnd{}, fmt.Errorf("terminal host answered pane.attach with nothing")
	}
	_ = conn.SetDeadline(time.Time{})
	end := AttachEnd{Attached: *answer.Result}
	if opts.Resize {
		// A host that cannot resize fails the attach before it draws, so
		// the option never quietly does nothing.
		if err := setPaneSize(ctx, opts.Socket, end.PaneID, rows, cols); err != nil {
			return AttachEnd{}, &ResizeError{Err: err}
		}
	}

	// Frames are whole screens, so one the painter has not got to yet is
	// replaced by the next.
	frames := make(chan Frame, 1)
	closed := make(chan string, 1)
	go func() {
		reason := "the terminal host closed the connection"
		defer func() { closed <- reason }()
		for {
			line, err := readFrame(br)
			if err != nil {
				return
			}
			var ev struct {
				Event string          `json:"event"`
				Data  json.RawMessage `json:"data"`
			}
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			switch ev.Event {
			case "pane.frame":
				var f Frame
				if json.Unmarshal(ev.Data, &f) != nil {
					continue
				}
				select {
				case <-frames:
				default:
				}
				frames <- f
			case "pane.closed":
				var c PaneClosed
				if json.Unmarshal(ev.Data, &c) == nil && c.Reason != "" {
					reason = c.Reason
				}
				return
			}
		}
	}()

	stop := make(chan struct{})
	defer close(stop)
	input := make(chan []byte)
	inputEnded := make(chan struct{})
	go func() {
		defer close(inputEnded)
		buf := make([]byte, 4096)
		for {
			n, err := opts.In.Read(buf)
			if n > 0 {
				select {
				case input <- append([]byte(nil), buf[:n]...):
				case <-stop:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	send := func(in AttachInput) {
		b, err := json.Marshal(in)
		if err != nil {
			return
		}
		// A connection that broke shows up as closed on the reader side.
		_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		_, _ = conn.Write(append(b, '\n'))
	}

	// Later resizes go through one goroutine, latest size first, so a slow
	// answer never holds up keys or frames.
	resizes := make(chan [2]int, 1)
	if opts.Resize {
		go func() {
			for {
				select {
				case <-stop:
					return
				case sz := <-resizes:
					// A pane that went shows up as closed on the reader side.
					_ = setPaneSize(ctx, opts.Socket, end.PaneID, sz[0], sz[1])
				}
			}
		}()
	}

	label := end.Label
	if label == "" {
		label = end.PaneID
	}
	p := &painter{out: opts.Out, rows: rows, cols: cols, label: label}
	p.enter()
	defer p.leave()
	for {
		select {
		case <-ctx.Done():
			end.Reason = "interrupted"
			return end, nil
		case end.Reason = <-closed:
			return end, nil
		case <-inputEnded:
			end.Reason = "the input ended"
			return end, nil
		case f := <-frames:
			p.paint(f)
		case b := <-input:
			if i := bytes.IndexByte(b, DetachKey); i >= 0 {
				if i > 0 {
					send(AttachInput{Input: b[:i]})
				}
				end.Reason = "detached"
				return end, nil
			}
			send(AttachInput{Input: b})
		case <-opts.Resized:
			rows, cols = opts.Size()
			p.rows, p.cols, p.full = rows, cols, true
			send(AttachInput{Rows: viewRows(rows), Cols: cols})
			if opts.Resize {
				select {
				case <-resizes:
				default:
				}
				resizes <- [2]int{rows, cols}
			}
		}
	}
}

// ResizeError is Attach's error when opts.Resize is set and the first
// pane.set_size fails; a host that predates it answers unknown_method.
type ResizeError struct{ Err error }

func (e *ResizeError) Error() string { return "resize the pane: " + e.Err.Error() }
func (e *ResizeError) Unwrap() error { return e.Err }

// PaneSizeFor is the pane size that fits a terminal of rows by cols under
// the attach footer, clamped to the sizes pane.set_size accepts.
func PaneSizeFor(rows, cols int) (int, int) {
	return min(max(viewRows(rows), MinRows), MaxRows), min(max(cols, MinCols), MaxCols)
}

// setPaneSize resizes paneID to fit a terminal of rows by cols with one
// pane.set_size request on a connection of its own.
func setPaneSize(ctx context.Context, socket, paneID string, rows, cols int) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("connect to the terminal host: %w", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	r, c := PaneSizeFor(rows, cols)
	req, err := json.Marshal(map[string]any{
		"id": "set_size", "method": "pane.set_size",
		"params": map[string]any{"pane_id": paneID, "rows": r, "cols": c},
	})
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return fmt.Errorf("send to the terminal host: %w", err)
	}
	line, err := readFrame(bufio.NewReader(conn))
	if err != nil {
		return fmt.Errorf("read the terminal host's answer: %w", err)
	}
	var answer struct {
		Error *herdr.APIError `json:"error"`
	}
	if err := json.Unmarshal(line, &answer); err != nil {
		return fmt.Errorf("terminal host answer: %w", err)
	}
	if answer.Error != nil {
		return answer.Error
	}
	return nil
}

// viewRows is how many pane rows a terminal of rows shows: all but the last,
// which is the footer.
func viewRows(rows int) int { return max(rows-1, 1) }

// painter draws frames into the terminal, rewriting only the rows that
// changed since the last frame, with a footer on the row below them.
type painter struct {
	out        io.Writer
	rows, cols int
	label      string

	full      bool
	drawn     []string
	footer    string
	modesSet  bool
	appCursor bool
	paste     bool
}

func (p *painter) enter() {
	// The alternate screen keeps the shell's scrollback intact; autowrap off
	// keeps a row wider than the terminal (while a resize is on its way to
	// the host) from wrapping or scrolling the screen.
	_, _ = io.WriteString(p.out, "\x1b[?1049h\x1b[?7l\x1b[0m\x1b[H\x1b[2J")
	p.full = true
}

func (p *painter) leave() {
	_, _ = io.WriteString(p.out, "\x1b[?2026l\x1b[0m\x1b[?2004l\x1b[?1l\x1b[?7h\x1b[?25h\x1b[?1049l")
}

func (p *painter) paint(f Frame) {
	var b strings.Builder
	// One synchronized update: the terminal shows the whole frame or none of it.
	b.WriteString("\x1b[?2026h\x1b[?25l")
	full := p.full || len(f.Rows) != len(p.drawn)
	if full {
		b.WriteString("\x1b[0m\x1b[H\x1b[2J")
		p.full, p.footer = false, ""
	}
	n := min(len(f.Rows), p.rows)
	for i := 0; i < n; i++ {
		if !full && f.Rows[i] == p.drawn[i] {
			continue
		}
		moveTo(&b, i, 0)
		b.WriteString(f.Rows[i])
		b.WriteString("\x1b[0m\x1b[K")
	}
	p.drawn = f.Rows

	if n < p.rows {
		footer := footerText(f, p.label, min(p.cols, f.PaneCols))
		if footer != p.footer {
			moveTo(&b, n, 0)
			b.WriteString("\x1b[0m\x1b[7m")
			b.WriteString(footer)
			b.WriteString("\x1b[0m\x1b[K")
			p.footer = footer
		}
	}

	if !p.modesSet || f.AppCursor != p.appCursor {
		b.WriteString(modeSeq(1, f.AppCursor))
	}
	if !p.modesSet || f.BracketedPaste != p.paste {
		b.WriteString(modeSeq(2004, f.BracketedPaste))
	}
	p.modesSet, p.appCursor, p.paste = true, f.AppCursor, f.BracketedPaste

	if f.CursorVisible && f.CursorRow < p.rows && f.CursorCol < p.cols {
		moveTo(&b, f.CursorRow, f.CursorCol)
		b.WriteString("\x1b[?25h")
	}
	b.WriteString("\x1b[?2026l")
	_, _ = io.WriteString(p.out, b.String())
}

// moveTo writes a cursor position for 0-based row and col.
func moveTo(b *strings.Builder, row, col int) {
	b.WriteString("\x1b[")
	b.WriteString(strconv.Itoa(row + 1))
	b.WriteByte(';')
	b.WriteString(strconv.Itoa(col + 1))
	b.WriteByte('H')
}

func modeSeq(mode int, on bool) string {
	if on {
		return "\x1b[?" + strconv.Itoa(mode) + "h"
	}
	return "\x1b[?" + strconv.Itoa(mode) + "l"
}

// footerText is the status line under the pane, padded or cut to width.
func footerText(f Frame, label string, width int) string {
	agent := "no agent"
	if f.Agent != "" {
		agent = f.Agent + " " + f.AgentStatus
	}
	text := " " + label + " · " + agent + " · Ctrl-] detaches"
	// A terminal smaller than the pane shows part of it.
	if len(f.Rows) < f.PaneRows {
		text += " · rows " + strconv.Itoa(f.Top+1) + "-" + strconv.Itoa(f.Top+len(f.Rows)) +
			" of " + strconv.Itoa(f.PaneRows)
	}
	if width < f.PaneCols {
		text += " · columns 1-" + strconv.Itoa(width) + " of " + strconv.Itoa(f.PaneCols)
	}
	if n := utf8.RuneCountInString(text); n < width {
		return text + strings.Repeat(" ", width-n)
	}
	return string([]rune(text)[:max(width, 0)])
}
