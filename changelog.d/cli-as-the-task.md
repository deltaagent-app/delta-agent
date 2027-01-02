### Security

- **An agent's own `delta-agent` commands.** `delta-agent task`, `issue`,
  `project` and `mcp`, run by an agent in its task, now call Delta Agent as that
  agent. They ignored the task's token before and could act as you.
