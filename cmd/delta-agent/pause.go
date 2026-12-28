package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// delta-agent pause, delta-agent resume and delta-agent stop-all drive the running
// server's pause routes (POST /api/pause, /api/resume, /api/stop-all), so the
// change takes effect at once and is recorded, published and sent to webhooks
// like a click in the UI. They need the server: the pause lives in its
// database and memory.
//
// The server is DELTA_AGENT_URL, else [server] addr of the configuration. The
// token is DELTA_AGENT_TOKEN, else [server] token. config.toml usually holds only
// the token's SHA-256, so without either the command signs itself in for a few
// minutes through the server's data directory, which the OS user running it
// owns. An agent's run token is refused (human_gate): the pause is the human's brake.

const (
	// pauseRequestTimeout bounds a pause, a resume or a read.
	pauseRequestTimeout = 30 * time.Second
	// stopAllRequestTimeout outlasts the server's own stop-all bound.
	stopAllRequestTimeout = 3 * time.Minute
)

// pauseCLI is what the pause commands need from their surroundings, so the
// tests can supply a fake server, environment and terminal.
type pauseCLI struct {
	getenv func(string) string
	out    io.Writer
	errOut io.Writer
	// confirm asks before a stop-all; nil means stdin is not a terminal.
	confirm func(prompt string) (bool, error)
	// loadConfig reads the configuration file.
	loadConfig func(path string) (config.Config, error)
	client     *http.Client
	// signIn makes a short operator session for the configured server; nil
	// asks for a token instead.
	signIn func(cfg config.Config) (string, error)
}

func defaultPauseCLI() pauseCLI {
	cli := pauseCLI{
		getenv: os.Getenv,
		out:    os.Stdout,
		errOut: os.Stderr,
		loadConfig: func(path string) (config.Config, error) {
			cfg, err := config.Load(path)
			if err != nil {
				return cfg, err
			}
			effective, _, err := effectiveConfig(context.Background(), cfg)
			// Keep local emergency controls available if the database cannot be read.
			if err != nil {
				effective.Network.Offline = true
			}
			return effective, nil
		},
		client: newDefaultHTTPClient(),
		signIn: signInThroughFiles,
	}
	if isTerminal(os.Stdin) {
		cli.confirm = func(prompt string) (bool, error) {
			fmt.Fprint(os.Stdout, prompt)
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return false, err
			}
			answer := strings.ToLower(strings.TrimSpace(line))
			return answer == "y" || answer == "yes", nil
		}
	}
	return cli
}

// commandSessionLifetime is how long a command's own sign-in lasts: the
// longest one, a stop-all, and then some.
const commandSessionLifetime = 2 * stopAllRequestTimeout

// signInThroughFiles makes an operator session for the server cfg describes,
// "" when that server takes no operator token.
func signInThroughFiles(cfg config.Config) (string, error) {
	if !cfg.Server.AuthConfigured() {
		return "", nil
	}
	return orchestrator.MintOperatorSession(cfg, commandSessionLifetime)
}

func runPause(args []string)   { os.Exit(defaultPauseCLI().run("pause", args)) }
func runResume(args []string)  { os.Exit(defaultPauseCLI().run("resume", args)) }
func runStopAll(args []string) { os.Exit(defaultPauseCLI().run("stop-all", args)) }

// run executes one pause command and returns the exit code.
func (c pauseCLI) run(cmd string, args []string) int {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(c.errOut)
	cfgPath := fs.String("config", "", "configuration file")
	serverURL := fs.String("url", "", "the server (default: DELTA_AGENT_URL, else [server] addr)")
	project := fs.String("project", "", "pause one project: its id, name or path (default: everything)")
	var reason *string
	var yes *bool
	if cmd != "resume" {
		reason = fs.String("reason", "", "a short note kept with the pause and sent with its webhook")
	}
	if cmd == "stop-all" {
		yes = fs.Bool("yes", false, "stop without asking")
	}
	// "pause status" takes the same flags before or after the word: the flag
	// package stops at the first non-flag argument, so parse what follows it
	// too.
	status := false
	if cmd == "pause" && len(args) > 0 && args[0] == "status" {
		status, args = true, args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if cmd == "pause" && !status && len(rest) > 0 && rest[0] == "status" {
		status = true
		if err := fs.Parse(rest[1:]); err != nil {
			return 2
		}
		rest = fs.Args()
	}
	if len(rest) > 0 {
		fmt.Fprintf(c.errOut, "%s: unexpected argument %q\n", cmd, rest[0])
		return 2
	}

	cfg, err := c.loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(c.errOut, "%s: %v\n", cmd, err)
		return 1
	}
	api := platformClient{
		base:  pauseServerURL(*serverURL, cfg, c.getenv),
		token: firstNonEmpty(c.getenv("DELTA_AGENT_TOKEN"), cfg.Server.Token),
		http:  c.client,
	}
	if err := applyOfflinePolicy(cfg, &api); err != nil {
		fmt.Fprintf(c.errOut, "%s: %v\n", cmd, err)
		return 1
	}
	timeout := pauseRequestTimeout
	if cmd == "stop-all" {
		timeout = stopAllRequestTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Only for the server this configuration is of: another one, named by
	// --url or DELTA_AGENT_URL, does not read this data directory.
	if api.token == "" && c.signIn != nil && firstNonEmpty(*serverURL, c.getenv("DELTA_AGENT_URL")) == "" {
		if api.token, err = c.signIn(cfg); err != nil {
			fmt.Fprintf(c.errOut, "%s: sign in to the server: %v (or set DELTA_AGENT_TOKEN)\n", cmd, err)
			return 1
		}
	}

	if status {
		var state model.PauseState
		if err := api.do(ctx, http.MethodGet, "/api/pause", nil, &state); err != nil {
			fmt.Fprintf(c.errOut, "%s: %v\n", cmd, pauseError(err))
			return 1
		}
		printPauseState(c.out, state)
		return 0
	}

	in := orchestrator.PauseInput{Source: model.PauseSourceCLI}
	if reason != nil {
		in.Reason = *reason
	}
	if strings.TrimSpace(*project) != "" {
		id, err := api.resolveProject(ctx, *project)
		if err != nil {
			fmt.Fprintf(c.errOut, "%s: %v\n", cmd, pauseError(err))
			return 1
		}
		in.ProjectID = id
	}

	switch cmd {
	case "pause", "resume":
		var state model.PauseState
		if err := api.do(ctx, http.MethodPost, "/api/"+cmd, in, &state); err != nil {
			fmt.Fprintf(c.errOut, "%s: %v\n", cmd, pauseError(err))
			return 1
		}
		printPauseState(c.out, state)
		return 0
	}
	return c.stopAll(ctx, api, in, yes != nil && *yes)
}

func pauseError(err error) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.Code == "human_gate" {
		return errors.New("an agent's run token cannot pause, resume or stop everything; the human does that")
	}
	return err
}

// stopAll shows what a stop-all would stop, asks unless yes, then stops it.
func (c pauseCLI) stopAll(ctx context.Context, api platformClient, in orchestrator.PauseInput, yes bool) int {
	path := "/api/stop-all"
	if in.ProjectID != "" {
		path += "?project_id=" + url.QueryEscape(in.ProjectID)
	}
	var preview orchestrator.StopAllPreview
	if err := api.do(ctx, http.MethodGet, path, nil, &preview); err != nil {
		fmt.Fprintf(c.errOut, "stop-all: %v\n", pauseError(err))
		return 1
	}
	if len(preview.Tasks) == 0 {
		fmt.Fprintln(c.out, "No task is starting, running or waiting; new work will be paused.")
	} else {
		fmt.Fprintf(c.out, "Stop everything pauses new work, then stops %d task%s:\n",
			len(preview.Tasks), plural(len(preview.Tasks)))
		for _, t := range preview.Tasks {
			fmt.Fprintf(c.out, "  %s  %s (%s%s)\n", t.ID, t.Title, t.Status, projectSuffix(t.ProjectName))
		}
	}
	if preview.Queued > 0 {
		verb := "stay"
		if preview.Queued == 1 {
			verb = "stays"
		}
		fmt.Fprintf(c.out, "%d queued task%s %s queued until you resume.\n", preview.Queued, plural(preview.Queued), verb)
	}
	if len(preview.Tasks) > 0 && !yes {
		if c.confirm == nil {
			fmt.Fprintln(c.errOut, "stop-all: stdin is not a terminal; pass --yes to stop without asking")
			return 1
		}
		ok, err := c.confirm(fmt.Sprintf("Stop %d task%s? [y/N] ", len(preview.Tasks), plural(len(preview.Tasks))))
		if err != nil {
			fmt.Fprintf(c.errOut, "stop-all: %v\n", err)
			return 1
		}
		if !ok {
			fmt.Fprintln(c.out, "Nothing was stopped or paused.")
			return 1
		}
	}
	var result orchestrator.StopAllResult
	if err := api.do(ctx, http.MethodPost, "/api/stop-all", in, &result); err != nil {
		fmt.Fprintf(c.errOut, "stop-all: %v\n", pauseError(err))
		return 1
	}
	fmt.Fprintf(c.out, "Stopped %d task%s.\n", len(result.Stopped), plural(len(result.Stopped)))
	for _, f := range result.Failed {
		fmt.Fprintf(c.errOut, "  not stopped: %s  %s: %s\n", f.ID, f.Title, f.Error)
	}
	printPauseState(c.out, result.Pause)
	if len(result.Failed) > 0 {
		return 1
	}
	return 0
}

// printPauseState writes every pause in force, or that nothing is paused.
func printPauseState(w io.Writer, state model.PauseState) {
	if state.Global == nil && len(state.Projects) == 0 {
		fmt.Fprintln(w, "Not paused: the queue, schedules, triggers and subtasks run.")
		return
	}
	if p := state.Global; p != nil {
		fmt.Fprintf(w, "Paused: everything, %s\n", pauseDetail(*p))
	}
	for _, p := range state.Projects {
		name := p.ProjectName
		if name == "" {
			name = p.ProjectID
		}
		fmt.Fprintf(w, "Paused: project %s, %s\n", name, pauseDetail(p))
	}
	fmt.Fprintln(w, "New agent work is held; running agents finish their turn.")
}

func pauseDetail(p model.Pause) string {
	s := "since " + p.PausedAt.Local().Format("2 Jan 15:04") + " (from " + pauseSourceWord(p.Source) + ")"
	if p.Reason != "" {
		s += ": " + p.Reason
	}
	return s
}

func pauseSourceWord(source string) string {
	switch source {
	case model.PauseSourceUI:
		return "the web UI"
	case model.PauseSourceCLI:
		return "the command line"
	}
	return "the API"
}

func projectSuffix(name string) string {
	if name == "" {
		return ""
	}
	return ", " + name
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// pauseServerURL is the server's base URL (delegates to serverBaseURL).
func pauseServerURL(flagURL string, cfg config.Config, getenv func(string) string) string {
	return serverBaseURL(flagURL, cfg, getenv)
}
