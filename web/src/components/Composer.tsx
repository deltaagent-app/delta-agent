import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { getTaskSkills, type ArtifactRef, type SlashSkill, type TaskStatus } from "../lib/api";
import { t, tRich } from "../i18n";
import { agentLabel } from "../lib/format";
import { insertSkill, matchSkills, slashQueryAt, type SkillMatch, type SlashQuery } from "../lib/skills";
import { useImageAttachments } from "../hooks/useImageAttachments";
import { ArtifactPicker, ArtifactRefChips } from "./ArtifactPicker";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import { ImageAttachButton, PendingImageStrip, pasteImages, useImageDrop } from "./ImageAttachments";
import { KeyHint } from "./KeyHint";
import { SkillMenu, skillOptionId } from "./SkillMenu";

/** How long a loaded skill list is reused before the menu asks again. */
const SKILLS_TTL_MS = 60_000;

interface SkillsState {
  skills: SlashSkill[];
  loadedAt: number;
  loading: boolean;
  failed: boolean;
}

/** After a failed load the menu asks again this soon. */
const SKILLS_RETRY_MS = 5_000;

/** The composer grows with its text up to this share of the window height. */
const MAX_HEIGHT_SHARE = 0.4;

const NO_SKILLS: SkillsState = { skills: [], loadedAt: 0, loading: false, failed: false };

/**
 * The task's slash menu entries, fetched when the menu first opens and again
 * once they are older than SKILLS_TTL_MS, so a skill added on disk shows up
 * without a reload.
 */
function useTaskSkills(taskId: string, wanted: boolean): SkillsState {
  const [state, setState] = useState<SkillsState>(NO_SKILLS);
  const inflight = useRef<AbortController | null>(null);

  useEffect(() => {
    setState(NO_SKILLS);
    return () => {
      inflight.current?.abort();
      inflight.current = null;
    };
  }, [taskId]);

  useEffect(() => {
    if (!wanted || inflight.current) return;
    if (state.loadedAt && Date.now() - state.loadedAt < SKILLS_TTL_MS) return;
    const controller = new AbortController();
    inflight.current = controller;
    setState((current) => ({ ...current, loading: true }));
    getTaskSkills(taskId, controller.signal)
      .then((response) => {
        if (controller.signal.aborted) return;
        setState({ skills: response.skills, loadedAt: Date.now(), loading: false, failed: false });
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        // Keep what was loaded before and ask again shortly.
        setState((current) => ({
          ...current,
          loadedAt: Date.now() - SKILLS_TTL_MS + SKILLS_RETRY_MS,
          loading: false,
          failed: true,
        }));
      })
      .finally(() => {
        if (inflight.current === controller) inflight.current = null;
      });
  }, [wanted, taskId, state.loadedAt]);

  return state;
}

function isMacPlatform(): boolean {
  if (typeof navigator === "undefined") return false;
  return /Mac|iPhone|iPad/i.test(navigator.platform);
}

function disabledReason(status: TaskStatus): string | null {
  switch (status) {
    case "queued":
      return t("composer.disabled.queued");
    case "starting":
      return t("composer.disabled.starting");
    case "running":
      return t("composer.disabled.running");
    case "stopped":
      return t("composer.disabled.stopped");
    case "done":
      return t("composer.disabled.done");
    case "failed":
      return t("composer.disabled.failed");
    default:
      return null;
  }
}

/** The dock's lamp shows why the composer is closed. */
function dockLamp(status: TaskStatus): { lit?: boolean; hollow?: boolean; flash?: boolean } {
  switch (status) {
    case "starting":
      return { lit: true, flash: true };
    case "running":
    case "failed":
      return { lit: true };
    case "queued":
    case "done":
      return { hollow: true };
    default:
      return {};
  }
}

export function Composer({
  taskId,
  status,
  agentKind,
  projectId,
  onSend,
}: {
  /** The task whose skills the slash menu lists. */
  taskId: string;
  status: TaskStatus;
  agentKind: string;
  /** Scopes the artifact picker and image uploads; defaults to the active project. */
  projectId?: string;
  onSend: (text: string, artifactIds: string[], imageIds: string[]) => Promise<boolean>;
}): ReactNode {
  const [text, setText] = useState("");
  const [focused, setFocused] = useState(false);
  const composerRef = useRef<HTMLDivElement | null>(null);
  const [refs, setRefs] = useState<ArtifactRef[]>([]);
  const [sending, setSending] = useState(false);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const isMac = isMacPlatform();
  const reason = disabledReason(status);
  const disabled = reason !== null || sending;
  const images = useImageAttachments(projectId);
  const { dragging, dropProps } = useImageDrop(images, !disabled);
  // A message may be images alone, but only once every upload has landed.
  const imagesBlocked = images.uploading || images.failed;
  const hasContent = Boolean(text.trim()) || images.ids.length > 0;

  // The slash menu: the /name under the caret, the highlighted row, and the
  // slash Escape dismissed (the menu stays shut until the caret leaves it).
  const [slash, setSlash] = useState<SlashQuery | null>(null);
  const [active, setActive] = useState(0);
  const [dismissed, setDismissed] = useState<number | null>(null);
  const menuId = useId();
  const menuOpen = slash !== null && dismissed !== slash.start && !reason;
  const skills = useTaskSkills(taskId, menuOpen);
  const matches = useMemo(
    () => (slash ? matchSkills(skills.skills, slash.query) : []),
    [skills.skills, slash],
  );

  useEffect(() => {
    setActive(0);
  }, [slash?.start, slash?.query]);

  /** Re-reads the /name under the caret after any edit or caret move. */
  const syncSlash = (element: HTMLTextAreaElement) => {
    const caret = element.selectionStart;
    const next = caret === element.selectionEnd ? slashQueryAt(element.value, caret) : null;
    setSlash((current) =>
      current && next && current.start === next.start && current.end === next.end && current.query === next.query
        ? current
        : next,
    );
    if (!next || next.start !== dismissed) setDismissed(null);
  };

  // The caret to restore after a pick. It is applied in the same commit as
  // the new text, before the next keystroke can land at the old position.
  const pendingCaret = useRef<number | null>(null);
  useLayoutEffect(() => {
    const caret = pendingCaret.current;
    const element = textareaRef.current;
    if (caret === null || !element) return;
    pendingCaret.current = null;
    element.focus();
    element.setSelectionRange(caret, caret);
  }, [text]);

  const pickSkill = (match: SkillMatch) => {
    if (!slash) return;
    const next = insertSkill(text, slash, match.skill.name);
    pendingCaret.current = next.caret;
    setText(next.text);
    setSlash(null);
  };

  // One line at rest; grows with the text up to MAX_HEIGHT_SHARE of the
  // window, then scrolls inside.
  useLayoutEffect(() => {
    const element = textareaRef.current;
    if (!element) return;
    const fit = () => {
      const max = Math.round(window.innerHeight * MAX_HEIGHT_SHARE);
      element.style.height = "0px";
      const height = Math.min(max, element.scrollHeight);
      element.style.height = `${height}px`;
      element.style.overflowY = element.scrollHeight > max ? "auto" : "hidden";
    };
    fit();
    window.addEventListener("resize", fit);
    return () => window.removeEventListener("resize", fit);
  }, [text, reason]);

  const submit = async () => {
    const value = text.trim();
    if (!hasContent || imagesBlocked || reason || sending) return;
    setSlash(null);
    setSending(true);
    try {
      const sent = await onSend(
        value,
        refs.map((ref) => ref.id),
        images.ids,
      );
      if (sent) {
        setText("");
        setRefs([]);
        images.clear();
      }
    } finally {
      setSending(false);
      textareaRef.current?.focus();
    }
  };

  if (reason) {
    const lamp = dockLamp(status);
    return (
      <div className="composer-shell">
        <div className="composer-dock" role="status" data-status={status}>
          <span
            className="lamp"
            data-status={status}
            data-lit={lamp.lit ? "true" : undefined}
            data-hollow={lamp.hollow ? "true" : undefined}
            data-flash={lamp.flash ? "true" : undefined}
            aria-hidden="true"
          />
          <span className="composer-dock__text">{reason}</span>
        </div>
      </div>
    );
  }

  // The tools row (artifact, image, key hints) shows while the composer is in
  // use: focused, holding text or attachments, or receiving a drop.
  const expanded =
    focused || Boolean(text.trim()) || refs.length > 0 || images.items.length > 0 || dragging;
  // On a review task Mark done is the view's proceed face; Send stays plain.
  const sendVariant = status === "review" ? "secondary" : "primary";

  return (
    <div className="composer-shell">
      <div
        ref={composerRef}
        className="composer"
        data-dragging={dragging ? "true" : undefined}
        data-expanded={expanded ? "true" : undefined}
        onFocus={() => setFocused(true)}
        onBlur={(event) => {
          const next = event.relatedTarget;
          if (next instanceof Node && composerRef.current?.contains(next)) return;
          // A file dialog or a popover can take focus without leaving the
          // composer for good; check where focus settled.
          window.requestAnimationFrame(() => {
            if (!composerRef.current?.contains(document.activeElement)) setFocused(false);
          });
        }}
        {...dropProps}
      >
        <label className="sr-only" htmlFor="task-composer">
          {t("composer.label", { agent: agentLabel(agentKind) })}
        </label>
        <ArtifactRefChips
          className="composer__refs"
          refs={refs}
          onRemove={(id) => setRefs((current) => current.filter((ref) => ref.id !== id))}
        />
        <PendingImageStrip className="composer__images" attachments={images} />
        {menuOpen ? (
          <SkillMenu
            listId={menuId}
            query={slash.query}
            matches={matches}
            active={active}
            loading={skills.loading && !skills.skills.length}
            failed={skills.failed && !skills.skills.length}
            agentLabel={agentLabel(agentKind)}
            onPick={pickSkill}
            onHover={setActive}
          />
        ) : null}
        <div className="composer__row">
          <TextArea
            id="task-composer"
            ref={textareaRef}
            label={t("composer.field.label", { agent: agentLabel(agentKind) })}
            isLabelHidden
            containerClassName="composer__field"
            controlClassName="composer__textarea"
            value={text}
            onChange={(value, event) => {
              setText(value);
              syncSlash(event.currentTarget);
            }}
            onSelect={(event) => syncSlash(event.currentTarget as HTMLTextAreaElement)}
            onBlur={() => setSlash(null)}
            onPaste={(event) => {
              if (!sending) pasteImages(event, images);
            }}
            placeholder={t("composer.field.placeholder", { agent: agentLabel(agentKind) })}
            rows={1}
            isDisabled={sending}
            aria-describedby="task-composer-hint"
            aria-autocomplete="list"
            aria-controls={menuOpen ? menuId : undefined}
            aria-activedescendant={
              menuOpen && matches.length ? skillOptionId(menuId, active) : undefined
            }
            onKeyDown={(event) => {
              if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                event.preventDefault();
                void submit();
                return;
              }
              if (!menuOpen) return;
              if (event.key === "Escape") {
                // Keep the Escape from reaching the page or a dialog.
                event.preventDefault();
                event.stopPropagation();
                setDismissed(slash.start);
                return;
              }
              if (!matches.length || event.nativeEvent.isComposing) return;
              if (event.key === "ArrowDown") {
                event.preventDefault();
                setActive((current) => (current + 1) % matches.length);
              } else if (event.key === "ArrowUp") {
                event.preventDefault();
                setActive((current) => (current - 1 + matches.length) % matches.length);
              } else if ((event.key === "Enter" && !event.shiftKey) || event.key === "Tab") {
                event.preventDefault();
                const match = matches[active];
                if (match) pickSkill(match);
              }
            }}
          />
          <Button
            label={t("composer.send.label")}
            variant={sendVariant}
            size="sm"
            className="composer__send"
            icon={sending ? undefined : <Icon name="send" size={13} />}
            onClick={() => void submit()}
            isDisabled={disabled || !hasContent || imagesBlocked}
            tooltip={images.uploading ? t("composer.send.waitingImages") : undefined}
          >
            {sending ? (
              t("common.sending")
            ) : (
              <span className="composer__send-label">{t("common.send")}</span>
            )}
          </Button>
        </div>
        <div
          className="composer__footer"
          onMouseDown={(event) => {
            // Keep focus in the composer when a tool is clicked: some browsers
            // do not focus a clicked button, and the row would fold away
            // under the pointer before the click lands.
            if (event.target instanceof Element && event.target.closest("button")) {
              event.preventDefault();
            }
          }}
        >
          <div className="composer__tools">
            <ArtifactPicker
              selectedIds={refs.map((ref) => ref.id)}
              onPick={(ref) => setRefs((current) => [...current, ref])}
              onDone={() => textareaRef.current?.focus()}
              projectId={projectId}
              placement="up"
              disabled={sending}
            />
            <ImageAttachButton
              attachments={images}
              disabled={sending}
              onDone={() => textareaRef.current?.focus()}
            />
            <span className="composer__hint" id="task-composer-hint">
              {tRich("composer.hint", {
                keys: (
                  <>
                    <KeyHint>{isMac ? "⌘" : "Ctrl"}</KeyHint>
                    <KeyHint>↵</KeyHint>
                  </>
                ),
                slash: <KeyHint>/</KeyHint>,
              })}
            </span>
          </div>
        </div>
      </div>
    </div>
  );
}
