### Added

- `delta-agent agent-user setup` and `delta-agent agent-user remove` set up and
  remove the separate account agents can run as. They replace
  `sudo scripts/agent-user-setup.sh`, which a release did not contain.

### Fixed

- `delta-agent doctor` and `delta-agent uninstall` print agent-user commands that
  run on an installed release. Uninstall names the program's own removal last,
  because the agent-user step needs it.
- Setting up the agent user works on Fedora, and its last step no longer asks for
  a second `[agent_user]` section, which made `config.toml` invalid.
