/**
 * Whether a link in an agent's answer points at a place in the code, such as
 * "internal/app/run.go#L12" or "/home/me/app/run.go:12". Delta Agent has no
 * page for those, so the answer shows them as text instead of a link that
 * goes nowhere.
 */

/** Paths of Delta Agent itself that also end in a file's name. */
const OWN = /^\/(api|artifacts)\//;

/** The place as text, "path:line"; undefined for a link that goes somewhere. */
export function codeReference(href: unknown): string | undefined {
  if (typeof href !== "string" || !href) return undefined;
  if (/^(#|\?|\/\/|[a-z][a-z0-9+.-]*:)/i.test(href) || OWN.test(href)) return undefined;
  const [, path, from, to] = /^([^#?]*?)(?:#L(\d+)(?:C\d+)?(?:-L?(\d+)(?:C\d+)?)?)?$/i.exec(href) ?? [];
  if (!path) return undefined;
  const lines = from ? `:${from}${to ? `-${to}` : ""}` : "";
  // An absolute path without a file's name in it can be a page of Delta Agent.
  if (path.startsWith("/") && !lines && !/(\.\w+|:\d+(-\d+)?)$/.test(path)) return undefined;
  let plain = path;
  try {
    plain = decodeURI(path);
  } catch {
    // Not an encoded address: shown as it was written.
  }
  return plain + lines;
}
