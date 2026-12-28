-- Named agents leave Work.
--
-- Additive: no table and no column goes, and no row is deleted. The step that
-- runs after this script (named_agents.go), in the same transaction, copies
-- what each named agent gave to the schedules and triggers that used it and
-- then archives every named agent. There is no state in between: an upgrade
-- that stops halfway rolls back whole and starts again.
--
--   * schedule.kept_settings and task_trigger.kept_settings hold those
--     settings as JSON (model.KeptSettings), as the agent had them: a model
--     family stays a family. NULL is a schedule or trigger without them.
--     profile_id is cleared, so nothing reads an agent at run time any more.
--   * paused_reason is why the upgrade switched a schedule or trigger off,
--     as a code: agent_archived, agent_missing or agent_other_project. Their
--     runs already failed on that agent. Switching it on again clears it.
--   * agent_profile.retired_at is when the upgrade archived the agent. NULL is
--     one a person had archived before.
--
-- Issues assigned to a named agent become unassigned, with an
-- issue.agent_unassigned event that names it. A project setup that still
-- waited for approval is closed, as it can no longer create an agent.
ALTER TABLE schedule ADD COLUMN kept_settings TEXT;
ALTER TABLE schedule ADD COLUMN paused_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_trigger ADD COLUMN kept_settings TEXT;
ALTER TABLE task_trigger ADD COLUMN paused_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_profile ADD COLUMN retired_at INTEGER;
