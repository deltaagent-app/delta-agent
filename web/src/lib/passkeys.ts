import { t } from "../i18n";
import {
  addMyPasskey,
  errorMessage,
  finishPasskeySignIn,
  isMockMode,
  finishSecretsKeyPasskey,
  myPasskeyOptions,
  passkeySignInOptions,
  secretsKeyPasskeyOptions,
  type Passkey,
  type PasskeyChallenge,
  type SecretsKeyStatus,
  type User,
} from "./api";
import { createPasskey, getPasskey, PasskeyError, passkeySupport, type PasskeySupport } from "./webauthn";

/*
 * The passkey flows the panel runs: ask the server for a
 * challenge, let the browser create or use a passkey, and hand the result
 * back. The demo has no authenticator, so there the browser step is skipped
 * and the mock accepts any credential.
 */

/** Whether this tab can use passkeys; the demo acts as a browser that can. */
export function browserPasskeySupport(): PasskeySupport {
  return isMockMode() ? "ok" : passkeySupport();
}

const DEMO_CREDENTIAL = {
  id: "ZGVtbw",
  rawId: "ZGVtbw",
  type: "public-key",
  response: { clientDataJSON: "e30", attestationObject: "o2NmbXRkbm9uZQ", authenticatorData: "AA", signature: "AA" },
  clientExtensionResults: {},
};

/**
 * Adds a passkey on this device to the signed-in account. An admin's passkey
 * that can open the secrets key mostly gives what opens it only when it is
 * used (confirm_key): onConfirm runs, and the browser asks for it once more.
 * Closing that second prompt keeps the passkey; its next sign-in lets it
 * open the key.
 */
export async function addPasskey(name: string, onConfirm?: () => void): Promise<Passkey> {
  const { flow, options } = await myPasskeyOptions();
  const credential = isMockMode() ? DEMO_CREDENTIAL : await createPasskey(options);
  const { confirm_key: confirm, ...passkey } = await addMyPasskey({ flow, name, credential });
  if (!confirm) return passkey;
  onConfirm?.();
  try {
    await openKeyWithPasskey(passkey.id);
    return { ...passkey, opens_key: true };
  } catch {
    return passkey;
  }
}

/**
 * Opens the locked secrets key with one of the account's passkeys, or, with
 * the key open, lets the passkey with this id open it from now on.
 */
export async function openKeyWithPasskey(passkey?: string): Promise<SecretsKeyStatus> {
  const { flow, options } = await secretsKeyPasskeyOptions(passkey);
  const credential = isMockMode() ? DEMO_CREDENTIAL : await getPasskey(options);
  return finishSecretsKeyPasskey(flow, credential);
}

/** Signs in with any passkey this site holds, without a username. */
export async function signInWithPasskey(): Promise<{ user: User }> {
  const { flow, options } = await passkeySignInOptions();
  const credential = isMockMode() ? DEMO_CREDENTIAL : await getPasskey(options);
  return finishPasskeySignIn(flow, credential);
}

/** The second step after a right password: one of the account's passkeys. */
export async function confirmWithPasskey(challenge: PasskeyChallenge): Promise<{ user: User }> {
  const credential = isMockMode() ? DEMO_CREDENTIAL : await getPasskey(challenge.options);
  return finishPasskeySignIn(challenge.flow, credential);
}

/** A failed passkey step in plain words; an API error keeps its own. */
export function passkeyErrorMessage(error: unknown): string {
  if (!(error instanceof PasskeyError)) return errorMessage(error);
  switch (error.kind) {
    case "cancelled":
      return t("passkeys.error.cancelled");
    case "exists":
      return t("passkeys.error.exists");
    case "security":
      return t("passkeys.error.security");
    case "insecure":
      return t("passkeys.error.insecure");
    case "unsupported":
      return t("passkeys.error.unsupported");
    default:
      return t("passkeys.error.failed", { detail: error.message });
  }
}

/** True when the person closed the passkey prompt (or it timed out). */
export function passkeyCancelled(error: unknown): boolean {
  return error instanceof PasskeyError && error.kind === "cancelled";
}

function browserName(agent: string): string | null {
  if (/Edg\//.test(agent)) return "Edge";
  if (/OPR\/|Opera/.test(agent)) return "Opera";
  if (/Firefox\/|FxiOS/.test(agent)) return "Firefox";
  if (/Chrome\/|CriOS/.test(agent)) return "Chrome";
  if (/Safari\//.test(agent)) return "Safari";
  return null;
}

function systemName(agent: string): string | null {
  if (/iPhone/.test(agent)) return "iPhone";
  if (/iPad/.test(agent)) return "iPad";
  if (/Android/.test(agent)) return "Android";
  if (/CrOS/.test(agent)) return "ChromeOS";
  if (/Windows/.test(agent)) return "Windows";
  if (/Mac OS X|Macintosh/.test(agent)) return "macOS";
  if (/Linux/.test(agent)) return "Linux";
  return null;
}

/** A name for a passkey made on this device: "Firefox on Linux". */
export function defaultPasskeyName(): string {
  const agent = typeof navigator === "undefined" ? "" : navigator.userAgent;
  const browser = browserName(agent);
  const system = systemName(agent);
  if (browser && system) return t("passkeys.defaultName", { browser, system });
  return browser ?? system ?? t("passkeys.defaultNameUnknown");
}
