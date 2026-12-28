/*
 * How a run used its agent's context (Run.context), worded once for the run
 * panel, Insights and the bake-off comparison.
 */
import type { RunContext } from "./api";
import { formatList, formatNumber, formatShare, formatTokenCount } from "./format";
import { t } from "../i18n";

/** "24K, 78% cached": the first call's prompt and the part read from the cache. */
export function contextStart(c: RunContext): string {
  return t("runContext.start", {
    tokens: formatTokenCount(c.start_tokens),
    cached: formatShare(c.start_cached_tokens, c.start_tokens),
  });
}

/** "2 · 268K → 20K, 250K → 18K": the count, then each compaction listed. */
export function contextCompactions(c: RunContext): string {
  if (c.compactions === 0) return t("runContext.compactions.none");
  const listed = (c.compacted ?? []).map((cp) =>
    t("runContext.compaction", {
      before: formatTokenCount(cp.before_tokens),
      after: cp.after_tokens ? formatTokenCount(cp.after_tokens) : "?",
    }),
  );
  return listed.length === 0
    ? formatNumber(c.compactions)
    : t("runContext.compactions.listed", {
        count: c.compactions,
        list: formatList(listed),
        more: c.compactions - listed.length,
      });
}

/** "3 calls, 410K tokens", or "None". */
export function contextRewrites(c: RunContext): string {
  return c.cache_rewrites === 0
    ? t("runContext.rewrites.none")
    : t("runContext.rewrites.value", {
        count: c.cache_rewrites,
        tokens: formatTokenCount(c.cache_rewrite_tokens),
      });
}
