package egress

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Asking about a host nobody listed. A gateway with Asks holds the connection,
// hands the question to whoever owns the gateway, and goes on when the answer
// is yes. The answer opens the host for the gateway's life; a no stays too.
//
// Only what a listed host could open is asked about. The name is looked up
// before the question, to say where it leads, and again after a yes: nothing
// learned before the wait is used to connect.

const (
	// AskHold is how long a connection waits for the answer.
	AskHold = 30 * time.Second
	// maxAskHeld bounds the connections of one gateway that wait.
	maxAskHeld = 32
	// maxAskNames bounds the different names one gateway looks up to ask about.
	// A lookup already tells the name's owner something, before anybody said
	// yes.
	maxAskNames = 32
	// raiseTimeout bounds storing one question.
	raiseTimeout = 10 * time.Second
)

// Question is a host that a container wants to reach.
type Question struct {
	// Host is in normal form: a valid host name or an IP address.
	Host string `json:"host"`
	Port int    `json:"port"`
	// Private is an address on a private network or this machine, and Own one
	// of this machine. Address is then the address.
	Private bool   `json:"private,omitempty"`
	Own     bool   `json:"own,omitempty"`
	Address string `json:"address,omitempty"`
}

// Answer is what somebody decided about a Question.
type Answer struct {
	Open bool `json:"open,omitempty"`
	// Private opens private addresses too: the question said it was one.
	Private bool `json:"private,omitempty"`
	// Reason is what a refused connection is answered with.
	Reason string `json:"reason,omitempty"`
	// Again: nobody decided, the question could not be raised. The next
	// attempt raises it again.
	Again bool `json:"again,omitempty"`
}

// Asks makes a gateway ask about hosts its policy does not open.
type Asks struct {
	// Raise stores the question and shows it. It is called when a connection
	// starts to wait and no other waits for the same question, so it may see
	// one again: it then answers what is known by now, nil while nothing is.
	// With an error the connection is refused.
	Raise func(ctx context.Context, q Question) (*Answer, error)
	// Hold is how long a connection waits; 0 takes AskHold.
	Hold time.Duration

	mu     sync.Mutex
	open   map[askKey]*ask
	names  map[string]bool
	held   int
	closed bool
}

type askKey struct {
	host    string
	port    int
	private bool
}

// ask is one question; done is closed once answer is set.
type ask struct {
	done    chan struct{}
	answer  *Answer
	waiters int
	// dropped: the question could not be raised, so none stands.
	dropped bool
}

const (
	askTimedOut = "Delta Agent asked the person whether this task may reach it, and nobody has answered yet. " +
		"You get a message when they do: go on with other work, or end your turn, and do not keep trying"
	askTooMany  = "too many connections wait for a person's answer"
	askNames    = "this run asked about too many different hosts"
	askClosed   = "the gateway is closing"
	askDenied   = "the person did not allow this task to reach it; go on without it"
	askNotAHost = "it is not a host name or address anyone can allow"
)

// admit is check for a new connection: it asks about a host the policy
// refuses, when the gateway asks, and waits for the answer. asked is set when
// a question stands for the refusal.
func (g *Gateway) admit(ctx context.Context, host string, port int) (addrs []netip.Addr, status int, reason string, asked bool) {
	addrs, status, reason = g.check(ctx, host, port)
	if g.Asks == nil || status != http.StatusForbidden || g.Policy == nil || !g.Policy.sandbox {
		return addrs, status, reason, false
	}
	q, status, reason := g.question(ctx, host, port)
	if reason != "" {
		return nil, status, reason, false
	}
	answer, raised := g.Asks.wait(ctx, q)
	if !answer.Open {
		return nil, http.StatusForbidden, nonBlank(answer.Reason, askDenied), raised
	}
	g.Policy.Open(q.Host, q.Port, answer.Private)
	// The time for connecting starts now, and the name may lead elsewhere by
	// now.
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dialTimeout)
	defer cancel()
	addrs, status, reason = g.check(checkCtx, q.Host, q.Port)
	return addrs, status, reason, false
}

func nonBlank(s, or string) string {
	if strings.TrimSpace(s) == "" {
		return or
	}
	return s
}

// question is what there is to ask about host and port, or the status and
// reason to refuse it without asking.
func (g *Gateway) question(ctx context.Context, host string, port int) (Question, int, string) {
	host = normalizeHost(host)
	rule, err := ParseRule(net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil || rule.Wildcard {
		return Question{}, http.StatusForbidden, askNotAHost
	}
	q := Question{Host: rule.Host, Port: port}
	if _, err := netip.ParseAddr(q.Host); err != nil && !g.Asks.mayLookUp(q.Host) {
		return Question{}, http.StatusForbidden, askNames
	}
	addrs, err := g.resolve(ctx, q.Host)
	if err != nil {
		return Question{}, http.StatusBadGateway, "cannot resolve: " + err.Error()
	}
	// As if a person had listed it.
	open, reason := g.reachable(q.Host, port, addrs, true)
	if reason != "" {
		return Question{}, http.StatusForbidden, reason
	}
	own := g.localAddrs()
	for _, a := range open {
		switch classify(a, own) {
		case addrPublic:
			continue
		case addrOwn:
			q.Own = true
		}
		if !q.Private {
			q.Private, q.Address = true, a.String()
		}
	}
	return q, 0, ""
}

// mayLookUp counts the names looked up for a question.
func (a *Asks) mayLookUp(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.names[name] {
		return true
	}
	if len(a.names) >= maxAskNames {
		return false
	}
	if a.names == nil {
		a.names = map[string]bool{}
	}
	a.names[name] = true
	return true
}

// wait raises q, unless another connection did, and waits for its answer.
// raised is false when no question stands for a refusal.
func (a *Asks) wait(ctx context.Context, q Question) (answer Answer, raised bool) {
	key := askKey{q.Host, q.Port, q.Private}
	a.mu.Lock()
	one := a.open[key]
	switch {
	case a.closed:
		a.mu.Unlock()
		return Answer{Reason: askClosed}, false
	case one != nil && one.answer != nil:
		a.mu.Unlock()
		return *one.answer, true
	case a.held >= maxAskHeld:
		a.mu.Unlock()
		return Answer{Reason: askTooMany}, false
	}
	if one == nil {
		one = &ask{done: make(chan struct{})}
		if a.open == nil {
			a.open = map[askKey]*ask{}
		}
		a.open[key] = one
	}
	a.held++
	one.waiters++
	first := one.waiters == 1
	a.mu.Unlock()
	// Leaving and looking at the answer are one step: whoever settles the
	// question then knows who heard it.
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.held--
		one.waiters--
		if one.answer != nil {
			answer, raised = *one.answer, !one.dropped
		}
	}()

	if first {
		// The question is there for the next attempt too, so it does not go
		// with this connection.
		raiseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), raiseTimeout)
		known, err := a.Raise(raiseCtx, q)
		cancel()
		if err != nil {
			// Not remembered: the next attempt may be stored.
			a.drop(key, one, Answer{Reason: err.Error()})
			return Answer{Reason: err.Error()}, false
		}
		if known != nil {
			a.settle(q.Host, q.Port, *known)
		}
	}
	hold := a.Hold
	if hold <= 0 {
		hold = AskHold
	}
	timer := time.NewTimer(hold)
	defer timer.Stop()
	select {
	case <-one.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return Answer{Reason: askTimedOut}, true
}

// drop answers the connections that wait for one and forgets it.
func (a *Asks) drop(key askKey, one *ask, answer Answer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.open[key] == one {
		delete(a.open, key)
	}
	one.dropped = true
	one.finish(answer)
}

func (o *ask) finish(answer Answer) {
	if o.answer == nil {
		o.answer = &answer
		close(o.done)
	}
}

// settle hands an answer to the connections that wait for it. A yes about a
// public address says nothing about a private one; a no is about the host. heard
// is set when a connection was still waiting.
func (a *Asks) settle(host string, port int, answer Answer) (heard bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, private := range []bool{false, true} {
		if answer.Open && private && !answer.Private {
			continue
		}
		key := askKey{host, port, private}
		one := a.open[key]
		if one == nil {
			if answer.Open || answer.Again {
				continue
			}
			one = &ask{done: make(chan struct{})}
			if a.open == nil {
				a.open = map[askKey]*ask{}
			}
			a.open[key] = one
		}
		if answer.Open {
			// The policy answers from here on.
			delete(a.open, key)
		}
		if answer.Again && one.answer == nil {
			delete(a.open, key)
			one.dropped = true
		}
		heard = heard || one.answer == nil && one.waiters > 0
		one.finish(answer)
	}
	return heard
}

// close answers everything that waits and refuses new questions.
func (a *Asks) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for key, one := range a.open {
		one.finish(Answer{Reason: askClosed})
		delete(a.open, key)
	}
}

// Answer carries out a decision about host and port: a yes opens it for as
// long as the gateway runs, and the connections that wait for it go on. heard is
// set when there were any.
func (g *Gateway) Answer(host string, port int, answer Answer) (heard bool, err error) {
	if g.Policy == nil || !g.Policy.sandbox {
		return false, errors.New("this gateway asks nothing")
	}
	rule, err := ParseRule(net.JoinHostPort(normalizeHost(host), strconv.Itoa(port)))
	if err != nil || rule.Wildcard {
		return false, errors.New(askNotAHost)
	}
	if answer.Open {
		g.Policy.Open(rule.Host, port, answer.Private)
	}
	if g.Asks != nil {
		heard = g.Asks.settle(rule.Host, port, answer)
	}
	return heard, nil
}

// Opened is a host that a yes opened for a run, for the gateway that is opened
// for it again.
type Opened struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Private bool   `json:"private,omitempty"`
}

// Open lets host through on port from now on: to public addresses, and with
// private set to those a listed host opens.
func (p *Policy) Open(host string, port int, private bool) {
	key := hostPort{normalizeHost(host), port}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.opened == nil {
		p.opened = map[hostPort]bool{}
	}
	p.opened[key] = p.opened[key] || private
}

type hostPort struct {
	host string
	port int
}

// openedLater reports whether Open let host, in normal form, through on port,
// and its private addresses too.
func (p *Policy) openedLater(host string, port int) (open, private bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	private, open = p.opened[hostPort{host, port}]
	return open, private
}
