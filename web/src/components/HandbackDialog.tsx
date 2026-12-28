import { PlainButton } from "../lib/astryx";
import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import {
  errorCode,
  errorMessage,
  getHandbackPreview,
  sendHandback,
  type ArtifactRef,
  type HandbackParentAgent,
  type HandbackPreview,
  type HandbackResult,
  type SubtaskSummary,
} from "../lib/api";
import { t } from "../i18n";
import {
  formatDurationSeconds,
  formatList,
  formatRelative,
  formatTokenCount,
  statusLabel,
} from "../lib/format";
import { MAX_HANDBACK_SUBTASKS } from "../lib/subtasks";
import { ArtifactRefChips } from "./ArtifactPicker";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { TextArea } from "@astryxdesign/core/TextArea";
import { ErrorText } from "./ErrorText";

/** How often the parent's idle time and cache state are read again. */
const IDLE_TICK_MS = 30_000;

/**
 * The parent agent's idle time and cache state at now. cold is set when the
 * agent has idled past its prompt cache's lifetime, so a message makes it
 * write its whole context to the cache again.
 */
export function parentAgentState(
  agent: HandbackParentAgent | undefined,
  now: number,
): { idleSeconds?: number; cacheLeftSeconds?: number; cold: boolean } {
  const since = agent?.idle_since ? Date.parse(agent.idle_since) : Number.NaN;
  if (Number.isNaN(since)) return { cold: false };
  const idleSeconds = Math.max(0, Math.floor((now - since) / 1000));
  const ttl = agent?.cache_ttl_seconds ?? 0;
  if (ttl <= 0) return { idleSeconds, cold: false };
  return { idleSeconds, cacheLeftSeconds: Math.max(0, ttl - idleSeconds), cold: idleSeconds >= ttl };
}

/**
 * Previews the outcome of finished subtasks and, on the human's say-so, sends
 * it (or their edit of it) to the parent task's agent. It never sends on its
 * own: the dialog opens on a click and sends on a second one.
 *
 * Every message wakes the parent's agent for a turn that sends its whole
 * context again, so the dialog starts with the named subtasks plus every
 * other finished one not yet sent, and says how long the parent has idled and
 * how much context it holds before anything goes.
 */
export function HandbackDialog({
  open,
  parentId,
  subtaskIds,
  onClose,
  onSent,
  onFollowup,
}: {
  open: boolean;
  parentId: string;
  subtaskIds: string[];
  onClose: () => void;
  onSent: (result: HandbackResult) => void;
  /** The parent has no live agent: continue as a follow-up of the parent. */
  onFollowup: (text: string, refs: ArtifactRef[], parentStatus: string) => void;
}): ReactNode {
  const [preview, setPreview] = useState<HandbackPreview | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [text, setText] = useState("");
  const [markDone, setMarkDone] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Set when the server says the outcome was already sent (a send raced
  // another tab), so the notice shows even though the preview did not.
  const [sentElsewhere, setSentElsewhere] = useState(false);
  const [notLive, setNotLive] = useState(false);
  // Every subtask the message can carry, as first composed: the named ones
  // and the parent's other ready ones. selected is the part it carries.
  const [candidates, setCandidates] = useState<SubtaskSummary[]>([]);
  const [selected, setSelected] = useState<string[]>([]);
  const [reloading, setReloading] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const reloadRef = useRef<AbortController | null>(null);
  const errorRef = useRef<HTMLDivElement | null>(null);
  const ids = subtaskIds.join(",");

  // The body scrolls; a refusal must not land out of sight below the text.
  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView({ block: "nearest" });
  }, [error]);

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    setPreview(null);
    setLoadError(null);
    setText("");
    setMarkDone(false);
    setError(null);
    setSentElsewhere(false);
    setNotLive(false);
    setCandidates([]);
    setSelected([]);
    setReloading(false);
    setNow(Date.now());
    getHandbackPreview(parentId, ids.split(","), controller.signal, true)
      .then((loaded) => {
        setPreview(loaded);
        setText(loaded.text);
        setNotLive(!loaded.parent_live);
        setCandidates([...loaded.subtasks, ...loaded.ready]);
        setSelected(loaded.subtasks.map((sub) => sub.id));
      })
      .catch((loadFailure) => {
        if (controller.signal.aborted) return;
        setLoadError(errorMessage(loadFailure));
      });
    const tick = window.setInterval(() => setNow(Date.now()), IDLE_TICK_MS);
    return () => {
      controller.abort();
      reloadRef.current?.abort();
      reloadRef.current = null;
      window.clearInterval(tick);
    };
  }, [open, parentId, ids]);

  // Recompose the message for another selection of the candidates.
  const recompose = (next: string[]) => {
    reloadRef.current?.abort();
    const controller = new AbortController();
    reloadRef.current = controller;
    // The message on screen still carries these if the new one fails.
    const shown = (preview?.subtasks ?? []).map((sub) => sub.id);
    setSelected(next);
    setReloading(true);
    setError(null);
    getHandbackPreview(parentId, next, controller.signal)
      .then((loaded) => {
        setPreview(loaded);
        setText(loaded.text);
        setNotLive(!loaded.parent_live);
        setSentElsewhere(false);
        setNow(Date.now());
      })
      .catch((loadFailure) => {
        if (controller.signal.aborted) return;
        setSelected(shown);
        setError(errorMessage(loadFailure));
      })
      .finally(() => {
        if (reloadRef.current !== controller) return;
        reloadRef.current = null;
        setReloading(false);
      });
  };

  const toggle = (id: string, checked: boolean) => {
    const next = candidates
      .map((sub) => sub.id)
      .filter((candidate) => (candidate === id ? checked : selected.includes(candidate)));
    if (!next.length || next.length > MAX_HANDBACK_SUBTASKS) return;
    recompose(next);
  };

  const subtasks = preview?.subtasks ?? [];
  const several = subtasks.length > 1;
  const sentBefore = subtasks.filter((sub) => sub.handed_back_at);
  const resend = sentBefore.length > 0 || sentElsewhere;
  const allDone = subtasks.length > 0 && subtasks.every((sub) => sub.status === "done");
  const edited = preview !== null && text !== preview.text;
  const parentNamed = preview ? "yes" : "no";
  const parentTitle = preview?.parent_title ?? "";
  const agent = notLive ? undefined : preview?.parent_agent;
  const agentState = parentAgentState(agent, now);
  const contextTokens = agent?.context_tokens ?? 0;
  const openSubtasks = preview?.open_subtasks ?? 0;
  const facts = [
    agent?.idle_since
      ? t("handbackDialog.parent.lastWorked", { when: formatRelative(agent.idle_since, now) })
      : "",
    contextTokens > 0
      ? t("handbackDialog.parent.context", { tokens: formatTokenCount(contextTokens) })
      : "",
    agentState.cacheLeftSeconds === undefined
      ? ""
      : agentState.cold
        ? t("handbackDialog.parent.cacheExpired")
        : t("handbackDialog.parent.cacheWarm", {
            left: formatDurationSeconds(agentState.cacheLeftSeconds),
          }),
    openSubtasks > 0 ? t("handbackDialog.parent.open", { count: openSubtasks }) : "",
  ].filter(Boolean);
  const choosable = candidates.length > 1;

  const submit = async (event?: FormEvent<HTMLFormElement>) => {
    event?.preventDefault();
    if (!preview || busy || reloading) return;
    if (notLive) {
      onFollowup(text.trim() || preview.text, preview.artifacts, preview.parent_status);
      return;
    }
    if (!text.trim()) {
      setError(t("handbackDialog.error.empty"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const result = await sendHandback(parentId, {
        subtask_ids: subtasks.map((sub) => sub.id),
        text: edited ? text : undefined,
        mark_done: markDone && !allDone ? true : undefined,
        resend: resend ? true : undefined,
      });
      onSent(result);
    } catch (sendFailure) {
      const code = errorCode(sendFailure);
      if (code === "already_handed_back") {
        setSentElsewhere(true);
        setError(t("handbackDialog.error.alreadySent"));
      } else if (code === "parent_not_live") {
        setNotLive(true);
        setError(null);
      } else {
        setError(errorMessage(sendFailure));
      }
    } finally {
      setBusy(false);
    }
  };

  const onTextKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submit();
    }
  };

  const title = several ? t("handbackDialog.title.several") : t("handbackDialog.title.one");
  const primaryLabel = notLive
    ? t("handbackDialog.primary.followup")
    : busy
      ? t("common.sending")
      : resend
        ? t("handbackDialog.primary.sendAgain")
        : t("handbackDialog.primary.send", { count: subtasks.length });

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={title}
      description={
        notLive
          ? t("handbackDialog.description.notLive", { named: parentNamed, title: parentTitle })
          : t("handbackDialog.description.live", { named: parentNamed, title: parentTitle })
      }
      width={680}
      className="handback-dialog"
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={primaryLabel}
            variant="primary"
            type="submit"
            form="handback-form"
            icon={<Icon name={notLive ? "plus" : "send"} size={13} />}
            isDisabled={busy || reloading || !preview || (!notLive && !text.trim())}
          />
        </>
      }
    >
      <form id="handback-form" onSubmit={(event) => void submit(event)}>
        <VStack gap={4}>
          {loadError ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={loadError} />
            </div>
          ) : !preview ? (
            <p className="handback-form__loading" role="status">
              {t("handbackDialog.loading")}
            </p>
          ) : (
            <>
              <ul className="handback-form__subtasks" aria-label={t("handbackDialog.subtasks.label")}>
                {(choosable ? candidates : subtasks).map((sub) => {
                  const included = selected.includes(sub.id);
                  const state = (
                    <span className="handback-form__state">
                      {statusLabel(sub.status)}
                      {sub.handed_back_at
                        ? ` · ${t("handbackDialog.sent", { when: formatRelative(sub.handed_back_at) })}`
                        : ""}
                    </span>
                  );
                  if (!choosable) {
                    return (
                      <li key={sub.id}>
                        <span className="handback-form__key">{sub.key}</span>
                        <span className="handback-form__title">{sub.title}</span>
                        {state}
                      </li>
                    );
                  }
                  return (
                    <li key={sub.id} className="handback-form__choice">
                      <CheckboxInput
                        size="sm"
                        label={t("handbackDialog.subtasks.include", { key: sub.key, title: sub.title })}
                        isLabelHidden
                        value={included}
                        onChange={(checked) => toggle(sub.id, checked)}
                        isDisabled={
                          busy ||
                          edited ||
                          (included ? selected.length <= 1 : selected.length >= MAX_HANDBACK_SUBTASKS)
                        }
                      />
                      <span className="handback-form__key">{sub.key}</span>
                      <span className="handback-form__title">{sub.title}</span>
                      {state}
                    </li>
                  );
                })}
              </ul>
              {choosable ? (
                <p className="handback-form__hint">
                  {edited
                    ? t("handbackDialog.subtasks.locked")
                    : t("handbackDialog.subtasks.hint", { count: MAX_HANDBACK_SUBTASKS })}
                </p>
              ) : null}

              {facts.length ? (
                <p className="handback-form__parent">
                  {facts.join(" · ")}
                </p>
              ) : null}

              {notLive ? (
                <div className="handback-notice" role="status">
                  <Icon name="info" size={14} />
                  <p>
                    {t("handbackDialog.notice.notLive", {
                      named: parentNamed,
                      title: parentTitle,
                      status: preview.parent_status,
                      statusText: statusLabel(preview.parent_status),
                    })}
                  </p>
                </div>
              ) : agentState.cold ? (
                <div className="handback-notice" data-tone="caution" role="status">
                  <Icon name="warning" size={14} />
                  <p>
                    {t("handbackDialog.notice.cold", {
                      idle: formatDurationSeconds(agentState.idleSeconds),
                      ttl: formatDurationSeconds(agent?.cache_ttl_seconds),
                      hasTokens: contextTokens > 0 ? "yes" : "no",
                      tokens: formatTokenCount(contextTokens),
                      open: openSubtasks,
                    })}
                    {resend ? ` ${t("handbackDialog.notice.resendShort")}` : ""}
                  </p>
                </div>
              ) : resend ? (
                <div className="handback-notice" role="status">
                  <Icon name="info" size={14} />
                  <p>
                    {t("handbackDialog.notice.resend", {
                      hasList: sentBefore.length ? "yes" : "no",
                      list: formatList(
                        sentBefore.map((sub) =>
                          t("handbackDialog.sentItem", {
                            key: sub.key,
                            when: formatRelative(sub.handed_back_at),
                          }),
                        ),
                      ),
                    })}
                  </p>
                </div>
              ) : null}

              <div className="handback-form__field">
                <TextArea
                  label={t("handbackDialog.message.label")}
                  description={t("handbackDialog.message.description")}
                  hasAutoFocus
                  controlClassName="handback-form__text"
                  value={text}
                  onChange={(value) => {
                    setText(value);
                    setError(null);
                  }}
                  onKeyDown={onTextKeyDown}
                  rows={14}
                  hasSpellCheck={false}
                />
                {edited ? (
                  <PlainButton
                    label={t("handbackDialog.reset")}
                    className="handback-form__reset"
                    onClick={() => setText(preview.text)}
                    isDisabled={busy}
                  />
                ) : null}
              </div>

              {preview.artifacts.length ? (
                <div className="form-field">
                  <span className="form-label">{t("handbackDialog.artifacts")}</span>
                  <ArtifactRefChips refs={preview.artifacts} />
                </div>
              ) : null}

              {!notLive && !allDone ? (
                <CheckboxInput
                  size="sm"
                  label={several ? t("handbackDialog.markDone.several") : t("handbackDialog.markDone.one")}
                  description={t("handbackDialog.markDone.description")}
                  value={markDone}
                  onChange={(checked) => setMarkDone(checked)}
                  isDisabled={busy}
                  className="checkbox-row"
                />
              ) : null}
            </>
          )}

          {error ? (
            <div ref={errorRef} className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}

const FOLLOWUP_STASH_KEY = "platform:handback-followup";

interface FollowupStash {
  task: string;
  prompt: string;
  refs: ArtifactRef[];
  parentStatus: string;
}

/**
 * Carries a handback the parent could not take over to the parent's page,
 * which opens its follow-up dialog prefilled with it. Session-only; when
 * storage is unavailable the parent's page simply opens without it.
 */
export function stashHandbackFollowup(stash: FollowupStash): void {
  try {
    window.sessionStorage.setItem(FOLLOWUP_STASH_KEY, JSON.stringify(stash));
  } catch {
    // Storage blocked: the human lands on the parent without the prefill.
  }
}

/** The stashed follow-up for taskId, removed as it is read. */
export function takeHandbackFollowup(taskId: string): FollowupStash | null {
  try {
    const raw = window.sessionStorage.getItem(FOLLOWUP_STASH_KEY);
    if (!raw) return null;
    const stash = JSON.parse(raw) as Partial<FollowupStash>;
    if (stash.task !== taskId || typeof stash.prompt !== "string") return null;
    window.sessionStorage.removeItem(FOLLOWUP_STASH_KEY);
    return {
      task: taskId,
      prompt: stash.prompt,
      refs: Array.isArray(stash.refs) ? stash.refs : [],
      parentStatus: typeof stash.parentStatus === "string" ? stash.parentStatus : "",
    };
  } catch {
    return null;
  }
}
