### Added

- **Custom agents over the Agent Client Protocol.** A custom agent with
  `protocol = "acp"` runs over structured messages instead of a terminal app.
  The task shows its messages, tool calls and usage, and asks you for the
  permissions it requests. It takes follow-ups, resumes its session on a retry
  and goes on through a restart of Delta Agent. It gets the project's MCP
  connections and runs on the model you choose for the task, as far as the
  agent supports them; the conversation says what it does not. The presets `goose` and
  `copilot` set this up for Goose and GitHub Copilot CLI; they are not tested
  with specific versions. See
  [Custom agent kinds](docs/user/concepts/agents.md#custom-agent-kinds).

### Upgrade notes

- **ACP settings.** Earlier releases accepted `protocol = "acp"` but started
  the command in a terminal. Such an entry now runs over the protocol, and
  Delta Agent refuses to start with settings that only fit a terminal app
  beside it: `resume_args`, `session_id_flag`, `status`, `dialog`, a
  `transcript` path, and `transcripts` set to `"terminal"` or `"acp"`. Remove
  them, and check the file with `delta-agent config check`.
- **Remote runners.** Update a runner before it runs such an agent: an older
  one refuses the start.
