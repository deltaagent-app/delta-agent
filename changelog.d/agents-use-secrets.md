### Fixed

- **Agents and secrets.** A new task's instructions now say that its agent may
  read a [secret](docs/user/concepts/connections.md) without asking you, unless
  it is set to **Always ask**. They also tell it to have new credentials stored
  as a secret, never in a project file such as `.env`. A project without any
  secret did not tell its agents that the feature exists.
