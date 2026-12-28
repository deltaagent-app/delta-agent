package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Settings › Health runs the checks `delta-agent doctor` prints. serve hands
// the API the same check sequence (Options.Checks); the server keeps its
// last report, so the dashboard can say how many problems there are without
// running anything.

const (
	// healthRunTimeout bounds one run; the deep probes start containers.
	healthRunTimeout     = 2 * time.Minute
	healthDeepRunTimeout = 5 * time.Minute
	// healthBootDelay lets the runtime settle before the first run.
	healthBootDelay = 15 * time.Second
	// healthInterval refreshes the dashboard's summary.
	healthInterval = 30 * time.Minute
	// healthHostPoll is how often the server looks whether another terminal
	// host answers than the one the last report describes.
	healthHostPoll = 15 * time.Second
)

// healthChecks runs the shared checks one at a time and keeps the last
// report.
type healthChecks struct {
	run health.Runner
	// finished is called after every run, so the dashboard's summary (the
	// rail footer) follows a run Settings › Health asked for too.
	finished func()
	// host names the runtime a run looks at (Server.runtimeHost), and
	// hostPoll is how often that is compared with the last report's.
	host     func(context.Context) string
	hostPoll time.Duration

	mu   sync.Mutex
	last *health.Report
	// lastHost is what host answered as last's run began.
	lastHost string
	inflight *healthRun
}

type healthRun struct {
	opts   health.Options
	done   chan struct{}
	report health.Report
}

// covers reports whether a run with these options answers a request for
// want.
func covers(have, want health.Options) bool {
	return (have.Full || !want.Full) && (have.Deep || !want.Deep)
}

// report returns the last report, or runs the checks when fresh is set or
// there is none. A run already under way that covers opts is shared.
func (h *healthChecks) report(ctx context.Context, opts health.Options, fresh bool) (health.Report, error) {
	h.mu.Lock()
	if !fresh && h.last != nil {
		r := *h.last
		h.mu.Unlock()
		return r, nil
	}
	run := h.inflight
	if run == nil || !covers(run.opts, opts) {
		run = h.startLocked(opts)
	}
	h.mu.Unlock()
	select {
	case <-run.done:
		return run.report, nil
	case <-ctx.Done():
		return health.Report{}, ctx.Err()
	}
}

// startLocked starts a run. It runs detached from the request that asked,
// so a closed tab still leaves its report for the next one. h.mu is held.
func (h *healthChecks) startLocked(opts health.Options) *healthRun {
	run := &healthRun{opts: opts, done: make(chan struct{})}
	h.inflight = run
	go func() {
		timeout := healthRunTimeout
		if opts.Deep {
			timeout = healthDeepRunTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		// Named before the checks: a host replaced while they run then
		// differs from the report's, and they run again.
		var host string
		if h.host != nil {
			host = h.host(ctx)
		}
		run.report = health.Run(ctx, h.run, opts)
		h.mu.Lock()
		h.last, h.lastHost = &run.report, host
		if h.inflight == run {
			h.inflight = nil
		}
		h.mu.Unlock()
		close(run.done)
		if h.finished != nil {
			h.finished()
		}
	}()
	return run
}

// outdated reports whether there is a last report and it was made against
// another runtime than host.
func (h *healthChecks) outdated(host string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last != nil && h.lastHost != host
}

// summary is the dashboard's view of the last report.
func (h *healthChecks) summary() *model.HealthSummary {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		return nil
	}
	s := h.last.Summary
	return &model.HealthSummary{
		Status: string(s.Status), Fail: s.Fail, Warn: s.Warn, CheckedAt: h.last.GeneratedAt,
	}
}

// runtimeHost names what the runtime checks look at: the terminal host by
// its build and start time, "herdr" under herdr, and "" while the terminal
// host does not answer.
func (s *Server) runtimeHost(ctx context.Context) string {
	if s.orch == nil {
		return ""
	}
	if !s.orch.Config().Runtime.Direct() {
		return "herdr"
	}
	h := s.orch.Health(ctx)
	if !h.OK || h.Host == nil {
		return ""
	}
	var started time.Time
	if h.Host.Started != nil {
		started = *h.Host.Started
	}
	return fmt.Sprintf("host %s %s", h.Host.Build, started.UTC().Format(time.RFC3339Nano))
}

// StartHealthChecks runs the quick checks shortly after start and every
// half hour after, so the rail can show problems nobody looked for, and once
// another terminal host answers than the last report describes (the server
// replaced it, or someone ran `host stop`), so a warning about the old one
// does not stay. The forge CLIs' sign-in (which asks GitHub) and the
// container probes run only when someone opens Settings › Health.
func (s *Server) StartHealthChecks(ctx context.Context) {
	if s.health == nil {
		return
	}
	go func() {
		timer := time.NewTimer(healthBootDelay)
		defer timer.Stop()
		poll := time.NewTicker(s.health.hostPoll)
		defer poll.Stop()
		for {
			scheduled := false
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				scheduled = true
			case <-poll.C:
				// Between a host's stop and the next one's start there is
				// nothing to check yet.
				host := s.runtimeHost(ctx)
				if host == "" || !s.health.outdated(host) {
					continue
				}
			}
			if _, err := s.health.report(ctx, health.Options{}, true); err != nil {
				return
			}
			if scheduled {
				timer.Reset(healthInterval)
			}
		}
	}()
}

// healthReport is GET /api/health/checks: the last report and what only the
// running server knows.
type healthReport struct {
	health.Report
	// Available is false when this server was started without the checks
	// (tests, or an embedding that did not hand them over).
	Available bool `json:"available"`
}

func (s *Server) handleHealthChecks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := health.Options{Full: true, Deep: q.Get("deep") == "1"}
	if requestCaller(r).Agent {
		// The deep probes start containers: the human's to ask for.
		opts.Deep = false
	}
	fresh := q.Get("fresh") == "1" || opts.Deep
	out := healthReport{Available: s.health != nil}
	if s.health != nil {
		rep, err := s.health.report(r.Context(), opts, fresh)
		if err != nil {
			s.writeError(w, err)
			return
		}
		out.Report = rep
	} else {
		out.Report = health.Report{GeneratedAt: time.Now().UTC(), Facts: []health.Fact{}, Checks: []health.Check{}, Logs: []health.LogFile{}}
	}
	out.Report = s.withLiveChecks(out.Report)
	s.writeJSON(w, http.StatusOK, out)
}

// The live database writes check, and what a fix the server performs says.
var (
	msgDBWritesTitle = i18n.Define("server.health.server.dbWrites.title", "Database writes",
		"Settings › Health: the title of the check that counts writes to Delta Agent's database it did not make itself.")
	msgDBWrites = i18n.Define("server.health.server.dbWrites",
		"something outside Delta Agent wrote the database {count, plural, one {# time} other {# times}} since the server started, last {last}",
		"Settings › Health: a check's finding, in lower case like the other findings. {last} is a time such as 6 Dec 12:24.")
	msgDBWritesExplain = i18n.Define("server.health.server.dbWrites.explain",
		"A direct write bypasses the API's checks (human gates, the task lifecycle), and an agent may have made it.",
		"Settings › Health: what a write to the database from outside Delta Agent means.")
	msgDBWritesFix = i18n.Define("server.health.server.dbWrites.fix",
		"Find what wrote it; Delta Agent's own CLI (doctor --fix-usage, secrets scrub) counts too. The warning clears when the server restarts.",
		"Settings › Health: a fix. doctor --fix-usage and secrets scrub are commands: keep them.")
	msgFixStateSecured = i18n.Define("server.health.fixed.stateSecure",
		"The data directory and its files are now readable by the server's user only.",
		"Settings › Health: a notice after the Restrict now button made the data directory private.")
	msgFixUsesHost = i18n.Define("server.health.fixed.useHost",
		"Agents now run in the built-in terminal host.",
		"Settings › Health: a notice after the Switch to the terminal host button changed where agents run.")
	msgFixHomeSecured = i18n.Define("server.health.fixed.containerHome",
		"The container home is now readable by the server's user only.",
		"Settings › Health: a notice after the Restrict now button made the container home private.")
)

// withLiveChecks adds what the server sees now and a stored report cannot:
// its uptime, and writes to the database it did not make.
// A report without checks says nothing about whether a task can run, so what
// is added here does not make it ready.
func (s *Server) withLiveChecks(rep health.Report) health.Report {
	ran := len(rep.Checks) > 0
	rep.Facts = append(append([]health.Fact{}, rep.Facts...),
		health.Fact{Label: "uptime", Value: (time.Since(s.started) / time.Second * time.Second).String()})
	checks := append([]health.Check{}, rep.Checks...)
	if ext := s.orch.ExternalDBWrites(); ext != nil {
		c := health.Check{ID: "server.db_writes", Group: health.GroupServer, Status: health.Warn}
		c.Title, c.TitleMsg = msgDBWritesTitle.Say(nil)
		c.Summary, c.SummaryMsg = msgDBWrites.Say(i18n.Args{"count": ext.Count, "last": ext.Last.Local().Format("2 Jan 15:04")})
		c.Explain, c.ExplainMsg = msgDBWritesExplain.Say(nil)
		c.Fix = health.NewFix(msgDBWritesFix, nil)
		checks = append(checks, c)
	}
	rep.Checks = checks
	rep.Summary = health.Summarize(checks)
	rep.Summary.Ready = rep.Summary.Ready && ran
	return rep
}

// healthFixRequest names a fix the server performs (a check's fix.action).
type healthFixRequest struct {
	Action string `json:"action"`
}

func (s *Server) handleHealthFix(w http.ResponseWriter, r *http.Request) {
	var req healthFixRequest
	if !decode(w, r, &req) {
		return
	}
	cfg := s.orch.Config()
	var done i18n.Message
	var err error
	switch req.Action {
	case "state.secure":
		err = config.SecureStateDir(cfg.Storage.DataDir)
		done = msgFixStateSecured
	case health.ActionUseHost:
		// The switch Settings makes, with its rules: refused while a task is
		// active or starting.
		_, err = s.orch.UpdateSettings(r.Context(), map[string]json.RawMessage{
			config.KeyRuntimeBackend: json.RawMessage(strconv.Quote(config.BackendDirect)),
		})
		done = msgFixUsesHost
	case "container.home.secure":
		if !cfg.Container.Enabled || cfg.Container.Home == "" {
			err = fmt.Errorf("%w: container isolation is off", orchestrator.ErrInvalid)
			break
		}
		err = os.Chmod(cfg.Container.Home, 0o700)
		done = msgFixHomeSecured
	default:
		err = fmt.Errorf("%w: no fix named %q", orchestrator.ErrInvalid, req.Action)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	message, msg := done.Say(nil)
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": message, "message_msg": msg})
}

// handleHealthDiagnostics is GET /api/health/diagnostics: the checks as
// doctor prints them, for a bug report. It holds versions, paths and the
// checks' findings; no token, prompt, secret or log line.
func (s *Server) handleHealthDiagnostics(w http.ResponseWriter, r *http.Request) {
	out := healthReport{Available: s.health != nil}
	if s.health != nil {
		rep, err := s.health.report(r.Context(), health.Options{Full: true}, r.URL.Query().Get("fresh") == "1")
		if err != nil {
			s.writeError(w, err)
			return
		}
		out.Report = rep
	}
	out.Report = s.withLiveChecks(out.Report)
	var b bytes.Buffer
	now := time.Now()
	fmt.Fprintf(&b, "Delta Agent diagnostics\n")
	fmt.Fprintf(&b, "  generated    %s\n", now.Format(time.RFC3339))
	fmt.Fprintf(&b, "  server       %s on %s/%s, %s\n", s.version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	if !out.Available {
		fmt.Fprintln(&b, "  checks       not available in this server")
	} else {
		fmt.Fprintf(&b, "  checked      %s (%d ms)\n", out.GeneratedAt.Local().Format(time.RFC3339), out.DurationMS)
	}
	p := &health.Printer{W: &b}
	for _, f := range out.Facts {
		p.Fact(f)
	}
	b.WriteByte('\n')
	for _, c := range out.Checks {
		p.Check(c)
	}
	if out.Available {
		fmt.Fprintf(&b, "\n%s", p.Verdict())
	}
	b.WriteByte('\n')
	for _, l := range out.Logs {
		p.Log(l)
	}
	fmt.Fprintf(&b, "\nThis file holds versions, paths and check results: no token, prompt, secret or log line.\n"+
		"Attach the log lines a report needs from the logs listed above.\n")
	name := "delta-agent-diagnostics-" + now.Format("20060102-150405") + ".txt"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(b.Len()))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b.Bytes())
}

// errorHint explains a raw error for the UI: its English and the message
// the panel words it by, or "" and nil.
func errorHint(code string, err error) (string, *i18n.Msg) {
	switch code {
	case "internal_error", "herdr_unavailable", "herdr_error":
	default:
		return "", nil
	}
	if m, ok := health.Explanation(err); ok {
		return m.Say(nil)
	}
	switch code {
	case "herdr_unavailable":
		return health.HintRuntimeUnreachable.Say(nil)
	case "internal_error":
		return health.HintUnexpected.Say(nil)
	}
	return "", nil
}
