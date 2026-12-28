/*
 * Dictation's settings, the parts that hold no UI: the endpoint form's draft,
 * what the key state means and what a test found. components/VoiceSettings
 * draws them; scripts/voiceSettings.test.mjs checks them.
 */
import type { VoiceConfig, VoiceKeyState, VoiceTestResult } from "./api";

/** The endpoint form as typed. */
export type VoiceDraft = VoiceConfig;

export function voiceDraftOf(config: VoiceConfig): VoiceDraft {
  return {
    transcribe_url: config.transcribe_url,
    provider: config.provider,
    model: config.model,
    language: config.language,
  };
}

/** What a save sends: every field, trimmed; the server checks the rest. */
export function voicePatchOf(draft: VoiceDraft): VoiceConfig {
  return {
    transcribe_url: draft.transcribe_url.trim(),
    provider: draft.provider.trim(),
    model: draft.model.trim(),
    language: draft.language.trim().toLowerCase(),
  };
}

export function sameVoice(a: VoiceConfig, b: VoiceConfig): boolean {
  return (
    a.transcribe_url === b.transcribe_url &&
    a.provider === b.provider &&
    a.model === b.model &&
    a.language === b.language
  );
}

/** An endpoint as a person reads it: its host and port, never the path or query. */
export function voiceHost(transcribeUrl: string): string {
  if (!transcribeUrl) return "";
  try {
    return new URL(transcribeUrl).host;
  } catch {
    return "";
  }
}

/** What the key section says, most urgent first. */
export type VoiceKeyNote = "locked" | "unreadable" | "otherEndpoint" | "sealed" | "file" | "none";

export function voiceKeyNote(key: VoiceKeyState): VoiceKeyNote {
  if (key.locked) return "locked";
  if (key.unreadable) return "unreadable";
  if (key.set && key.other_endpoint) return "otherEndpoint";
  if (key.sends === "sealed") return "sealed";
  if (key.sends === "file") return "file";
  return "none";
}

/** What a test found, for its result line. */
export type VoiceTestOutcome = "ok" | "keyUnchecked" | "notSent" | "refused" | "unreachable";

export function voiceTestOutcome(result: VoiceTestResult): VoiceTestOutcome {
  if (result.ok) return "ok";
  if (result.key_unchecked && result.reached) return "keyUnchecked";
  if (!result.sent) return "notSent";
  if (result.reached) return "refused";
  return "unreachable";
}

/** The result line's state: green when it answered, amber when the key went unchecked, else red. */
export function voiceTestTone(outcome: VoiceTestOutcome): "true" | "unknown" | "false" {
  if (outcome === "ok") return "true";
  if (outcome === "keyUnchecked") return "unknown";
  return "false";
}
