### Changed

- **Claude plan usage comes only from Claude Code.** Delta Agent no longer asks
  Anthropic for usage itself and no longer uses Claude Code's sign-in for that.
  Every Claude run now reports the 5-hour and weekly usage, on your own sign-in
  as well as on a stored token, and so do chats in Agent mode. When a run
  reports nothing, Delta Agent asks Claude Code itself with its `/usage`
  command. A figure is as old as the account's last run
  ([Claude usage](docs/user/concepts/usage-limits.md#claude-usage)).
- **An older Claude figure still holds a task** when the limit was used up and
  has not reset yet. Any other figure older than 15 minutes holds nothing, as
  before.

### Removed

- **Using a Claude reset from Delta Agent.** Use it in Claude: type `/usage` in
  Claude Code, or open Settings > Usage on claude.ai. Codex resets stay.

### Security

- **Claude sign-ins stay where they are.** Reading a remote runner's plan usage
  no longer sends it the stored Claude tokens and API keys, whatever version
  the runner has.

### Upgrade notes

- **Claude usage starts empty.** Each account shows its usage again after its
  next Claude run. Remote runners need no update for this.
