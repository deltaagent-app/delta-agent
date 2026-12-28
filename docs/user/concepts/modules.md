# Modules

## Modules

Most of what Delta Agent does is optional. Features are grouped into modules
that can be switched off, so a newcomer who wants to run an agent on a repo
and answer its prompts from the browser sees a short rail and a short New
task dialog. Tasks, approvals, the review of each turn, the queue, pause and
Settings are always there.

| Module | What it adds |
| --- | --- |
| Issues | the backlog, triage, the board and tracker sync; agents are taught to file follow-up work |
| Subtasks | tasks are told how to delegate part of their work, and [subtask blocks](/docs/user/concepts/agents.md#subtasks) start it (stored as `fleet`, the key of the former Named agents module, so an upgrade keeps your choice) |
| Library | skills, memories, rubrics, checks and learnings composed into each task's context |
| Artifacts | published pages, documents, decks, boards and images, and briefs that reference them |
| Bake-offs | one brief sent to two or three agent configurations, and the Bake-offs page, rail item and dashboard section that follow them |
| Automations | schedules and inbound triggers |
| Connections & secrets | MCP servers and APIs connected to agents, and shared secrets |
| Git review | the Branches and Pull requests pages, and opening a PR/MR from a task |
| Insights | cost, throughput and agent comparisons over time |

Switch them in **Settings › Modules**: one switch per module for every
project, and beside it the selected project's own choice (same as everywhere,
on, or off). A module that is off:

- disappears from the rail, the mobile tab bar, the command palette, the
  shortcuts and the New task dialog; its pages show an empty state with a
  link back to Settings;
- is not taught: its instructions (for example the work-tracking or
  artifacts skill, how to start subtasks, automatic memories) are left out of the
  context of tasks created afterwards, and its guides are not written into a
  run's `.delta-agent-artifacts/skills/`. That also leaves the agent more room;
- starts no work: subtask blocks are refused, schedule occurrences and
  trigger fires are skipped and recorded, and connections are not loaded
  into runs;
- files nothing: an artifact, learnings or issue block an agent writes
  anyway stays in its reply, where you can read it, with a status line
  saying it was not published, proposed or filed and why;
- keeps its data. Nothing is deleted, the API still answers, and switching
  the module back on shows everything again.

A new install's config.toml lists a small starter set (`[modules] enabled =
["git_review"]`), and the setup wizard asks which modules to start with.
A config.toml without `[modules]` turns every module on, so upgrading an
existing install changes nothing.

## Language and regional formats

The panel is in English. Dates, relative times, numbers, durations and costs
follow your browser's region: with a Dutch browser the panel stays English
and writes "12 Dec, 14:05", "1.234,5" and "$198,42". Costs are always US
dollars, as the server records them; only how they are written changes.

The panel is ready for translations, though none ships yet. Every page's
text is in the message catalogue, and so is the text the server words for a
person (connection setup guides, Settings › Health, permission notes, error
hints, status lines in a conversation): the server sends its English with a
code the catalogue words. Raw errors, command output and text written for
agents stay English. A translation is one JSON file of ICU messages, and
English fills in anything it leaves out; Help's glossary can have a
translation of its own beside it. Once a catalogue exists, the panel takes the
first language in your browser's list that has one. See
[docs/guides/translations.md](/docs/guides/translations.md) to add a language
or to preview one, including the pseudo-locale (`en-XA`), which marks every
translated string.
