package herdr

import (
	"context"
	"time"
)

// NewReconnecting builds a client without requiring a live herdr socket.
//
// It validates cfg, then starts background supervisors and returns
// immediately. The control supervisor calls EnsureSession (when Config.AutoStart
// is set) and Ping with capped exponential backoff, so a server that is down at
// startup is picked up as soon as it becomes available. The subscription
// supervisor keeps events flowing across subscription-connection losses. Use
// Ready to observe whether the session is currently reachable, and Close to
// stop the supervisors.
//
// Invalid configuration is the only error. New remains the strict constructor
// used by doctor and tests.
func NewReconnecting(cfg Config) (*Client, error) {
	cfg = cfg.withDefaults()
	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}

	c.wg.Add(2)
	go c.controlSupervisor()
	go c.subSupervisor()
	return c, nil
}

// controlSupervisor keeps the client's readiness state in sync with the herdr
// server. It never gives up: while the server is unreachable it retries with a
// 1s-to-30s exponential backoff.
func (c *Client) controlSupervisor() {
	defer c.wg.Done()

	initial := c.cfg.reconnectInitial
	backoff := initial
	ready := false
	notReadyLogged := false

	for {
		if c.isClosed() {
			return
		}

		err := c.ensureSession(!ready)
		if err == nil {
			c.setReady(true)
			c.clearErr()
			if !ready {
				logf("herdr: session %q ready", c.cfg.Session)
				ready = true
			}
			notReadyLogged = false
			backoff = initial
			if !c.sleep(c.cfg.readyCheck) {
				return
			}
			continue
		}

		c.setReady(false)
		c.setErr(err)
		if !notReadyLogged || ready {
			logf("herdr: session %q not ready: %v", c.cfg.Session, err)
			notReadyLogged = true
		}
		ready = false

		if !c.sleep(backoff) {
			return
		}
		backoff = nextBackoff(backoff, c.cfg.reconnectMax)
	}
}

// ensureSession makes the session available and verifies it with a ping.
// ensure is false when the session was ready on the previous check, which
// avoids probing the socket on every healthy cycle.
func (c *Client) ensureSession(ensure bool) error {
	if ensure && c.cfg.AutoStart && c.cfg.Dial == nil {
		if err := EnsureSession(c.ctx, c.cfg); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(c.ctx, c.cfg.StartTimeout)
	defer cancel()
	_, err := c.Ping(ctx)
	return err
}

// sleep waits for d and reports whether the client is still open.
func (c *Client) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.done:
		return false
	case <-t.C:
		return true
	}
}
