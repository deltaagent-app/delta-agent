package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// `delta-agent bug-report` writes the bundle a bug report carries
// (internal/bugreport) without the server: the checks run as doctor runs
// them, the database is opened read-only, and nothing is sent anywhere.
// Report a problem in the panel builds the same bundle from the running
// server.

func runBugReport(args []string) {
	fs := flag.NewFlagSet("bug-report", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	taskID := fs.String("task", "", "include this task's settings, runs and timeline")
	messages := fs.Bool("messages", false, "with --task, also include its title, brief and conversation (read the bundle before you share it)")
	lines := fs.Int("lines", bugreport.DefaultLogLines, "how many of each log's last lines to include")
	out := fs.String("out", "", "where to write the zip (default: delta-agent-bug-report-<time>.zip here; - for standard output)")
	title := fs.String("title", "", "the issue's title in the prefilled issue form")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: delta-agent bug-report [--task ID [--messages]] [--lines N] [--out PATH]\n\n"+
			"Writes a zip for a bug report: versions, the system checks, the effective configuration\n"+
			"and the end of the logs, with secrets, addresses and private folders taken out.\n"+
			"Nothing is sent anywhere.\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if *taskID == "" && fs.NArg() == 1 {
		*taskID = fs.Arg(0)
	} else if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}
	fail := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "bug-report: "+format+"\n", a...)
		os.Exit(1)
	}
	if *messages && *taskID == "" {
		fail("--messages needs --task: it adds that task's conversation")
	}
	if *lines < 1 || *lines > bugreport.MaxLogLines {
		fail("--lines must be between 1 and %d", bugreport.MaxLogLines)
	}

	ctx := context.Background()
	now := time.Now()
	b, cfg, err := collectBugReport(ctx, *cfgPath, *taskID, *messages, os.Stderr)
	if err != nil {
		fail("%v", err)
	}
	b.Generated, b.LogLines = now, *lines

	var zipped bytes.Buffer
	if err := bugreport.Write(&zipped, b); err != nil {
		fail("write the bundle: %v", err)
	}
	if *out == "-" {
		if _, err := os.Stdout.Write(zipped.Bytes()); err != nil {
			fail("%v", err)
		}
		return
	}
	path := *out
	if path == "" {
		path = bugreport.FileName(now)
	}
	path = config.Expand(path)
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, bugreport.FileName(now))
	}
	// Owner-only: until it is read, it is the person's to share.
	if err := os.WriteFile(path, zipped.Bytes(), 0o600); err != nil {
		fail("%v", err)
	}
	fmt.Print(bugReportDone(path, int64(zipped.Len()), b, cfg, *title))
}

// collectBugReport gathers everything a bundle holds, as `delta-agent doctor`
// sees the installation. progress gets a line before each slow step. A
// config.toml that does not load is part of the report, not an error.
func collectBugReport(ctx context.Context, cfgPath, taskID string, messages bool, progress io.Writer) (bugreport.Bundle, config.Config, error) {
	b := bugreport.Bundle{}
	shownPath := cfgPath
	if shownPath == "" {
		shownPath, _ = config.DefaultPath()
	} else {
		shownPath = config.Expand(shownPath)
	}
	cfg, loadErr := config.Load(cfgPath)
	if loadErr != nil {
		b.ConfigError = loadErr.Error()
		cfg = config.Defaults()
		cfg.Support.IssueURL = ""
		if raw, err := os.ReadFile(shownPath); err == nil {
			b.ConfigText = string(raw)
			cfg.Support.IssueURL = config.IssueURLFrom(b.ConfigText)
		}
		if dir, err := config.DataDir(); err == nil {
			cfg.Storage.DataDir = dir
			cfg.Server.DB = filepath.Join(dir, "delta-agent.db")
		}
	}
	orchestrator.ScrubTaskScopePath()
	effective, fromSettings, err := cfg, false, error(nil)
	if loadErr == nil {
		effective, fromSettings, err = effectiveConfig(ctx, cfg)
		if err != nil {
			b.Problems = append(b.Problems, "stored settings: "+err.Error())
		}
		b.Config = &effective
	}

	// The checks, as doctor runs them: the forge CLIs' sign-in included, no
	// container probes, and no terminal host started for them.
	fmt.Fprintln(progress, "Running the system checks…")
	started := time.Now()
	opts := health.Options{Full: true}
	var rep health.Report
	var runtimeVersion string
	if loadErr != nil {
		var col health.Collector
		col.Check(configCheck(shownPath, loadErr))
		// Which runtime the file meant is unknown: both runtimes' logs go.
		for _, backend := range []string{config.BackendDirect, config.BackendHerdr} {
			c := cfg
			c.Runtime.Backend = backend
			for _, l := range logFiles(checkEnv{cfg: c}) {
				col.Log(l)
			}
		}
		rep = col.Report(started, opts)
	} else {
		var col health.Collector
		configIssues, issuesChecked := configIssuesFor(shownPath)
		env := checkEnv{cfg: effective, configPath: shownPath, fromSettings: fromSettings, opts: opts,
			configIssues: configIssues, configIssuesChecked: issuesChecked}
		client := runChecks(ctx, env, &col)
		rep = col.Report(started, opts)
		if client != nil {
			runtimeVersion = pingVersion(ctx, client, effective)
			_ = client.Close()
		}
	}
	b.Doctor = &rep

	fmt.Fprintln(progress, "Reading versions, logs and the database…")
	b.Environment = bugReportEnvironment(ctx, effective, "cli", runtimeVersion)
	b.Logs = bugreport.LogsFrom(rep.Logs)

	var paths []string
	st, err := store.OpenReadOnly(ctx, effective.Server.DB)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if taskID != "" {
			return b, cfg, fmt.Errorf("no database at %s, so no task %s", effective.Server.DB, taskID)
		}
	case err != nil:
		if taskID != "" {
			return b, cfg, fmt.Errorf("open the database: %w", err)
		}
		b.Problems = append(b.Problems, "the database: "+err.Error())
	default:
		defer st.Close()
		if rows, err := st.ListSettingOverrides(ctx); err == nil {
			for _, r := range rows {
				b.Overrides = append(b.Overrides, r.Key)
			}
			slices.Sort(b.Overrides)
		}
		if projects, err := st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true}); err == nil {
			paths = projectPaths(projects)
		}
		if taskID != "" {
			t, err := bugreport.ReadTask(ctx, st, taskID, messages, orchestrator.MaskCredentialShapes)
			switch {
			case errors.Is(err, bugreport.ErrTaskNotFound):
				return b, cfg, err
			case err != nil:
				// A database this build reads wrongly (a newer or an older
				// schema) is itself worth reporting: the rest still goes.
				fmt.Fprintf(progress, "WARN  the task is left out: %v\n", err)
				b.Problems = append(b.Problems, "task "+taskID+": "+err.Error())
			default:
				b.Task = t
				paths = append(paths, t.Task.RepoPath)
			}
		}
	}
	home, _ := os.UserHomeDir()
	b.Redactor = bugreport.NewRedactor(home, paths, orchestrator.MaskCredentialShapes).WithUser(bugreport.CurrentUser())
	return b, effective, nil
}

// projectPaths are the folders of projects, redacted as [project N].
func projectPaths(projects []model.Project) []string {
	out := make([]string, 0, len(projects))
	for _, p := range projects {
		out = append(out, p.Path)
	}
	return out
}

// pingVersion is the runtime's version as its ping reports it: herdr's
// version and protocol, or the terminal host's version and build.
func pingVersion(ctx context.Context, client *herdr.Client, cfg config.Config) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pong, err := client.Ping(ctx)
	if err != nil {
		return ""
	}
	if cfg.Runtime.Direct() {
		if info, ok := buildid.FromCapabilities(pong.Version, pong.Capabilities); ok && info.ID != "" {
			return pong.Version + " (build " + info.ID + ")"
		}
		return pong.Version
	}
	return fmt.Sprintf("%s (protocol %d)", pong.Version, pong.Protocol)
}

// healthVersion is the runtime's version as the server last saw it.
func healthVersion(h model.HerdrHealth) string {
	if !h.OK {
		return ""
	}
	if h.Backend == config.BackendDirect {
		if h.Host != nil && h.Host.Build != "" {
			return h.Version + " (build " + h.Host.Build + ")"
		}
		return h.Version
	}
	if h.Protocol > 0 {
		return fmt.Sprintf("%s (protocol %d)", h.Version, h.Protocol)
	}
	return h.Version
}

// bugReportEnvironment describes this installation for a bug report:
// Delta Agent's build, the system, the runtime, isolation and each agent CLI.
func bugReportEnvironment(ctx context.Context, cfg config.Config, source, runtimeVersion string) bugreport.Environment {
	self := buildid.Self(version)
	env := bugreport.Environment{
		Platform: version, Build: self.ID, Built: self.Built,
		Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		Host:    bugreport.HostDetails(ctx),
		Backend: cfg.Runtime.Backend, Runtime: runtimeVersion,
		Isolation: isolationText(cfg), Source: source,
		Agents: agentVersions(ctx, cfg),
	}
	return env
}

func isolationText(cfg config.Config) string {
	switch {
	case cfg.Container.Enabled:
		engine := cfg.Container.Runtime
		if engine == "" {
			engine = "docker or podman"
		}
		return fmt.Sprintf("containers (%s, %s network)", engine, cfg.Container.Network)
	case cfg.AgentUser.Enabled():
		return "a separate agent user"
	case cfg.TaskScope.TaskScopeEnabled():
		return fmt.Sprintf("task scopes (memory_high %s, memory_max %s)", cfg.TaskScope.MemoryHigh, cfg.TaskScope.MemoryMax)
	}
	return "none"
}

// agentVersions asks each agent CLI Delta Agent may start for its version, as
// doctor does; with none enabled, the ones installed here.
func agentVersions(ctx context.Context, cfg config.Config) []bugreport.Agent {
	kinds := cfg.AgentKinds()
	if len(kinds) == 0 && !cfg.Container.Enabled {
		kinds = installedAgents()
	}
	out := make([]bugreport.Agent, 0, len(kinds))
	for _, kind := range kinds {
		a := bugreport.Agent{Kind: kind}
		bin := kind
		custom, isCustom := cfg.CustomAgent(kind)
		if isCustom {
			bin = custom.Binary
		}
		switch path, err := exec.LookPath(bin); {
		case cfg.Container.Enabled:
			a.Note = "in the container image"
		case err != nil:
			a.Note = "not installed"
		case isCustom:
			a.Note = "custom agent"
		default:
			ver, err := agentcheck.Version(ctx, agentRunner, path)
			if err != nil {
				a.Note = err.Error()
				break
			}
			a.Version, a.Compatibility = ver, agentcheck.Compatibility(kind, ver)
		}
		out = append(out, a)
	}
	return out
}

// bugReportDone is what bug-report prints once the zip is written: what it
// holds, what to read before sharing it, and where to report.
func bugReportDone(path string, size int64, b bugreport.Bundle, cfg config.Config, title string) string {
	var s strings.Builder
	fmt.Fprintf(&s, "\nWrote %s (%s).\n", path, sizeText(size))
	parts := []string{"versions", "the system checks", "the effective configuration"}
	if len(b.Logs) > 0 {
		names := make([]string, 0, len(b.Logs))
		for _, l := range b.Logs {
			names = append(names, l.Name)
		}
		parts = append(parts, fmt.Sprintf("the last %d lines of %s", b.LogLines, strings.Join(names, " and ")))
	}
	if t := b.Task; t != nil {
		what := "its runs and timeline"
		if t.Text {
			what = "its runs, timeline, title, brief and conversation"
		}
		parts = append(parts, fmt.Sprintf("task %s (%s)", t.Task.ID, what))
	}
	fmt.Fprintf(&s, "It holds %s.\n", joinWords(parts))
	s.WriteString("Secrets, addresses, e-mail, your home folder and project folders are taken out; README.txt\n" +
		"inside says how. Read it before you share it. Nothing was sent anywhere.\n")
	env := b.Redactor.Environment(b.Environment)
	body := "**What happened**\n\n_What you did, what you expected, and what happened instead._\n\n" +
		bugreport.Summary(env, b.Doctor) + bugreport.BundleLine(filepath.Base(path))
	if form := bugreport.IssueFormURL(cfg.Support.IssueURL, title, body); form != "" {
		if bugreport.PublicTracker(cfg.Support.IssueURL) {
			s.WriteString("\nThe issue will be public: anyone can read its text and download the files you attach.\n")
		}
		if bugreport.IssueFormFits(form) {
			fmt.Fprintf(&s, "\nTo report it, open this form, describe the problem and attach the zip:\n  %s\n", form)
		} else {
			fmt.Fprintf(&s, "\nTo report it, open this form and attach the zip:\n  %s\n", bugreport.IssueFormURL(cfg.Support.IssueURL, "", ""))
			s.WriteString("\nThe text is too long for the form's link. Paste it there yourself:\n\n")
			if title != "" {
				s.WriteString(title + "\n\n")
			}
			s.WriteString(body)
		}
	} else {
		s.WriteString("\nPaste this where you report the problem, and attach the zip:\n\n" + body)
	}
	return s.String()
}

func joinWords(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
