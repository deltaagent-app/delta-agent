package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// Agent CLI versions.
//
// Delta Agent depends on private behaviour of three fast-moving CLIs: the text
// of their dialogs, the layout of their logs. Each run records the version of
// the CLI it started, so a task stuck on a screen Delta Agent cannot read says
// which release drew it, and a version outside the range this build was
// tested with (internal/agentcheck) is said in the task's conversation once.
//
// The version is read where the agent runs: the binary on this machine's
// PATH (`<binary> --version`, cached by the binary's path, size and mtime, so
// an upgrade under a running server is noticed on the next run), the runner's
// PATH, or the image of the run's container on either machine.
// Custom agents are not asked: Delta Agent has no range for them.

// agentVersionTimeout bounds one probe. A container probe first has to start
// the container.
const (
	agentVersionTimeout          = agentcheck.VersionTimeout
	agentVersionContainerTimeout = container.AgentVersionTimeout
)

// errNoAgentVersion is a kind or a machine whose version Delta Agent does not
// read.
var errNoAgentVersion = errors.New("agent version not read")

// agentVersionProbe reads kind's version for a run on runnerID ("" is this
// machine). Tests replace it.
type agentVersionProbe func(ctx context.Context, kind, runnerID string) (string, error)

// agentVersionCache keeps each probed binary's version. A failed probe is
// kept for agentVersionRetry, then asked again; one its caller gave up on is
// not kept. Concurrent asks for one binary share a probe.
type agentVersionCache struct {
	mu      sync.Mutex
	entries map[string]*agentVersionEntry

	// The default image's tag can be rebuilt under a running server. Settings
	// reads its last observed ID while an inspection runs in the background.
	imageID     string
	inspecting  bool
	inspectedAt time.Time
}

type agentVersionEntry struct {
	done    chan struct{}
	version string
	err     error
	// failedAt is when a failed probe ended: it is kept for
	// agentVersionRetry, so a CLI that does not answer is not asked on every
	// request of the settings page. Read and written under the cache's mu.
	failedAt time.Time
}

// agentVersionRetry is how long a failed probe is remembered.
const agentVersionRetry = time.Minute

// get returns key's version, running probe once for every caller that asks
// while it runs.
func (c *agentVersionCache) get(ctx context.Context, key string, probe func(context.Context) (string, error)) (string, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]*agentVersionEntry)
	}
	e, ok := c.entries[key]
	if ok && !e.failedAt.IsZero() && time.Since(e.failedAt) >= agentVersionRetry {
		ok = false
	}
	if !ok {
		e = &agentVersionEntry{done: make(chan struct{})}
		c.entries[key] = e
	}
	c.mu.Unlock()
	if ok {
		select {
		case <-e.done:
			return e.version, e.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	version, err := probe(ctx)
	if err == nil && version == "" {
		err = errNoAgentVersion
	}
	if err != nil {
		c.mu.Lock()
		e.failedAt = time.Now()
		if ctx.Err() != nil && c.entries[key] == e {
			// The caller gave up; the CLI did not fail. Let the next one ask.
			delete(c.entries, key)
		}
		c.mu.Unlock()
	}
	// Waiters read these after done is closed.
	e.version, e.err = version, err
	close(e.done)
	return version, err
}

// peek returns key's version when a probe already read it.
func (c *agentVersionCache) peek(key string) (string, bool) {
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	if !ok {
		return "", false
	}
	select {
	case <-e.done:
		return e.version, e.err == nil
	default:
		return "", false
	}
}

// agentCLIVersion is a probe outside a run. Only this machine's default
// image is available without a run ID.
func (o *Orchestrator) agentCLIVersion(ctx context.Context, kind, runnerID string) (string, error) {
	return o.agentVersionForRun(ctx, model.Run{AgentKind: kind, RunnerID: runnerID})
}

func (o *Orchestrator) agentVersionForRun(ctx context.Context, run model.Run) (string, error) {
	kind, runnerID := run.AgentKind, run.RunnerID
	if o.agentVersionProbe != nil {
		return o.agentVersionProbe(ctx, kind, runnerID)
	}
	if _, ok := agentcheck.RangeFor(kind); !ok {
		return "", errNoAgentVersion
	}
	if _, custom := o.conf().CustomAgent(kind); custom {
		return "", errNoAgentVersion
	}
	var name string
	if o.containerEnabled() && run.ID != "" {
		name = containerName(run.ID)
	}
	if runnerID != "" {
		if o.containerEnabled() && name == "" {
			return "", errNoAgentVersion
		}
		versions, err := o.readRunnerAgentVersions(ctx, runnerID, runnerapi.AgentVersionsRequest{Kind: kind, Container: name})
		if err != nil {
			return "", err
		}
		if v := versions[kind]; v != "" {
			return v, nil
		}
		return "", errNoAgentVersion
	}
	if !o.containerEnabled() {
		return o.localAgentVersion(ctx, kind, "")
	}
	imageID, err := o.versionImageID(ctx, name)
	if err != nil {
		return "", err
	}
	return o.localAgentVersion(ctx, kind, imageID)
}

func (o *Orchestrator) localAgentVersion(ctx context.Context, kind, imageID string) (string, error) {
	key, probe, err := o.agentVersionSource(kind, imageID)
	if err != nil {
		return "", err
	}
	return o.agentVersions.get(ctx, key, probe)
}

// ErrRunnerVersionsUnavailable is a failed runner RPC, independent of the
// terminal runtime's health.
var ErrRunnerVersionsUnavailable = errors.New("runner agent versions unavailable")

// RunnerAgentVersions is the separate, on-demand read for Settings. Listing
// runners for a task or the queue never waits for a version probe.
func (o *Orchestrator) RunnerAgentVersions(ctx context.Context, id string) (map[string]string, error) {
	if _, err := o.st.GetRunner(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: runner %s", ErrNotFound, id)
		}
		return nil, err
	}
	return o.readRunnerAgentVersions(ctx, id, runnerapi.AgentVersionsRequest{})
}

func (o *Orchestrator) readRunnerAgentVersions(ctx context.Context, id string, req runnerapi.AgentVersionsRequest) (map[string]string, error) {
	rc, err := o.runnerFor(id)
	if err != nil {
		return nil, err
	}
	timeout := runnerCallTimeout
	if req.Container != "" {
		// A host-only runner would silently ignore the container field.
		if !rc.hello.Has(runnerapi.FeatureAgentContainerVersion) {
			return nil, errNoAgentVersion
		}
		req.Runtime = o.conf().Container.Runtime
		timeout = agentVersionContainerTimeout + agentVersionTimeout
	}
	versions := rc.hello.AgentVersions
	if req.Container != "" || rc.hello.Has(runnerapi.FeatureAgentVersions) {
		var out runnerapi.AgentVersionsResponse
		if err := rc.callWithin(ctx, timeout, runnerapi.PathAgentVersions, req, &out); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrRunnerVersionsUnavailable, id, err)
		}
		// An absent version is unknown. Don't attribute the old hello version
		// to a run after an upgrade, removal or failed probe.
		versions = out.Versions
	}
	clean := make(map[string]string)
	for _, k := range agentcheck.Kinds() {
		if v := versions[k]; v != "" && len(v) <= 64 && agentcheck.ParseVersion(v) == v {
			clean[k] = v
		}
	}
	return clean, nil
}

// agentVersionSource names what identifies kind's binary on this machine and
// how to read its version: the container image's, or the binary on PATH.
func (o *Orchestrator) agentVersionSource(kind, imageID string) (string, func(context.Context) (string, error), error) {
	binary := o.agentBinary(kind)
	if o.containerEnabled() {
		name := filepath.Base(binary)
		if imageID == "" {
			return "", nil, errNoAgentVersion
		}
		key := "container|" + imageID + "|" + name
		return key, func(ctx context.Context) (string, error) {
			rt, err := o.containerRuntime(ctx)
			if err != nil {
				return "", err
			}
			out, err := container.AgentVersionOutput(ctx, rt, imageID, name, containerInstance(o.conf().Storage.DataDir))
			if err != nil {
				return "", err
			}
			if v := agentcheck.ParseVersion(string(out)); v != "" {
				return v, nil
			}
			return "", fmt.Errorf("%s --version printed no version", name)
		}, nil
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", nil, err
	}
	key := path
	if fi, err := os.Stat(path); err == nil {
		key = fmt.Sprintf("%s|%d|%d", path, fi.Size(), fi.ModTime().UnixNano())
	}
	run := o.setupRunner
	if run == nil {
		run = agentcheck.ExecRunner("")
	}
	return key, func(ctx context.Context) (string, error) {
		return agentcheck.Version(ctx, run, path)
	}, nil
}

// versionImageID never builds or pulls an image. A run prepares it before
// agent.started, and Settings can discover a "delta-agent container build"
// even if the server started before the first build.
func (o *Orchestrator) versionImageID(ctx context.Context, name string) (string, error) {
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return "", err
	}
	if name != "" {
		// A run can use a project image. It must not change Settings' image
		// or postpone the background check for other CLIs.
		return container.RunImageID(ctx, rt, name)
	}
	id, err := container.ImageID(ctx, rt, o.containerDefaultPlan().Image)
	if err != nil {
		return "", err
	}
	c := &o.agentVersions
	c.mu.Lock()
	c.imageID = id
	c.mu.Unlock()
	if id == "" {
		return "", errNoAgentVersion
	}
	return id, nil
}

// cachedAgentVersion is the version a probe already read for kind on this
// machine, without asking the CLI: Settings shows it without running a
// container.
func (o *Orchestrator) cachedAgentVersion(kind string) string {
	if _, custom := o.conf().CustomAgent(kind); custom {
		return ""
	}
	o.agentVersions.mu.Lock()
	imageID := o.agentVersions.imageID
	o.agentVersions.mu.Unlock()
	key, _, err := o.agentVersionSource(kind, imageID)
	if err != nil {
		return ""
	}
	v, _ := o.agentVersions.peek(key)
	return v
}

// WarmAgentVersions reads the version of every built-in agent CLI installed
// on this machine in the background, so Settings › Agent platforms has them
// from the server's start (serve calls it once).
func (o *Orchestrator) WarmAgentVersions(ctx context.Context) {
	if o.containerEnabled() {
		o.warmContainerVersions(ctx, true)
		return
	}
	for _, kind := range agentcheck.Kinds() {
		if !o.agentInstalled(kind) {
			continue
		}
		go func() {
			_, _ = o.agentCLIVersion(ctx, kind, "")
		}()
	}
}

// Inspect at most once per interval across all GET /api/agents callers.
// One pass probes the built-in CLIs in order to limit container starts.
// A concurrent run shares its CLI's cache entry and never waits on the rest.
func (o *Orchestrator) warmContainerVersions(ctx context.Context, force bool) {
	c := &o.agentVersions
	c.mu.Lock()
	if c.inspecting || (!force && time.Since(c.inspectedAt) < 15*time.Second) {
		c.mu.Unlock()
		return
	}
	c.inspecting = true
	c.inspectedAt = time.Now()
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			c.inspecting = false
			c.mu.Unlock()
		}()
		id, err := o.versionImageID(ctx, "")
		if err != nil {
			return
		}
		for _, kind := range agentcheck.Kinds() {
			if ctx.Err() != nil {
				return
			}
			if _, custom := o.conf().CustomAgent(kind); !custom {
				_, _ = o.localAgentVersion(ctx, kind, id)
			}
		}
	}()
}

// agentPlatformVersion fills p's version fields from what a probe already
// read, and starts one in the background for an installed CLI on this
// machine that none has read yet: the settings page never waits on a CLI.
func (o *Orchestrator) agentPlatformVersion(p *model.AgentPlatform) {
	r, ok := agentcheck.RangeFor(p.Kind)
	if !ok {
		return
	}
	p.Tested = &model.AgentVersionRange{Min: r.Min, Verified: r.Verified}
	if v := o.cachedAgentVersion(p.Kind); v != "" {
		p.Version = v
		p.Compat = agentcheck.Compatibility(p.Kind, v)
		return
	}
	if p.Installed && !p.Container && o.agentVersionProbe == nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), agentVersionTimeout)
			defer cancel()
			_, _ = o.agentCLIVersion(ctx, p.Kind, "")
		}()
	}
}

// The status lines a run's agent version writes. {agent} is the agent's
// product name, {version}, {min} and {tested} versions, {command} the update
// command.
var (
	msgAgentVersionOld = i18n.Define("server.status.agentVersion.old",
		"{agent} {version} is older than Delta Agent supports ({min} or later). Its tasks can fail to start, miss approvals or show no conversation. Update it: {command}",
		"Status line in a task's conversation when the agent CLI is too old. {agent} is a product name (Claude Code, Codex, OpenCode, Antigravity CLI); {version} and {min} are versions; {command} is a shell command: keep it.")
	msgAgentVersionNew = i18n.Define("server.status.agentVersion.new",
		"{agent} {version} is newer than the versions Delta Agent was tested with ({tested}). It usually works; if approvals are not shown or the conversation stays empty, this is the first thing to suspect.",
		"Status line in a task's conversation when the agent CLI is newer than Delta Agent was tested with. {agent} is a product name; {version} is a version, {tested} a range of versions (2.1.0–2.1.x).")
)

// recordAgentVersion reads the version of the CLI run started and records it
// on the run, on the timeline, and, when it is outside the tested range and
// the task's previous run did not already say so, as a status line. It runs
// in the background after the agent started: a failure is logged, never
// fatal.
func (o *Orchestrator) recordAgentVersion(ctx context.Context, task model.Task, run model.Run) {
	ctx, cancel := context.WithTimeout(ctx, agentVersionContainerTimeout+agentVersionTimeout)
	defer cancel()
	version, err := o.agentVersionForRun(ctx, run)
	if err != nil {
		if !errors.Is(err, errNoAgentVersion) {
			o.log.Debug("read agent version", "task", task.ID, "run", run.ID, "agent", run.AgentKind, "err", err)
		}
		return
	}
	compat := agentcheck.Compatibility(run.AgentKind, version)
	if err := o.st.SetRunAgentVersion(ctx, run.ID, version, compat); err != nil {
		o.log.Warn("record agent version", "task", task.ID, "run", run.ID, "err", err)
		return
	}
	o.mu.Lock()
	if cur, ok := o.active[task.ID]; ok && cur.run.ID == run.ID {
		cur.run.AgentVersion, cur.run.AgentCompat = version, compat
	}
	o.mu.Unlock()
	r, _ := agentcheck.RangeFor(run.AgentKind)
	o.timeline(ctx, task.ID, run.ID, "agent.version", map[string]any{
		"agent": run.AgentKind, "version": version, "compat": compat,
		"min": r.Min, "verified": r.Verified,
	})
	o.publish(events.RunUpdated, task.ID, run.ID, 0)
	o.publish(events.TaskUpdated, task.ID, run.ID, 0)
	if line := o.agentVersionStatus(ctx, task.ID, run, version, compat); line.text != "" {
		o.appendStatusLine(ctx, task.ID, run.ID, line)
	}
}

// agentVersionStatus is the status line for a version outside the tested
// range, or no line when it is within, or when an earlier run of the task
// already recorded the same version (a retry or a follow-up says it once).
func (o *Orchestrator) agentVersionStatus(ctx context.Context, taskID string, run model.Run, version, compat string) statusLine {
	if compat != agentcheck.CompatOld && compat != agentcheck.CompatNew {
		return statusLine{}
	}
	if runs, err := o.st.ListRuns(ctx, taskID); err == nil {
		for _, other := range runs {
			if other.ID != run.ID && other.AgentKind == run.AgentKind && other.AgentVersion == version {
				return statusLine{}
			}
		}
	}
	return agentVersionLine(run.AgentKind, version, compat)
}

// agentVersionLine words kind's version against its range.
func agentVersionLine(kind, version, compat string) statusLine {
	r, _ := agentcheck.RangeFor(kind)
	label := kind
	if spec, ok := agentSpecFor(kind); ok {
		label = spec.Label
	}
	switch compat {
	case agentcheck.CompatOld:
		command, _ := agentcheck.Update(kind)
		return sayStatus(msgAgentVersionOld, i18n.Args{
			"agent": label, "version": version, "min": r.Min, "command": command,
		})
	case agentcheck.CompatNew:
		return sayStatus(msgAgentVersionNew, i18n.Args{
			"agent": label, "version": version, "tested": r.String(),
		})
	}
	return statusLine{}
}
