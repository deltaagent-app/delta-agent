### Security

- **The `/` menu of a task.** For a task in a container or under the agent user,
  the menu no longer follows links that lead out of the task's folder or the
  agent's home, and no longer lists plugins installed outside that home. An agent
  could use such a link to read the first line of a file it has no access to.
  Without a container or agent user, linked skills are listed as before.
