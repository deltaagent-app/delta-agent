### Fixed

- **Ask first with Antigravity CLI asks.** It ran commands and edited files without
  waiting. Every edit, new file and command now waits for you.
- Read only and Sandboxed no longer switch off the deny rules in Antigravity CLI's
  own `settings.json`. If that file cannot be read, a start in these modes or in
  Ask first fails and says why.
