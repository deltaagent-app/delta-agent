# Contributing

Thank you for helping improve Delta Agent. Before starting substantial work, open
an issue or discuss the change with the maintainers. Report a
vulnerability privately, as [SECURITY.md](SECURITY.md) describes, never in a
public issue.

## Set up

Delta Agent runs on Linux and macOS; Windows development uses WSL 2. Install Go
1.27.4, Node 24 or later and npm 11 or later. An agent CLI and, for the herdr
backend, herdr are needed for live agent testing. See
[the development guide](docs/development.md) for prerequisites, configuration,
runtime choices and troubleshooting.

```bash
make build
./bin/delta-agent doctor
./bin/delta-agent
```

For UI work, `cd web && npm run dev` proxies API requests to a server on port
8789; `npm run dev:mock` runs with mock data instead. Read [AGENTS.md](AGENTS.md)
and the linked architecture and design guidance before changing the code.

## Changes and checks

Every change reaches `main` through a pull request, the maintainers' own too.
Fork the repository, branch from `main` and open the pull request against
`main`. A maintainer approves each run of the checks. All CI checks must
pass and every review comment must be resolved; a maintainer then adds it to the
merge queue, which squashes it into one commit under the pull request's title.
You need not update a branch that is only behind `main`. The rules in full:
[Branches and merging](docs/development.md#branches-and-merging).

Keep changes focused, explain the problem and behavior in the pull request,
and include relevant tests. Update documentation and API contracts when they
change. A change that users notice adds a file in
[changelog.d/](changelog.d/README.md); `CHANGELOG.md` itself changes only in a
release. Run the checks appropriate to the change in AGENTS.md. At minimum, the
general checks are:

```bash
gofmt -l internal cmd  # must print nothing
make verify
cd web && npm run typecheck
```

For a change to documentation alone, `make verify-docs` is enough, and it is all
that CI runs.

AGENTS.md describes when to run race, cross-platform, UI, translation and live
smoke checks. Report checks you could not run and why in the pull request.
Maintainers review contributions and may ask for changes before merging.

## Agent-assisted contributions

Agent-written and agent-assisted changes follow the same review and testing
standards as other contributions. The person submitting a pull request is
responsible for reviewing and understanding its changes, having the right to
contribute them, and describing any material agent assistance and validation.
Do not include secrets, private data, or code you cannot contribute. Never
submit an unreviewed agent transcript as a substitute for an explanation.

Participation is subject to the [Code of Conduct](CODE_OF_CONDUCT.md).

## License

Delta Agent is licensed under the [EUPL-1.2](LICENSE). By submitting a
contribution you license it under the same terms and confirm that you have
the right to do so; if you wrote it for an employer, that may need their consent.
