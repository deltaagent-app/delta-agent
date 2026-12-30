### Fixed

- **Report a problem with a long description.** A pasted log could make the
  issue form's link longer than GitHub accepts. The form now opens with the
  title and the environment, and the dialog offers the description to copy.
  `delta-agent bug-report` prints the text when a long `--title` does the same.
