### Added

- **Keep the agent's session when you switch accounts.** When a Claude Code task
  reaches a usage limit, a switch to another Claude Code account can now keep the
  agent's session, so the agent still knows what it read and did. You choose
  between that and a new session when you switch. Everything in the session goes
  to the other account; Claude Code can ask you to confirm. If the session cannot
  go on, a new one starts with the conversation so far, as before. Other agents
  still start a new session.

### Fixed

- **Retry after a switch that could not start.** When a task was switched to
  another subscription and its start was refused, **Retry** lost the conversation.
  The new session now gets it.
