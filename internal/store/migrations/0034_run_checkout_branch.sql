-- Record the branch a shared-checkout run worked on.
--
-- A task without a worktree runs in the project checkout. When that checkout
-- had a branch other than the base checked out, the task's work lives on that
-- branch, and the human can merge it or open a pull request just like a
-- worktree task's branch. The column is empty for worktree runs, a detached
-- HEAD and older rows. Additive and safe on an existing database.

ALTER TABLE run ADD COLUMN checkout_branch TEXT;
