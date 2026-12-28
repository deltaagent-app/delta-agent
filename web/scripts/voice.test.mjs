import test from "node:test";
import assert from "node:assert/strict";
import {
  appendDictation,
  clock,
  destination,
  downsample,
  encodeWav,
  giveConsent,
  hasConsent,
} from "../src/lib/voice.ts";
import { pickVoice, speechChunks, speechText } from "../src/lib/readAloud.ts";

test("a 48 kHz recording becomes 16 kHz by averaging", () => {
  const input = Float32Array.from({ length: 12 }, (_, i) => i);
  assert.deepEqual(Array.from(downsample(input, 48_000)), [1, 4, 7, 10]);
  // 44.1 kHz does not divide evenly; the length still follows the rate.
  assert.equal(downsample(new Float32Array(44_100), 44_100).length, 16_000);
  assert.deepEqual(Array.from(downsample(Float32Array.of(0.5, -0.5), 16_000)), [0.5, -0.5]);
  assert.throws(() => downsample(new Float32Array(10), 8_000));
});

test("a recording is encoded as the WAV the server accepts", () => {
  const wav = encodeWav(Float32Array.of(0, 1, -1, 2, 0.5));
  const view = new DataView(wav.buffer);
  const text = (at, n) => String.fromCharCode(...wav.slice(at, at + n));
  assert.equal(text(0, 4), "RIFF");
  assert.equal(text(8, 8), "WAVEfmt ");
  assert.equal(view.getUint16(20, true), 1, "PCM");
  assert.equal(view.getUint16(22, true), 1, "mono");
  assert.equal(view.getUint32(24, true), 16_000);
  assert.equal(view.getUint16(34, true), 16, "16-bit");
  assert.equal(text(36, 4), "data");
  assert.equal(view.getUint32(40, true), 10);
  assert.equal(wav.length, 54);
  // Out-of-range samples clip instead of wrapping.
  assert.deepEqual(
    [0, 1, 2, 3, 4].map((i) => view.getInt16(44 + i * 2, true)),
    [0, 32767, -32768, 32767, 16383],
  );
});

test("dictated text joins the draft without losing it", () => {
  assert.equal(appendDictation("", "  Hello there. "), "Hello there.");
  assert.equal(appendDictation("Compare these", "by cost"), "Compare these by cost");
  assert.equal(appendDictation("Compare these  ", "by cost"), "Compare these by cost");
  assert.equal(appendDictation("- one\n", "two"), "- one\ntwo");
  assert.equal(appendDictation("Keep me", "   "), "Keep me");
});

test("the clock shows minutes and seconds", () => {
  assert.equal(clock(0), "0:00");
  assert.equal(clock(9.9), "0:09");
  assert.equal(clock(180), "3:00");
  assert.equal(clock(-1), "0:00");
});

test("consent holds for one destination only", () => {
  const items = new Map();
  const storage = { getItem: (k) => items.get(k) ?? null, setItem: (k, v) => items.set(k, v) };
  const local = { enabled: true, available: true, provider: "whisper.cpp", host: "127.0.0.1:8178", local: true, max_seconds: 180 };
  assert.equal(hasConsent(local, storage), false);
  giveConsent(local, storage);
  assert.equal(hasConsent(local, storage), true);
  // An admin who points dictation at a hosted API asks everyone again.
  const hosted = { ...local, provider: "Hosted speech", host: "speech.example.test", local: false };
  assert.notEqual(destination(hosted), destination(local));
  assert.equal(hasConsent(hosted, storage), false);
  assert.equal(hasConsent(local, null), false);
});

test("a reply is read as words, without markup, links or code", () => {
  const reply = [
    "## Two **venues**",
    "",
    "- The [library hall](https://example.test/hall) seats 40.",
    "- `Room B` is _cheaper_[^1].",
    "",
    "| Venue | Cost |",
    "| --- | --- |",
    "| Hall | 120 |",
    "",
    "```js",
    "book(hall)",
    "```",
    "> See https://example.test for times.",
  ].join("\n");
  const text = speechText(reply, "Code block");
  assert.equal(
    text,
    ["Two venues", "The library hall seats 40.", "Room B is cheaper.", "Venue, Cost", "Hall, 120", "Code block.", "See for times."].join("\n"),
  );
  assert.doesNotMatch(text, /https?:|\*|`|#|\|/);
});

test("long text is read in short utterances, split at sentences", () => {
  const sentence = "This sentence has exactly forty-six characters.";
  const chunks = speechChunks(Array(10).fill(sentence).join(" "), 100);
  assert.ok(chunks.every((chunk) => chunk.length <= 100), chunks.join("|"));
  assert.equal(chunks.join(" "), Array(10).fill(sentence).join(" "));
  assert.ok(chunks.every((chunk) => chunk.endsWith(".")));
  // A sentence longer than the limit is cut at a space.
  const long = speechChunks(`${"word ".repeat(60)}end.`, 50);
  assert.ok(long.length > 1 && long.every((chunk) => chunk.length <= 50));
  assert.deepEqual(speechChunks("  \n "), []);
});

test("only a voice of the device itself is picked", () => {
  const voices = [
    { name: "Google UK English", lang: "en-GB", localService: false, default: false },
    { name: "Daniel", lang: "en-GB", localService: true, default: false },
    { name: "Xander", lang: "nl-NL", localService: true, default: true },
  ];
  assert.equal(pickVoice(voices, "en-GB").name, "Daniel");
  assert.equal(pickVoice(voices, "en-US").name, "Daniel");
  assert.equal(pickVoice(voices, "nl").name, "Xander");
  assert.equal(pickVoice(voices, "fr-FR").name, "Xander", "the device's default when no voice speaks the language");
  assert.equal(pickVoice(voices.slice(0, 1), "en-GB"), null, "a network voice is never used");
});
