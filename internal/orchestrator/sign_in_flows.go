package orchestrator

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/oidc"
)

// Sign-in ceremonies in flight: passkey challenges and single
// sign-on round trips. They live in memory only: a restart ends them, and
// the person starts again. Each is taken once.

const (
	// passkeyFlowTTL is how long a passkey challenge may be answered.
	passkeyFlowTTL = 5 * time.Minute
	// oidcFlowTTL is how long a round trip through the provider may take.
	oidcFlowTTL = 10 * time.Minute
	// maxFlows bounds each kind of flow. When it is full the oldest goes:
	// a flood of unanswered challenges cannot grow memory, only make
	// someone start again.
	maxFlows = 2000
)

type flowEntry[T any] struct {
	v       T
	expires time.Time
}

// flowStore keeps one kind of flow by a random id. mu is a leaf lock.
type flowStore[T any] struct {
	mu sync.Mutex
	m  map[string]flowEntry[T]
}

func randomID() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// put stores v for ttl under id, or under a new random id when id is "".
func (s *flowStore[T]) put(id string, v T, ttl time.Duration) (string, error) {
	if id == "" {
		var err error
		if id, err = randomID(); err != nil {
			return "", err
		}
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]flowEntry[T])
	}
	if len(s.m) >= maxFlows {
		oldest, oldestAt := "", time.Time{}
		for k, e := range s.m {
			if now.After(e.expires) {
				delete(s.m, k)
				continue
			}
			if oldest == "" || e.expires.Before(oldestAt) {
				oldest, oldestAt = k, e.expires
			}
		}
		if len(s.m) >= maxFlows {
			delete(s.m, oldest)
		}
	}
	s.m[id] = flowEntry[T]{v: v, expires: now.Add(ttl)}
	return id, nil
}

// take removes and returns the flow id names, if it is there and alive.
func (s *flowStore[T]) take(id string) (T, bool) {
	var zero T
	if id == "" {
		return zero, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok {
		return zero, false
	}
	delete(s.m, id)
	if time.Now().After(e.expires) {
		return zero, false
	}
	return e.v, true
}

// signInState is the orchestrator's sign-in machinery beyond passwords.
type signInState struct {
	passkeys flowStore[passkeyFlow]
	oidc     flowStore[oidcFlow]

	clientOnce sync.Once
	client     *oidc.Client
}

// oidcClient is the provider client, made on first use.
func (o *Orchestrator) oidcClient() *oidc.Client {
	o.signIn.clientOnce.Do(func() {
		if o.signIn.client == nil {
			o.signIn.client = oidc.NewClient(&http.Client{Timeout: 15 * time.Second, Transport: OutboundTransport{Offline: o.Offline}})
		}
	})
	return o.signIn.client
}

// SetOIDCClient replaces the provider client, before any sign-in; tests
// point it at a fake provider.
func (o *Orchestrator) SetOIDCClient(c *oidc.Client) {
	o.signIn.client = c
}
