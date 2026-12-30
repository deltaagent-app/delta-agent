### Fixed

- **Messages in Agent mode while tasks run.** A message you send no longer waits
  for a task to end when running tasks fill every place in the queue, so you can
  still say "stop everything in this project". Two such replies can run at once on
  top of `max_concurrent`; automatic replies, reports and schedules still wait.
