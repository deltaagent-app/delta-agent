### Changed

- **Accepting an agent's schedule or trigger needs a signed-in session.** This is
  the card of a new, changed or resumed one, and of a run that waits.

### Upgrade notes

- **HTTP API.** A script that accepts an agent's schedule or trigger card with an
  API token now gets 403 `session_required`. Creating, changing, resuming and running schedules and
  triggers through their own routes works with a token as before.
