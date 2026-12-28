-- Skill groups on learning proposals.
--
-- An agent's skill proposal may suggest the library group (skill.group_name)
-- the skill should be filed under. Accepting the proposal creates the skill in
-- that group unless the human picks another. Empty means "Ungrouped", and
-- memory proposals never carry one. Additive and safe on an existing database.

ALTER TABLE learning ADD COLUMN group_name TEXT NOT NULL DEFAULT '';
