package orchestrator

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runtimebackend"
)

// A running terminal host keeps the binary it started from, and `serve`
// never replaces it: stopping it ends every agent in it. A fix to the host
// can therefore stay inactive for days. The server compares the
// host's build with its own, so Health can say so, and replaces a host that
// runs older code at a moment it runs nothing at all.

// hostRestartTimeout bounds the wait for a new host after the old one
// retired. The client's own supervisor keeps trying after it.
const hostRestartTimeout = 30 * time.Second

// hostBuild compares the host that answered pong with the server's build.
// Nil when the server's own build is unknown.
func (o *Orchestrator) hostBuild(pong *herdr.Pong) *model.HostBuild {
	if !o.build.Known() {
		return nil
	}
	host, reported := buildid.FromCapabilities(pong.Version, pong.Capabilities)
	hb := &model.HostBuild{
		Status:        string(buildid.Compare(o.build, host, reported)),
		Build:         host.ID,
		ServerVersion: o.build.Version,
		ServerBuild:   o.build.ID,
	}
	if !host.Started.IsZero() {
		started := host.Started
		hb.Started = &started
	}
	return hb
}

// replaceStaleHost retires the terminal host when it runs older code than
// the server and has no workspace, so the next start gets a host built from
// the server's binary. The host checks that it is empty itself, under its own
// lock, and refuses otherwise: this never ends an agent. Starts are held
// meanwhile, as for a backend switch. Hosts from before builds were reported
// do not know the request and stay until a person stops them, and a host
// started after this server never counts, so a binary replaced on disk
// cannot make the server replace hosts over and over.
func (o *Orchestrator) replaceStaleHost(ctx context.Context) {
	cfg := o.conf()
	h := o.local()
	if h == nil || !cfg.Runtime.Direct() || !o.build.Known() || o.build.Started.IsZero() || !h.Ready() {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pong, err := h.Ping(callCtx)
	if err != nil {
		return
	}
	host, reported := buildid.FromCapabilities(pong.Version, pong.Capabilities)
	if !reported || host.Started.IsZero() || !host.Started.Before(o.build.Started) ||
		buildid.Compare(o.build, host, reported) != buildid.Older {
		return
	}
	if wss, err := h.WorkspaceList(callCtx); err != nil || len(wss) > 0 {
		return
	}

	o.mu.Lock()
	if o.closed || o.startsStopped || o.runtimeSwitching || len(o.active)+len(o.starting)+len(o.admitted) > 0 {
		o.mu.Unlock()
		return
	}
	o.runtimeSwitching = true
	o.mu.Unlock()
	defer o.finishRuntimeSwitch()

	if err := h.RetireHost(callCtx); err != nil {
		// Busy means a workspace appeared since the list: try again later.
		o.log.Debug("terminal host: older than the server but not retired", "err", err)
		return
	}
	o.log.Info("terminal host retired: it ran older code than the server and no workspace",
		"host_version", pong.Version, "host_build", host.ID, "host_started", host.Started,
		"server_version", o.build.Version, "server_build", o.build.ID)
	if err := o.awaitNewHost(ctx, *cfg, h, host.Started); err != nil {
		o.log.Warn("terminal host: no new host answered yet; the client keeps trying", "err", err)
	} else {
		o.log.Info("terminal host replaced", "server_build", o.build.ID)
	}
	o.publish(events.HerdrStatus, "", "", 0)
}

// awaitNewHost waits until a host other than the retired one (started at
// old) answers, starting it as soon as the retired host's socket is gone
// rather than at the client's next readiness check.
func (o *Orchestrator) awaitNewHost(ctx context.Context, cfg config.Config, h *herdr.Client, old time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, hostRestartTimeout)
	defer cancel()
	for {
		pingCtx, pingCancel := context.WithTimeout(ctx, 2*time.Second)
		pong, err := h.Ping(pingCtx)
		pingCancel()
		if err == nil {
			if b, _ := buildid.FromCapabilities(pong.Version, pong.Capabilities); !b.Started.Equal(old) {
				return nil
			}
		} else if _, serr := os.Stat(cfg.Runtime.HostSocket); errors.Is(serr, fs.ErrNotExist) {
			// The retired host removes its socket as it exits.
			err := o.ensureHost(ctx, cfg)
			if err == nil {
				continue
			}
			o.log.Debug("terminal host: start a new host", "err", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ensureHostSession starts cfg's terminal host when none serves its socket,
// as the client's own auto-start does.
func ensureHostSession(ctx context.Context, cfg config.Config) error {
	hcfg, err := runtimebackend.ClientConfig(cfg)
	if err != nil {
		return err
	}
	return herdr.EnsureSession(ctx, hcfg)
}
