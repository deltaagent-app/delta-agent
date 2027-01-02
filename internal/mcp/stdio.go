package mcp

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"sync"
)

// Pipes are the ends of a running MCP program.
type Pipes struct {
	In  io.WriteCloser
	Out io.Reader
	// Stop ends the program and waits for it.
	Stop func() error
}

// Program starts a connection with a program that reads one message per line
// and writes the same way. It owns the program from here on, also on an error.
func Program(ctx context.Context, p Pipes) (*Client, error) {
	c := &Client{}
	var mu sync.Mutex
	pr := newPeer(func(_ context.Context, raw []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if _, err := p.In.Write(append(raw, '\n')); err != nil {
			return ErrClosed
		}
		return nil
	}, func() error {
		_ = p.In.Close()
		return p.Stop()
	}, c.noted)
	c.conn = pr
	go func() {
		r := bufio.NewReader(p.Out)
		for {
			line, err := readLine(r, MaxMessage)
			if err != nil {
				pr.ended(err)
				return
			}
			if line = bytes.TrimSpace(line); len(line) > 0 {
				pr.take(line)
			}
		}
	}()
	if err := c.start(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}
