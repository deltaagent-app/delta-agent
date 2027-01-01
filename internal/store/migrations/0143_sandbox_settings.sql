-- What a project adds to the sandbox recipes of its runs, as JSON
-- (model.SandboxSettings): hosts, a CPU and a memory limit, and whether its
-- containers have a network of their own. '' follows the server.
ALTER TABLE project ADD COLUMN sandbox_settings TEXT NOT NULL DEFAULT '';

-- What one task changes for its own runs (model.TaskSandbox), '' for nothing.
ALTER TABLE task ADD COLUMN sandbox_settings TEXT NOT NULL DEFAULT '';
