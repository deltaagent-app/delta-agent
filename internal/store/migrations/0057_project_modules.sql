-- Feature modules.
--
-- Additive, in-place upgrade. Platform's optional modules (issues, fleet,
-- library, artifacts, bake_offs, automations, connections, git_review,
-- insights) are switched on globally by config.toml's [modules] enabled or
-- its live settings override. project.modules holds one project's own
-- switches as a JSON object of module key to true (on here) or false (off
-- here); a module it leaves out follows the global set. Existing projects
-- get '{}', so an upgrade changes nothing.

ALTER TABLE project ADD COLUMN modules TEXT NOT NULL DEFAULT '{}';
