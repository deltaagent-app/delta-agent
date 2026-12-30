### Changed

- **`delta-agent update --version` with an older version says how to go back.** It
  said "nothing to do" and ended as if it had worked. It still installs nothing,
  and now fails and names the steps
  ([Going back](docs/user/guides/operations.md#going-back)).

### Fixed

- **A database from a newer version.** The refusal to start spoke of "platform"
  instead of Delta Agent, and `delta-agent doctor` called the newer version's
  settings faulty and the network offline without saying why.
- **`delta-agent update` on a binary you unpacked yourself.** It took a release
  archive for a `go install` build and printed a `go install` command. It now
  points to `install.sh` and the release.
