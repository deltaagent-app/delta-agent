-- A project can have its new runs start from a sandbox recipe: what the run
-- sees of the disk, the hosts it reaches, the credentials it holds and its
-- limits, made from the permission mode, the project and the task. Off for
-- every project until an admin switches it on.
ALTER TABLE project ADD COLUMN sandbox INTEGER NOT NULL DEFAULT 0;

-- The recipe a run started with, as JSON (model.SandboxRecipe), and '' for a
-- run without one. It holds names only, never a secret value, token or path.
ALTER TABLE run ADD COLUMN sandbox TEXT NOT NULL DEFAULT '';
