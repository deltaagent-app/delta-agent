# Agent output protocols

Beyond talking normally, an agent can publish artifacts, file issues, start
subtasks and propose learnings by ending its reply with a fenced block Delta
Agent parses from the agent's native transcript. All four
parsers are forgiving, never write anything themselves, and strip the block
from the visible reply. A malformed or refused block does not break the
reply; a status line says what happened and why.

Only the exact info string counts: near-matches such as extra words or different
capitalisation are left in the reply as ordinary text.

## Artifacts: `delta-agent:artifact`

Four backticks:

````text
````delta-agent:artifact
id: art_…
key: report
type: doc
title: Release notes
description: What changed in 1.5
file: .delta-agent-artifacts/release-notes.html
````
````

Header fields are `id`, `key`, `type`, `title`, `description` and `file`.
An optional `---` line separates the header from inline HTML. `file` wins
over inline HTML; images always come from `file`. Types are `html`, `doc`,
`slides`, `design`, `whiteboard` and `image`, with friendly aliases accepted
for the viewer. At most three artifact blocks are processed per reply.

- A file path is relative to the task's working directory. HTML is stored
  up to 1.5 MiB (`1536 KiB`); an image up to 10 MiB and must sniff as PNG,
  JPEG, GIF or WebP.
- Reusing the same `key` in one task revises that task's artifact in place;
  `id:` revises an existing artifact of the project. Each change keeps the
  replaced version (the newest 50 versions are retained).
- Invalid blocks are stripped and skipped with a note. Artifact HTML is
  always served sandboxed; see
  [Artifacts](/docs/user/concepts/artifacts.md).

## Issues: `delta-agent:issue`

Four backticks:

````text
````delta-agent:issue
title: Add retry to the importer
priority: high
labels: bug, importer
parent: ABC-12
---
The importer fails on a missing checksum and leaves the batch half-written.
````
````

- `title` is required, 3–200 runes. `priority` accepts `urgent`, `high`,
  `medium`, `low`, `none`, `0`–`4`, `p1`–`p4` or `normal`. `labels` is a
  comma-separated list, at most 12 labels of up to 40 runes each.
  `parent` names an issue identifier.
- The optional description after `---` is limited to 16 KiB of Markdown.
- At most five issue blocks are filed per reply; extra or invalid complete
  blocks are still stripped and counted as dropped.
- Filed issues land in **Triage** linked to the task. With the Issues module
  off nothing is filed and the block stays in the reply.

## Subtasks: `delta-agent:subtask`

Four backticks:

````text
````delta-agent:subtask
agent: claude
key: update-readme
title: Document the new flag
after: previous-key
worktree: yes
model: opus
effort: high
---
Update README.md for the new --verbose flag and run the docs check.
````
````

- `agent` is required and names the task's own agent kind, such as `claude`
  or `codex`, up to 120 runes. Anything else is refused, an archived named
  agent too; the brief says what role the subtask has. `key` is optional and normalized, or
  derived as `subtask-<sha256[:10]>`. `after` names a sibling key to wait
  for. `issue` names a sub-issue of the parent task's issue (`ABC-43`): the
  subtask is filed under it, is refused while the sub-issue is blocked, and
  sends its outcome to the parent by itself; it cannot be combined with
  `after`. `worktree` accepts `yes`/`true`/`on`/`1` or `no`/`false`/`off`/`0`.
  `model` and `effort` set the child's values where the parent's platform
  allows. `model` takes a model id, an alias such as `opus`, or a family such
  as `claude-opus,newest`, which becomes its newest version when the subtask
  starts. A model the person blocked for their work is refused; a family with
  a blocked version becomes the newest version that is left. Unknown fields are
  ignored.
- The brief after the required `---` line must be 10 runes to 16 KiB.
- Any number of subtask blocks may appear in a reply. Permission mode and
  module rules can refuse delegation; see
  [Subtasks](/docs/user/concepts/agents.md#subtasks).

## Learnings: `delta-agent:learnings`

Three backticks containing JSON. Both keys are optional; malformed JSON
yields no proposals but the block is still stripped. Duplicate blocks in one
reply are merged under the caps.

````markdown
```delta-agent:learnings
{
  "memories": [
    {
      "content": "Integration tests need TEST_DATABASE_URL set.",
      "category": "testing",
      "importance": "high",
      "when_to_use": "When running the test suite",
      "tags": ["tests", "env"]
    }
  ],
  "skills": [
    {
      "name": "release-checklist",
      "description": "Prepare a release and run checks",
      "when_to_use": "Before tagging a version",
      "instructions": "1. Update CHANGELOG.md\n2. Run make verify",
      "group": "Release",
      "tags": ["release"]
    }
  ]
}
```
````

- At most eight memories and four skills per reply. Memory content is at
  least 5 runes and clipped to 2,000. Skill `name` is at least 3 runes,
  `instructions` at least 5 runes and clipped to 6,000.
- Proposals wait in **Library → Learnings** and the task rail. Nothing enters
  the library until a person accepts it, and chooses whether a memory is for
  the project or one repository. Dismiss is permanent for that task. See
  [Library](/docs/user/concepts/library.md#learnings).

## Retired: `delta-agent:agents`

Project setup used this block to propose named agents, which are archived. It
is still stripped from a reply, and a status line says that nothing was made.
Agents for a project are proposed in Agent mode now.
