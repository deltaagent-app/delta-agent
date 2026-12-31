### Changed

- **The first start opens your browser on setup.** `delta-agent`, and
  `delta-agent service install`, open the one-time sign-in link in your browser
  when you run them from a terminal on your own desktop, WSL 2 included, and a new
  installation opens on the setup wizard instead of Agent mode, until it has a
  project. `--no-open` keeps `delta-agent` from opening it.
- **A new installation has every module on.** It started with only Git review; the
  setup wizard now shows all of them ticked, to untick what you do not want.

- **Setup sees an agent you install or sign in without a reload.** It checks again
  when you come back to the page, and **Check again** stands beside every install
  and sign-in command and says what it found.

### Fixed

- **`delta-agent doctor` no longer reads as if the server cannot start without an
  agent.** When only a coding agent is missing, it says to run `delta-agent`,
  whose setup helps you install one.
- **OpenCode is found right after you install it.** Setup said "not installed"
  until the server was restarted.
