-- Why a task runs on the subscription, model and effort it does, when Delta
-- Agent chose them (model.TaskChoice as JSON): the difficulty and reason
-- given, and the plan usage the choice rested on. NULL for every task whose
-- creator chose, or that took the defaults.
--
-- It records one moment and is never updated. A task that was moved to
-- another subscription, model or effort since keeps the row's value, and
-- reads skip it (store.decodeTaskChoice).
ALTER TABLE task ADD COLUMN choice TEXT;
