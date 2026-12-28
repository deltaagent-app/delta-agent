-- Permission modes.
--
-- Additive, in-place upgrade. A permission mode is a named level of autonomy
-- (cli, read_only, ask, edit, sandbox, full) that Platform maps onto each
-- agent CLI's own permission and sandbox flags at launch.
--
--   * project.permission_mode is the default for tasks people start, and
--     project.unattended_permission_mode the default for new schedules and
--     triggers, whose tasks nobody may be watching. 'cli' (the CLI's own
--     settings, which every task ran with until now) and 'sandbox' (never
--     asks, commands confined to the workspace without network).
--   * task.permission_mode is the mode the task resolved at creation. Tasks
--     created earlier ran with the CLI's own settings, so they read 'cli'.
--   * run.permission_mode is the mode one attempt launched with; NULL on runs
--     from before this migration.
--   * template.permission_mode and agent_profile.permission_mode are optional
--     defaults; NULL inherits.
--   * schedule.permission_mode and task_trigger.permission_mode store the
--     resolved mode, so each occurrence runs what the automation shows.
--     Existing automations keep running exactly as before ('cli'); only new
--     ones take the project's unattended default.

ALTER TABLE project ADD COLUMN permission_mode TEXT NOT NULL DEFAULT 'cli';
ALTER TABLE project ADD COLUMN unattended_permission_mode TEXT NOT NULL DEFAULT 'sandbox';
ALTER TABLE task ADD COLUMN permission_mode TEXT NOT NULL DEFAULT 'cli';
ALTER TABLE run ADD COLUMN permission_mode TEXT;
ALTER TABLE template ADD COLUMN permission_mode TEXT;
ALTER TABLE agent_profile ADD COLUMN permission_mode TEXT;
ALTER TABLE schedule ADD COLUMN permission_mode TEXT NOT NULL DEFAULT 'cli';
ALTER TABLE task_trigger ADD COLUMN permission_mode TEXT NOT NULL DEFAULT 'cli';
