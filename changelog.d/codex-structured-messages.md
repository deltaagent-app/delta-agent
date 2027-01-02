### Added

- **Codex without its terminal app (pilot, off by default).** With
  `codex_app_server = true` under `[agents]`, Delta Agent exchanges structured
  messages with Codex instead of typing into its terminal app and reading the
  screen. Approvals, questions, follow-ups, interrupting and resuming work as
  before, and a task keeps running while the server restarts. The terminal of
  such a task shows a short log instead of Codex's screen. It works on remote
  runners too, also when their connection drops for a while; a runner of an
  older version keeps the terminal app until you update it.
