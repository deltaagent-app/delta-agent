# Try it without your own code

Two ways to see every main flow before an agent touches a repository of
yours:

- **The sample project.** Pick **Sample project** in the wizard's project
  step (or `POST /api/projects/sample`) and choose
  [sandbox or host](/docs/user/concepts/permissions.md#sandbox-or-host). Delta Agent writes a small Python shop
  into `~/.local/share/delta-agent/samples/sample-shop`, commits it on `main` as
  `Delta Agent <platform@localhost>` (your git identity, signing and hooks are
  not used) and makes it a project. It has one failing test and a TODO, and
  needs git; the agent runs its tests with `python3`. Its dashboard offers
  three **practice briefs**: fix the failing test in its own worktree (an
  approval if the agent's mode asks first, a diff to review, a branch to
  merge), build the TODO after asking you how (a question to answer), and
  publish a report on the project as an artifact (nothing in the repository
  changes). The agent and its usage are real; the code is throwaway. A second
  sample is `sample-shop-2`. When you are done, open **Manage…** in the
  project menu, archive the sample, then **Delete the sample**: its folder,
  its tasks with their history and worktrees, and the project go, and nothing
  else is touched. Stop any task of it that is still open first.
- **The demo.** Open [demo.deltaagent.app](https://demo.deltaagent.app/)
  without installing anything, or, in your own panel, **Look around the demo** on the sign-in screen or the
  wizard's first step, or `?demo=1` on any page, runs the panel on built-in
  made-up projects in that browser tab, with a guided tour: the board, an
  approval, a diff review, branches, an artifact, issues and automations.
  Nothing in it reaches an agent, a repository or the server, and it needs no
  agent CLI. **Leave the demo** (or the tour's last stop) returns to the real
  panel. `cd web && npm run build:demo` builds the demo alone into
  `web/dist-demo`, a static site to host anywhere that serves `index.html`
  for unknown paths.

Attach to the agent terminals whenever you want the real thing:

```bash
delta-agent attach                  # the built-in terminal host
herdr session attach delta-agent    # herdr
```
