# Artifacts

An artifact is a project-scoped deliverable: an interactive page, a document, a
slide deck, a design board, a whiteboard or an image. The HTML or image is
stored in SQLite, included in exports and backups, and listed under
**Artifacts**.

- **Types** are metadata for the viewer and the authoring skill; every type but
  `image` is rendered as a complete HTML document in a sandboxed iframe.
- **Images** are screenshots, downloaded pictures or AI-generated images: PNG,
  JPEG, GIF or WebP up to 10 MiB, sniffed from the bytes. The gallery shows a
  thumbnail and the viewer fits the picture or shows it at actual size. Any
  agent can publish a screenshot or a downloaded image; **only Codex can
  generate one**. An agent other than Codex asked to generate an image stops
  the task and replies that it needs Codex (the `Artifact: image` guide says so).
- **Agents** write the document to a file (by default under
  `.delta-agent-artifacts/` in the working directory) and end the reply with a
  four-backtick `delta-agent:artifact` block naming it: `key`, `type`, `title`,
  `description`, `file`. The HTML can also follow a `---` line inline; an image
  is always a file, and a block without `type:` whose file is a `.png`, `.jpg`,
  `.gif` or `.webp` publishes an image. Up to three per reply. Reusing the same `key` in one task revises the artifact in
  place; `id:` revises an existing artifact of the project. The block is
  stripped from the conversation and announced with a visible status line.
- **Referencing**: pick existing artifacts with **Reference artifact** in the
  chat composer, the new-task form or a follow-up, or use **New task with
  this** on an artifact. Delta Agent writes each one's current HTML to
  `.delta-agent-artifacts/<id>.html` (an image to `<id>.png`, `.jpg`, `.gif` or
  `.webp`) and lists the files in the brief or message,
  so the agent can read it or edit it and publish it back by id.
- **Working folder**: `.delta-agent-artifacts/` holds the type guides
  (`skills/*.md`), exported references, attached images (`images/`) and
  drafts. It carries its own
  `.gitignore` (`*`), so it never appears in git status, diffs or commits.
- **You** can create an artifact from **Artifacts → New artifact**, which starts
  from a type-specific template, then edit the metadata or source. An image
  artifact takes an uploaded picture instead, and **Edit** can replace it.
- **Sandboxing**: previews use a sandboxed iframe; `/api/artifacts/{id}/raw`
  serves the file with `Content-Security-Policy: sandbox allow-scripts …`, so
  artifact scripts cannot read Delta Agent cookies or call its authenticated API.
  An image is served as its stored type with `nosniff` and
  `default-src 'none'; sandbox`.
- **Skills**: every task's context points at `Delta Agent artifacts`, which says
  how to publish and update and is written to
  `.delta-agent-artifacts/skills/delta-agent-artifacts.md`. The six type guides (`Artifact: HTML page`, `Artifact:
  document`, `Artifact: slide deck`, `Artifact: design board`, `Artifact:
  whiteboard`, `Artifact: image`) carry the build advice and are written to
  `.delta-agent-artifacts/skills/` for the agent to read when it builds that type.
- **History**: changing the HTML or the image makes a new `version`, and
  Delta Agent keeps the version it replaced, whoever changed it: you, an agent
  publishing by `key` or `id`, or a restore. Metadata edits update the current
  version in place. The artifact's **History** tab lists each version with who
  made it, in which task and when; a version opens in the same sandboxed
  viewer, **Diff** compares it with the current or the previous version (the
  HTML source or the visible text, shown as plain text), and **Restore** makes
  a new version equal to it after a confirm, so history is never rewritten.
  Each artifact keeps its newest 50 earlier versions, up to 32 MiB of HTML and
  image bytes; older ones are pruned. Diffs stop at 40,000 lines or 2,000
  changed lines and say so. Exports carry the history as
  `artifact_revisions`, and backups copy it with the database.
  Project deletion removes its artifacts and their history. Task retention
  does not delete a deliverable that outlived its task.

## Images

Attach screenshots or mockups to a new task, a follow-up or a chat message:
**Attach image**, paste from the clipboard, or drop files on the text box.
Up to 8 per brief or message, each a PNG, JPEG, GIF or WebP up to 10 MiB. A
message may be images alone.

- Each image uploads as soon as you add it (`POST /api/images`), so a bad file
  is refused while you are still writing. The server sniffs the bytes and
  refuses anything else (SVG and HTML included), whatever its name.
- Agents only receive text, so Delta Agent writes each image to
  `.delta-agent-artifacts/images/<id>.<ext>` in the working directory and appends
  an `## Attached images` list naming the files. Claude Code, Codex,
  OpenCode and Antigravity CLI open them with their own image or file-reading tools.
- The conversation and the task's rail show thumbnails; each opens full size.
- Images live in SQLite with their task: backups include them, the JSON export
  does not, and retention deletes them with the task. An upload that is never
  sent is pruned after a day.
