# Changelog entries

Every change that someone who uses Delta Agent notices gets a file of its own
here, in the same pull request. Two branches then never edit the same lines, as
they did when each added to `CHANGELOG.md`.

Name the file after the change, such as `enlarge-a-diagram.md`:

```markdown
### Fixed

- **What it is about.** What was wrong and what happens now, for the person who
  uses it.

### Upgrade notes

- **Configuration.** What upgrading asks of them.
```

- The headings are `### Added`, `### Changed`, `### Removed`, `### Fixed`,
  `### Security` and `### Upgrade notes`. Use only those the change needs, with a
  list under each.
- Write links as they work from the repository's root (`docs/user/…`): the text
  ends up in `CHANGELOG.md`.
- A later change to something not released yet edits that change's file.
- No entry for a refactoring, a test or a document.

`scripts/release.sh changelog` checks the files and prints them as one section.
The release writes that section into `CHANGELOG.md` and deletes the files
([Releasing Delta Agent](../docs/development.md#releasing-delta-agent)).
