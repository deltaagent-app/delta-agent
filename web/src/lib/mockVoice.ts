/*
 * Mock of dictation's settings (/api/admin/voice*) and the status the
 * composer reads (GET /api/voice). The demo starts with a speech engine on
 * the server's machine, as config.toml would name it; Settings can change
 * the endpoint, hold a key for it and test it. A test of a loopback
 * endpoint answers, as whisper.cpp would; a hosted one refuses without a key
 * and answers with one, so every result line can be seen.
 */
import type {
  ServerEventType,
  SettingSource,
  VoiceConfig,
  VoiceKeyState,
  VoiceSettings,
  VoiceSettingsPatch,
  VoiceStatus,
  VoiceTestResult,
} from "./api";
import type { MockResponse } from "./mock";

export interface VoiceMockDeps {
  nowIso(): string;
  emit(type: ServerEventType): void;
  /** Whether offline mode is on. */
  offline(): boolean;
  fail(status: number, code: string, message: string): MockResponse;
}

export interface VoiceMock {
  /** GET /api/voice. */
  status(): VoiceStatus;
  /** Why POST /api/voice/transcriptions refuses a recording agreed to go where the query says, or null. */
  refuse(agreed: URLSearchParams): MockResponse | null;
  /** Answers /api/admin/voice*, or null for another route. */
  route(method: string, pathname: string, body: unknown): MockResponse | null;
  /** POST /api/settings/reset with "voice". */
  reset(): void;
}

/** The longest recording accepted. */
const MAX_SECONDS = 180;

/** config.toml's [voice] in the demo. */
const FILE_VOICE: VoiceConfig = {
  transcribe_url: "http://127.0.0.1:8178/v1/audio/transcriptions",
  provider: "whisper.cpp on this server",
  model: "",
  language: "",
};

function parse(raw: string): URL | null {
  try {
    const url = new URL(raw);
    return url.host ? url : null;
  } catch {
    return null;
  }
}

function loopback(host: string): boolean {
  const name = host.replace(/^\[|\]$/g, "").toLowerCase();
  return name === "localhost" || name === "::1" || name.startsWith("127.");
}

function origin(url: URL): string {
  return `${url.protocol}//${url.host}`.toLowerCase();
}

export function createVoiceMock(deps: VoiceMockDeps): VoiceMock {
  let value: VoiceConfig = { ...FILE_VOICE };
  let source: SettingSource = "file";
  let updatedAt: string | undefined;
  // The sealed key: only the origin it was set for is kept in the demo.
  let key: { origin: string; updated_at: string } | null = null;

  const status = (): VoiceStatus => {
    const url = parse(value.transcribe_url);
    if (!url) return { enabled: false, available: false, local: false, max_seconds: MAX_SECONDS };
    const local = loopback(url.hostname);
    return {
      enabled: true,
      available: local || !deps.offline(),
      provider: value.provider || url.host,
      host: url.host,
      local,
      max_seconds: MAX_SECONDS,
    };
  };

  const keyState = (): VoiceKeyState => {
    const url = parse(value.transcribe_url);
    const state: VoiceKeyState = {
      set: key !== null,
      other_endpoint: false,
      locked: false,
      unreadable: false,
      file: false,
      sends: "none",
    };
    if (key) {
      state.host = new URL(key.origin).host;
      state.updated_at = key.updated_at;
      state.other_endpoint = !url || origin(url) !== key.origin;
      if (!state.other_endpoint) state.sends = "sealed";
    }
    return state;
  };

  const view = (): VoiceSettings => ({
    endpoint: {
      value: { ...value },
      file_value: { ...FILE_VOICE },
      source,
      ...(updatedAt ? { updated_at: updatedAt } : {}),
    },
    key: keyState(),
    status: status(),
  });

  const normalize = (next: VoiceConfig): VoiceConfig | string => {
    const v: VoiceConfig = {
      transcribe_url: next.transcribe_url.trim(),
      provider: next.provider.trim(),
      model: next.model.trim(),
      language: next.language.trim().toLowerCase(),
    };
    if ([...v.provider].length > 60) return "voice.provider must be one line of at most 60 characters";
    if (v.language && !/^[a-z]{2,3}$/.test(v.language)) {
      return `voice.language "${v.language}" must be a two- or three-letter ISO 639 code such as "en", or empty`;
    }
    if (!v.transcribe_url) return v;
    const url = parse(v.transcribe_url);
    if (
      !url ||
      url.username ||
      url.password ||
      url.hash ||
      !(url.protocol === "https:" || (url.protocol === "http:" && loopback(url.hostname)))
    ) {
      return `voice.transcribe_url "${v.transcribe_url}" must be an https:// URL (http:// only for a loopback host) with no credentials, such as http://127.0.0.1:8178/v1/audio/transcriptions`;
    }
    return v;
  };

  const same = (a: VoiceConfig, b: VoiceConfig) =>
    a.transcribe_url === b.transcribe_url && a.provider === b.provider && a.model === b.model && a.language === b.language;

  const test = (): MockResponse => {
    const url = parse(value.transcribe_url);
    if (!url) return deps.fail(409, "voice_off", "dictation is off: an admin turns it on under Settings › Server");
    const local = loopback(url.hostname);
    if (!local && deps.offline()) {
      return deps.fail(409, "network_offline", "offline mode is on; outbound requests are disabled");
    }
    if (local) {
      const result: VoiceTestResult = { ok: true, sent: true, reached: true, local, took_ms: 412 };
      return { status: 200, body: result };
    }
    const keyed = key !== null && key.origin === origin(url);
    const result: VoiceTestResult = keyed
      ? { ok: true, sent: true, reached: true, local, took_ms: 1_180 }
      : {
          ok: false,
          sent: true,
          reached: true,
          status: 401,
          error: "the endpoint answered 401: Incorrect API key provided",
          local,
          took_ms: 236,
        };
    return { status: 200, body: result };
  };

  return {
    status,
    refuse(agreed) {
      const now = status();
      if (!now.enabled) return deps.fail(409, "voice_off", "dictation is off: an admin turns it on under Settings › Server");
      if (agreed.get("provider") !== now.provider || agreed.get("host") !== now.host || agreed.get("local") !== String(now.local)) {
        return deps.fail(409, "voice_moved", "dictation now goes to another endpoint than this browser agreed to, so the recording was not sent; reload the page, then record again");
      }
      if (!now.available) return deps.fail(409, "network_offline", "offline mode is on; outbound requests are disabled");
      return null;
    },
    reset() {
      value = { ...FILE_VOICE };
      source = "file";
      updatedAt = undefined;
      deps.emit("settings.updated");
    },
    route(method, pathname, body) {
      if (pathname === "/api/admin/voice") {
        if (method === "GET") return { status: 200, body: view() };
        if (method === "PATCH") {
          const patch = (body ?? {}) as VoiceSettingsPatch;
          const keys = ["transcribe_url", "provider", "model", "language"] as const;
          if (!keys.some((k) => typeof patch[k] === "string")) {
            return deps.fail(400, "invalid_input", "invalid input: give transcribe_url, provider, model or language");
          }
          const next = { ...value };
          for (const k of keys) {
            const v = patch[k];
            if (typeof v === "string") next[k] = v;
          }
          const checked = normalize(next);
          if (typeof checked === "string") return deps.fail(400, "invalid_input", `invalid input: ${checked}`);
          if (!same(checked, value)) {
            value = checked;
            if (same(value, FILE_VOICE)) {
              source = "file";
              updatedAt = undefined;
            } else {
              source = "override";
              updatedAt = deps.nowIso();
            }
            deps.emit("settings.updated");
          }
          return { status: 200, body: view() };
        }
        return null;
      }
      if (pathname === "/api/admin/voice/key") {
        if (method === "PUT") {
          const raw = String((body as { key?: unknown } | null)?.key ?? "").trim();
          if (!raw || raw.length > 4096 || /\s/.test(raw)) {
            return deps.fail(400, "invalid_input", "invalid input: the key is 1 to 4096 bytes on one line without spaces; DELETE removes it");
          }
          const url = parse(value.transcribe_url);
          if (!url) {
            return deps.fail(409, "conflict", "conflict: set the endpoint first: a key is kept for the endpoint it was set for");
          }
          key = { origin: origin(url), updated_at: deps.nowIso() };
          deps.emit("settings.updated");
          return { status: 200, body: view() };
        }
        if (method === "DELETE") {
          key = null;
          deps.emit("settings.updated");
          return { status: 200, body: view() };
        }
        return null;
      }
      if (pathname === "/api/admin/voice/test" && method === "POST") return test();
      return null;
    },
  };
}
