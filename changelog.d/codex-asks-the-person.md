### Security

- **Codex in Ask first and Auto-edit asks you again.** With
  `approvals_reviewer = "auto_review"` in your Codex configuration or the
  repository's, Codex approved its own requests in these modes and nothing
  reached you. Delta Agent now starts both modes with you as the reviewer.
  Tasks that run with the agent's own settings still follow the Codex
  configuration.
