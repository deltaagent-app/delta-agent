-- text_hash fingerprints the title and description a proposal was filed
-- with, so the thread can tell that a recommendation was already filed,
-- even after the issue was edited in Work. Unlike digest it leaves out the
-- project, priority and labels: the same text filed into another project is
-- still the same recommendation. '' on rows filed before this migration;
-- their issue's current text stands in for it.
ALTER TABLE agent_proposal ADD COLUMN text_hash TEXT NOT NULL DEFAULT '';
