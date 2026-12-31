# Install

> **This is a release candidate** for the first stable release. Expect bugs and changes that break your setup
> between versions. Agents execute commands on your machine: try it on a
> project you can restore, and keep backups. There is no stable release yet, so
> the commands below name the release candidate.

## Requirements

- Linux or macOS, amd64 or arm64
- The built-in terminal host is included. [herdr](https://herdr.dev) 0.9.0 or
  later is optional (see [Where agents run](/docs/user/concepts/runtime.md#where-agents-run))
- At least one of `claude`, `codex`, `opencode`, `agy` on `PATH`, signed in. The
  server starts without one, and its setup helps you install it
- git 2.39+
- Only to build from source: Go 1.27+ and Node 24+ / npm 11+

`delta-agent doctor` checks all of this and names the fix for whatever is
missing. The server runs on Linux and macOS. On Windows, run it inside WSL 2
([Windows: run inside WSL 2](/docs/user/getting-started/install.md#windows-run-inside-wsl-2)) or use the container
image; native Windows is not supported.

## Install

```bash
curl -fsSL https://github.com/deltaagent-app/delta-agent/releases/download/v0.1.0-rc.1/install.sh | sh -s -- --version 0.1.0-rc.1
```

The installer picks the build for your machine, checks it against the release's
`SHA256SUMS` (and that file's [Sigstore](https://www.sigstore.dev)
signature when `cosign` is installed), and puts `delta-agent` in `~/.local/bin`. Run it again to upgrade. `sh -s -- --version 1.4.2` installs
a given version, `--dir /usr/local/bin` another folder (with `sudo` when you
cannot write to it). It never picks a pre-release by itself: name one with
`--version 1.5.0-rc.1`.

When the folder is not on your `PATH`, the installer adds it in your shell's
startup file (`~/.bashrc`, `~/.zshrc`, fish's `conf.d`), so new terminals find
`delta-agent`. It cannot change the terminal you already have open: run the
`export PATH=…` line it prints there, or open a new one. `--no-modify-path`
leaves the file alone. With `sudo`, or in a shell it does not know, it only
prints the line. If you still get `delta-agent: command not found`, run:

```bash
export PATH="$HOME/.local/bin:$PATH"
```

Once installed this way, `delta-agent update` upgrades in one step: it reads
the public release manifest, runs the release's installer for the newest
stable version and prints the restart reminder. `--check` reports without
installing, `--version X.Y.Z` pins a newer version, `--dir` picks another folder,
`--from` uses a local release folder or mirror, and `--manifest URL|PATH`
overrides the manifest URL or reads a local file. A `go install`
binary prints the command to run instead. Offline mode refuses every network
request. See [Upgrades and downgrades](/docs/user/guides/operations.md#upgrades-and-downgrades).

Other ways in:

- **By hand**: download `delta-agent_<version>_<os>_<arch>.tar.gz` and
  `SHA256SUMS` from the release, check with `sha256sum --check
  --ignore-missing SHA256SUMS`, and put the `delta-agent` binary on `PATH`.
- **From source**: `make build` (Go 1.27+, Node 24+) produces `./bin/delta-agent`.
- **As a container** on a server: see [Remote access](/docs/guides/remote.md).

`delta-agent version` prints the version (`1.4.2`); a build from source between
releases prints the next patch's pre-release with its commit
(`1.4.3-dev.3+g1a2b3c4`). What each release changes, and what upgrading to
it migrates, is in [CHANGELOG.md](/CHANGELOG.md).

## macOS without herdr

New installs use the built-in host automatically. To switch an existing
installation, choose the built-in terminal host in **Settings → Runtime**.
Run `delta-agent attach` to list panes, then `delta-agent attach --resize TASK`
with the task ID. Press Ctrl-] to detach. Desktop notifications use macOS
notification settings.

**Settings → Health** and `delta-agent doctor` list the Linux protections
unavailable on this Mac. Native tasks run as you, without task scopes or
per-task memory limits. Docker or Podman can provide isolation and memory
limits. The server lacks Linux's `prctl` memory protection, leaves Claude
scratchpads alone and uses the persistent “Connection lost” warning to
detect an OpenCode server loss.

## Start at login

`delta-agent` serves only while its terminal is open. To have Delta Agent
start by itself, at every login and after a reboot, install it as a login
service:

```bash
delta-agent service install      # start now, and at every login
delta-agent service status       # installed? running? what it runs (exit 0/3/4)
delta-agent service logs -f      # follow the server's log
delta-agent service restart      # after replacing the binary or editing config.toml
delta-agent service stop         # stop the server until the next login
delta-agent service uninstall    # stop it and remove the service
```

`install` writes a systemd user service on Linux
(`~/.config/systemd/user/delta-agent.service`) or a launchd agent on macOS
(`~/Library/LaunchAgents/local.delta-agent.plist`), makes it start at login,
starts it and waits until it answers. **Stopping or restarting the service
stops the server only:** the terminal host (in a systemd scope of its own) or
herdr keeps every agent running, as across any restart of the server, and
reconcile picks the tasks up again when it starts. The unit stops only its
main process (`KillMode=process`) and the launchd agent abandons its process
group; both wait 180 s for the server to finish the starts in flight, and
start it again after a crash.

- The service runs `delta-agent serve --config <config.toml>` from the binary you
  ran `install` with (a package manager's link, such as
  `/opt/homebrew/bin/delta-agent`, keeps naming the current version), with the
  `PATH`, locale and XDG folders of that shell: a service manager's own `PATH`
  lacks `~/.local/bin` and the like, where the agent CLIs usually are. Run
  `install` again after you change `PATH` or move the binary; it restarts the
  server only when the service changed. `install --keep-env` moves the service
  to another binary and keeps the environment it has.
- The server's output is appended to `<data dir>/server.log`, as with
  `scripts/start.sh` (on systemd older than 240 it stays in the journal);
  `delta-agent service logs` reads whichever it is. When a start makes the
  operator token (the first one), `install` or `start` repeats the one-time
  sign-in link the server wrote there; `delta-agent token url` prints another.
- A server already running (started in a terminal or by `scripts/start.sh`)
  holds the database, so `install` makes the service start at the next login
  without starting it beside that server, and says so.
  `delta-agent service start --replace` (or `install --replace`) stops that
  server, waits for it to let the database go, and starts the service.
- On Linux the service starts when you log in; `--boot` also turns on linger
  (`loginctl enable-linger`), so it starts at boot, before anyone logs in. A
  launchd agent starts when you log in to the Mac's desktop. Where no systemd
  user manager runs (some containers, WSL without systemd), `install` says so;
  start `delta-agent serve` from that system's own init, or use the
  [container image](/docs/guides/remote.md).
- `restart` and `install` read config.toml first and refuse one that does not
  load, so a typo never takes the running server down.
- `--config PATH` installs a service for another configuration and `--name`
  gives it a name of its own ([A second instance](/docs/user/guides/operations.md#a-second-instance)); the
  other commands find a service by `--name` or by the `--config` it serves.
- `delta-agent doctor` and **Settings → Health** say whether the service is
  installed, starts at login and runs, and what to do when it is not. They also
  warn when it runs another binary than the `delta-agent` you run doctor with
  (doctor only), or, built from source, a version behind its checkout.

## Windows: run inside WSL 2

**WSL 2 is experimental:** nobody has reported a tested install yet.
[Tell us](https://github.com/deltaagent-app/delta-agent/issues) how yours goes.

Delta Agent's server does not run on native Windows: it needs Unix file locks,
PTYs and signals. On Windows, run it inside **WSL 2** (Windows' Linux
subsystem; use WSL 2, not WSL 1), or use the
[container image](/docs/guides/remote.md). A native Windows binary compiles, but
`delta-agent serve` stops with a message pointing here and `delta-agent doctor`
fails the operating system check.

Install the requirements above and Delta Agent itself inside the WSL 2
distribution, with the same install command as on Linux, and start `delta-agent`
from a WSL terminal. The first start opens your Windows browser; later, open
http://127.0.0.1:8789 there: WSL 2 forwards listeners on
loopback to Windows. If that does not work, browse to the distribution's IP
address (shown by `hostname -I`) with the same port.

Keep repositories, worktrees and Delta Agent's data directory in the Linux
filesystem (for example under `~`), not on a Windows drive under `/mnt/c`.
Files there go through a slower translation layer, lack Unix permissions and
reliable file-change notifications that agents and dev servers depend on, and
git can rewrite line endings or miss permission changes. A project that has
to stay on a Windows drive will run more slowly and its watchers may miss
changes.
