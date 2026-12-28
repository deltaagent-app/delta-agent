// Unit tests for the passkey helpers (lib/webauthn.ts): base64url, the
// options the server sends in WebAuthn's JSON form, and the credential JSON
// it reads back (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import {
  asPasskeyError,
  assertionJSON,
  base64urlDecode,
  base64urlEncode,
  creationOptionsFromJSON,
  getPasskey,
  passkeySupport,
  registrationJSON,
  requestOptionsFromJSON,
  unwrapOptions,
} from "../src/lib/webauthn.ts";

const bytes = (...values) => new Uint8Array(values);
const text = (value) => new TextEncoder().encode(value);
const asBytes = (buffer) => [...new Uint8Array(buffer)];

test("base64urlEncode writes the URL alphabet without padding", () => {
  assert.equal(base64urlEncode(new ArrayBuffer(0)), "");
  assert.equal(base64urlEncode(text("hello")), "aGVsbG8");
  assert.equal(base64urlEncode(text("hell")), "aGVsbA");
  assert.equal(base64urlEncode(text("hel")), "aGVs");
  assert.equal(base64urlEncode(bytes(0xfb, 0xff)), "-_8");
  assert.equal(base64urlEncode(bytes(0xfb, 0xff).buffer), "-_8");
});

test("base64urlEncode reads only a view's own bytes", () => {
  const whole = bytes(1, 2, 0xfb, 0xff, 3);
  assert.equal(base64urlEncode(whole.subarray(2, 4)), "-_8");
  assert.equal(base64urlEncode(new DataView(whole.buffer, 2, 2)), "-_8");
});

test("base64urlDecode reads with or without padding, and standard base64", () => {
  assert.deepEqual(asBytes(base64urlDecode("")), []);
  assert.deepEqual(asBytes(base64urlDecode("-_8")), [0xfb, 0xff]);
  assert.deepEqual(asBytes(base64urlDecode("-_8=")), [0xfb, 0xff]);
  assert.deepEqual(asBytes(base64urlDecode("+/8=")), [0xfb, 0xff]);
  assert.equal(new TextDecoder().decode(base64urlDecode("aGVsbG8")), "hello");
  assert.equal(new TextDecoder().decode(base64urlDecode("aGVsbG8=")), "hello");
});

test("base64urlDecode refuses what is not base64url", () => {
  for (const bad of ["a", "abcde", "ab cd", "a@b", "ab=c", "abc==="]) {
    assert.throws(() => base64urlDecode(bad), TypeError, bad);
  }
});

test("base64url round-trips every length", () => {
  for (let length = 0; length < 70; length++) {
    const data = new Uint8Array(length);
    for (let index = 0; index < length; index++) data[index] = (index * 37 + length * 11) & 0xff;
    const encoded = base64urlEncode(data);
    assert.match(encoded, /^[A-Za-z0-9_-]*$/);
    assert.deepEqual(asBytes(base64urlDecode(encoded)), [...data]);
  }
});

test("base64urlEncode handles more bytes than one call can spread", () => {
  const data = new Uint8Array(200_000).map((_, index) => index & 0xff);
  assert.deepEqual(asBytes(base64urlDecode(base64urlEncode(data))), [...data]);
});

test("creation options: the challenge, user id and excluded passkeys become bytes", () => {
  const json = {
    rp: { id: "platform.example.com", name: "Platform" },
    user: { id: "dXNyX2FkYQ", name: "ada", displayName: "Ada" },
    challenge: "Y2hhbGxlbmdl",
    pubKeyCredParams: [{ type: "public-key", alg: -7 }],
    excludeCredentials: [{ id: "-_8", type: "public-key", transports: ["internal"] }],
    authenticatorSelection: { residentKey: "preferred", userVerification: "preferred" },
    attestation: "none",
    timeout: 300000,
  };
  const options = creationOptionsFromJSON(json);
  assert.equal(new TextDecoder().decode(options.challenge), "challenge");
  assert.equal(new TextDecoder().decode(options.user.id), "usr_ada");
  assert.equal(options.user.name, "ada");
  assert.equal(options.user.displayName, "Ada");
  assert.deepEqual(asBytes(options.excludeCredentials[0].id), [0xfb, 0xff]);
  assert.deepEqual(options.excludeCredentials[0].transports, ["internal"]);
  assert.equal(options.rp.id, "platform.example.com");
  assert.equal(options.attestation, "none");
  assert.deepEqual(options.pubKeyCredParams, [{ type: "public-key", alg: -7 }]);
  // The JSON it came from is left alone.
  assert.equal(json.challenge, "Y2hhbGxlbmdl");
});

test("request options: allowed passkeys become bytes, and none stays none", () => {
  const second = requestOptionsFromJSON({
    challenge: "Y2hhbGxlbmdl",
    rpId: "localhost",
    allowCredentials: [{ id: "AQID", type: "public-key" }],
    userVerification: "discouraged",
  });
  assert.equal(new TextDecoder().decode(second.challenge), "challenge");
  assert.deepEqual(asBytes(second.allowCredentials[0].id), [1, 2, 3]);
  assert.equal(second.userVerification, "discouraged");

  const passwordless = requestOptionsFromJSON({ challenge: "AA", userVerification: "required" });
  assert.equal("allowCredentials" in passwordless, false);
  assert.equal(passwordless.userVerification, "required");
});

test("an empty list Go wrote as null and a zero timeout count as left out", () => {
  const json = { challenge: "AA", allowCredentials: null, timeout: 0, extensions: null, userVerification: "required" };
  assert.deepEqual(unwrapOptions(json), { challenge: "AA", userVerification: "required" });
  const creation = creationOptionsFromJSON({
    challenge: "AA",
    user: { id: "AQ", name: "ada", displayName: "" },
    excludeCredentials: null,
    authenticatorSelection: { residentKey: "preferred", authenticatorAttachment: null },
  });
  assert.equal("excludeCredentials" in creation, false);
  assert.deepEqual(creation.authenticatorSelection, { residentKey: "preferred" });
});

test("options wrapped as {publicKey} are read too", () => {
  assert.deepEqual(unwrapOptions({ publicKey: { challenge: "AA" } }), { challenge: "AA" });
  assert.deepEqual(unwrapOptions({ challenge: "AA" }), { challenge: "AA" });
  assert.deepEqual(unwrapOptions(null), {});
  const options = requestOptionsFromJSON({ publicKey: { challenge: "AQID" } });
  assert.deepEqual(asBytes(options.challenge), [1, 2, 3]);
});

test("a created passkey is encoded by hand when the browser has no toJSON", () => {
  const credential = {
    id: "-_8",
    rawId: bytes(0xfb, 0xff).buffer,
    type: "public-key",
    authenticatorAttachment: "platform",
    response: {
      clientDataJSON: text("{}").buffer,
      attestationObject: bytes(1, 2, 3).buffer,
      getTransports: () => ["internal", "hybrid"],
    },
    getClientExtensionResults: () => ({ credProps: { rk: true } }),
  };
  assert.deepEqual(registrationJSON(credential), {
    id: "-_8",
    rawId: "-_8",
    type: "public-key",
    response: { clientDataJSON: "e30", attestationObject: "AQID", transports: ["internal", "hybrid"] },
    clientExtensionResults: { credProps: { rk: true } },
    authenticatorAttachment: "platform",
  });
});

test("a browser's own toJSON is used when it gives the expected shape", () => {
  const own = {
    id: "abc",
    rawId: "abc",
    type: "public-key",
    response: { clientDataJSON: "e30", authenticatorData: "AQ", signature: "Ag", userHandle: "Aw" },
    clientExtensionResults: {},
  };
  const credential = { toJSON: () => own };
  assert.deepEqual(assertionJSON(credential), own);
});

test("a toJSON that throws or is incomplete falls back to encoding by hand", () => {
  const response = {
    clientDataJSON: text("{}").buffer,
    authenticatorData: bytes(1).buffer,
    signature: bytes(2).buffer,
    userHandle: new ArrayBuffer(0),
  };
  const base = { id: "AQ", rawId: bytes(1).buffer, type: "public-key", response, authenticatorAttachment: null };
  const expected = {
    id: "AQ",
    rawId: "AQ",
    type: "public-key",
    response: { clientDataJSON: "e30", authenticatorData: "AQ", signature: "Ag" },
    clientExtensionResults: {},
  };
  const throwing = {
    ...base,
    toJSON: () => {
      throw new Error("extension");
    },
  };
  assert.deepEqual(assertionJSON(throwing), expected);
  assert.deepEqual(assertionJSON({ ...base, toJSON: () => ({ id: "AQ", rawId: "AQ", response: {} }) }), expected);
});

test("browser failures become passkey errors a person can act on", () => {
  const named = (name) => Object.assign(new Error(name), { name });
  assert.equal(asPasskeyError(named("NotAllowedError")).kind, "cancelled");
  assert.equal(asPasskeyError(named("AbortError")).kind, "cancelled");
  assert.equal(asPasskeyError(named("InvalidStateError")).kind, "exists");
  assert.equal(asPasskeyError(named("SecurityError")).kind, "security");
  assert.equal(asPasskeyError(named("NotSupportedError")).kind, "unsupported");
  assert.equal(asPasskeyError(new TypeError("boom")).kind, "failed");
  const error = asPasskeyError(named("NotAllowedError"));
  assert.equal(asPasskeyError(error), error);
});

test("without a browser, passkeys are unsupported", () => {
  assert.equal(passkeySupport(), "unsupported");
});

/* ── The PRF extension (what opens the secrets key) ─────────────────────── */

const prfInput = { first: base64urlEncode(bytes(1, 2, 3)) };

test("options: the PRF extension's inputs become bytes, other extensions stay", () => {
  const creation = creationOptionsFromJSON({
    user: { id: "dQ" },
    challenge: "Yw",
    extensions: { credProps: true, prf: { eval: prfInput } },
  });
  assert.equal(creation.extensions.credProps, true);
  assert.deepEqual(asBytes(creation.extensions.prf.eval.first), [1, 2, 3]);

  const request = requestOptionsFromJSON({
    challenge: "Yw",
    allowCredentials: [{ id: "-_8", type: "public-key" }],
    extensions: { prf: { evalByCredential: { "-_8": prfInput } } },
  });
  assert.equal(request.extensions.prf.eval, undefined);
  assert.deepEqual(asBytes(request.extensions.prf.evalByCredential["-_8"].first), [1, 2, 3]);
  assert.equal(requestOptionsFromJSON({ challenge: "Yw" }).extensions, undefined);
});

/** Runs get with a browser whose own JSON helpers do (or do not) know the PRF extension. */
async function getWithNative(options, credential, parse) {
  const saved = ["window", "navigator", "PublicKeyCredential"].map((name) => [
    name,
    Object.getOwnPropertyDescriptor(globalThis, name),
  ]);
  const set = (name, value) => Object.defineProperty(globalThis, name, { value, configurable: true, writable: true });
  let asked;
  const PublicKeyCredential = Object.assign(function () {}, { parseRequestOptionsFromJSON: parse });
  set("window", { isSecureContext: true, PublicKeyCredential });
  set("PublicKeyCredential", PublicKeyCredential);
  set("navigator", { credentials: { get: async (value) => ((asked = value.publicKey), credential) } });
  try {
    return { json: await getPasskey(options), asked };
  } finally {
    for (const [name, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  }
}

test("a browser's own JSON helpers never see the PRF extension, nor lose it", async () => {
  const secret = bytes(...Array.from({ length: 32 }, (_, index) => index));
  const credential = {
    id: "-_8",
    type: "public-key",
    rawId: bytes(0xfb, 0xff).buffer,
    response: {},
    getClientExtensionResults: () => ({ prf: { results: { first: secret.buffer } } }),
    // As a browser that leaves the extension's bytes as they are.
    toJSON: () => ({
      id: "-_8",
      rawId: "-_8",
      type: "public-key",
      response: { clientDataJSON: "e30", authenticatorData: "AA", signature: "AQ" },
      clientExtensionResults: { prf: { results: { first: {} } } },
    }),
  };
  let parsed;
  const { json, asked } = await getWithNative(
    { challenge: "Yw", extensions: { prf: { eval: prfInput } } },
    credential,
    (value) => {
      parsed = value;
      return { challenge: base64urlDecode(value.challenge) };
    },
  );
  assert.equal(parsed.extensions.prf, undefined);
  assert.deepEqual(asBytes(asked.extensions.prf.eval.first), [1, 2, 3]);
  assert.deepEqual(json.clientExtensionResults, { prf: { results: { first: base64urlEncode(secret) } } });
});

test("credentials: what the PRF extension gave is base64url, and only that", () => {
  const created = registrationJSON({
    id: "-_8",
    type: "public-key",
    rawId: bytes(0xfb, 0xff).buffer,
    response: { clientDataJSON: text("{}").buffer, attestationObject: bytes(1).buffer },
    getClientExtensionResults: () => ({ credProps: { rk: true }, prf: { enabled: true } }),
  });
  assert.deepEqual(created.clientExtensionResults, { credProps: { rk: true }, prf: { enabled: true } });

  const used = assertionJSON({
    id: "-_8",
    type: "public-key",
    rawId: bytes(0xfb, 0xff).buffer,
    response: {
      clientDataJSON: text("{}").buffer,
      authenticatorData: bytes(2).buffer,
      signature: bytes(3).buffer,
      userHandle: null,
    },
    getClientExtensionResults: () => ({ prf: { results: { first: bytes(9, 8).buffer } } }),
  });
  assert.deepEqual(used.clientExtensionResults, { prf: { results: { first: "CQg" } } });
});
