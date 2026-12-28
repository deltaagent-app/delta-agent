-- How each run used its agent's context: its first and largest prompt, its
-- compactions and its cache rewrites (model.RunContext).
--
-- Additive, in-place upgrade: new columns on run with defaults that leave
-- every existing run without figures (context_calls 0), as a run of an agent
-- whose log does not report them stays. `platform doctor --fix-usage` counts
-- them for ended runs whose logs are still on this machine.
--
-- context_compacted holds the first compactions one by one as a JSON array
-- of {at, before_tokens, after_tokens, trigger}; '' when there were none.
ALTER TABLE run ADD COLUMN context_calls INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN context_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN context_start_cached INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN context_peak INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN context_compactions INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN context_compacted TEXT NOT NULL DEFAULT '';
ALTER TABLE run ADD COLUMN context_cache_rewrites INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN context_cache_rewrite_tokens INTEGER NOT NULL DEFAULT 0;
