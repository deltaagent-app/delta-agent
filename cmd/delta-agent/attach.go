package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/termhost"
)

const attachUsage = `Usage: delta-agent attach [flags] [TASK]

Shows a task's agent from the built-in terminal host (the direct runtime
backend, from config.toml or the Settings switch) in this terminal and sends
what you type to it. TASK is a task id
(tsk_...), a workspace label (task-...), an agent name or a pane id. Without
TASK, lists what can be attached. Press Ctrl-] to detach; the agent keeps
running.

The pane keeps its size unless --resize is given: then the pane takes this
terminal's size (less the status line, within 10 to 500 rows and 40 to 1000
columns) when the attach starts and whenever the terminal is resized, and the
agent redraws to fit. The size applies to every viewer and stays after the
detach.

Flags:
`

// runAttach attaches this terminal to a pane of the built-in terminal host,
// or lists the panes there are.
//
//	delta-agent attach [--config PATH] [--socket PATH] [--resize] [TASK]
func runAttach(args []string) {
	fs := flag.NewFlagSet("attach", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file (for the runtime backend and host socket)")
	socket := fs.String("socket", "", "terminal host socket (default [runtime] host_socket)")
	resize := fs.Bool("resize", false, "resize the pane to this terminal (affects every viewer, kept after detach)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), attachUsage)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 1 {
		fs.Usage()
		os.Exit(2)
	}
	if !termhost.Supported() {
		fmt.Fprintln(os.Stderr, termhost.ErrUnsupported)
		os.Exit(1)
	}
	if *socket == "" {
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "load config:", err)
			os.Exit(1)
		}
		runtimeCfg, _, err := effectiveRuntimeConfig(context.Background(), cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "WARN  stored runtime backend not read (%v); using config.toml\n", err)
		}
		if !runtimeCfg.Runtime.Direct() {
			fmt.Fprintf(os.Stderr, "delta-agent attach is for the built-in terminal host, and this configuration runs agents in herdr.\n"+
				"Attach to them with: herdr session attach %s\n"+
				"If the running server uses the built-in terminal host, pass --socket %s.\n",
				runtimeCfg.Herdr.Session, runtimeCfg.Runtime.HostSocket)
			os.Exit(2)
		}
		*socket = runtimeCfg.Runtime.HostSocket
	}
	if termhost.PID(*socket) <= 0 {
		fmt.Fprintf(os.Stderr, "terminal host not running (socket %s)\n", *socket)
		os.Exit(1)
	}
	if fs.NArg() == 0 {
		os.Exit(listAttachable(*socket))
	}
	os.Exit(attachTerminal(*socket, fs.Arg(0), *resize))
}

// attachTarget is what pane.attach looks for: a task id stands for its
// workspace label; anything else is a label, agent name or pane id already.
func attachTarget(arg string) string {
	arg = strings.TrimSpace(arg)
	if strings.HasPrefix(arg, "tsk_") {
		return orchestrator.WorkspaceLabel(arg)
	}
	return arg
}

// listAttachable prints the host's workspaces and their agents.
func listAttachable(socket string) int {
	c, err := herdr.New(herdr.Config{Socket: socket, Protocol: termhost.Protocol, StartTimeout: 2 * time.Second})
	if err != nil {
		fmt.Fprintf(os.Stderr, "terminal host not reachable (socket %s): %v\n", socket, err)
		return 1
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snap, err := c.Snapshot(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "terminal host at %s does not answer: %v\n", socket, err)
		return 1
	}
	if len(snap.Workspaces) == 0 {
		fmt.Println("no workspaces in the terminal host")
		return 0
	}
	agents := map[string]herdr.Agent{}
	for _, a := range snap.Agents {
		agents[a.PaneID] = a
	}
	cwds := map[string]string{}
	for _, p := range snap.Panes {
		cwds[p.WorkspaceID] = p.Cwd
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "WORKSPACE\tPANE\tAGENT\tSTATUS\tDIRECTORY")
	for _, ws := range snap.Workspaces {
		pane := ws.WorkspaceID + ":p1"
		for _, p := range snap.Panes {
			if p.WorkspaceID == ws.WorkspaceID {
				pane = p.PaneID
				break
			}
		}
		kind, status := "-", "-"
		if a, ok := agents[pane]; ok {
			kind, status = a.Agent, a.AgentStatus
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", ws.Label, pane, kind, status, cwds[ws.WorkspaceID])
	}
	_ = w.Flush()
	fmt.Println("\ndelta-agent attach <task id | workspace | pane>   (Ctrl-] detaches)")
	return 0
}

// attachTerminal runs one attach in this terminal and reports how it ended.
func attachTerminal(socket, arg string, resize bool) int {
	in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	if !isTTY(in) || !isTTY(out) {
		fmt.Fprintln(os.Stderr, "delta-agent attach needs a terminal for its input and output")
		return 2
	}
	size := func() (int, int) {
		rows, cols, err := terminalSize(out)
		if err != nil || rows <= 0 || cols <= 0 {
			return 24, 80
		}
		return rows, cols
	}
	winch := make(chan os.Signal, 1)
	notifyResize(winch)
	defer signal.Stop(winch)
	resized := make(chan struct{}, 1)
	go func() {
		for range winch {
			select {
			case resized <- struct{}{}:
			default:
			}
		}
	}()
	// Raw mode turns Ctrl-C into a byte for the agent; these come from
	// outside (kill, a closed terminal window).
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGHUP, os.Interrupt)
	defer stop()

	tty, err := makeRaw(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, "put the terminal in raw mode:", err)
		return 1
	}
	end, err := termhost.Attach(ctx, termhost.AttachOptions{
		Socket: socket, Target: attachTarget(arg),
		In: os.Stdin, Out: os.Stdout, Size: size, Resized: resized, Resize: resize,
	})
	_ = tty.restore()
	if err != nil {
		var apiErr *herdr.APIError
		if !errors.As(err, &apiErr) {
			fmt.Fprintf(os.Stderr, "attach %s: %v\n", arg, err)
			return 1
		}
		var resizeErr *termhost.ResizeError
		if errors.As(err, &resizeErr) {
			fmt.Fprintf(os.Stderr, "attach %s: resize the pane: %s\n", arg, apiErr.Message)
			if apiErr.Code == "unknown_method" {
				fmt.Fprintln(os.Stderr, "the running terminal host predates pane.set_size; attach without --resize, or "+
					"once no task runs, `delta-agent host stop` and the next server start runs the current binary")
			}
			return 1
		}
		fmt.Fprintf(os.Stderr, "attach %s: %s\n", arg, apiErr.Message)
		switch apiErr.Code {
		case "agent_not_found":
			fmt.Fprintln(os.Stderr, "run `delta-agent attach` without arguments to list what is running")
		case "unknown_method":
			// A running host keeps the binary it started with.
			fmt.Fprintln(os.Stderr, "the running terminal host predates attach; once no task runs, "+
				"`delta-agent host stop` and the next server start runs the current binary")
		}
		return 1
	}
	name := end.Label
	if name == "" {
		name = end.PaneID
	}
	fmt.Printf("%s (pane %s): %s\n", name, end.PaneID, end.Reason)
	return 0
}
