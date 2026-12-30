### Fixed

- **Artifacts after a restart.** When Delta Agent restarted while an agent was
  live, it could publish that task's artifacts again: a second copy of one
  without a key, an older version on top of the newest, or the agent's text over
  your own edit. Each artifact block is now applied once. Copies and versions an
  earlier restart made are not removed: delete a copy, or restore the version
  you want from the artifact's history.
- **A reply that was only a block.** After its module was switched off, a restart
  could say that an artifact, learning or issue was not published or filed,
  although it had been.

### Upgrade notes

- **Database migrations.** The first start migrates the database from version
  137 to 138, after copying it. 0.1.0-alpha.2 then refuses to start on it; going
  back means restoring that copy.
