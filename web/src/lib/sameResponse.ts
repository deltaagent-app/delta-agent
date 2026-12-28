import type { Message } from "./api";

/**
 * Structural equality for JSON API responses, so `useApi` does not replace
 * state (and re-render every consumer) when a refetch returned the same data.
 *
 * `generated_at` is stamped on every dashboard, waiting and insights response
 * even when nothing else changed; its top-level value says when the response
 * was generated, not that the data differs. Keep the previous stamp when the
 * rest is equal.
 */
export function sameResponse(a: unknown, b: unknown): boolean {
  return equal(a, b, true);
}

/**
 * Whether two copies of a message draw the same block: a refetch or a
 * resync hands back new objects for messages that did not change, and only
 * a changed one should parse its Markdown again. Compares what MessageBlock
 * reads; seq, run and time stay outside the block.
 */
export function sameMessage(a: Message, b: Message): boolean {
  if (a === b) return true;
  return (
    a.id === b.id &&
    a.content === b.content &&
    a.partial === b.partial &&
    a.kind === b.kind &&
    a.role === b.role &&
    a.tool_name === b.tool_name &&
    a.actor_name === b.actor_name &&
    equal(a.content_msg, b.content_msg, false)
  );
}

function equal(a: unknown, b: unknown, topLevel: boolean): boolean {
  if (Object.is(a, b)) return true;
  if (typeof a !== "object" || typeof b !== "object" || a === null || b === null) return false;

  if (a instanceof Date || b instanceof Date) {
    return a instanceof Date && b instanceof Date && a.getTime() === b.getTime();
  }
  if (a instanceof Map || b instanceof Map) {
    if (!(a instanceof Map) || !(b instanceof Map) || a.size !== b.size) return false;
    for (const [key, value] of a) {
      if (!b.has(key) || !equal(value, b.get(key), false)) return false;
    }
    return true;
  }
  if (a instanceof Set || b instanceof Set) {
    if (!(a instanceof Set) || !(b instanceof Set) || a.size !== b.size) return false;
    for (const value of a) if (!b.has(value)) return false;
    return true;
  }
  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
    for (let index = 0; index < a.length; index += 1) {
      if (!equal(a[index], b[index], false)) return false;
    }
    return true;
  }

  const left = a as Record<string, unknown>;
  const right = b as Record<string, unknown>;
  const keys = new Set([...Object.keys(left), ...Object.keys(right)]);
  for (const key of keys) {
    if (topLevel && key === "generated_at") continue;
    if (
      !Object.prototype.hasOwnProperty.call(left, key) ||
      !Object.prototype.hasOwnProperty.call(right, key)
    ) {
      return false;
    }
    if (!equal(left[key], right[key], false)) return false;
  }
  return true;
}
