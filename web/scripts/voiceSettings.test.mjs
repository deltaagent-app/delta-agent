import test from "node:test";
import assert from "node:assert/strict";
import {
  sameVoice,
  voiceDraftOf,
  voiceHost,
  voiceKeyNote,
  voicePatchOf,
  voiceTestOutcome,
  voiceTestTone,
} from "../src/lib/voiceSettings.ts";
import { createVoiceMock } from "../src/lib/mockVoice.ts";
import { destination } from "../src/lib/voice.ts";

const key = (over = {}) => ({
  set: false,
  other_endpoint: false,
  locked: false,
  unreadable: false,
  file: false,
  sends: "none",
  ...over,
});

test("a save sends the form trimmed, and an unchanged form is not dirty", () => {
  const saved = { transcribe_url: "https://stt.example.test/v1/audio/transcriptions", provider: "Example", model: "m1", language: "en" };
  const draft = voiceDraftOf(saved);
  assert.ok(sameVoice(voicePatchOf(draft), saved));
  const typed = { ...draft, transcribe_url: `  ${saved.transcribe_url} `, language: " EN " };
  assert.ok(sameVoice(voicePatchOf(typed), saved), "whitespace and case are not a change");
  assert.ok(!sameVoice(voicePatchOf({ ...draft, model: "m2" }), saved));
});

test("an endpoint is shown by its host, never its path or query", () => {
  assert.equal(voiceHost("https://stt.example.test:8443/v1/audio/transcriptions?api-version=1"), "stt.example.test:8443");
  assert.equal(voiceHost(""), "");
  assert.equal(voiceHost("not a url"), "");
});

test("the key note puts what stops dictation first", () => {
  assert.equal(voiceKeyNote(key({ set: true, locked: true, sends: "none" })), "locked");
  assert.equal(voiceKeyNote(key({ set: true, unreadable: true, file: true, sends: "file" })), "unreadable");
  assert.equal(voiceKeyNote(key({ set: true, other_endpoint: true, file: true, sends: "file" })), "otherEndpoint");
  assert.equal(voiceKeyNote(key({ set: true, sends: "sealed" })), "sealed");
  assert.equal(voiceKeyNote(key({ file: true, sends: "file" })), "file");
  assert.equal(voiceKeyNote(key()), "none");
});

test("a test result says what happened and how it lights", () => {
  const base = { ok: false, sent: true, reached: false, local: false, took_ms: 10 };
  const cases = [
    [{ ...base, ok: true, reached: true }, "ok", "true"],
    [{ ...base, reached: true, key_unchecked: true, error: "not checked" }, "keyUnchecked", "unknown"],
    [{ ...base, sent: false, error: "the key file cannot be read" }, "notSent", "false"],
    [{ ...base, reached: true, status: 401, error: "the endpoint answered 401" }, "refused", "false"],
    [{ ...base, error: "connection refused" }, "unreachable", "false"],
    [{ ...base, key_unchecked: true, error: "connection refused" }, "unreachable", "false"],
  ];
  for (const [result, outcome, tone] of cases) {
    assert.equal(voiceTestOutcome(result), outcome, JSON.stringify(result));
    assert.equal(voiceTestTone(outcome), tone);
  }
});

function mock({ offline = false } = {}) {
  const events = [];
  const voice = createVoiceMock({
    nowIso: () => "2026-01-01T00:00:00Z",
    emit: (type) => events.push(type),
    offline: () => offline,
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }),
  });
  return { voice, events };
}

test("the demo refuses a recording agreed to go somewhere else", () => {
  const { voice } = mock();
  const agreed = ({ provider, host, local }) => new URLSearchParams({ provider, host, local: String(local) });
  const before = agreed(voice.status());
  assert.equal(voice.refuse(before), null);
  voice.route("PATCH", "/api/admin/voice", { transcribe_url: "https://stt.example.test/v1/audio/transcriptions" });
  const refused = voice.refuse(before);
  assert.equal(refused.status, 409);
  assert.equal(refused.body.error.code, "voice_moved");
  assert.equal(voice.refuse(agreed(voice.status())), null);
  assert.equal(voice.refuse(new URLSearchParams()).body.error.code, "voice_moved");
});

test("the demo's endpoint changes live, and the composer's consent destination follows", () => {
  const { voice, events } = mock();
  const before = destination(voice.status());
  assert.equal(voice.status().local, true);

  const saved = voice.route("PATCH", "/api/admin/voice", {
    transcribe_url: "https://stt.example.test/v1/audio/transcriptions",
    provider: "Example Speech",
  });
  assert.equal(saved.status, 200);
  assert.equal(saved.body.endpoint.source, "override");
  assert.equal(saved.body.status.host, "stt.example.test");
  assert.equal(saved.body.status.local, false);
  assert.notEqual(destination(voice.status()), before, "a new destination asks for consent again");
  assert.deepEqual(events, ["settings.updated"]);

  const bad = voice.route("PATCH", "/api/admin/voice", { transcribe_url: "http://stt.example.test/x" });
  assert.equal(bad.status, 400, "plain http only for a loopback host");

  voice.reset();
  assert.equal(voice.route("GET", "/api/admin/voice", null).body.endpoint.source, "file");
  assert.equal(destination(voice.status()), before);
});

test("the demo's key is kept for the endpoint it was set for", () => {
  const { voice } = mock();
  voice.route("PATCH", "/api/admin/voice", { transcribe_url: "https://stt.example.test/v1/audio/transcriptions" });
  const refused = voice.route("POST", "/api/admin/voice/test", {});
  assert.equal(refused.body.ok, false);
  assert.equal(refused.body.status, 401);

  const set = voice.route("PUT", "/api/admin/voice/key", { key: "demo-key-123" });
  assert.equal(set.body.key.sends, "sealed");
  assert.equal(set.body.key.host, "stt.example.test");
  assert.ok(!JSON.stringify(set.body).includes("demo-key-123"), "the key never comes back");
  assert.equal(voice.route("POST", "/api/admin/voice/test", {}).body.ok, true);

  const moved = voice.route("PATCH", "/api/admin/voice", { transcribe_url: "https://other.example.test/v1/audio/transcriptions" });
  assert.equal(moved.body.key.other_endpoint, true);
  assert.equal(moved.body.key.sends, "none");
  assert.equal(voice.route("POST", "/api/admin/voice/test", {}).body.ok, false, "the old key does not go to the new host");

  assert.equal(voice.route("DELETE", "/api/admin/voice/key", null).body.key.set, false);
});

test("the demo refuses what the server refuses", () => {
  const { voice } = mock({ offline: true });
  voice.route("PATCH", "/api/admin/voice", { transcribe_url: "https://stt.example.test/v1/audio/transcriptions" });
  assert.equal(voice.status().available, false);
  assert.equal(voice.route("POST", "/api/admin/voice/test", {}).status, 409);

  voice.route("PATCH", "/api/admin/voice", { transcribe_url: "" });
  assert.equal(voice.status().enabled, false);
  assert.equal(voice.route("POST", "/api/admin/voice/test", {}).status, 409);
  assert.equal(voice.route("PUT", "/api/admin/voice/key", { key: "demo-key-123" }).status, 409);
  assert.equal(voice.route("PUT", "/api/admin/voice/key", { key: "two words" }).status, 400);
});
