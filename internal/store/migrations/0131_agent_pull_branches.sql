-- An agent of Agent mode may fast-forward the branch of a project's main
-- checkout (pull_branch) without asking. A setting of its own beside
-- push_branches, off for every agent: only its owner switches it on, and each
-- person for the built-in one. On a shared agent it holds for the owner alone.
ALTER TABLE thread_agent ADD COLUMN pull_branches INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_builtin ADD COLUMN pull_branches INTEGER NOT NULL DEFAULT 0;
