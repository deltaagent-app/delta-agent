### Fixed

- **Approvals of Antigravity CLI's subagents.** When a subagent asked to edit a
  file or run a command, the task stayed in waiting and showed nothing. The
  request now shows on the task, also while the main agent is still working, and
  you approve or refuse it there. The CLI itself stops waiting for an answer
  after 60 seconds. A task whose subagent was refused no longer stays in waiting.
