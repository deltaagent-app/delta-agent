package herdr

import "context"

// defaultMaxConns is the maximum number of simultaneous control connections.
// Herdr closes a control connection after answering one request, so every call
// gets a fresh connection; the cap bounds concurrency and socket pressure.
const defaultMaxConns = 8

// checkout reserves a control-connection slot and dials a fresh connection.
// The caller must return it with release. At most one request is ever in flight
// on a connection, and a connection is never reused.
func (c *Client) checkout(ctx context.Context) (*clientConn, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		c.poolMu.Lock()
		if c.closed.Load() {
			c.poolMu.Unlock()
			return nil, ErrClosed
		}

		limit := c.maxConns
		if limit <= 0 {
			limit = defaultMaxConns
		}
		if c.poolTotal < limit {
			c.poolTotal++
			c.poolMu.Unlock()

			conn, err := c.dial(ctx)
			if err != nil {
				c.releaseSlot()
				return nil, err
			}
			sc, err := c.newConn(conn, kindControl)
			if err != nil {
				_ = conn.Close()
				c.releaseSlot()
				return nil, err
			}
			return sc, nil
		}

		notify := c.poolNotify
		c.poolMu.Unlock()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.done:
			return nil, ErrClosed
		case <-notify:
		}
	}
}

// release closes a control connection and returns its slot. Control
// connections are single-use because the server closes them after the
// response, so there is no reusable connection to keep.
func (c *Client) release(sc *clientConn) {
	if c.closed.Load() {
		sc.quietClose()
		c.dropConn(sc)
		return
	}

	c.poolMu.Lock()
	if c.poolTotal > 0 {
		c.poolTotal--
	}
	c.broadcastLocked()
	c.poolMu.Unlock()

	sc.quietClose()
	c.dropConn(sc)
}

// releaseSlot gives back reserved capacity after a failed dial or connection
// setup.
func (c *Client) releaseSlot() {
	c.poolMu.Lock()
	if c.poolTotal > 0 {
		c.poolTotal--
	}
	c.broadcastLocked()
	c.poolMu.Unlock()
}

// broadcastLocked wakes every goroutine waiting for a free connection. The
// caller must hold poolMu.
func (c *Client) broadcastLocked() {
	close(c.poolNotify)
	c.poolNotify = make(chan struct{})
}

// poolSize reports the number of control-connection slots in use. It is used by
// tests and diagnostics.
func (c *Client) poolSize() int {
	c.poolMu.Lock()
	defer c.poolMu.Unlock()
	return c.poolTotal
}
