### Fixed

- **OpenCode's default model with a key held in Delta Agent.** When OpenCode's
  configured default was a model of a provider whose key Delta Agent holds
  (Mistral or Google Gemini), a task without a chosen model started on another
  provider's model without saying so. It now starts on the configured default.
  Tasks in a container already did.
