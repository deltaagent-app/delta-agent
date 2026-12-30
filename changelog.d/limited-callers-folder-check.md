### Security

- **Folders outside a project.** A person or agent limited to some projects
  could start or move a task in a folder outside them through a link inside the
  project's folder, and could learn from the error whether any folder exists.
  Delta Agent now follows the link before it decides, and refuses the folder
  before it looks for it.
- **Files an agent swaps while Delta Agent reads them.** A published artifact or
  a new file in a review can no longer be swapped for a link to a file outside
  the task's folder between the check and the read.
