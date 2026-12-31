### Fixed

- **`delta-agent: command not found` after installing.** When `~/.local/bin` (or
  the `--dir` you chose) is not on your `PATH`, `install.sh` now adds it in your
  shell's startup file and prints the line to run in the terminal you have
  open. `--no-modify-path` leaves the file alone, and `delta-agent update` never
  touches it.
