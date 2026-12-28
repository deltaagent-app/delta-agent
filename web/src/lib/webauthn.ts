/*
 * Passkeys (WebAuthn) in the browser. The server sends options in
 * the WebAuthn Level 3 JSON forms (PublicKeyCredentialCreationOptionsJSON,
 * PublicKeyCredentialRequestOptionsJSON: every binary field base64url without
 * padding) and wants the credential's toJSON() back. A browser with the JSON
 * helpers (PublicKeyCredential.parse…FromJSON, credential.toJSON) does the
 * conversion itself; any other gets the same conversion by hand. The PRF
 * extension (what an admin's passkey opens the secrets key with) is
 * always converted by hand: browsers' helpers differ on it.
 *
 * This module has no imports, so scripts/webauthn.test.mjs runs it under
 * Node; lib/passkeys.ts words its errors for people.
 */

/** Whether this page can use passkeys at all. */
export type PasskeySupport = "ok" | "insecure" | "unsupported";

/**
 * ok: a secure context (https or localhost) with the WebAuthn API.
 * insecure: plain http to anything but localhost, where browsers hide it.
 * unsupported: a browser without it.
 */
export function passkeySupport(): PasskeySupport {
  if (typeof window === "undefined") return "unsupported";
  if (!window.isSecureContext) return "insecure";
  if (typeof window.PublicKeyCredential !== "function") return "unsupported";
  if (typeof navigator === "undefined" || !navigator.credentials) return "unsupported";
  return "ok";
}

/* ── base64url ──────────────────────────────────────────────────────────── */

/** Bytes as base64url without padding, the encoding of every WebAuthn JSON field. */
export function base64urlEncode(data: ArrayBuffer | ArrayBufferView): string {
  const bytes =
    data instanceof ArrayBuffer ? new Uint8Array(data) : new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
  let binary = "";
  // In slices: a spread of a large array overflows the call stack.
  for (let start = 0; start < bytes.length; start += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(start, start + 0x8000));
  }
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/**
 * base64url (with or without padding; standard base64 is read too) as
 * bytes. Throws a TypeError for anything else.
 */
export function base64urlDecode(value: string): ArrayBuffer {
  if (typeof value !== "string" || !/^[A-Za-z0-9+/_-]*={0,2}$/.test(value)) {
    throw new TypeError("not base64url");
  }
  const base64 = value.replace(/=+$/, "").replace(/-/g, "+").replace(/_/g, "/");
  if (base64.length % 4 === 1) throw new TypeError("not base64url");
  const padded = base64 + "===".slice((base64.length + 3) % 4);
  const binary = atob(padded);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index++) bytes[index] = binary.charCodeAt(index);
  return bytes.buffer;
}

/* ── Errors ─────────────────────────────────────────────────────────────── */

/**
 * cancelled: the person closed the prompt, it timed out, or no passkey of
 * theirs fits (browsers say the same NotAllowedError for all three).
 * exists: this authenticator already holds a passkey for the account.
 * security: the address cannot hold passkeys (an IP address, another host).
 * insecure / unsupported: see passkeySupport. failed: anything else.
 */
export type PasskeyErrorKind = "cancelled" | "exists" | "security" | "insecure" | "unsupported" | "failed";

/** A passkey ceremony that did not finish, by what a person can do about it. */
export class PasskeyError extends Error {
  readonly kind: PasskeyErrorKind;

  constructor(kind: PasskeyErrorKind, message: string) {
    super(message);
    this.name = "PasskeyError";
    this.kind = kind;
  }
}

/** A browser's WebAuthn failure as a PasskeyError. */
export function asPasskeyError(error: unknown): PasskeyError {
  if (error instanceof PasskeyError) return error;
  const name = (error as { name?: unknown } | null)?.name;
  const message = error instanceof Error ? error.message : String(error);
  switch (name) {
    case "NotAllowedError":
    case "AbortError":
      return new PasskeyError("cancelled", message);
    case "InvalidStateError":
      return new PasskeyError("exists", message);
    case "SecurityError":
      return new PasskeyError("security", message);
    case "NotSupportedError":
      return new PasskeyError("unsupported", message);
    default:
      return new PasskeyError("failed", message);
  }
}

function requireSupport(): void {
  const support = passkeySupport();
  if (support !== "ok") throw new PasskeyError(support, `passkeys: ${support}`);
}

/* ── Options: JSON → what navigator.credentials takes ───────────────────── */

type JsonObject = Record<string, unknown>;

function asObject(value: unknown): JsonObject {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as JsonObject) : {};
}

/** A copy without null members (Go writes an empty list as null), nested objects included. */
function withoutNulls(object: JsonObject): JsonObject {
  const out: JsonObject = {};
  for (const [key, value] of Object.entries(object)) {
    if (value === null || value === undefined) continue;
    out[key] = value && typeof value === "object" && !Array.isArray(value) ? withoutNulls(value as JsonObject) : value;
  }
  return out;
}

/**
 * The options themselves, ready for the browser. A server that wraps them
 * the way navigator.credentials does ({publicKey: …}) is read too; a null
 * member (an empty list from Go) and a zero timeout count as left out, as
 * the browser's own parser refuses a null list.
 */
export function unwrapOptions(options: unknown): JsonObject {
  const object = asObject(options);
  const inner = object.publicKey;
  const json = withoutNulls(inner && typeof inner === "object" && !Array.isArray(inner) ? (inner as JsonObject) : object);
  if (json.timeout === 0) delete json.timeout;
  return json;
}

function descriptorsFromJSON(list: unknown): PublicKeyCredentialDescriptor[] | undefined {
  if (!Array.isArray(list)) return undefined;
  return list.map((entry) => {
    const descriptor = asObject(entry);
    return {
      ...descriptor,
      type: (descriptor.type as PublicKeyCredentialType | undefined) ?? "public-key",
      id: base64urlDecode(String(descriptor.id ?? "")),
    } as PublicKeyCredentialDescriptor;
  });
}

function prfValuesFromJSON(value: unknown): JsonObject {
  const values = asObject(value);
  const out: JsonObject = {};
  for (const name of ["first", "second"]) {
    if (typeof values[name] === "string") out[name] = base64urlDecode(values[name]);
  }
  return out;
}

/** The options' extensions, with the inputs of the PRF extension as bytes. */
function extensionsFromJSON(json: JsonObject): JsonObject | undefined {
  if (!json.extensions) return undefined;
  const extensions = { ...asObject(json.extensions) };
  if (!extensions.prf) return extensions;
  const asked = asObject(extensions.prf);
  const prf: JsonObject = {};
  if (asked.eval) prf.eval = prfValuesFromJSON(asked.eval);
  if (asked.evalByCredential) {
    prf.evalByCredential = Object.fromEntries(
      Object.entries(asObject(asked.evalByCredential)).map(([id, value]) => [id, prfValuesFromJSON(value)]),
    );
  }
  return { ...extensions, prf };
}

/** Creation options from their JSON form, by hand (no parseCreationOptionsFromJSON). */
export function creationOptionsFromJSON(options: unknown): PublicKeyCredentialCreationOptions {
  const json = unwrapOptions(options);
  const user = asObject(json.user);
  const out: JsonObject = {
    ...json,
    challenge: base64urlDecode(String(json.challenge ?? "")),
    user: { ...user, id: base64urlDecode(String(user.id ?? "")) },
  };
  const exclude = descriptorsFromJSON(json.excludeCredentials);
  if (exclude) out.excludeCredentials = exclude;
  else delete out.excludeCredentials;
  const extensions = extensionsFromJSON(json);
  if (extensions) out.extensions = extensions;
  return out as unknown as PublicKeyCredentialCreationOptions;
}

/** Request options from their JSON form, by hand (no parseRequestOptionsFromJSON). */
export function requestOptionsFromJSON(options: unknown): PublicKeyCredentialRequestOptions {
  const json = unwrapOptions(options);
  const out: JsonObject = { ...json, challenge: base64urlDecode(String(json.challenge ?? "")) };
  const allow = descriptorsFromJSON(json.allowCredentials);
  if (allow) out.allowCredentials = allow;
  else delete out.allowCredentials;
  const extensions = extensionsFromJSON(json);
  if (extensions) out.extensions = extensions;
  return out as unknown as PublicKeyCredentialRequestOptions;
}

/** The JSON without the PRF extension, which the browser's own parser may refuse or drop. */
function withoutPRF(json: JsonObject): JsonObject {
  if (!asObject(json.extensions).prf) return json;
  const extensions = { ...asObject(json.extensions) };
  delete extensions.prf;
  return { ...json, extensions };
}

/** What the browser's parser made of json, with the PRF extension put back. */
function withPRF<T extends { extensions?: AuthenticationExtensionsClientInputs }>(parsed: T, json: JsonObject): T {
  const prf = extensionsFromJSON(json)?.prf;
  if (prf) parsed.extensions = { ...parsed.extensions, prf } as AuthenticationExtensionsClientInputs;
  return parsed;
}

function parseCreation(options: unknown): PublicKeyCredentialCreationOptions {
  const json = unwrapOptions(options);
  if (typeof PublicKeyCredential.parseCreationOptionsFromJSON === "function") {
    try {
      return withPRF(
        PublicKeyCredential.parseCreationOptionsFromJSON(
          withoutPRF(json) as unknown as PublicKeyCredentialCreationOptionsJSON,
        ),
        json,
      );
    } catch {
      // A field the browser's parser refuses: convert by hand instead.
    }
  }
  return creationOptionsFromJSON(json);
}

function parseRequest(options: unknown): PublicKeyCredentialRequestOptions {
  const json = unwrapOptions(options);
  if (typeof PublicKeyCredential.parseRequestOptionsFromJSON === "function") {
    try {
      return withPRF(
        PublicKeyCredential.parseRequestOptionsFromJSON(
          withoutPRF(json) as unknown as PublicKeyCredentialRequestOptionsJSON,
        ),
        json,
      );
    } catch {
      // As above.
    }
  }
  return requestOptionsFromJSON(json);
}

/* ── Credentials → the JSON the server reads ────────────────────────────── */

/** A new passkey as POST /api/me/passkeys takes it: the credential's toJSON(). */
export interface RegistrationCredentialJSON {
  id: string;
  rawId: string;
  type: string;
  response: {
    clientDataJSON: string;
    attestationObject: string;
    transports?: string[];
    [key: string]: unknown;
  };
  clientExtensionResults: JsonObject;
  authenticatorAttachment?: string;
}

/** A passkey's signature as POST /api/auth/passkey takes it. */
export interface AssertionCredentialJSON {
  id: string;
  rawId: string;
  type: string;
  response: {
    clientDataJSON: string;
    authenticatorData: string;
    signature: string;
    userHandle?: string;
  };
  clientExtensionResults: JsonObject;
  authenticatorAttachment?: string;
}

function isBytes(value: unknown): value is ArrayBuffer | ArrayBufferView {
  return value instanceof ArrayBuffer || ArrayBuffer.isView(value);
}

/** The extension results in the JSON form: what the PRF extension gave as base64url. */
function extensionResults(credential: PublicKeyCredential): JsonObject {
  let results: JsonObject;
  try {
    results = asObject(credential.getClientExtensionResults?.());
  } catch {
    return {};
  }
  if (!results.prf) return results;
  const given = asObject(results.prf);
  const values = asObject(given.results);
  const prf: JsonObject = {};
  if (typeof given.enabled === "boolean") prf.enabled = given.enabled;
  if (isBytes(values.first)) prf.results = { first: base64urlEncode(values.first) };
  return { ...results, prf };
}

/** A credential's own toJSON(), when the browser has one that gives the expected shape. */
function nativeJSON(credential: PublicKeyCredential, fields: readonly string[]): JsonObject | null {
  if (typeof credential.toJSON !== "function") return null;
  try {
    const json = asObject(credential.toJSON());
    const response = asObject(json.response);
    if (typeof json.id !== "string" || typeof json.rawId !== "string") return null;
    if (!fields.every((field) => typeof response[field] === "string")) return null;
    const results = { ...asObject(json.clientExtensionResults) };
    delete results.prf;
    const { prf } = extensionResults(credential);
    json.clientExtensionResults = prf ? { ...results, prf } : results;
    return json;
  } catch {
    // Some password-manager extensions replace the credential with an object
    // whose toJSON throws: encode it by hand.
    return null;
  }
}

/** A created credential in the JSON form, by hand where the browser has no toJSON. */
export function registrationJSON(credential: PublicKeyCredential): RegistrationCredentialJSON {
  const native = nativeJSON(credential, ["clientDataJSON", "attestationObject"]);
  if (native) return native as unknown as RegistrationCredentialJSON;
  const response = credential.response as AuthenticatorAttestationResponse;
  let transports: string[] | undefined;
  try {
    transports = typeof response.getTransports === "function" ? response.getTransports() : undefined;
  } catch {
    transports = undefined;
  }
  return {
    id: credential.id,
    rawId: base64urlEncode(credential.rawId),
    type: credential.type,
    response: {
      clientDataJSON: base64urlEncode(response.clientDataJSON),
      attestationObject: base64urlEncode(response.attestationObject),
      ...(transports?.length ? { transports } : {}),
    },
    clientExtensionResults: extensionResults(credential),
    ...(credential.authenticatorAttachment ? { authenticatorAttachment: credential.authenticatorAttachment } : {}),
  };
}

/** An assertion in the JSON form, by hand where the browser has no toJSON. */
export function assertionJSON(credential: PublicKeyCredential): AssertionCredentialJSON {
  const native = nativeJSON(credential, ["clientDataJSON", "authenticatorData", "signature"]);
  if (native) return native as unknown as AssertionCredentialJSON;
  const response = credential.response as AuthenticatorAssertionResponse;
  return {
    id: credential.id,
    rawId: base64urlEncode(credential.rawId),
    type: credential.type,
    response: {
      clientDataJSON: base64urlEncode(response.clientDataJSON),
      authenticatorData: base64urlEncode(response.authenticatorData),
      signature: base64urlEncode(response.signature),
      ...(response.userHandle && response.userHandle.byteLength
        ? { userHandle: base64urlEncode(response.userHandle) }
        : {}),
    },
    clientExtensionResults: extensionResults(credential),
    ...(credential.authenticatorAttachment ? { authenticatorAttachment: credential.authenticatorAttachment } : {}),
  };
}

/* ── Ceremonies ─────────────────────────────────────────────────────────── */

/**
 * Asks the browser to create a passkey for the server's creation options and
 * returns it in the JSON form. Every failure is a PasskeyError.
 */
export async function createPasskey(options: unknown, signal?: AbortSignal): Promise<RegistrationCredentialJSON> {
  requireSupport();
  let credential: Credential | null;
  try {
    credential = await navigator.credentials.create({ publicKey: parseCreation(options), signal });
  } catch (error) {
    throw asPasskeyError(error);
  }
  if (!credential) throw new PasskeyError("cancelled", "no credential was created");
  return registrationJSON(credential as PublicKeyCredential);
}

/**
 * Asks the browser to sign the server's request options with a passkey and
 * returns the assertion in the JSON form. Every failure is a PasskeyError.
 */
export async function getPasskey(options: unknown, signal?: AbortSignal): Promise<AssertionCredentialJSON> {
  requireSupport();
  let credential: Credential | null;
  try {
    credential = await navigator.credentials.get({ publicKey: parseRequest(options), signal });
  } catch (error) {
    throw asPasskeyError(error);
  }
  if (!credential) throw new PasskeyError("cancelled", "no passkey was chosen");
  return assertionJSON(credential as PublicKeyCredential);
}
