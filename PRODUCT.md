# Product

<!-- impeccable:product-schema 1 -->

> Written during the 2026-11-14 UI redesign from README.md.
> Facts are stated plainly. Anything marked **(inferred)** is a working
> hypothesis, not a confirmed answer.

## Delta Agent

web

## Users

- **First: developers** and development teams running several coding agents (Claude Code, Codex, OpenCode, Antigravity CLI) on their own machines or a shared server, in the built-in terminal host or herdr.
- **Second: small mixed teams**, in small and mid-sized organisations in the EU. One technical person installs Delta Agent, signs in the agent CLIs and runs the server. Their colleagues use it in the browser for research, file analysis, reports and follow-up, and need no terminal or Git. Delta Agent does not yet promise a setup without that technical person.
- The market is the EU first; nothing limits use elsewhere.
- They work across a handful of checkouts; each one is a project with its own board, automations and library. On a shared server each person has an account and sees the projects they belong to.
- Both groups use Delta Agent to explore an idea, analyse information or prepare a report before anyone knows which repository the work belongs to. That is Agent mode; everything tied to a folder, Git, tasks, issues and review is Work mode.
- **(inferred)** They keep the browser tab open beside the editor and glance at it between other work. Most visits are short: see what is blocked, answer it, go back. Longer visits are for reviewing a finished turn and writing the next brief.
- **(inferred)** Developers, and the person who runs the server, are comfortable with terminals, git worktrees and TOML config, and expect keyboard shortcuts. Colleagues are not assumed to be: text they meet in Agent mode, issues and reports should make sense without those terms.

## Product Purpose

Delta Agent is a local workspace for teams that work with AI agents, in two modes. For developers it is the control plane for their coding agents; for their colleagues it is where questions, analysis and reports become work someone can pick up.

- **Work** is project execution. The built-in terminal host or herdr runs the terminals. Delta Agent gives durable tasks, one dashboard, a readable conversation view, and approvals without attaching to a TUI. Success means no agent sits blocked unnoticed, finished turns are reviewed and closed by a human, and history survives restarts.
- **Agent** is a private assistant without a folder. A person asks, brainstorms, analyses and refines a report in their own persistent threads. When the conversation yields work, they file a clear brief into the right Work project's triage. Success means an idea becomes a triage item a person can accept, without the chat ever touching a checkout or starting a task.

## Positioning

- Agents run in real herdr terminals that can be attached at any time. The web UI is a view and a control surface, not a sandbox.
- Agent mode is the exception that is sandboxed on purpose. A thread belongs to one person, not to a project, and its turns run Claude Code in an isolated runtime with no checkout, shell or file access. Their only tools are a small fixed set of Delta Agent's own, which read Work, organise its issues, start and steer tasks and create projects as that person, checked by the server on every call. The person sets per agent whether it asks first; a new project, a change that reaches an external tracker, or a start beyond the number of open tasks the person allows waits below Autopilot, and after web pages, attached files or a task's result every change does. Files the person attaches stay private to the thread. Work crosses from Agent to Work as issues, tasks and new projects only: the agent creates a project where its person may, creates, edits and triages issues, and starts tasks, or a person picks briefs from a thread and files them in triage, in a project the person may write to. A person can make several agents of their own, each linked to the projects it may work with; it reads and files in those alone, enforced by the server, and in none without a link. They can share one with the members of its projects: each uses it with their own access, in threads only they see. The issue or task carries only the brief and the agent's name. The agent itself never writes a file: asked to change one, it starts a task, which is an ordinary one in the project's permission mode and comes back to a person for review. Finishing work stays a human step in Work, except for an agent its person set to Autopilot: it may merge and mark done a task it started, when the server finds that every check passed on exactly that commit, and it never touches a protected branch or pushes. It closes the issue of that task only when it is a step of a plan the person approved.
- A settled agent turn becomes `review`, never `done`. Completion is a human decision, except for work no human asked for in the moment: a task a schedule or trigger started is closed by Delta Agent when its turn settles, and what it leaves for a person becomes a triage issue.
- Agents belong to Agent mode. The named agents Work once had (role, standing instructions, skills, memories) are archived and read-only; nothing in Work offers one. A schedule, trigger or task that used one keeps a copy of its settings, shown and removable, never with more permissions than before.
- An agent can propose memories and skills at the end of a run; they wait in an inbox until a human accepts or dismisses them. Rubrics turn "done" into a checklist the human signs, never the agent's own report.
- Every project starts with thirteen built-in guide skills: six for the control plane (tasks, workspaces, knowledge, learning capture, automation, work tracking), the always-loaded artifacts skill and six for artifact authoring (HTML page, document, slide deck, design board, whiteboard, image), so an agent can be taught the platform from the library.
- Artifacts are project-scoped HTML deliverables. Agents publish them from a task with an artifact skill; the UI previews them in a sandbox and allows editing the source. Pages, documents, slides, design boards and whiteboards share one rendering path.

## Operating Context

- Lifecycle (Work tasks): `queued → starting → running ⇄ needs_input`. A settled turn goes to `review`, then reply or mark done. Exit or crash goes to `failed`; any state can be stopped. An Agent turn is not a task: it streams into its thread and ends `completed`, `failed` or `cancelled`. It holds a concurrency slot while it streams but never waits in the queue, and it has no review or done.
- The concurrency queue (global and per-repo limits), optional per-task git worktrees, dependencies between tasks, templates, schedules, outbound webhooks (Slack or generic), and full-text search over transcripts.
- Projects: a project is a working directory chosen through a folder browser, and it is the tenant for tasks, agents, automations and the library. Agents and skills can be imported from another project.
- A project's Library holds skills, memories, rubrics and the learning inbox. A task snapshots its rubric criteria and its composed context at creation, so later library edits cannot rewrite history.
- Served at `127.0.0.1:8789` by default. Sign-in is on from the first start: an operator token with a one-time sign-in link, or user accounts with roles (viewer, operator, admin) and per-project membership.
- Mock mode (`npm run dev:mock` or `?mock=1`) renders fixtures with a fake SSE stream.

## Capabilities and Constraints

- React 19, Vite 8, TypeScript, the Astryx component library (`@astryxdesign/core`) themed as the signal box, and plain CSS for layout. The built UI is embedded in the Go binary, so fonts and assets must be bundled locally. There are no runtime CDN requests.
- Each agent kind advertises different capabilities (resume, approvals, usage). Custom kinds fall back to terminal transcripts.
- Cost and duration come from native transcripts where available. Where an agent reports tokens but no cost (Codex, OpenCode on a subscription, Claude until its agent exits), Delta Agent prices them at models.dev list prices. They may be absent.

## Brand Commitments

- **EU claims stay precise.** Delta Agent is made in the EU, runs on the user's own machine or server and is licensed under the EUPL-1.2. Never say or imply that data stays in the EU: the agents send prompts and files to the model provider the user chooses, and many of those are in the US. Broader support for EU AI providers is a plan, not a feature; do not advertise it until it ships.
- The source is open under the EUPL-1.2.
- The product is **Delta Agent**, the company name. Use the mark from deltaagent.nl and the [app design rules](DESIGN.md).
- **(inferred)** The tone is plain and operational: short labels, no marketing voice, sentence case.

## Evidence on Hand

- Fixtures live in `web/src/lib/mock.ts`. There are no screenshots of real use, no testimonials and no usage data, and none should be invented.

## Product Principles

1. **Attention first.** What is waiting on the human (needs input, review) outranks what is merely running.
2. **The human closes the loop.** Nothing is marked done by the machine, with a few narrow exceptions. An unattended automation task closes itself and hands its loose ends to triage, so the human closes the loop on issues instead of on every run. And an agent in Agent mode that its person set to Autopilot merges and marks done a task it started itself, when every check passed on exactly the commit it merges and a person confirmed the definition of done; the issue stays theirs to close, unless it is a step of a plan they approved. Where its person allows it, such an agent also marks a task it started done on its own judgement, but only when the server finds the work merged, or none, and nothing open; one click reopens it. Under a permission of its own it can close an issue the same way, once a task of that issue is done, all work is merged and no task or sub-issue is open.
3. **Glanceable from the side.** State must be legible from the tab title, the favicon, and one look at the board.
4. **The real thing is one step away.** Every view links back to the terminal, the transcript, or the diff it summarises.
5. **One project at a time.** The board shows the project you are in. Work from another checkout belongs on its own board, not as noise on this one. Agent mode is not in a project; it reaches Work only as its person, in the projects they may open and linked to the agent.

## Accessibility & Inclusion

- **(inferred)** WCAG 2.2 AA contrast. Full keyboard operation; the app already ships j/k, g-chords and `?` shortcuts. Respect `prefers-reduced-motion`; flashing lamps fall back to steady.
