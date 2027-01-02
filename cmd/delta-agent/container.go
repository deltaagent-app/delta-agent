package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// containerUsage is `delta-agent container`'s help.
const containerUsage = `Usage:
  delta-agent container build [--pull]   build Delta Agent's agent image now (--pull: with the
                                      agents' newest releases); a custom image is pulled
  delta-agent container build --project P [--pull]
                                      build the image project P's tasks run in again: its
                                      devcontainer or named image with the agents added
                                      (--pull: with its newest base image, without the cache)
  delta-agent container login [AGENT] [--account A]
                                      sign AGENT (claude, codex, opencode, agy; default claude)
                                      in inside a container, into the container home; with
                                      --account, one added Claude account (its name or id) in a
                                      folder of its own there. Not needed for a Claude account
                                      with a stored API key
  delta-agent container login AGENT --sandbox [--account A] [--data-dir DIR]
                                      sign AGENT, also one you added, in for its tasks in
                                      projects with the sandbox on, apart from the
                                      container home; on a runner, DIR is that runner's
                                      data directory. On a Linux server without
                                      [container], this machine's own CLI signs in
  delta-agent container shell [--project P]
                                      open a shell in a container with the container home,
                                      in project P's image when given

Flags:
  --config PATH   configuration file (default ~/.config/delta-agent/config.toml)
  --project P     a project's id, name or folder
  --account A     login: an added Claude account's name or id
`

// runContainer is `delta-agent container`: the setup a task container needs
// before its first start. It works whether or not [container] is enabled,
// so the agents can be signed in before it is.
func runContainer(args []string) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(containerUsage)
		return
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("container "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, containerUsage) }
	cfgPath := fs.String("config", "", "configuration file")
	pull := fs.Bool("pull", false, "rebuild with the newest base image and agent releases")
	projectArg := fs.String("project", "", "a project's id, name or folder")
	sandboxed := fs.Bool("sandbox", false, "login: sign in for the tasks of projects with the sandbox on")
	dataDir := fs.String("data-dir", "", "login --sandbox: the data directory to sign in for, such as a runner's")
	accountArg := fs.String("account", "", "an added Claude account's name or id")
	// The agent may come before the flags: `login claude --account work`.
	agentArg := ""
	if sub == "login" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		agentArg, rest = rest[0], rest[1:]
	}
	_ = fs.Parse(rest)

	fail := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "delta-agent container: "+format+"\n", a...)
		os.Exit(1)
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fail("config: %v", err)
	}
	ctx := context.Background()
	effective, _, err := effectiveConfig(ctx, cfg)
	if err != nil {
		fail("read network settings: %v", err)
	}
	if effective.Network.Offline {
		fail("container commands are disabled in offline mode")
	}
	if (*sandboxed || *dataDir != "") && sub != "login" || *dataDir != "" && !*sandboxed {
		fail("--sandbox goes with login, and --data-dir with --sandbox")
	}
	here := *sandboxed && signsInHere(cfg, runtime.GOOS, *dataDir)
	var rt container.Runtime
	if !here {
		if rt, err = container.Find(ctx, cfg.Container.Runtime); err != nil {
			fail("%v", err)
		}
	}
	var project *model.Project
	plan := container.DefaultPlan(cfg.Container.Image)
	if *projectArg != "" {
		projects, err := storedProjects(ctx, cfg)
		if err != nil {
			fail("%v", err)
		}
		if project, err = findProject(projects, *projectArg); err != nil {
			fail("%v", err)
		}
		if plan, err = projectPlan(ctx, cfg, *project, rt); err != nil {
			fail("project %s: %v", project.Name, err)
		}
		fmt.Printf("project %s runs in %s (%s)\n", project.Name, plan.Image, describePlanText(plan))
		for _, n := range plan.Notes {
			fmt.Printf("note: %s\n", n)
		}
	}
	switch sub {
	case "build":
		if fs.NArg() != 0 {
			fail("build takes no arguments")
		}
		if project != nil && plan.Layered() {
			opts := buildOptions(cfg, os.Stdout, project.ID)
			opts.Pull, opts.Force = *pull, true
			if err := container.EnsureImage(ctx, rt, plan, opts); err != nil {
				fail("%v", err)
			}
			fmt.Printf("image %s is ready\n", plan.Image)
			return
		}
		if err := buildContainerImage(ctx, cfg, rt, *pull, os.Stdout); err != nil {
			fail("%v", err)
		}
		image, _ := containerImage(cfg)
		fmt.Printf("image %s is ready\n", image)
	case "login":
		if project != nil {
			fail("login signs in to the container home every project shares; it takes no --project")
		}
		kind := "claude"
		if fs.NArg() > 1 || (fs.NArg() == 1 && agentArg != "") {
			fail("login takes one agent")
		}
		if arg := strings.TrimSpace(agentArg + fs.Arg(0)); arg != "" {
			kind = arg
		}
		if *accountArg != "" && kind != agentcheck.Claude {
			fail("--account is for claude: %s has one sign-in", kind)
		}
		account, err := claudeAccountRef(ctx, cfg, *accountArg)
		if err != nil {
			fail("%v", err)
		}
		if account != "" && !*sandboxed {
			fmt.Println("Claude Code starts in the account's own folder in the container home. Sign in when it asks, then leave it with /exit.")
			os.Exit(runInteractiveContainer(ctx, cfg, rt, plan, "", sharedCLIHome(cfg), claudeAccountLoginArgs(account)))
		}
		bin := kind
		custom, added := cfg.CustomAgent(kind)
		if added {
			bin = filepath.Base(custom.Binary)
		}
		hostNetwork := here || interactiveHostNetwork(rt)
		cmd := container.LoginCommand(kind, hostNetwork)
		cmd[0] = bin
		if *dataDir != "" {
			if cfg.Storage.DataDir, err = filepath.Abs(config.Expand(*dataDir)); err != nil {
				fail("%v", err)
			}
		}
		if *sandboxed {
			known := added || *dataDir != "" || slices.Contains([]string{"claude", "codex", "opencode", "agy"}, kind)
			if why := sandboxLoginRefusal(cfg.Storage.DataDir, kind, known); why != "" {
				fail("%s", why)
			}
		} else if n := heldAgentLogins(ctx, cfg)[kind]; n > 0 {
			fmt.Printf("Delta Agent holds a sign-in for %d %s account(s) (Settings › Subscriptions › Advanced), which their runs use in every runtime. "+
				"This signs the container home in for the accounts without one.\n", n, kind)
		}
		switch {
		case account != "":
			fmt.Println("Claude Code starts in the account's own folder in the home its sandboxed tasks share. Sign in when it asks, then leave it with /exit.")
		case kind == "claude" && *sandboxed:
			fmt.Println("Claude Code starts in the home its sandboxed tasks share. Sign in when it asks, then leave it with /exit.")
		case kind == "claude":
			fmt.Println("Claude Code starts in the container home. Sign in when it asks, then leave it with /exit.")
		case added && *sandboxed:
			fmt.Printf("%s starts in the home its sandboxed tasks share. Sign in the way it asks, then leave it.\n", kind)
		case kind == "codex" && !hostNetwork:
			fmt.Println("The container runs in a VM here, which a browser sign-in cannot call back to: Codex signs in with a device code.")
		case kind == "opencode" && !hostNetwork:
			fmt.Println("The container runs in a VM here, which a browser sign-in cannot call back to: choose an API key or a headless (device code) method.")
		case kind == "agy" && !hostNetwork:
			fmt.Println("The container runs in a VM here, which a browser sign-in cannot call back to: Antigravity CLI prints a sign-in URL and asks for the authorization code.")
		}
		ownFolder := taskhome.SignInDir(cfg.Storage.DataDir, kind) != ""
		switch {
		case here && ownFolder:
			os.Exit(machineSandboxLogin(ctx, cfg, kind, cmd))
		case here:
			if added {
				cmd[0] = custom.Binary
			}
			os.Exit(boxAgentHomeLogin(ctx, cfg, kind, account, cmd))
		case *sandboxed && ownFolder:
			os.Exit(containerSandboxLogin(ctx, cfg, rt, plan, kind, cmd))
		case *sandboxed:
			os.Exit(containerAgentHomeLogin(ctx, cfg, rt, plan, kind, account, cmd))
		}
		os.Exit(runInteractiveContainer(ctx, cfg, rt, plan, "", sharedCLIHome(cfg), cmd))
	case "shell":
		if fs.NArg() != 0 {
			fail("shell takes no arguments")
		}
		projectID := ""
		if project != nil {
			projectID = project.ID
		}
		os.Exit(runInteractiveContainer(ctx, cfg, rt, plan, projectID, sharedCLIHome(cfg), []string{"/bin/sh", "-l"}))
	default:
		fmt.Fprint(os.Stderr, containerUsage)
		os.Exit(2)
	}
}

// claudeAccountLoginArgs signs Claude Code in for an added account in the home
// the command runs in.
func claudeAccountLoginArgs(account string) []string {
	return []string{"/bin/sh", "-lc", orchestrator.ClaudeHomeLoginScript, "delta-agent", account}
}

// containerImage is the configured image and whether it is the built-in
// one.
func containerImage(cfg config.Config) (string, bool) {
	if cfg.Container.Image != "" {
		return cfg.Container.Image, false
	}
	return container.BuiltinImage(), true
}

// buildContainerImage builds the built-in image (always, when pull asks for
// fresh agents; else only when missing) or pulls a custom one, with a
// stored registry login shared with every project when its registry has
// one.
func buildContainerImage(ctx context.Context, cfg config.Config, rt container.Runtime, pull bool, out io.Writer) error {
	image, builtin := containerImage(cfg)
	if !builtin {
		return container.Pull(ctx, rt, image, buildOptions(cfg, out, ""))
	}
	if !pull {
		if ok, err := container.ImageExists(ctx, rt, image); err == nil && ok {
			return nil
		}
	}
	fmt.Fprintf(out, "building %s (a few minutes the first time)\n", image)
	return container.BuildBuiltin(ctx, rt, pull, out)
}

// interactiveHostNetwork reports whether runInteractiveContainer shares the
// host's network: only with an engine that runs containers on this
// machine's kernel. Docker Desktop and a Podman machine run them in a VM,
// whose host network is the VM's.
func interactiveHostNetwork(rt container.Runtime) bool { return !rt.InVM() }

// runInteractiveContainer runs argv in a container of plan's image on this
// terminal, with home as its home and working directory, and
// returns its exit code. With an engine on this machine it shares the
// host's network, so a sign-in that redirects the browser to a localhost
// port reaches the CLI waiting there.
func runInteractiveContainer(ctx context.Context, cfg config.Config, rt container.Runtime, plan container.ImagePlan, projectID string, home cliHome, argv []string) int {
	var err error
	if plan.Layered() {
		err = container.EnsureImage(ctx, rt, plan, buildOptions(cfg, os.Stderr, projectID))
	} else {
		err = buildContainerImage(ctx, cfg, rt, false, os.Stderr)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "delta-agent container: %v\n", err)
		return 1
	}
	spec, err := homeContainerSpec(cfg, rt, home)
	if err != nil {
		fmt.Fprintf(os.Stderr, "delta-agent container: %v\n", err)
		return 1
	}
	spec.TTY = true
	spec.Env = []string{"TERM", "COLORTERM", "LANG", "LC_ALL"}
	spec.AgentGroups = plan.AgentGroups()
	if interactiveHostNetwork(rt) {
		spec.Network = container.NetworkHost
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "delta-agent container: %v\n", err)
		return 1
	}
	cmd := exec.CommandContext(ctx, rt.Binary, append(append(opts, plan.Image), argv...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "delta-agent container: %v\n", err)
		return 1
	}
	return 0
}

// cliHome is the home of a container the CLI runs.
type cliHome struct {
	dir string
	// mounts are the home and what goes with it.
	mounts []container.Mount
	// passwd is the folder for the passwd file that names the home.
	passwd string
}

// sharedCLIHome is the container home.
func sharedCLIHome(cfg config.Config) cliHome {
	home := cfg.Container.Home
	return cliHome{dir: home, mounts: []container.Mount{{Source: home}}, passwd: filepath.Join(cfg.Storage.DataDir, "container")}
}

// homeContainerSpec is a container with only home mounted, as its home and
// working directory: what a task container has, without a workspace.
func homeContainerSpec(cfg config.Config, rt container.Runtime, home cliHome) (container.Spec, error) {
	if err := container.EnsureHome(home.dir); err != nil {
		return container.Spec{}, err
	}
	spec := container.Spec{
		Labels:  map[string]string{"dev.platform.instance.cli": container.Instance(cfg.Storage.DataDir)},
		Workdir: home.dir,
		Home:    home.dir,
		Mounts:  home.mounts,
		UID:     os.Getuid(),
		GID:     os.Getgid(),
	}
	// The allowlist network's gateway lives in the server; the CLI's own
	// containers (sign-in, doctor's probes) take the engine's network.
	if cfg.Container.Network == config.ContainerNetworkHost {
		spec.Network = container.NetworkHost
	}
	if rt.NeedsPasswd() {
		userFile, groupFile, err := container.WriteUserFiles(home.passwd, home.dir)
		if err != nil {
			return container.Spec{}, err
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	return spec, nil
}

// containerRunOutput runs argv in a home-only container without a terminal
// and returns its stdout.
func containerRunOutput(ctx context.Context, cfg config.Config, rt container.Runtime, argv ...string) (string, error) {
	return containerRunOutputWith(ctx, cfg, rt, "", argv...)
}

// containerRunOutputWith is containerRunOutput in a container that lets a
// CLI's own sandbox run inside it when sandboxProfile is set.
func containerRunOutputWith(ctx context.Context, cfg config.Config, rt container.Runtime, sandboxProfile string, argv ...string) (string, error) {
	spec, err := homeContainerSpec(cfg, rt, sharedCLIHome(cfg))
	if err != nil {
		return "", err
	}
	spec.SandboxProfile = sandboxProfile
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return "", err
	}
	image, _ := containerImage(cfg)
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, rt.Binary, append(append(opts, image), argv...)...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return string(out), fmt.Errorf("%w: %s", err, firstLine(string(exit.Stderr), err))
		}
		return string(out), err
	}
	return string(out), nil
}
