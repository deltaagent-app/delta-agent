package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	deltaagent "deltaagent.app/delta-agent"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/updates"
)

const (
	// updateInterval is the minimum time between automatic release-manifest
	// fetches. The check runs at most once a day.
	updateInterval = 24 * time.Hour
	// updateTick is how often the background loop wakes to see whether an
	// automatic check is due (or a settings change kicked it).
	updateTick = time.Hour
	// updateCloseWait bounds Close's wait for a manifest fetch to observe
	// cancellation.
	updateCloseWait = 5 * time.Second
)

// currentVersion is the running build's version, or the dev placeholder when
// an orchestrator was built without one.
func (o *Orchestrator) currentVersion() string {
	if v := strings.TrimSpace(o.build.Version); v != "" {
		return v
	}
	return "0.0.0-dev"
}

// initReleaseState records this run's version in the release-state row and
// loads the cached release check. A new install starts with its notes already
// seen; an upgraded database leaves last_seen_version behind so What's new
// shows the new version's notes once.
func (o *Orchestrator) initReleaseState() {
	if o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingsLoadTimeout)
	defer cancel()
	rs, err := o.st.GetReleaseState(ctx)
	if err != nil {
		o.log.Warn("updates: read release state", "err", err)
		return
	}
	current := o.currentVersion()
	fresh := o.st.Fresh()
	changed := false
	if fresh {
		if rs.LastRunVersion != current || rs.LastSeenVersion != current {
			rs.LastRunVersion = current
			rs.LastSeenVersion = current
			changed = true
		}
	} else if rs.LastRunVersion != current {
		rs.LastRunVersion = current
		changed = true
	}
	if changed {
		if err := o.st.SaveReleaseState(ctx, rs); err != nil {
			o.log.Warn("updates: save release state", "err", err)
		}
	}
	o.releaseMu.Lock()
	o.release = rs
	o.releaseMu.Unlock()
}

func (o *Orchestrator) releaseSnapshot() model.ReleaseState {
	o.releaseMu.Lock()
	defer o.releaseMu.Unlock()
	return o.release
}

func (o *Orchestrator) saveReleaseLocked(ctx context.Context, rs model.ReleaseState) error {
	if o.st == nil {
		return nil
	}
	return o.st.SaveReleaseState(ctx, rs)
}

// UpdateStatus reports the release check state: the current build, whether the
// check is enabled, offline mode, and the cached latest release. Available is
// computed from the cached manifest so it stays truthful without a request.
func (o *Orchestrator) UpdateStatus() model.UpdateStatus {
	cfg := o.conf()
	rs := o.releaseSnapshot()
	current := o.currentVersion()
	status := model.UpdateStatus{
		CurrentVersion:     current,
		CheckEnabled:       cfg.Updates.Check,
		Offline:            cfg.Network.Offline,
		ManifestConfigured: strings.TrimSpace(cfg.Updates.URL) != "",
		LastError:          rs.LastError,
	}
	if rs.LatestVersion != "" {
		status.LatestVersion = rs.LatestVersion
		if newer, err := updates.IsNewer(rs.LatestVersion, current); err == nil && newer {
			status.Available = true
		}
		if !rs.ReleasedAt.IsZero() {
			t := rs.ReleasedAt
			status.ReleasedAt = &t
		}
		status.ReleaseURL = rs.ReleaseURL
		status.InstallURL = rs.InstallURL
	}
	if !rs.CheckedAt.IsZero() {
		t := rs.CheckedAt
		status.CheckedAt = &t
	}
	return status
}

// releaseNotes reads the embedded CHANGELOG section for a version; tests
// replace it to exercise version transitions without a released CHANGELOG
// heading.
var releaseNotes = deltaagent.ReleaseNotes

// WhatsNew returns the release notes embedded for the running version and
// whether they are unseen. Notes show after an upgrade, never on a fresh
// install, and not after a downgrade.
func (o *Orchestrator) WhatsNew() model.WhatsNew {
	current := o.currentVersion()
	notes := releaseNotes(current)
	rs := o.releaseSnapshot()
	unseen := false
	if notes != "" {
		if strings.TrimSpace(rs.LastSeenVersion) == "" {
			unseen = true
		} else if cmp, err := updates.Compare(current, rs.LastSeenVersion); err == nil && cmp > 0 {
			unseen = true
		}
	}
	return model.WhatsNew{Version: current, Notes: notes, Unseen: unseen}
}

// MarkWhatsNewSeen acknowledges the running version's release notes.
func (o *Orchestrator) MarkWhatsNewSeen(ctx context.Context) (model.WhatsNew, error) {
	current := o.currentVersion()
	o.releaseMu.Lock()
	rs := o.release
	rs.LastSeenVersion = current
	o.release = rs
	err := o.saveReleaseLocked(ctx, rs)
	o.releaseMu.Unlock()
	if err != nil {
		return model.WhatsNew{}, err
	}
	if o.bus != nil {
		o.publish(events.UpdatesUpdated, "", "", 0)
	}
	return o.WhatsNew(), nil
}

func (o *Orchestrator) updateHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: OutboundTransport{
			Offline: o.Offline,
		},
	}
}

// CheckUpdates performs a manual release check. It is an explicit user action,
// so it runs even when the automatic check is off, but offline mode still
// refuses the request (ErrOffline). A fetch or parse failure is recorded in
// last_error and returned in the status rather than as an error; only policy or
// configuration refusals return an error.
func (o *Orchestrator) CheckUpdates(ctx context.Context) (model.UpdateStatus, error) {
	status, err := o.checkForUpdate(ctx, false)
	if err != nil && !errors.Is(err, ErrOffline) && !errors.Is(err, ErrUpdatesUnavailable) {
		return status, nil
	}
	return status, err
}

// checkForUpdate fetches the manifest once. automatic waits for the policy and
// the daily interval; manual only needs online mode and a configured URL.
func (o *Orchestrator) checkForUpdate(ctx context.Context, automatic bool) (model.UpdateStatus, error) {
	if status, err, ok := o.updatePreconditions(automatic); !ok {
		return status, err
	}
	o.updateCheckMu.Lock()
	defer o.updateCheckMu.Unlock()
	// Re-check policy and due time after waiting on another check.
	if status, err, ok := o.updatePreconditions(automatic); !ok {
		return status, err
	}
	cfg := o.conf()
	url := strings.TrimSpace(cfg.Updates.URL)
	manifest, fetchErr := updates.Fetch(ctx, o.updateHTTPClient(), url)
	if errors.Is(fetchErr, ErrOffline) {
		if automatic {
			return o.UpdateStatus(), nil
		}
		return o.UpdateStatus(), ErrOffline
	}
	now := time.Now().UTC()
	o.releaseMu.Lock()
	rs := o.release
	rs.CheckedAt = now
	if fetchErr == nil {
		rs.LatestVersion = manifest.Version
		rs.ReleasedAt = manifest.ReleasedAt
		rs.ReleaseURL = manifest.ReleaseURL
		rs.InstallURL = manifest.InstallURL
		rs.LastError = ""
	} else {
		rs.LastError = fetchErr.Error()
	}
	o.release = rs
	saveErr := o.saveReleaseLocked(ctx, rs)
	o.releaseMu.Unlock()
	if saveErr != nil {
		o.log.Warn("updates: save release state", "err", saveErr)
	}
	if o.bus != nil {
		o.publish(events.UpdatesUpdated, "", "", 0)
	}
	return o.UpdateStatus(), fetchErr
}

// updatePreconditions reports whether a check may run. ok is false when the
// caller should stop with the returned status and error (automatic checks
// simply return when disabled, offline or not configured). For an automatic
// check, a recent checked_at also stops it.
func (o *Orchestrator) updatePreconditions(automatic bool) (model.UpdateStatus, error, bool) {
	cfg := o.conf()
	status := o.UpdateStatus()
	if cfg.Network.Offline {
		if automatic {
			return status, nil, false
		}
		return status, ErrOffline, false
	}
	if strings.TrimSpace(cfg.Updates.URL) == "" {
		if automatic {
			return status, nil, false
		}
		return status, ErrUpdatesUnavailable, false
	}
	if automatic {
		if !cfg.Updates.Check {
			return status, nil, false
		}
		rs := o.releaseSnapshot()
		if !rs.CheckedAt.IsZero() && time.Since(rs.CheckedAt) < updateInterval {
			return status, nil, false
		}
	}
	return status, nil, true
}

// StartUpdates launches the background release-check loop. It makes no request
// unless [updates] check is on, offline mode is off and a manifest URL is
// configured, and at most once a day.
func (o *Orchestrator) StartUpdates(ctx context.Context) {
	o.mu.Lock()
	if o.closed || o.updateCancel != nil {
		o.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	o.updateCancel = cancel
	o.updateWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.updateWG.Done()
		o.updateLoop(runCtx)
	}()
}

func (o *Orchestrator) updateLoop(ctx context.Context) {
	o.autoCheckUpdates(ctx)
	ticker := time.NewTicker(updateTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			o.autoCheckUpdates(ctx)
		case <-o.updateKick:
			o.autoCheckUpdates(ctx)
		}
	}
}

func (o *Orchestrator) autoCheckUpdates(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	_, err := o.checkForUpdate(ctx, true)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrOffline) && !errors.Is(err, ErrUpdatesUnavailable) {
		o.log.Warn("updates: check failed", "err", err)
	}
}

// waitUpdates joins the update loop after Close has cancelled it, bounded so a
// stuck network call cannot block shutdown indefinitely.
func (o *Orchestrator) waitUpdates() {
	done := make(chan struct{})
	go func() {
		o.updateWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(updateCloseWait):
		o.log.Warn("updates: shutdown wait timed out", "wait", updateCloseWait)
	}
}

// kickUpdateCheck wakes the background loop after updates.check or offline
// mode changed.
func (o *Orchestrator) kickUpdateCheck() {
	if o.updateKick == nil {
		return
	}
	select {
	case o.updateKick <- struct{}{}:
	default:
	}
}
