# Security policy

## Report a vulnerability

Report it privately through GitHub:
[Report a vulnerability](https://github.com/deltaagent-app/delta-agent/security/advisories/new)
(the repository's **Security** tab). Do not open a public issue, discussion or
pull request for it.

Please include:

- the version (`delta-agent version`), the operating system and how you run it
  (built-in terminal host, herdr, container, remote server);
- what an attacker needs, and what they gain;
- steps or a small proof of concept.

Leave out real tokens, private code and other people's data. The bundle from
**Report a problem** is redacted, but read it before you attach it.

Maintainers answer in the advisory, agree a disclosure date with you, and
credit you there unless you ask them not to.

## Supported versions

Fixes go into the newest release. Until 1.0.0 older release lines get no
separate fixes, so upgrade first (`delta-agent update`).

## What counts

Delta Agent runs coding agents that execute commands on your machine, so an
agent doing what its permission mode allows is not a vulnerability by itself.
Getting past a boundary Delta Agent sets is, for example:

- reaching the API or the panel without signing in, or acting beyond a role or
  a project's membership;
- a run token doing what only a person may do, or reaching another project;
- a secret or connection value showing up in a reply, log, export or process
  list;
- leaving the container, agent user or sandbox a run was started in;
- an artifact's HTML escaping its sandbox;
- the installer or updater accepting a file that fails its checks.

A flaw in an agent CLI or a model provider belongs with its maker. Tell us too
when Delta Agent makes it worse.
