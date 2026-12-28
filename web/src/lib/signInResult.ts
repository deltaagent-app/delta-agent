import { t } from "../i18n";

/*
 * Single sign-on ends with the provider sending the browser back to a page
 * of this panel: on failure with `?sign_in_error=<code>`, after
 * linking an identity with `?sso_linked=1`. main.tsx takes both from the
 * address bar before the router reads it, so no page sees them and a reload
 * does not repeat them. The sign-in screen or Settings › Your account says
 * what happened, and anything else shows it as a toast.
 */

export interface SignInResult {
  /** The provider's or Platform's refusal, as a code. */
  error?: string;
  /** An identity was linked to the signed-in account. */
  linked?: boolean;
}

let taken: SignInResult | undefined;

/**
 * Reads the outcome from the address bar on the first call, removes it from
 * there and its history entry, and returns the same on every later call
 * (React's strict mode renders twice).
 */
export function takeSignInResult(): SignInResult {
  if (taken !== undefined) return taken;
  taken = {};
  if (typeof window === "undefined") return taken;
  const url = new URL(window.location.href);
  const error = url.searchParams.get("sign_in_error");
  const linked = url.searchParams.get("sso_linked");
  if (error === null && linked === null) return taken;
  url.searchParams.delete("sign_in_error");
  url.searchParams.delete("sso_linked");
  window.history.replaceState(window.history.state, "", `${url.pathname}${url.search}${url.hash}`);
  taken = {
    ...(error ? { error: error.trim().slice(0, 64) } : {}),
    ...(linked === "1" ? { linked: true } : {}),
  };
  return taken;
}

/** The outcome not yet shown, if any. */
export function pendingSignInResult(): SignInResult {
  return taken ?? {};
}

/** Marks the outcome shown, so no other place repeats it. */
export function clearSignInResult(): void {
  taken = {};
}

/** A sign_in_error code in words a person can act on. */
export function signInErrorText(code: string): string {
  switch (code) {
    case "oidc_denied":
      return t("signIn.error.oidcDenied");
    case "oidc_expired":
      return t("signIn.error.oidcExpired");
    case "oidc_failed":
      return t("signIn.error.oidcFailed");
    case "oidc_not_allowed":
      return t("signIn.error.oidcNotAllowed");
    case "oidc_no_account":
      return t("signIn.error.oidcNoAccount");
    case "oidc_disabled":
      return t("signIn.error.oidcDisabled");
    case "oidc_linked_elsewhere":
      return t("signIn.error.oidcLinkedElsewhere");
    case "secrets_locked":
      return t("signIn.error.secretsLocked");
    default:
      return t("signIn.error.unknown", { code });
  }
}

/**
 * The path single sign-on returns to: this page, without the outcome of an
 * earlier attempt. The fragment stays behind: the server appends its own
 * query to the path.
 */
export function returnPath(): string {
  if (typeof window === "undefined") return "/";
  const url = new URL(window.location.href);
  url.searchParams.delete("sign_in_error");
  url.searchParams.delete("sso_linked");
  return `${url.pathname}${url.search}` || "/";
}
