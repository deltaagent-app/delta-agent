package herdr

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// subKey identifies one subscription for client-side deduplication.
type subKey struct {
	Type   string
	PaneID string
}

func keyOf(sub Subscription) subKey {
	return subKey{Type: sub.Type, PaneID: sub.PaneID}
}

type subOp int

const (
	subOpAdd subOp = iota
	subOpRemove
)

// subCommand is one subscribe/unsubscribe request handled by the subscription
// supervisor. resp is buffered so the supervisor never blocks on a caller that
// has already given up.
type subCommand struct {
	op   subOp
	subs []Subscription
	resp chan error
}

// Subscribe registers for events on the client's event stream.
//
// Herdr subscriptions are per pane and there is no global agent-status stream.
// The acknowledgement is returned by this call; subsequent notifications are
// delivered on Events. Previously registered subscriptions are deduplicated,
// and all subscriptions share one dedicated connection so ordinary request
// traffic cannot disturb them. Herdr accepts one events.subscribe per
// connection, so adding a subscription replaces that connection with one
// carrying the full desired set; delivery for existing panes can pause briefly
// while the replacement is established.
//
// A subscription connection lost after the acknowledgement is recovered in the
// background: the supervisor redials and re-sends every desired subscription
// with backoff. Subscribe returns an error while herdr is unreachable, but the
// lost subscription is retried in the background once a connection is possible.
func (c *Client) Subscribe(ctx context.Context, subs []Subscription) error {
	if len(subs) == 0 {
		return nil
	}
	return c.subUpdate(ctx, subOpAdd, subs)
}

// Unsubscribe removes subscriptions from the desired set.
//
// Because the client keeps one shared subscription connection, the connection
// is closed and the remaining subscriptions are re-established on a fresh one.
// Removing a subscription that was never registered is a no-op.
func (c *Client) Unsubscribe(ctx context.Context, subs []Subscription) error {
	if len(subs) == 0 {
		return nil
	}
	return c.subUpdate(ctx, subOpRemove, subs)
}

func (c *Client) subUpdate(ctx context.Context, op subOp, subs []Subscription) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.isClosed() {
		return ErrClosed
	}

	resp := make(chan error, 1)
	cmd := subCommand{op: op, subs: subs, resp: resp}
	select {
	case c.subCmd <- cmd:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return ErrClosed
	}

	select {
	case err := <-resp:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return ErrClosed
	}
}

// subSupervisor owns the desired subscription set and the single shared
// subscription connection. It serialises subscribe/unsubscribe requests with
// reconnects so the server's subscription set converges on the desired set.
func (c *Client) subSupervisor() {
	defer c.wg.Done()

	desired := make(map[subKey]Subscription)
	var conn *clientConn
	var retry <-chan time.Time
	restoring := false
	initial := c.cfg.reconnectInitial
	backoff := initial

	for {
		if c.isClosed() {
			c.closeSubConn(conn)
			return
		}

		if conn != nil {
			select {
			case <-c.done:
				c.closeSubConn(conn)
				return
			case <-conn.lost:
				conn = nil
				restoring = true
				logf("herdr: subscription connection lost; reconnecting")
				retry = time.After(backoff)
				backoff = nextBackoff(backoff, c.cfg.reconnectMax)
			case cmd := <-c.subCmd:
				err := c.applySubCommand(cmd, desired, &conn)
				replySubCommand(cmd, err)
				if err != nil && conn == nil && len(desired) > 0 {
					retry = time.After(backoff)
					backoff = nextBackoff(backoff, c.cfg.reconnectMax)
				}
			}
			continue
		}

		if len(desired) == 0 {
			retry = nil
			select {
			case <-c.done:
				return
			case cmd := <-c.subCmd:
				replySubCommand(cmd, c.applySubCommand(cmd, desired, &conn))
			}
			continue
		}

		if retry != nil {
			select {
			case <-c.done:
				return
			case <-retry:
				retry = nil
			case cmd := <-c.subCmd:
				// A request from a caller is a reason to try immediately.
				err := c.applySubCommand(cmd, desired, &conn)
				replySubCommand(cmd, err)
				retry = nil
				continue
			}
		}

		if conn != nil {
			continue
		}
		if len(desired) == 0 {
			continue
		}

		newConn, err := c.openSubConn(desired)
		if err != nil {
			if c.isClosed() {
				return
			}
			restoring = true
			logf("herdr: subscription reconnect failed: %v (retrying in %v)", err, backoff)
			retry = time.After(backoff)
			backoff = nextBackoff(backoff, c.cfg.reconnectMax)
			continue
		}
		conn = newConn
		backoff = initial
		if restoring {
			logf("herdr: subscriptions restored for %d pane(s)", len(desired))
			restoring = false
		}
	}
}

// applySubCommand mutates the desired subscription set and, when possible,
// synchronously brings the server-side state in line. It reports API and dial
// errors to the caller; connection failures leave the desired set intact so
// the supervisor's background reconnect can retry it.
func (c *Client) applySubCommand(cmd subCommand, desired map[subKey]Subscription, conn **clientConn) error {
	switch cmd.op {
	case subOpAdd:
		fresh, err := freshSubscriptions(cmd.subs, desired)
		if err != nil {
			return err
		}
		if len(fresh) == 0 {
			return nil
		}
		for _, sub := range fresh {
			desired[keyOf(sub)] = sub
		}

		// Herdr carries one events.subscribe request per connection: the
		// connection is then reserved for notifications. Replace the shared
		// connection and send the full desired set so every pane is covered.
		if *conn != nil {
			c.closeSubConn(*conn)
			*conn = nil
		}
		sc, err := c.openSubConn(desired)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				// The server rejected the set; assume the new entries are at
				// fault rather than retrying them forever.
				for _, sub := range fresh {
					delete(desired, keyOf(sub))
				}
			}
			return err
		}
		*conn = sc
		return nil

	case subOpRemove:
		for _, sub := range cmd.subs {
			if sub.Type == "" {
				return fmt.Errorf("herdr: events.unsubscribe: subscription type is required")
			}
		}
		removed := false
		for _, sub := range cmd.subs {
			if _, ok := desired[keyOf(sub)]; ok {
				delete(desired, keyOf(sub))
				removed = true
			}
		}
		if !removed {
			return nil
		}
		if len(desired) == 0 {
			c.closeSubConn(*conn)
			*conn = nil
			return nil
		}
		if *conn != nil {
			// Close the shared connection so the server stops sending the
			// removed subscription; the supervisor immediately re-subscribes
			// the remaining set on a fresh connection.
			c.closeSubConn(*conn)
			*conn = nil
		}
		return nil
	}

	return fmt.Errorf("herdr: unknown subscription operation %d", cmd.op)
}

// freshSubscriptions validates subs and returns those not already desired,
// removing duplicates within the request.
func freshSubscriptions(subs []Subscription, desired map[subKey]Subscription) ([]Subscription, error) {
	fresh := make([]Subscription, 0, len(subs))
	seen := make(map[subKey]struct{}, len(subs))
	for _, sub := range subs {
		if sub.Type == "" {
			return nil, fmt.Errorf("herdr: events.subscribe: subscription type is required")
		}
		key := keyOf(sub)
		if _, ok := desired[key]; ok {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		fresh = append(fresh, sub)
	}
	return fresh, nil
}

// openSubConn opens a dedicated connection and subscribes the full desired set
// with a single request. Herdr reserves the connection for notifications after
// that acknowledgement. The caller owns the returned connection and must close
// it with closeSubConn.
func (c *Client) openSubConn(desired map[subKey]Subscription) (*clientConn, error) {
	if c.isClosed() {
		return nil, ErrClosed
	}

	subs := make([]Subscription, 0, len(desired))
	for _, sub := range desired {
		subs = append(subs, sub)
	}
	sort.Slice(subs, func(i, j int) bool {
		if subs[i].Type != subs[j].Type {
			return subs[i].Type < subs[j].Type
		}
		return subs[i].PaneID < subs[j].PaneID
	})

	conn, err := c.dial(c.ctx)
	if err != nil {
		if c.isClosed() {
			return nil, ErrClosed
		}
		return nil, err
	}
	sc, err := c.newConn(conn, kindSub)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	var ack subscriptionAck
	if err := sc.doCall(c.ctx, "events.subscribe", subscribeParams{Subscriptions: subs}, &ack, 0); err != nil {
		sc.quietClose()
		c.dropConn(sc)
		return nil, err
	}
	if ack.Type != "" && ack.Type != "subscription_started" {
		sc.quietClose()
		c.dropConn(sc)
		return nil, fmt.Errorf("herdr: events.subscribe: unexpected acknowledgement %q", ack.Type)
	}
	return sc, nil
}

func (c *Client) closeSubConn(conn *clientConn) {
	if conn == nil {
		return
	}
	conn.quietClose()
	c.dropConn(conn)
}

func replySubCommand(cmd subCommand, err error) {
	select {
	case cmd.resp <- err:
	default:
	}
}

// nextBackoff doubles d, capped at max.
func nextBackoff(d, max time.Duration) time.Duration {
	if d <= 0 {
		return max
	}
	next := d * 2
	if next <= 0 || next > max {
		return max
	}
	return next
}
