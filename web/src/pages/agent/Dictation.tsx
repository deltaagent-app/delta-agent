import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { ChatDictationButton } from "@astryxdesign/core/Chat";
import { Dialog } from "../../components/Dialog";
import { useApi } from "../../hooks/useApi";
import { t } from "../../i18n";
import { ApiError, errorMessage, getVoiceStatus, transcribe, type VoiceDestination, type VoiceStatus } from "../../lib/api";
import { useServerEvents } from "../../lib/serverEvents";
import {
  SILENT,
  audioContext,
  clock,
  giveConsent,
  hasConsent,
  micProblem,
  record,
  type Levels,
  type Recording,
} from "../../lib/voice";

/** Where a dictation is: asking first, opening the microphone, recording, or waiting for text. */
export type DictationPhase = "idle" | "consent" | "starting" | "recording" | "transcribing";

/** The microphone's levels, read by the button alone so the pane does not render 20 times a second. */
interface LevelStore {
  get: () => Levels;
  set: (levels: Levels) => void;
  subscribe: (listener: () => void) => () => void;
}

function levelStore(): LevelStore {
  let current = SILENT;
  const listeners = new Set<() => void>();
  return {
    get: () => current,
    set: (levels) => {
      current = levels;
      listeners.forEach((listener) => listener());
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

export interface Dictation {
  /** The server's dictation settings; null while loading or when the request failed. */
  status: VoiceStatus | null;
  phase: DictationPhase;
  /** When recording began (ms), for the clock. */
  startedAt: number;
  /** What a screen reader hears about the latest step. */
  announcement: string;
  levels: LevelStore;
  /** The microphone button: records, or first says where audio goes. */
  toggle: () => void;
  /** The person agreed in the consent dialog: remember it and record. */
  accept: () => void;
  decline: () => void;
  /** Stops recording and turns it into text. */
  stop: () => void;
  /** Drops the recording, or the request for its text. */
  cancel: () => void;
}

type Problem = { type: "error" | "warning"; message: string };

/** What went wrong opening the microphone, in words that say what to do. */
function micErrorText(error: unknown): string {
  const name = error instanceof DOMException ? error.name : "";
  switch (name) {
    case "NotAllowedError":
    case "SecurityError":
      return t("agentChat.voice.micBlocked");
    case "NotFoundError":
    case "OverconstrainedError":
      return t("agentChat.voice.micMissing");
    case "NotReadableError":
      return t("agentChat.voice.micBusy");
    default:
      return t("agentChat.voice.micFailed");
  }
}

/** Why a recording came back without text. */
function transcribeErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "voice_off":
        return t("agentChat.voice.off");
      case "voice_moved":
        return t("agentChat.voice.moved");
      case "network_offline":
        return t("agentChat.voice.offline");
      case "voice_busy":
        return t("agentChat.voice.busy");
      case "payload_too_large":
        return t("agentChat.voice.tooLong");
      case "voice_failed":
        return t("agentChat.voice.failed", { reason: error.message });
      default:
        break;
    }
  }
  return t("agentChat.voice.failed", { reason: errorMessage(error) });
}

/**
 * Dictation for one composer. Text comes back through onText to be edited;
 * nothing is sent to the Agent from here. Esc stops a dictation before
 * anything else in the pane sees the key.
 */
export function useDictation({
  enabled,
  onText,
  onProblem,
}: {
  enabled: boolean;
  onText: (text: string) => void;
  onProblem: (problem: Problem | null) => void;
}): Dictation {
  const voice = useApi((signal) => getVoiceStatus(signal), [], { enabled });
  const status = voice.data;
  // An admin changes the endpoint under Settings › Server without a restart:
  // read where audio goes again, so a new destination asks for consent again.
  const { refresh: refreshVoice, setData: setVoice } = voice;
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") refreshVoice();
  });
  const [phase, setPhase] = useState<DictationPhase>("idle");
  const [startedAt, setStartedAt] = useState(0);
  const [announcement, setAnnouncement] = useState("");
  const levels = useMemo(levelStore, []);
  const recording = useRef<Recording | null>(null);
  const request = useRef<AbortController | null>(null);
  // Where the person agreed this recording may go; status can change under it.
  const agreed = useRef<VoiceDestination | null>(null);
  const limit = useRef(0);
  // Bumped by every cancel, so a microphone that opens after it is closed again.
  const attempt = useRef(0);
  const live = useRef({ onText, onProblem, status });
  live.current = { onText, onProblem, status };

  const reset = useCallback(() => {
    window.clearTimeout(limit.current);
    recording.current = null;
    request.current = null;
    setPhase("idle");
  }, []);

  // The endpoint changed after the person agreed, and the server sent the
  // recording nowhere: read where audio goes now and ask about that.
  const askAgain = useCallback(
    async (moved: ApiError, signal: AbortSignal) => {
      let next: VoiceStatus | null = null;
      let problem: Problem = { type: "warning", message: transcribeErrorText(moved) };
      try {
        next = await getVoiceStatus(signal);
      } catch (error) {
        problem = { type: "error", message: transcribeErrorText(error) };
      }
      if (signal.aborted) return;
      reset();
      setAnnouncement("");
      if (next) {
        setVoice(next);
        if (!next.enabled) problem = { type: "error", message: t("agentChat.voice.off") };
        else if (!next.available) problem = { type: "error", message: t("agentChat.voice.offline") };
        else if (!hasConsent(next)) setPhase("consent");
      }
      live.current.onProblem(problem);
    },
    [reset, setVoice],
  );

  const stop = useCallback(() => {
    const current = recording.current;
    const destination = agreed.current;
    if (!current || !destination) return;
    window.clearTimeout(limit.current);
    recording.current = null;
    const wav = current.finish();
    const controller = new AbortController();
    request.current = controller;
    setPhase("transcribing");
    setAnnouncement(t("agentChat.voice.transcribing"));
    transcribe(wav, destination, controller.signal).then(
      ({ text }) => {
        if (controller.signal.aborted) return;
        reset();
        if (text) {
          live.current.onText(text);
          setAnnouncement(t("agentChat.voice.added"));
        } else {
          live.current.onProblem({ type: "warning", message: t("agentChat.voice.nothingHeard") });
          setAnnouncement(t("agentChat.voice.nothingHeard"));
        }
      },
      (error) => {
        if (controller.signal.aborted) return;
        if (error instanceof ApiError && error.code === "voice_moved") {
          void askAgain(error, controller.signal);
          return;
        }
        reset();
        setAnnouncement("");
        live.current.onProblem({ type: "error", message: transcribeErrorText(error) });
      },
    );
  }, [askAgain, reset]);

  const begin = useCallback(
    (voiceStatus: VoiceStatus) => {
      // In the click itself: Safari runs only a context made in a gesture.
      const context = audioContext();
      const mine = ++attempt.current;
      agreed.current = voiceStatus;
      live.current.onProblem(null);
      setPhase("starting");
      setAnnouncement(t("agentChat.voice.starting"));
      record(context, levels.set).then(
        (started) => {
          if (mine !== attempt.current) {
            started.discard();
            return;
          }
          recording.current = started;
          setStartedAt(Date.now());
          setPhase("recording");
          setAnnouncement(t("agentChat.voice.recordingStarted"));
          // Stop a little before the server's limit, so the last words count.
          limit.current = window.setTimeout(stop, Math.max(1, voiceStatus.max_seconds - 1) * 1000);
        },
        (error) => {
          if (mine !== attempt.current) return;
          reset();
          // The composer's status announces the error itself.
          setAnnouncement("");
          live.current.onProblem({ type: "error", message: micErrorText(error) });
        },
      );
    },
    [levels, reset, stop],
  );

  const cancel = useCallback(() => {
    attempt.current++;
    recording.current?.discard();
    request.current?.abort();
    reset();
    setAnnouncement(t("agentChat.voice.discarded"));
  }, [reset]);

  const toggle = useCallback(() => {
    const voiceStatus = live.current.status;
    if (!voiceStatus?.enabled) return;
    switch (phase) {
      case "recording":
        stop();
        return;
      case "starting":
        cancel();
        return;
      case "transcribing":
      case "consent":
        return;
      default:
        break;
    }
    if (!voiceStatus.available) {
      live.current.onProblem({ type: "error", message: t("agentChat.voice.offline") });
      return;
    }
    const problem = micProblem();
    if (problem) {
      live.current.onProblem({
        type: "error",
        message: problem === "insecure" ? t("agentChat.voice.insecure") : t("agentChat.voice.unsupported"),
      });
      return;
    }
    if (!hasConsent(voiceStatus)) {
      setPhase("consent");
      return;
    }
    begin(voiceStatus);
  }, [phase, stop, cancel, begin]);

  const accept = useCallback(() => {
    const voiceStatus = live.current.status;
    if (!voiceStatus) return;
    giveConsent(voiceStatus);
    begin(voiceStatus);
  }, [begin]);

  const decline = useCallback(() => setPhase("idle"), []);

  // Leaving the thread drops a recording and its request.
  useEffect(
    () => () => {
      attempt.current++;
      window.clearTimeout(limit.current);
      recording.current?.discard();
      request.current?.abort();
    },
    [],
  );

  // Esc ends a dictation first: captured on the document, before the
  // composer's own Esc (which stops a reply) can see it.
  const active = phase === "starting" || phase === "recording" || phase === "transcribing";
  useEffect(() => {
    if (!active) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.isComposing) return;
      event.preventDefault();
      event.stopPropagation();
      cancel();
    };
    document.addEventListener("keydown", onKey, true);
    return () => document.removeEventListener("keydown", onKey, true);
  }, [active, cancel]);

  return { status, phase, startedAt, announcement, levels, toggle, accept, decline, stop, cancel };
}

/** The microphone, beside Send: Astryx's dictation button fed by the server's speech to text. */
export function DictationButton({ dictation }: { dictation: Dictation }): ReactNode {
  const levels = useSyncExternalStore(dictation.levels.subscribe, dictation.levels.get);
  const { phase, toggle, stop, cancel } = dictation;
  const listening = phase === "recording";
  const value = useMemo(
    () => ({
      isSupported: true,
      isListening: listening,
      isSpeaking: levels.volume > 0.02,
      volume: levels.volume,
      bands: levels.bands,
      rawBands: levels.bands,
      interimTranscript: "",
      start: toggle,
      stop,
      abort: cancel,
      toggle,
    }),
    [listening, levels, toggle, stop, cancel],
  );
  if (!dictation.status?.enabled) return null;
  const label =
    phase === "recording"
      ? t("agentChat.voice.stop")
      : phase === "transcribing"
        ? t("agentChat.voice.transcribing")
        : phase === "starting"
          ? t("agentChat.voice.starting")
          : t("agentChat.voice.start");
  return (
    <ChatDictationButton
      dictation={value}
      size="md"
      label={label}
      className="agent-dictation__button"
      data-phase={phase}
    />
  );
}

/** The recording's clock and its Stop and Cancel, in the composer's footer. */
export function DictationStrip({ dictation }: { dictation: Dictation }): ReactNode {
  const { phase, startedAt, status } = dictation;
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (phase !== "recording") return;
    const timer = window.setInterval(() => setNow(Date.now()), 500);
    return () => window.clearInterval(timer);
  }, [phase]);
  const max = status?.max_seconds ?? 0;
  const elapsed = phase === "recording" ? Math.min(max, (now - startedAt) / 1000) : 0;
  const active = phase === "starting" || phase === "recording" || phase === "transcribing";
  // The live region stays mounted while the strip comes and goes, so screen
  // readers hear every step.
  return (
    <>
      <span className="sr-only" role="status">
        {dictation.announcement}
      </span>
      {active ? (
        <span className="agent-dictation" role="group" aria-label={t("agentChat.voice.group")}>
          <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
          {phase === "recording" ? (
            <span className="agent-dictation__clock">
              <span className="agent-dictation__word">{t("agentChat.voice.recording")} </span>
              <time>{clock(elapsed)}</time>
              <span className="agent-dictation__max"> / {clock(max)}</span>
            </span>
          ) : (
            <span className="agent-dictation__clock">
              {phase === "starting" ? t("agentChat.voice.starting") : t("agentChat.voice.transcribing")}
            </span>
          )}
          {phase === "recording" ? (
            <Button label={t("agentChat.voice.finish")} size="sm" variant="secondary" onClick={dictation.stop} />
          ) : null}
          <Button label={t("agentChat.voice.cancel")} size="sm" variant="ghost" onClick={dictation.cancel} />
        </span>
      ) : null}
    </>
  );
}

/** Says where audio goes before a person's first recording, and again when that changes. */
export function DictationConsent({ dictation }: { dictation: Dictation }): ReactNode {
  const { status, phase } = dictation;
  if (!status) return null;
  const provider = status.provider || status.host || "";
  const host = status.host ?? "";
  return (
    <Dialog
      open={phase === "consent"}
      onClose={dictation.decline}
      title={t("agentChat.voice.consentTitle")}
      purpose="required"
      width={520}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" onClick={dictation.decline} />
          <Button
            label={t("agentChat.voice.consentAccept")}
            variant="primary"
            onClick={dictation.accept}
            data-autofocus
          />
        </>
      }
    >
      <div className="agent-consent">
        <p className="agent-consent__where" data-local={status.local ? "true" : "false"}>
          {status.local
            ? t("agentChat.voice.consentLocal", { provider, host })
            : t("agentChat.voice.consentHosted", { provider, host })}
        </p>
        <ul className="agent-consent__list">
          <li>{t("agentChat.voice.consentEdit")}</li>
          <li>{t("agentChat.voice.consentStored")}</li>
          <li>{t("agentChat.voice.consentLength", { max: clock(status.max_seconds) })}</li>
        </ul>
      </div>
    </Dialog>
  );
}
