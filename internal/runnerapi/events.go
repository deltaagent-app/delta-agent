package runnerapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// The runner's event stream: what happens on the runner that the
// server should hear of at once, instead of at its next sweep. The server
// opens PathEvents once per connection and reads one JSON Event per line
// for as long as the connection lasts, opening it again when it ends. An
// event the runner could not write is queued again, so the next stream, or
// the call that also answers it (a gateway's refused destinations), still
// carries it.

// FeatureEvents is announced by a runner that serves PathEvents.
const FeatureEvents = "events-1"

// PathEvents is the event stream, a GET whose answer never ends.
const PathEvents = "/v1/events"

// Event types.
const (
	// EventEgressBlocked is a destination a gateway refused: RunID names
	// the run ("shared" for one-shot containers), Egress what was refused.
	EventEgressBlocked = "container.egress_blocked"
	// EventSandboxAsk is a host that run RunID wants to reach and nobody
	// listed: Ask is the question for a person (FeatureSandboxAsk). It is
	// answered by PathContainerAnswer. A new stream carries each question
	// without an answer again.
	EventSandboxAsk = "sandbox.ask"
)

// Event is one line of the event stream.
type Event struct {
	Type   string           `json:"type"`
	RunID  string           `json:"run_id,omitempty"`
	Egress *EgressBlock     `json:"egress,omitempty"`
	Ask    *egress.Question `json:"ask,omitempty"`
}

// MaxEventLine bounds one line of the event stream.
const MaxEventLine = 64 << 10

// Stream opens a GET on path whose answer is read for as long as ctx
// lives, and returns its body. A refusal is an *Error, as for Call.
func (c Client) Stream(ctx context.Context, path string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tunnel.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp.Body, nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var payload struct {
		Error Error `json:"error"`
	}
	if json.Unmarshal(data, &payload) == nil && (payload.Error.Code != "" || payload.Error.Message != "") {
		payload.Error.Status = resp.StatusCode
		return nil, &payload.Error
	}
	return nil, &Error{Status: resp.StatusCode, Message: strings.TrimSpace(string(data))}
}
