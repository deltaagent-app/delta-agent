package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// A runner's event stream (runnerapi.PathEvents): what happens on
// the runner that this server should hear of at once. It carries the
// destinations a run's container gateway refused, which the timeline then
// shows as they happen, as it does for this machine's gateways
// (noteEgressBlocked); the container sweep's gateway call still collects
// any the stream did not carry (a runner of an older build, a stream
// between two openings).

const (
	// runnerEventsBackoffMax caps the wait before the stream is opened
	// again.
	runnerEventsBackoffMax = 30 * time.Second
	// runnerEventsSteady is how long a stream must have lasted for the
	// next opening to wait only the shortest backoff.
	runnerEventsSteady = time.Minute
)

// runnerEventStream reads the event stream of a connected runner that
// serves one, opening it again when it ends, until the runner's connection
// ends.
func (o *Orchestrator) runnerEventStream(rc *runnerConn) {
	if !rc.hello.Has(runnerapi.FeatureEvents) {
		return
	}
	backoff := time.Second
	for rc.ctx.Err() == nil {
		opened := time.Now()
		err := o.readRunnerEvents(rc)
		if rc.ctx.Err() != nil {
			return
		}
		if time.Since(opened) >= runnerEventsSteady {
			backoff = time.Second
		}
		o.log.Debug("runner event stream ended; opening it again", "runner", rc.id, "in", backoff.String(), "err", err)
		select {
		case <-rc.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, runnerEventsBackoffMax)
	}
}

// readRunnerEvents opens the runner's event stream once and handles each
// event until the stream ends.
func (o *Orchestrator) readRunnerEvents(rc *runnerConn) error {
	ctx, cancel := context.WithCancel(rc.ctx)
	defer cancel()
	// Only the opening is bounded: the stream then lasts as long as the
	// runner's connection.
	opening := time.AfterFunc(runnerCallTimeout, cancel)
	body, err := rc.api.Stream(ctx, runnerapi.PathEvents)
	if !opening.Stop() && err == nil {
		_ = body.Close()
		return errors.New("the event stream took too long to open")
	}
	if err != nil {
		return err
	}
	defer body.Close()
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 4<<10), runnerapi.MaxEventLine)
	for sc.Scan() {
		var ev runnerapi.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			o.log.Warn("runner event: decode", "runner", rc.id, "err", err)
			continue
		}
		o.onRunnerEvent(rc, ev)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read the event stream: %w", err)
	}
	return nil
}

// onRunnerEvent handles one event of runner rc. A run's event counts only
// for a run of that runner.
func (o *Orchestrator) onRunnerEvent(rc *runnerConn, ev runnerapi.Event) {
	ctx, cancel := context.WithTimeout(rc.ctx, runnerCallTimeout)
	defer cancel()
	switch ev.Type {
	case runnerapi.EventSandboxAsk:
		if ev.Ask == nil || o.st == nil {
			return
		}
		run, err := o.st.GetRun(ctx, ev.RunID)
		if err != nil || run.RunnerID != rc.id {
			o.log.Warn("runner event: a question of no run of it; ignored", "runner", rc.id, "run", ev.RunID, "err", err)
			return
		}
		o.raiseRunnerHost(ctx, rc, run.ID, *ev.Ask)
	case runnerapi.EventEgressBlocked:
		if ev.Egress == nil {
			return
		}
		if ev.RunID == "" || ev.RunID == sharedGatewayKey {
			// One-shot containers' shared gateway: the log only, as for
			// this machine's.
			o.log.Info("container egress refused", "runner", rc.id, "gateway", sharedGatewayKey,
				"host", truncateRunes(ev.Egress.Host, 255), "port", ev.Egress.Port, "reason", truncateRunes(ev.Egress.Reason, 300))
			return
		}
		if o.st == nil {
			return
		}
		run, err := o.st.GetRun(ctx, ev.RunID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				o.log.Warn("runner event: look up run", "runner", rc.id, "run", ev.RunID, "err", err)
			}
			return
		}
		if run.RunnerID != rc.id {
			o.log.Warn("runner event: a run of another machine; ignored", "runner", rc.id, "run", ev.RunID, "type", ev.Type)
			return
		}
		o.noteRunnerEgressBlocked(ctx, *run, *ev.Egress)
	default:
		o.log.Debug("runner event: unknown type; ignored", "runner", rc.id, "type", ev.Type)
	}
}
