package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// Which sandbox a runner can start.
//
// A runner carries out a recipe in a container only. It says whether its
// machine has an engine that answers (runnerapi.SandboxReport). A start asks
// it before anything is staged, a pool passes over a runner that cannot, and
// Settings › Remote runners and Settings › Health show what it said last.

const (
	// runnerSandboxTTL is how long the last answer is shown, and reused to
	// place a pooled task, before the runner is asked again.
	runnerSandboxTTL = time.Minute
	// runnerSandboxTimeout bounds one question: the runner asks its engine
	// twice at most, and bubblewrap when there is none.
	runnerSandboxTimeout = 50 * time.Second
)

// runnerSandboxState is a connection's last report. Its mutex is a leaf lock.
type runnerSandboxState struct {
	mu      sync.Mutex
	report  *runnerapi.SandboxReport
	runtime string
	at      time.Time
	asking  bool
}

// askRunnerSandbox asks rc's runner what it can start, and keeps the answer.
// It is nil for a runner that does not report it.
func (o *Orchestrator) askRunnerSandbox(ctx context.Context, rc *runnerConn) (*runnerapi.SandboxReport, error) {
	if !rc.hello.Has(runnerapi.FeatureSandboxReport) {
		return nil, nil
	}
	prefer := o.conf().Container.Runtime
	var out runnerapi.SandboxReport
	if err := rc.callWithin(ctx, runnerSandboxTimeout, runnerapi.PathSandboxReport, runnerapi.SandboxReportRequest{Runtime: prefer}, &out); err != nil {
		return nil, err
	}
	s := &rc.sandbox
	s.mu.Lock()
	changed := s.report == nil || *s.report != out
	s.report, s.runtime, s.at = &out, prefer, time.Now()
	s.mu.Unlock()
	if changed && o.bus != nil {
		o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	}
	return &out, nil
}

// lastRunnerSandbox is the last report, nil before the first and for another
// engine than the configuration names now. One that is old is asked for again
// in the background: no list waits for a runner.
func (o *Orchestrator) lastRunnerSandbox(rc *runnerConn) *runnerapi.SandboxReport {
	if !rc.hello.Has(runnerapi.FeatureSandboxReport) {
		return nil
	}
	s := &rc.sandbox
	s.mu.Lock()
	defer s.mu.Unlock()
	known := s.report != nil && s.runtime == o.conf().Container.Runtime
	if (time.Since(s.at) >= runnerSandboxTTL || s.report != nil && !known) && !s.asking {
		s.asking = true
		go func() {
			if _, err := o.askRunnerSandbox(rc.ctx, rc); err != nil && rc.ctx.Err() == nil {
				o.log.Debug("ask a runner for its sandbox", "runner", rc.id, "err", err)
			}
			s.mu.Lock()
			s.asking, s.at = false, time.Now()
			s.mu.Unlock()
		}()
	}
	if !known {
		return nil
	}
	report := *s.report
	return &report
}

// runnerSandboxView is what the app shows of a connected runner's sandbox, nil
// while it is not known.
func (o *Orchestrator) runnerSandboxView(rc *runnerConn) *model.RunnerSandbox {
	switch {
	case !o.conf().Container.Enabled:
		return &model.RunnerSandbox{Problem: model.RunnerSandboxContainersOff}
	case !runnerSandbox(rc.hello):
		return &model.RunnerSandbox{Problem: model.RunnerSandboxOldRunner}
	}
	report := o.lastRunnerSandbox(rc)
	switch {
	case report == nil:
		return nil
	case report.Engine != "":
		return &model.RunnerSandbox{Engine: report.Engine}
	}
	return &model.RunnerSandbox{Problem: model.RunnerSandboxNoEngine, Detail: report.Problem, Bubblewrap: report.Bubblewrap}
}

// cannotIsolate reports that a runner cannot start a sandbox, for a pool to
// pass over it. It asks a runner that was not asked yet.
func (o *Orchestrator) cannotIsolate(ctx context.Context, rc *runnerConn) bool {
	v := o.runnerSandboxView(rc)
	if v == nil {
		if _, err := o.askRunnerSandbox(ctx, rc); err != nil {
			return true
		}
		v = o.runnerSandboxView(rc)
	}
	return v != nil && v.Problem != ""
}

// refuseRunnerEngine refuses a start in the sandbox on a runner whose machine
// has no container engine that answers. One that does not report it, or whose
// answer does not come, goes on: its preparation of the container fails the
// start there.
func (o *Orchestrator) refuseRunnerEngine(ctx context.Context, rc *runnerConn) error {
	report, err := o.askRunnerSandbox(ctx, rc)
	if err != nil {
		o.log.Warn("ask a runner for its sandbox", "runner", rc.id, "err", err)
		return nil
	}
	if report == nil || report.Engine != "" {
		return nil
	}
	but := ""
	if report.Bubblewrap {
		but = " (bubblewrap works there, but on a runner Delta Agent does not use it yet)"
	}
	return &RunnerUnsupportedError{Message: fmt.Sprintf("this project runs its tasks in the sandbox, which cannot start on runner %s: %s%s. "+
		"Solve that on the runner's machine, choose another runner, or have an admin change the project to run on the host",
		o.runnerName(ctx, rc.id), report.Problem, but)}
}

var (
	placeRunners = i18n.Define("server.health.place.runners", "Settings › Remote runners",
		"Settings › Health: a place in the panel a fix links to.")
	msgRunnerSandboxTitle = i18n.Define("server.health.security.runnerSandbox.title", "Project sandbox on runner {name}",
		"Settings › Health: the title of a check. {name} is the name a person gave a remote runner.")
	msgRunnerSandboxOK = i18n.Define("server.health.security.runnerSandbox.ok", "runner {name} can start a project's sandbox ({engine})",
		"Settings › Health: a check's finding, in lower case like the other findings. {name} is a remote runner; {engine} is what the container engine calls itself, such as Docker version 29.1.0.")
	msgRunnerSandboxUnknown = i18n.Define("server.health.security.runnerSandbox.unknown",
		"runner {name} {connected, select, yes {has not said yet whether it} other {is not connected, so it is not known whether it}} can start a project's sandbox",
		"Settings › Health: a check's finding. {name} is a remote runner.")
	msgRunnerSandboxOff = i18n.Define("server.health.security.runnerSandbox.off",
		"runner {name} cannot start a project's sandbox: on a runner that needs containers, and [container] is off",
		"Settings › Health: a check's finding. {name} is a remote runner; [container] is a config.toml section: keep it.")
	msgRunnerSandboxOld = i18n.Define("server.health.security.runnerSandbox.old",
		"runner {name} cannot start a project's sandbox: it runs an older Delta Agent",
		"Settings › Health: a check's finding. {name} is a remote runner.")
	msgRunnerSandboxNone = i18n.Define("server.health.security.runnerSandbox.none",
		"runner {name} cannot start a project's sandbox: no container engine answers there",
		"Settings › Health: a check's finding; what the runner said is shown beside it. {name} is a remote runner.")
	msgRunnerSandboxExplain = i18n.Define("server.health.security.runnerSandbox.explain",
		"Tasks of a project with the sandbox on fail at start on this runner; they never run outside it.",
		"Settings › Health: what it means that a remote runner cannot start the sandbox.")
	msgRunnerSandboxOffFix = i18n.Define("server.health.security.runnerSandbox.fix.off",
		"Turn on [container] in the server's configuration", "Settings › Health: a fix. [container] is a config.toml section: keep it.")
	msgRunnerSandboxOldFix = i18n.Define("server.health.security.runnerSandbox.fix.old",
		"Update Delta Agent on the runner's machine and start the runner again", "Settings › Health: a fix.")
	msgRunnerSandboxNoneFix = i18n.Define("server.health.security.runnerSandbox.fix.none",
		"Install or start Docker or Podman on the runner's machine", "Settings › Health: a fix. Docker and Podman are programs.")
)

// RunnerSandboxChecks are Settings › Health's checks of the sandbox on each
// runner that a project with the sandbox on uses. Only the running server has
// the runners' connections, so `delta-agent doctor` has none of them.
func (o *Orchestrator) RunnerSandboxChecks(ctx context.Context) []health.Check {
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{})
	if err != nil {
		return nil
	}
	runners, err := o.st.ListRunners(ctx)
	if err != nil {
		return nil
	}
	var out []health.Check
	for _, r := range runners {
		if !slices.ContainsFunc(projects, func(p model.Project) bool {
			return p.Sandbox && (p.RunnerID == r.ID || p.RunnerPool && carriesLabels(r.Labels, p.RunnerLabels))
		}) {
			continue
		}
		var v *model.RunnerSandbox
		rc := o.runnerConn(r.ID)
		if rc != nil {
			v = o.runnerSandboxView(rc)
		}
		out = append(out, runnerSandboxCheck(r.ID, r.Name, rc != nil, v))
	}
	return out
}

// runnerSandboxCheck is the finding whether the runner can start a project's
// sandbox, as v says; v is nil while that is not known.
func runnerSandboxCheck(id, name string, connected bool, v *model.RunnerSandbox) health.Check {
	c := health.Check{ID: "security.runner_sandbox." + id, Group: health.GroupSecurity, Status: health.Fail}
	args := i18n.Args{"name": name, "connected": "no"}
	c.Title, c.TitleMsg = msgRunnerSandboxTitle.Say(args)
	if connected {
		args["connected"] = "yes"
	}
	switch {
	case v == nil:
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgRunnerSandboxUnknown.Say(args)
	case v.Problem == "":
		c.Status = health.OK
		args["engine"] = v.Engine
		c.Summary, c.SummaryMsg = msgRunnerSandboxOK.Say(args)
	case v.Problem == model.RunnerSandboxContainersOff:
		c.Summary, c.SummaryMsg = msgRunnerSandboxOff.Say(args)
		c.Fix = health.NewFix(msgRunnerSandboxOffFix, nil)
	case v.Problem == model.RunnerSandboxOldRunner:
		c.Summary, c.SummaryMsg = msgRunnerSandboxOld.Say(args)
		c.Fix = health.NewFix(msgRunnerSandboxOldFix, nil)
	default:
		c.Summary, c.SummaryMsg = msgRunnerSandboxNone.Say(args)
		c.Detail = v.Detail
		c.Fix = health.NewFix(msgRunnerSandboxNoneFix, nil)
	}
	if c.Status == health.Fail {
		c.Explain, c.ExplainMsg = msgRunnerSandboxExplain.Say(nil)
	}
	return c
}
