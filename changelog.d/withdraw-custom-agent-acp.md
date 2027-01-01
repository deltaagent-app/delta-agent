### Fixed

- **Custom agents.** Delta Agent validates that custom agents use the terminal
  transport. Earlier releases accepted Agent Client Protocol (ACP) settings
  even though the runtime could only launch the CLI in a terminal.

### Upgrade notes

- **ACP settings.** Remove custom entries that require ACP before upgrading.
  To keep Goose, GitHub Copilot CLI or another ACP-configured agent as a
  terminal custom agent, configure its interactive command with `binary` and
  `args`. Remove the `goose` or `copilot` preset and any ACP values in
  `protocol`, `transcripts` or `transcript.format`. Check the updated
  configuration with `delta-agent config check`.
