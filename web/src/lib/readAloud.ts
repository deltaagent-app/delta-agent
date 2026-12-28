/**
 * Read aloud: the browser's speech synthesis, with voices the device runs
 * itself only. A network voice (Chrome's "Google" voices, for instance)
 * would send the reply's text to its vendor, so it is never offered.
 */
import { useEffect, useSyncExternalStore } from "react";

/** The words of a Markdown reply, without its markup, links or code. */
export function speechText(markdown: string, codeLabel = "code"): string {
  return markdown
    .replace(/```[\s\S]*?(```|$)/g, `\n${codeLabel}.\n`)
    .replace(/<[^>\n]+>/g, " ")
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/\[\^?\d+\]/g, "")
    .replace(/https?:\/\/\S+/g, "")
    .replace(/`([^`]*)`/g, "$1")
    .replace(/^[ \t]{0,3}#{1,6}[ \t]+/gm, "")
    .replace(/^[ \t]*>[ \t]?/gm, "")
    .replace(/^[ \t]*(?:[-*+]|\d+[.)])[ \t]+(?:\[[ xX]\][ \t]+)?/gm, "")
    .replace(/^[ \t]*\|?[ \t]*:?-{3,}.*$/gm, "")
    .replace(/[ \t]*\|[ \t]*/g, ", ")
    .replace(/(\*\*|__|\*|_|~~)(\S(?:[^*_~\n]*?\S)?)\1/g, "$2")
    .replace(/[ \t]{2,}/g, " ")
    .replace(/[ \t]+([.,;:!?])/g, "$1")
    .replace(/^[ \t,]+|[ \t,]+$/gm, "")
    .replace(/\n{2,}/g, "\n")
    .trim();
}

/**
 * Splits text into utterances of at most max characters, at sentence ends
 * where it can: some engines stop a long utterance part way.
 */
export function speechChunks(text: string, max = 200): string[] {
  const out: string[] = [];
  const sentences = text.match(/[^.!?\n]+(?:[.!?]+["')\]]*|\n|$)/g) ?? [];
  let current = "";
  const push = () => {
    if (current.trim()) out.push(current.trim());
    current = "";
  };
  for (const raw of sentences) {
    const sentence = raw.replace(/\s+/g, " ").trim();
    if (!sentence) continue;
    if (sentence.length > max) {
      push();
      let rest = sentence;
      while (rest.length > max) {
        let cut = rest.lastIndexOf(" ", max);
        if (cut <= 0) cut = max;
        out.push(rest.slice(0, cut).trim());
        rest = rest.slice(cut).trim();
      }
      current = rest;
      continue;
    }
    if (current && current.length + 1 + sentence.length > max) push();
    current = current ? `${current} ${sentence}` : sentence;
  }
  push();
  return out;
}

/** The voice for lang among those the device runs itself; null when there is none. */
export function pickVoice(
  voices: Pick<SpeechSynthesisVoice, "lang" | "localService" | "default">[],
  lang: string,
): (typeof voices)[number] | null {
  const local = voices.filter((voice) => voice.localService);
  if (!local.length) return null;
  const base = lang.toLowerCase().split("-")[0];
  const exact = local.filter((voice) => voice.lang.toLowerCase() === lang.toLowerCase());
  const same = local.filter((voice) => voice.lang.toLowerCase().split(/[-_]/)[0] === base);
  const pool = exact.length ? exact : same.length ? same : local;
  return pool.find((voice) => voice.default) ?? pool[0];
}

// Playback -------------------------------------------------------------------

const synth = (): SpeechSynthesis | null =>
  typeof window !== "undefined" && "speechSynthesis" in window ? window.speechSynthesis : null;

let speaking: string | null = null;
const listeners = new Set<() => void>();
const emit = () => listeners.forEach((listener) => listener());
const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};
// Each start gets a number, so a late end event of a stopped reading
// cannot clear a newer one.
let generation = 0;

function setSpeaking(key: string | null) {
  speaking = key;
  emit();
}

/** Stops any reading. */
export function stopReading(): void {
  generation++;
  synth()?.cancel();
  if (speaking !== null) setSpeaking(null);
}

/**
 * Reads text aloud under key, replacing any reading. Call it from the
 * click: mobile browsers only start speech inside a person's gesture.
 * Returns false when the device has no voice of its own.
 */
export function startReading(key: string, text: string): boolean {
  const engine = synth();
  if (!engine) return false;
  const lang = document.documentElement.lang || navigator.language || "en";
  const voice = pickVoice(engine.getVoices(), lang) as SpeechSynthesisVoice | null;
  const chunks = speechChunks(text);
  if (!voice || !chunks.length) return false;
  stopReading();
  const mine = ++generation;
  chunks.forEach((chunk, index) => {
    const utterance = new SpeechSynthesisUtterance(chunk);
    utterance.voice = voice;
    utterance.lang = voice.lang;
    const last = index === chunks.length - 1;
    utterance.onend = () => {
      if (last && mine === generation) setSpeaking(null);
    };
    utterance.onerror = () => {
      if (mine === generation) stopReading();
    };
    engine.speak(utterance);
  });
  setSpeaking(key);
  return true;
}

/** The key of the reading in progress, or null. */
export function useReading(): string | null {
  return useSyncExternalStore(subscribe, () => speaking, () => null);
}

// Voices load after the page in some browsers; the list changes then.
let hasLocal = false;
const voiceListeners = new Set<() => void>();
function readVoices() {
  const next = Boolean(synth()?.getVoices().some((voice) => voice.localService));
  if (next !== hasLocal) {
    hasLocal = next;
    voiceListeners.forEach((listener) => listener());
  }
}
function subscribeVoices(listener: () => void) {
  const engine = synth();
  voiceListeners.add(listener);
  if (voiceListeners.size === 1 && engine) {
    engine.addEventListener?.("voiceschanged", readVoices);
    readVoices();
  }
  return () => {
    voiceListeners.delete(listener);
    if (!voiceListeners.size) engine?.removeEventListener?.("voiceschanged", readVoices);
  };
}

/** Whether the device has a voice of its own to read with. */
export function useCanReadAloud(): boolean {
  return useSyncExternalStore(subscribeVoices, () => hasLocal, () => false);
}

/** Stops reading when the caller unmounts, and on Esc not taken by anything else. */
export function useStopReadingOnLeave(): void {
  const key = useReading();
  useEffect(() => stopReading, []);
  useEffect(() => {
    if (key === null) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.defaultPrevented) {
        event.preventDefault();
        stopReading();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [key]);
}
