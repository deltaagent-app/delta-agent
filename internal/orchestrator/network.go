package orchestrator

import (
	"errors"
	"net/http"
)

// ErrOffline is a policy refusal. Callers must not treat it as a failed
// delivery, an invalid credential or a reason to retry immediately.
var ErrOffline = errors.New("Delta Agent is offline. An admin can enable outbound requests in Settings › Server.")

// Offline reads the same immutable snapshot as the rest of the live settings.
func (o *Orchestrator) Offline() bool { return o.conf().Network.Offline }

func (o *Orchestrator) RefreshPrices() bool {
	cfg := o.conf()
	return !cfg.Network.Offline && cfg.Pricing.RefreshEnabled()
}

// OutboundTransport checks the current policy on each request, including
// redirects and later pages of an already running sync.
type OutboundTransport struct {
	Offline func() bool
	Base    http.RoundTripper
}

func (t OutboundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.Offline() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrOffline
	}
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}
