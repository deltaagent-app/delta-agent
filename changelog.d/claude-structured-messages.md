### Added

- **Claude Code without its terminal app (pilot, off by default).** With
  `claude_stream_json = true` under `[agents]`, Delta Agent exchanges structured
  messages with Claude Code instead of typing into its terminal app and reading
  the screen. Approvals, questions, plans, follow-ups, interrupting and resuming
  work as before, and a task keeps running while the server restarts. The
  terminal of such a task shows a short log instead of Claude's screen. A folder
  you have not told Claude Code to trust yet, and a repository with MCP servers
  you have not decided on, still open in the terminal app, where Claude can ask
  you. Remote runners take part once they have this version.
