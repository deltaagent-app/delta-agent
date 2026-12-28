/**
 * Dictation for the Agent chat. The browser records into memory; when the
 * person stops, the recording goes to Delta Agent, which passes it to the
 * speech-to-text endpoint an admin configured ([voice] in config.toml) and
 * returns the text for the composer. Nothing is stored on either side, and
 * nothing reaches the Agent until the person sends their message.
 */
import type { VoiceDestination, VoiceStatus } from "./api";

/** The rate the server accepts: 16 kHz mono 16-bit PCM WAV. */
export const VOICE_RATE = 16_000;

/**
 * Averages input down to `to` samples a second. Each output sample is the
 * mean of the input samples it covers, which filters out what 16 kHz cannot
 * hold well enough for speech.
 */
export function downsample(input: Float32Array, from: number, to = VOICE_RATE): Float32Array {
  if (from === to) return input.slice();
  if (from < to) throw new Error(`cannot raise ${from} Hz to ${to} Hz`);
  const ratio = from / to;
  const out = new Float32Array(Math.floor(input.length / ratio));
  for (let i = 0; i < out.length; i++) {
    const start = Math.floor(i * ratio);
    const end = Math.min(input.length, Math.floor((i + 1) * ratio));
    let sum = 0;
    for (let j = start; j < end; j++) sum += input[j];
    out[i] = end > start ? sum / (end - start) : 0;
  }
  return out;
}

/** Encodes samples (-1…1) as mono 16-bit PCM WAV. */
export function encodeWav(samples: Float32Array, rate = VOICE_RATE): Uint8Array<ArrayBuffer> {
  const bytes = new Uint8Array(44 + samples.length * 2);
  const view = new DataView(bytes.buffer);
  const ascii = (at: number, text: string) => {
    for (let i = 0; i < text.length; i++) bytes[at + i] = text.charCodeAt(i);
  };
  ascii(0, "RIFF");
  view.setUint32(4, 36 + samples.length * 2, true);
  ascii(8, "WAVE");
  ascii(12, "fmt ");
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true); // PCM
  view.setUint16(22, 1, true); // mono
  view.setUint32(24, rate, true);
  view.setUint32(28, rate * 2, true);
  view.setUint16(32, 2, true);
  view.setUint16(34, 16, true);
  ascii(36, "data");
  view.setUint32(40, samples.length * 2, true);
  for (let i = 0; i < samples.length; i++) {
    const s = Math.max(-1, Math.min(1, samples[i]));
    view.setInt16(44 + i * 2, s < 0 ? s * 0x8000 : s * 0x7fff, true);
  }
  return bytes;
}

/** Adds dictated text to a draft: after a space, or on its own line after a list or a blank line. */
export function appendDictation(draft: string, text: string): string {
  const words = text.trim();
  if (!words) return draft;
  if (!draft.trim()) return words;
  if (/\n\s*$/.test(draft)) return `${draft.replace(/[ \t]+$/, "")}${words}`;
  return `${draft.replace(/\s+$/, "")} ${words}`;
}

/** "m:ss" for a recording's length. */
export function clock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

// Consent -------------------------------------------------------------------

const CONSENT_KEY = "delta-agent.voice.consent";

/**
 * What a person agreed to: this destination. Another one asks again, so an
 * admin who changes the endpoint under Settings › Server (live, no restart)
 * makes every browser ask before the next recording goes to it. The server
 * compares the same three fields with each recording (409 voice_moved), for a
 * change this browser has not heard of.
 */
export function destination(status: VoiceDestination): string {
  return JSON.stringify([status.provider ?? "", status.host ?? "", status.local]);
}

function store(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

/** Whether this browser was told where audio goes and agreed. */
export function hasConsent(status: VoiceStatus, storage = store()): boolean {
  return storage?.getItem(CONSENT_KEY) === destination(status);
}

export function giveConsent(status: VoiceStatus, storage = store()): void {
  storage?.setItem(CONSENT_KEY, destination(status));
}

// Recording -----------------------------------------------------------------

/** Why the microphone cannot be used here, before asking for it. */
export type MicProblem = "insecure" | "unsupported";

export function micProblem(): MicProblem | null {
  if (typeof window === "undefined") return "unsupported";
  if (!window.isSecureContext) return "insecure";
  if (!navigator.mediaDevices?.getUserMedia || typeof AudioContext === "undefined") return "unsupported";
  if (!("audioWorklet" in AudioContext.prototype)) return "unsupported";
  return null;
}

/** Level bands the dictation button draws: five, low to high, each 0–1. */
export interface Levels {
  volume: number;
  bands: number[];
}

export const SILENT: Levels = { volume: 0, bands: [0, 0, 0, 0, 0] };

/** A recording in progress. */
export interface Recording {
  /** Ends the recording and returns it as WAV. */
  finish: () => Uint8Array<ArrayBuffer>;
  /** Ends the recording and drops what it holds. */
  discard: () => void;
}

// The capture worklet copies 2048-sample batches to the page.
const CAPTURE = `registerProcessor("delta-agent-capture", class extends AudioWorkletProcessor {
  constructor() { super(); this.buf = new Float32Array(2048); this.n = 0; }
  process(inputs) {
    const ch = inputs[0] && inputs[0][0];
    if (!ch) return true;
    for (let i = 0; i < ch.length; i++) {
      this.buf[this.n++] = ch[i];
      if (this.n === this.buf.length) { this.port.postMessage(this.buf); this.buf = new Float32Array(2048); this.n = 0; }
    }
    return true;
  }
});`;

/**
 * Creates the audio context. Call it in the click that starts recording:
 * Safari only lets a context run that was made in a person's gesture.
 */
export function audioContext(): AudioContext {
  const context = new AudioContext();
  void context.resume().catch(() => undefined);
  return context;
}

/**
 * Asks for the microphone and records until finished or discarded. The
 * stream, the context and every buffer are released when it ends.
 */
export async function record(context: AudioContext, onLevels: (levels: Levels) => void): Promise<Recording> {
  let stream: MediaStream | null = null;
  let url = "";
  try {
    stream = await navigator.mediaDevices.getUserMedia({
      audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true },
    });
    url = URL.createObjectURL(new Blob([CAPTURE], { type: "text/javascript" }));
    await context.audioWorklet.addModule(url);
  } catch (error) {
    stream?.getTracks().forEach((track) => track.stop());
    void context.close().catch(() => undefined);
    throw error;
  } finally {
    if (url) URL.revokeObjectURL(url);
  }
  const live = stream;
  if (context.state === "suspended") await context.resume().catch(() => undefined);
  const source = context.createMediaStreamSource(live);
  const capture = new AudioWorkletNode(context, "delta-agent-capture");
  const analyser = context.createAnalyser();
  analyser.fftSize = 1024;
  analyser.smoothingTimeConstant = 0.6;
  source.connect(capture);
  source.connect(analyser);
  let chunks: Float32Array[] = [];
  capture.port.onmessage = (event: MessageEvent<Float32Array>) => chunks.push(event.data);

  // Levels for the button, about 20 times a second.
  const freq = new Uint8Array(analyser.frequencyBinCount);
  const wave = new Uint8Array(analyser.fftSize);
  const hz = context.sampleRate / analyser.fftSize;
  // Speech sits between about 100 Hz and 4 kHz.
  const edges = [100, 300, 700, 1300, 2300, 4000].map((f) => Math.max(1, Math.round(f / hz)));
  const timer = window.setInterval(() => {
    analyser.getByteFrequencyData(freq);
    analyser.getByteTimeDomainData(wave);
    let sum = 0;
    for (const v of wave) sum += ((v - 128) / 128) ** 2;
    const bands = edges.slice(0, -1).map((from, i) => {
      let peak = 0;
      for (let j = from; j < edges[i + 1] && j < freq.length; j++) peak = Math.max(peak, freq[j]);
      return Math.max(0, (peak - 90) / 165);
    });
    onLevels({ volume: Math.sqrt(sum / wave.length), bands });
  }, 50);

  let ended = false;
  const end = () => {
    if (ended) return;
    ended = true;
    window.clearInterval(timer);
    capture.port.onmessage = null;
    source.disconnect();
    capture.disconnect();
    live.getTracks().forEach((track) => track.stop());
    void context.close().catch(() => undefined);
    onLevels(SILENT);
  };
  return {
    finish: () => {
      const rate = context.sampleRate;
      end();
      const length = chunks.reduce((n, chunk) => n + chunk.length, 0);
      const all = new Float32Array(length);
      let at = 0;
      for (const chunk of chunks) {
        all.set(chunk, at);
        at += chunk.length;
      }
      chunks = [];
      return encodeWav(downsample(all, rate));
    },
    discard: () => {
      end();
      chunks = [];
    },
  };
}
