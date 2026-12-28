-- Skill groups.
--
-- A skill may name one group (free text, e.g. "Artifacts"). The library and
-- the skill pickers show skills under collapsible group headings; an empty
-- group means "Ungrouped". The column is named group_name because GROUP is
-- an SQL keyword; the API field is "group".
--
-- The seeded platform skills get the groups their current seed carries, so a
-- built-in row an operator edited is grouped too. Additive and safe on an
-- existing database.

ALTER TABLE skill ADD COLUMN group_name TEXT NOT NULL DEFAULT '';

UPDATE skill SET group_name = 'Artifacts'
WHERE builtin_key = 'platform-artifacts' OR builtin_key LIKE 'artifact-%';

UPDATE skill SET group_name = 'Platform'
WHERE builtin_key LIKE 'platform-%' AND group_name = '';
