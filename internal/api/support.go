package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"

	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Report a problem builds the bundle `delta-agent bug-report` writes
// (internal/bugreport) from the running server, and the environment summary
// an issue's form is filled in with. Nothing is sent anywhere: the browser
// downloads the zip and opens the tracker's form, and the person submits it.

// supportStale is how old a report of the checks may be and still go in a
// bundle; an older or partial one runs again.
const supportStale = 5 * time.Minute

// supportReport is GET /api/support/report.
type supportReport struct {
	// IssueURL is the tracker Report a problem opens: [support] issue_url,
	// or the release's own when the key is left out; "" offers the report's
	// text to copy instead.
	IssueURL string `json:"issue_url"`
	// IssuePublic says that IssueURL is Delta Agent's public tracker, where
	// anyone can read the issue.
	IssuePublic bool `json:"issue_public"`
	// Summary is the environment in Markdown for the issue's body: versions
	// and the checks' counts, redacted.
	Summary string `json:"summary"`
	// Version is Delta Agent's version, for the issue's title.
	Version string `json:"version"`
}

func (s *Server) handleSupportReport(w http.ResponseWriter, r *http.Request) {
	env := s.supportEnvironment(r.Context())
	var rep *health.Report
	if s.health != nil {
		// The last report is enough for counts; none yet runs the quick checks.
		if last, err := s.health.report(r.Context(), health.Options{}, false); err == nil {
			last = s.withLiveChecks(last)
			rep = &last
		}
	}
	red := s.supportRedactor(r.Context(), nil)
	issueURL := s.orch.Config().Support.IssueURL
	s.writeJSON(w, http.StatusOK, supportReport{
		IssueURL:    issueURL,
		IssuePublic: bugreport.PublicTracker(issueURL),
		Summary:     bugreport.Summary(red.Environment(env), rep),
		Version:     s.version,
	})
}

// handleSupportBundle is GET /api/support/bundle: the zip, with ?task= a
// task's runs and timeline, with &messages=1 its brief and conversation too,
// and ?lines= each log's last lines.
func (s *Server) handleSupportBundle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	lines := bugreport.DefaultLogLines
	if raw := q.Get("lines"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > bugreport.MaxLogLines {
			s.writeError(w, fmt.Errorf("%w: lines must be between 1 and %d", orchestrator.ErrInvalid, bugreport.MaxLogLines))
			return
		}
		lines = n
	}
	messages := q.Get("messages") == "1"
	taskID := q.Get("task")
	if messages && taskID == "" {
		s.writeError(w, fmt.Errorf("%w: messages needs a task", orchestrator.ErrInvalid))
		return
	}

	cfg := s.orch.Config()
	b := bugreport.Bundle{Generated: time.Now(), LogLines: lines, Config: &cfg}
	if taskID != "" {
		t, err := s.orch.SupportTask(ctx, taskID, messages)
		if err != nil {
			s.writeError(w, err)
			return
		}
		b.Task = t
	}
	b.Environment = s.supportEnvironment(ctx)
	if s.health == nil {
		b.DoctorNote = "The system checks are not available in this server."
	} else {
		opts := health.Options{Full: true}
		rep, err := s.health.report(ctx, opts, false)
		if err == nil && (!rep.Full || time.Since(rep.GeneratedAt) > supportStale) {
			rep, err = s.health.report(ctx, opts, true)
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
		rep = s.withLiveChecks(rep)
		b.Doctor = &rep
		b.Logs = bugreport.LogsFrom(rep.Logs)
		if !rep.GeneratedAt.IsZero() {
			b.DoctorNote = "The system checks ran in the server at " + rep.GeneratedAt.Local().Format(time.RFC3339) + "."
		}
	}
	if keys, err := s.orch.SettingOverrideKeys(ctx); err == nil {
		b.Overrides = keys
	} else {
		b.Problems = append(b.Problems, "stored settings: "+err.Error())
	}
	var extra []string
	if b.Task != nil {
		extra = append(extra, b.Task.Task.RepoPath)
	}
	b.Redactor = s.supportRedactor(ctx, extra)

	var buf bytes.Buffer
	if err := bugreport.Write(&buf, b); err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+bugreport.FileName(b.Generated)+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

// supportEnvironment is Options.Environment's description of the
// installation, or Delta Agent's own version and the system without it.
func (s *Server) supportEnvironment(ctx context.Context) bugreport.Environment {
	if s.environment != nil {
		return s.environment(ctx)
	}
	cfg := s.orch.Config()
	return bugreport.Environment{
		Platform: s.version, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		Host: bugreport.HostDetails(ctx), Backend: cfg.Runtime.Backend, Source: "server",
		Agents: []bugreport.Agent{},
	}
}

// supportRedactor takes out the server's home folder, every project's folder
// and the extra folders (a task's repository), and credential shapes.
func (s *Server) supportRedactor(ctx context.Context, extra []string) *bugreport.Redactor {
	var paths []string
	if projects, err := s.orch.ListProjects(ctx, true); err == nil {
		for _, p := range projects {
			paths = append(paths, p.Path)
		}
	}
	home, _ := os.UserHomeDir()
	return bugreport.NewRedactor(home, append(paths, extra...), orchestrator.MaskCredentialShapes).
		WithUser(bugreport.CurrentUser())
}
