### Added

- **A sign-in per Claude account in containers and for the agent user.**
  `delta-agent container login claude --account Work` and `delta-agent agent-user
  login --account Work` sign an added account in there in a folder of its own.
  Without one it still uses the sign-in of that home.
- **A folder for a Claude account that has none.** Such an account ran only on a
  stored sign-in. **Set its folder** under Sign-ins gives it a folder that Claude
  Code is signed in to; its tasks go on there with their conversations.
- **Your own machine.** A remote runner can be marked as your own machine. Only
  such a runner still gets a stored Claude token.

### Changed

- **Anthropic API key in OpenCode's Claude Agent.** A key stored for a Claude
  account now works there too. Before, such a task did not start.

### Removed

- **Storing a token from `claude setup-token`.** Anthropic's rules may not allow
  it. Use Claude Code's own sign-in or an Anthropic API key:
  [Which Claude sign-in to use](docs/user/concepts/sign-ins.md#which-claude-sign-in-to-use).
  Delta Agent also no longer asks Anthropic which organization a sign-in belongs
  to.

### Upgrade notes

- **Stored Claude tokens are deleted after 30 days.** They keep working until
  then, and the accounts, tasks and conversations stay. Settings → Subscriptions →
  Advanced → Sign-ins and `delta-agent doctor` name each account that has one, the
  day it goes and how to sign in instead:
  [A stored token from an older version](docs/user/concepts/sign-ins.md#a-stored-token-from-an-older-version).
- **Remote runners.** A task on a stored Claude token no longer starts on a runner
  until you mark that runner as your own machine, sign Claude Code in on it and
  remove the token, or store an API key.
- **Backups.** A backup made before the deletion still contains the token, sealed.
