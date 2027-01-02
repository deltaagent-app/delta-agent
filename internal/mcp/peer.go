package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
)

// peer is a conn over a stream that carries the messages of both sides in any
// order: a program's input and output, or the older transport with events.
type peer struct {
	// send writes one message, and stop ends the stream.
	send  func(ctx context.Context, raw []byte) error
	stop  func() error
	noted func(method string)

	mu      sync.Mutex
	next    int64
	waiting map[string]chan message
	err     error
	done    chan struct{}
}

func newPeer(send func(context.Context, []byte) error, stop func() error, noted func(string)) *peer {
	return &peer{send: send, stop: stop, noted: noted, waiting: map[string]chan message{}, done: make(chan struct{})}
}

func (p *peer) speaks(string) {}

func (p *peer) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	if p.err != nil {
		defer p.mu.Unlock()
		return nil, p.err
	}
	p.next++
	id := strconv.FormatInt(p.next, 10)
	answer := make(chan message, 1)
	p.waiting[id] = answer
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.waiting, id)
		p.mu.Unlock()
	}()
	raw, err := request(id, method, params)
	if err != nil {
		return nil, err
	}
	if err := p.send(ctx, raw); err != nil {
		return nil, err
	}
	select {
	case m := <-answer:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-p.done:
		return nil, p.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *peer) notify(ctx context.Context, method string, params any) error {
	raw, err := request("", method, params)
	if err != nil {
		return err
	}
	return p.send(ctx, raw)
}

// take handles one message of the server's.
func (p *peer) take(raw []byte) {
	var m message
	if json.Unmarshal(raw, &m) != nil {
		return // a program that prints something else
	}
	switch {
	case m.Method != "" && m.hasID():
		if out, err := encode(answerServer(m)); err == nil {
			// Not from the reader: a server that does not read would stop it.
			go func() { _ = p.send(context.Background(), out) }()
		}
	case m.Method != "":
		p.noted(m.Method)
	case m.hasID():
		p.mu.Lock()
		answer := p.waiting[string(m.ID)]
		delete(p.waiting, string(m.ID))
		p.mu.Unlock()
		if answer != nil {
			answer <- m
		}
	}
}

// ended fails what still waits, once.
func (p *peer) ended(err error) {
	if err == nil || errors.Is(err, io.EOF) {
		err = ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		p.err = err
		close(p.done)
	}
}

func (p *peer) close() error {
	p.ended(ErrClosed)
	return p.stop()
}

// request is one message as it is sent; id "" makes a notification.
func request(id, method string, params any) ([]byte, error) {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != "" {
		m["id"] = json.RawMessage(id)
	}
	if params != nil {
		m["params"] = params
	}
	return encode(m)
}

// readLine is the next line of r, of at most max bytes.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > max {
			return nil, ErrTooLarge
		}
		line = append(line, part...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				return line, nil
			}
			return nil, err
		}
	}
}
