# Operations

This guide covers keeping a Delta Agent instance healthy: backups and
exports, restores, upgrades and downgrades, database compaction, retention,
tool-output trimming, uninstall and running a second instance alongside the
first.

## Backups and exports

```bash
delta-agent backup [--out PATH]     # compressed backup without the search index
delta-agent export [--out PATH]     # JSON export; --out - prints to stdout
delta-agent restore                 # list the backups, newest first, with their schema
delta-agent restore FILE [--check]  # replace the database with a backup (server stopped)
                                 # --user NAME: check a locked key with an admin's password
delta-agent db compact              # shrink the database file after deletions (server stopped)
delta-agent uninstall [--keep-data] [--yes] [--config PATH]  # remove Delta Agent from this machine
```

Backups default to `[storage] backup_dir` (`<data dir>/backups`) with a
timestamp, readable by their owner only. New backups are compressed
(`delta-agent-<time>[-kind].db.zst`): a small header carrying the schema version
and creation time, then a zstd-compressed SQLite `VACUUM INTO` copy without
the search index (`message_fts`, `task_fts`, `library_fts`). Restoring or
opening the restored database rebuilds those tables. Older `.db.gz` and raw
`.db` copies stay listed, downloadable, restorable and deletable.

A scheduled backup runs daily at `[storage] backup_time` (default `03:00`
local). The first run of each ISO week also writes a weekly copy; the newest
`daily_backups` (7) daily and `weekly_backups` (4) weekly copies are kept.
Scheduled backups run on a read-only connection of their own so the server's
single SQLite connection stays free. `backup_time = ""` or both counts at 0
turns the schedule off. `delta-agent backup` copies the database as it is and
never migrates it; `--out PATH` ending in `.zst` writes the current archive,
a `.gz` output uses the legacy gzip format, and any other explicit output is
a raw SQLite copy for scripts that open it directly. After each new manual
backup, the newest `[storage] manual_backups` (5) manual copies are kept; set
`manual_backups = 0` to keep them all. Settings → Data shows the schedule,
next run and backup kinds, lists the backups, downloads, deletes or takes one
(**Back up now**) and downloads the JSON export; the same operations are `GET
/api/admin/backups`, `GET /api/admin/backups/{name}`, `DELETE
/api/admin/backups/{name}`, `POST /api/admin/backup` and `GET
/api/admin/export` (auth-protected when a token is set). A backup holds
connection and secret values sealed; they open only with the same
`<data dir>/secrets.key`, so keep a copy of that file somewhere safe or plan
to re-enter the values. A locked key file also needs the operator token it is
locked with. The JSON export leaves connections and secrets out and cannot be
restored. Backups live on the same disk as the database by default, so they
do not protect against a disk failure: set `[storage] backup_dir` to another
disk or copy backups elsewhere as well.

## Uninstall

`delta-agent uninstall [--keep-data] [--yes] [--config PATH]` removes Delta Agent
from this machine. It lists every target before changing anything and refuses
while a task is `starting`, `running`, `needs_input` or `waiting` (stop or
settle them first). Without a terminal it needs `--yes`; `--config` names
another instance's file without creating a missing one. It stops and removes
Delta Agent's login service, stops a server that was started in a terminal
before it removes any data, stops Platform-owned systemd task and check scopes
(and empty task slices), stops the built-in terminal host, removes
`.delta-agent-artifacts/` from known projects, task worktrees and their
local branches, runtime files, the data directory and config.toml. A kept
branch of a task that was already deleted, with no worktree left, stays: delete
it with `git branch -D`. Every local branch under `delta-agent/` or `platform/`,
where earlier versions put task branches, is removed.

`--keep-data` keeps the data directory's contents (database, backups,
`secrets.key`, worktrees, `task-scope`, `container-home`, `task-homes`, `agent-signins`,
`sandbox-homes`, `agent-home`, ACME,
container, `tool-calls`, `samples` and `move`) and leaves worktrees, branches
and agent-user ACLs alone; it still removes config, services,
`server.log`, the host socket and logs, pricing cache, herdr logs and locks,
minted sign-ins, `runner-staging/` and `.delta-agent-artifacts/`. With
`[agent_user]` set, a normal run strips its ACLs from project and worktree
folders. A custom `[storage] backup_dir` outside the data directory has only
Delta Agent backup files removed, never the directory. Uninstall skips a mounted
agent-home view and other mounted paths (never deleting through them), naming
them at the end with unmount hints. Removing the default
`~/.config/delta-agent/config.toml` also removes its directory; an explicit
`--config` removes only that file.

The `delta-agent` program itself stays, and the end of the run prints the command
that removes it: `rm` for an install by `install.sh`, `brew uninstall delta-agent`
for Homebrew. Delta Agent never stops herdr: where herdr runs the agents, the end
of the run also prints `herdr session stop <session>` and optionally `herdr session delete <session>`, and with
`[agent_user]` set `delta-agent agent-user remove` with its `--agent` and `--view`,
to remove the account, sudo rule and bindfs view; run that one before you
remove the program. An error removing repositories stops before data
is deleted, so fixing the cause and running it again finishes the removal;
with nothing left to remove it is a no-op.

## Compacting the database

SQLite keeps pages freed by retention, the tool output trim and the search
index rebuild inside the file and reuses them for new rows, so after those
cleanups the file stops growing rather than shrinking. `delta-agent db compact`
gives the freed pages back to the disk once.

It is worth running when a large share of the database file is free pages:
Settings → Data shows how much (`freelist_count × page_size` of the file), for
example after a large trim or retention pass has freed gigabytes. It is not
automatic because it swaps the database file and needs free disk space for a
second copy beside it while the old one is kept.

1. Stop the server (`delta-agent service stop`, `scripts/stop.sh`, or however
   you run it). Agents keep running in herdr or the terminal host: compaction
   stops nothing, and it refuses while a server holds the database lock
   (`delta-agent.db.lock`).
2. Run `delta-agent db compact` (`--config PATH` selects another instance). It
   runs `VACUUM INTO` a temporary copy beside the database, checks the copy's
   SQLite `integrity_check` and FTS5 `integrity-check` on every search table
   (the message index also against the messages it reads its text from),
   and swaps it in only when both pass. The output names the sizes before and
   after and how much was freed.
3. The replaced file is kept as `<db>.pre-compact` until the next server start
   opens the compacted database, then start removes it. If the start fails,
   the old file is still there: with the server stopped, put it back in place
   of the database, or restore a backup. A previous `<db>.pre-compact` still
   present makes the command refuse until it is dealt with.
4. Start the server: `delta-agent serve`.

Everything stored in the database stays as it was: tasks, conversation,
issues, the library, settings and search. Worktrees, branches and files on
disk are not touched.

## Upgrades and downgrades

**Seeing that an update exists.** **Settings › Updates** can check the public
release manifest at most once a day: it is off by default (`[updates] check =
true` turns it on), sends one GET with standard HTTP headers and no identifier,
and makes no request in offline mode. When a newer release is out, the rail
footer shows a quiet badge linking to Settings › Updates, which has the latest
version, release link, upgrade command and **Check now** (an admin action,
allowed even while the daily check is off). A build with no manifest URL says
the check is unavailable.

**What's new.** After an upgrade the **What's new** panel opens once with the
running version's section of [CHANGELOG.md](/CHANGELOG.md), embedded in the
binary; Settings › Updates keeps it at hand. A fresh install starts with its
notes already seen.

To upgrade, read the new release's upgrade notes in
[CHANGELOG.md](/CHANGELOG.md), install it the way you installed the last
one (run `install.sh` again, `delta-agent update` for an install-script
install, or `brew upgrade`; the first two take a pre-release, such as a release candidate,
only when you name it with `--version`), and restart the server: a running server keeps
the version it started with. Agents keep running through the restart. The
built-in terminal host keeps its old code while it holds any task's terminal;
the server replaces it once it holds none, and Settings and `delta-agent
doctor` say meanwhile that it is older. Upgrade a server and its runners
together, since a runner of another version is flagged.

`delta-agent update` upgrades an install-script install in one step: it reads
the release manifest, runs the release's installer for the newest stable
version (`--version X.Y.Z` pins a newer version, `--check` reports without
installing, `--from` uses a local release folder or mirror, `--dir` picks
another folder, `--manifest` overrides the manifest URL or reads a local file)
and prints the restart reminder. It recognises an install-script install by
the `.delta-agent.sha256` stamp `install.sh` writes beside the binary; a
Homebrew or `go install` binary prints the command to run instead. It never
installs an older version: see [Going back](#going-back). Offline
mode refuses every network request.

Before a new build applies a migration to an existing database, it copies the
database to `<backup dir>/delta-agent-<time>-migrate-v<from>-to-v<to>.db.zst` in
the same compressed format, and keeps the newest `[storage] migration_backups`
(1) of those copies; scheduled daily and weekly copies have their own
rotation. Manual backups are capped by `[storage] manual_backups` (5; 0 keeps
all) after each new manual copy; `before-restore` copies are kept until
deleted from Settings → Data or removed by hand. Other backups are never
pruned. A copy that cannot be written (a full disk, say) stops the start
before anything is migrated; `migration_backups = 0` migrates without one. On
a large database the copy takes a while, and the log says so.

A build started on a database a newer build migrated refuses to start, naming
both schema versions and the pre-migration copy to restore:

```text
/…/delta-agent.db is at schema version 53, but this build of Delta Agent knows versions up to 52:
a newer Delta Agent upgraded it. Start that newer version again, or roll back to a backup this
build can run: `delta-agent restore /…/backups/delta-agent-20261208-101500-migrate-v52-to-v53.db.zst`
(changes made since that backup are lost)
```

`delta-agent doctor` prints the database's schema against the build's.

### Going back

Going back to an older version loses what the database gained since the
upgrade, unless the two versions have the same schema.

1. In the newer version, finish or stop every task that still has an agent. The
   restore refuses while an agent it does not know runs, and 0.1.0-alpha.2 and
   older publish a live task's artifacts again when they start: copies, and older
   versions over your own edits.
2. Stop the server, and install the older version by name with that release's
   installer (for Homebrew or a binary you placed yourself, put back that
   version's `delta-agent`):

   ```bash
   curl -fsSL https://github.com/deltaagent-app/delta-agent/releases/download/v0.1.0-alpha.1/install.sh | sh -s -- --version 0.1.0-alpha.1
   ```

3. Start it. When the schema is the same it runs, and you are done. Otherwise
   it refuses and names the copy to restore: run the `delta-agent restore …`
   command it prints ([Restoring a backup](#restoring-a-backup)), then start
   it again.
4. The built-in terminal host may still run the newer version, and an older
   server does not replace it. Run `delta-agent host stop` once no task needs
   its agent; the server starts one of its own version.

Only the newest pre-migration copy is kept by default. After two upgrades that
each migrated the database, the copy for the oldest version is gone: raise
`[storage] migration_backups`, or keep a copy of the file elsewhere, when you
may want to go back further.

An agent that kept running through the restore goes on. What it answered since
the backup is read back from its own log, but the messages you sent it in that
time are not.

## Restoring a backup

1. Stop the server (`delta-agent service stop`, `scripts/stop.sh`, or however
   you run it). Agents keep running in herdr or the terminal host: restore
   stops nothing, and it refuses while a server holds the database lock
   (`delta-agent.db.lock`).
2. `delta-agent restore FILE`, where FILE is a path or a name in the backup
   directory; `--check` only checks it. Current compressed `.db.zst` copies,
   older `.db.gz` copies and raw `.db` copies all work. The command checks
   the backup's integrity and schema (newer than the build, or not a Delta Agent
   database, is refused), copies the current database to
   `delta-agent-<time>-before-restore.db.zst` (a raw `.db` byte for byte when
   SQLite cannot read it), and swaps the file, removing the old write-ahead
   log so it cannot be replayed into the restored one. Compressed backups are
   decompressed during the restore; `restore --check` checks them too.
3. It refuses when a task has an agent running that the backup does not have
   live: the next start would not know it, and reconcile closes every task
   workspace no live run owns. Stop or finish those tasks first, or pass
   `--force`.
4. It reports whether `<data dir>/secrets.key` opens the backup's sealed
   values: a plain key is checked; a locked one only with `--user NAME`,
   an admin whose password opens it, the password on stdin (the account is
   looked up in the current database, or in the backup when there is none
   yet; a refused password stops the restore before anything changes); a
   missing one is named. Put back the key from when the backup was taken
   if it was replaced, or re-enter the values.
5. Start the server. A backup from an older schema is migrated on start,
   after another pre-migration copy; the search index omitted from a backup
   is rebuilt when it opens.

Everything stored in the database returns to the backup: tasks, conversation,
issues, the library and settings changed in the UI. Worktrees, branches and
files on disk are not touched. To undo the restore, restore the
`before-restore` copy it took.

## Retention

Retention is off by default. With `[storage] retention_days = 7` (or the same
value set live in Settings → Server), a job runs at boot, right after a live
change turns it on or shortens it, and every 24 h, deleting `done`/`failed`/`stopped` tasks whose
`finished_at` is older than the cutoff. Runs, messages, timeline events and
search rows are removed with them, along with rubric checks, learnings,
check results, project-setup sessions, webhook deliveries and images (the same
cleanup as **Delete task**). Each deletion also writes the same audit row and
publishes the same live `task.deleted` notification as **Delete task**; linked
issues receive `issue.task_deleted` and have their status re-derived, and a
deleted bake-off contender notifies its remaining rivals. Cleanup runs in
bounded batches. Artifacts are kept. Queued and active tasks are never deleted;
a terminal task is kept while a non-terminal task depends on it, while it has an
unfinished subtask or follow-up, or while any run's worktree directory still
exists (the retained task, path and branch are logged so **Clean up** remains
available). Before a retained task's runs disappear, retention snapshots their
Claude session ids. It records every deletion audit in a committed batch first,
then applies the same conservative scratchpad cleanup and timeline audit
described in [Projects](/docs/user/concepts/projects.md), skipping cleanup once its context is
cancelled. A project that opted out is never cleaned.

## Trimming tool output

The tool output trim keeps the tasks and cuts their bulk instead: command
output and the files agents read are most of the stored conversation text,
and nothing reads them back once a task has finished. It is off by default.
With `[storage] trim_tool_output_days = 60` (or the same value set live in
Settings → Server, which asks first when it turns on or shortens), a pass
runs at boot, right after a live change, and every 24 h, after retention.
Each tool result over 4 KB of a `done`/`failed`/`stopped` task that finished
before the cutoff keeps its first and last kilobyte around a line such as
`[… 186 KB trimmed …]`, and the conversation shows a **Trimmed** tag and a
note on it. The task, its other messages, costs in Insights, timeline,
learnings and issue links stay; the task's timeline gets a
`task.output_trimmed` row with the count and bytes. A task that runs again is
trimmed again once its new finish is old enough. The cut text leaves search:
the pass rewrites the search rows with the messages, in pieces of at most 32
results or 1 MiB, pausing after each piece for at least as long as it held
the database, then merges the message search index in bounded steps so the
replaced terms leave it too. SQLite
reuses the freed pages, so the database file stops growing for a while rather
than shrinking; when a large share of the file is free pages, `delta-agent db
compact` with the server stopped gives the space back to the disk (see
[Compacting the database](/docs/user/guides/operations.md#compacting-the-database)). Backups taken before a
pass keep the whole output, and are the only undo.

## A second instance

Several servers can run side by side when each has its own config file, data
directory, port and runtime: a terminal host in its own data directory, or a
herdr session of its own. They share nothing but the binary and the
agent CLIs' own logins (`~/.claude`, `~/.codex`, …):

```toml
# ~/.config/delta-agent-2/config.toml
[server]
addr = "127.0.0.1:8790"

[runtime]
backend = "direct"         # its own terminal host, in data_dir below

# or, with backend = "herdr", a headless herdr server and socket of its own:
# [herdr]
# session = "delta-agent-2"

[storage]
data_dir = "~/.local/share/delta-agent-2"   # db, worktrees, backups, log, pid
```

```bash
DELTA_AGENT_CONFIG=~/.config/delta-agent-2/config.toml scripts/server.sh start
DELTA_AGENT_CONFIG=~/.config/delta-agent-2/config.toml scripts/server.sh status
./bin/delta-agent doctor --config ~/.config/delta-agent-2/config.toml
# or as a login service of its own, delta-agent-2.service (local.delta-agent-2):
delta-agent service install --config ~/.config/delta-agent-2/config.toml --name delta-agent-2
```

Write the config file before the first start: a missing file is created with
the defaults, which point at the first instance's database and herdr session.
`serve` locks `<db>.lock` and the effective runtime's lock
(`$XDG_CACHE_HOME/platform/herdr-<session>.lock`, or
`<host socket>.server.lock` under the direct backend) and exits when either is
already held, because reconcile closes every `task-*` workspace in its runtime
that its own database does not own. Attach to the second herdr session with
`herdr --session delta-agent-2`. Keep the two instances on different projects:
both export `.delta-agent-artifacts/` into the working directory.
