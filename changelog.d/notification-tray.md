### Added

- **A bell with everything that waits for you.** The top bar has a bell that
  opens a [notification tray](docs/user/concepts/notifications.md#the-notification-tray):
  questions, failures, bake-offs to compare and turns to review in every
  project, each with its project's name. It counts what you have not read.

### Fixed

- **Notifications with nothing to do.** A task that rests in review no longer
  alerts again when its agent wakes up for a moment without saying anything, or
  when something else about the task changes. Work that is finished within
  seconds does not alert either. This goes for desktop alerts, push and
  webhooks.
- **Popups of servers that agents try out.** A Delta Agent server that a task of
  another Delta Agent started no longer shows its test tasks on your desktop.
