package runner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The questions of a sandboxed run's gateway on this runner. The connection
// waits here; the question goes to the server on the event stream, which
// answers with PathContainerAnswer. A question stays until it is answered, so a
// stream that opens later carries it again: the server knows one it has.

// gatewayAsk is a question without an answer. sent is set once a stream
// carried it.
type gatewayAsk struct {
	q    egress.Question
	sent bool
}

// errNoServer refuses a host while no server listens to what is asked.
var errNoServer = errors.New("Delta Agent's server is not connected, so nobody can be asked about it; try again later")

// raise queues a question of gw for the server. Nobody is asked while no
// server listens: the connection is refused.
func (r *Runner) raise(gw *runnerGateway, q egress.Question) error {
	if r.ctr.events.listeners() == 0 {
		return errNoServer
	}
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if slices.ContainsFunc(gw.asks, func(a *gatewayAsk) bool { return a.q.Host == q.Host && a.q.Port == q.Port && a.q.Private == q.Private }) {
		return nil
	}
	gw.asks = append(gw.asks, &gatewayAsk{q: q})
	// Stream readers take gw.mu only after they woke.
	gw.notify()
	return nil
}

// takeAsks hands over the questions no stream carried yet.
func (gw *runnerGateway) takeAsks() []egress.Question {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var out []egress.Question
	for _, a := range gw.asks {
		if !a.sent {
			a.sent = true
			out = append(out, a.q)
		}
	}
	return out
}

// askAgain makes the next round of the streams carry every question without an
// answer.
func (gw *runnerGateway) askAgain() {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	for _, a := range gw.asks {
		a.sent = false
	}
}

// answer carries out a decision and forgets its question.
func (gw *runnerGateway) answer(host string, port int, answer egress.Answer) (bool, error) {
	if gw.gate == nil {
		return false, errors.New("the gateway is not open")
	}
	heard, err := gw.gate.Answer(host, port, answer)
	if err != nil {
		return false, err
	}
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.asks = slices.DeleteFunc(gw.asks, func(a *gatewayAsk) bool {
		return a.q.Host == host && a.q.Port == port && (!answer.Open || answer.Private || !a.q.Private)
	})
	return heard, nil
}

// containerAnswer hands a run's gateway what a person decided.
func (r *Runner) containerAnswer(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerAnswerRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if !safeKeyRE.MatchString(in.RunID) || in.RunID == sharedGatewayKey {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "run id is not usable")
		return
	}
	gw := r.gateway(in.RunID)
	if gw == nil {
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, "the run has no open gateway here")
		return
	}
	heard, err := gw.answer(in.Host, in.Port, in.Answer)
	if err != nil {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, err.Error())
		return
	}
	r.log.Info("sandbox question answered", "run", in.RunID, "host", net.JoinHostPort(in.Host, strconv.Itoa(in.Port)), "open", in.Answer.Open)
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerAnswerResponse{Heard: heard})
}

// asksOf makes gw ask the server about hosts nobody listed.
func (r *Runner) asksOf(gw *runnerGateway) *egress.Asks {
	return &egress.Asks{Raise: func(_ context.Context, q egress.Question) (*egress.Answer, error) {
		return nil, r.raise(gw, q)
	}}
}
