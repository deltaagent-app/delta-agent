-- Agent edits to tracked issue fields wait for the human.
--
-- Additive, in-place upgrade.
--
--   * issue.tracker_held is a JSON object from a tracked field name (title,
--     description, labels, priority) to a hash of the value an agent set it
--     to. While the field still holds that value the automatic tracker push
--     leaves it out; the human's explicit push (or accepting the issue from
--     triage) sends it and clears the entry. NULL when nothing is held.

ALTER TABLE issue ADD COLUMN tracker_held TEXT;
