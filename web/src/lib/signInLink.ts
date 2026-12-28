/**
 * A sign-in link: `<url>/#token=<token>`. The server's first start and
 * `delta-agent token url` print one with a one-time code, `delta-agent token new`
 * one with the operator token. It rides in the fragment, which the browser
 * never sends to a server or proxy log. The panel takes it once, removes it
 * from the address bar and its history entry, and exchanges it for the
 * HttpOnly cookie.
 */

let taken: string | null | undefined;

/** Reads `token` from a fragment such as `#token=abc`; null without one. */
export function tokenFromHash(hash: string): string | null {
  const fragment = hash.startsWith("#") ? hash.slice(1) : hash;
  if (!fragment.includes("token=")) return null;
  const token = new URLSearchParams(fragment).get("token")?.trim();
  return token ? token : null;
}

/**
 * What was pasted into the token field: a whole sign-in link gives the token
 * or code in it, anything else is the token itself.
 */
export function tokenFromPaste(value: string): string {
  const text = value.trim();
  const hash = text.indexOf("#");
  return (hash >= 0 ? tokenFromHash(text.slice(hash)) : null) ?? text;
}

/**
 * The sign-in link's token, taken from the address bar on the first call and
 * the same on every later one (React's strict mode renders twice).
 */
export function takeSignInToken(): string | null {
  if (taken !== undefined) return taken;
  taken = null;
  if (typeof window === "undefined") return taken;
  taken = tokenFromHash(window.location.hash);
  if (taken) {
    const { pathname, search } = window.location;
    window.history.replaceState(window.history.state, "", `${pathname}${search}`);
  }
  return taken;
}
