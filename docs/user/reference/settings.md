# Settings and overrides

Delta Agent reads `~/.config/delta-agent/config.toml` (or the file given with
`--config PATH`). The [Configuration reference](/docs/configuration.md) lists
every table and key with its default, accepted values, description and whether
it applies live or needs a restart. `delta-agent config check` validates the
file, and `delta-agent config show --effective` shows the file with the
overrides Settings stored on top and where each value came from.

## Live settings

Most keys are read once at start-up. A few can also be changed from **Settings**
(or `PATCH /api/settings`) and apply at once, without a restart:

| Setting | config.toml key | Applies |
| --- | --- | --- |
| Subscriptions | `[agents] allowed` | to new tasks and the top bar's usage; tasks already created keep running |
| Other models | `[agents] other_models` | to the model menus of Claude Code and Codex and to automatic choice; tasks that already use such a model keep it |
| Modules | `[modules] enabled` | the rail and dialogs at once; to tasks created afterwards (see [Modules](/docs/user/concepts/modules.md#modules)) |
| Active runs, per repository | `[queue] max_concurrent`, `max_per_repo` | immediately; a raised limit admits queued tasks |
| Worktrees | `[git] worktrees` | to new tasks and fresh runs; existing worktrees stay reviewable and mergeable |
| Server alerts | `[ui] notifications` | from the next transition |
| Release check | `[updates] check` | turning it on checks once now, then at most daily while online (Settings → Updates) |
| Retention | `[storage] retention_days` | a pass runs at once when it turns on or shortens, then daily |
| Tool output trim | `[storage] trim_tool_output_days` | a pass runs at once when it turns on or changes, then daily |
| Runtime backend | `[runtime] backend` | at once, while no task is active or starting: herdr ↔ built-in terminal host |
| Webhook destinations | `[notifications]`, `[[notifications.webhooks]]` | from the next delivery |
| Quiet hours, public URL | `[notifications.quiet_hours]`, `[notifications] public_url` | from the next notification; held ones go out when quiet hours end |
| Desktop alerts | `[notifications.desktop]` | from the next herdr popup or in-tab alert |
| Sign-in requirement, single sign-on | `[auth] require`, `[auth.oidc]` | from the next sign-in (Settings → Sign-in) |

Your own choices are not in this table, because they hold for you alone:
notifications, agent schedules, and the
[subscriptions and models you prefer or block](/docs/user/concepts/usage-limits.md#subscriptions-and-models-you-prefer-or-block).

config.toml is never rewritten (its comments survive). A change is stored as an
override in the database, layered on top of the file, and validated with the
same rules as the file. Each row in Settings says whether its value comes from
`config.toml` or was changed there, and **Reset** drops the override so the file
value applies again. Setting a value back to the file's value drops the
override too. Destination URLs typed in Settings are write-only: only the host is
ever shown, and they are not exported. Every change is recorded as a
`settings.changed` timeline event (with no task) and listed under Runtime →
Recent changes.

Switch between them in **Settings → Runtime**; the server refuses
the switch while a task is active or starting, because that run's pane belongs
to the runtime it started in. Finish or stop those tasks, then switch. Panes of
tasks already in review stay in the old runtime, and Delta Agent no longer opens
their terminal there; retries and new tasks use the new one. The choice is
stored as a settings override on top of config.toml and is used for the first
client after a restart too; the server moves its instance lock to the new
runtime before it connects.

The server address, token, allowed hosts and origins, public URL and HTTPS
settings, the terminal host socket, the herdr session and the data directory
are read only at start-up: change them in config.toml (or with
`delta-agent config set TABLE.KEY=VALUE…`, which keeps the file's comments) and
restart the server. Settings marks them "restart to change".
Changing settings needs a sign-in; a trigger secret cannot reach these
endpoints.
