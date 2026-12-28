import { IconButton } from "@astryxdesign/core/IconButton";
import {
  useEffect,
  useId,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import { listArtifacts, type ArtifactRef, type ArtifactSummary } from "../lib/api";
import { artifactTypeLabel } from "../lib/artifacts";
import { formatRelative } from "../lib/format";
import { t } from "../i18n";
import { Link } from "../lib/router";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";

/** The server's cap on artifacts referenced by one brief or message. */
export const MAX_ARTIFACT_REFS = 8;

export function toArtifactRef(
  artifact: Pick<ArtifactSummary, "id" | "title" | "type" | "mime">,
): ArtifactRef {
  return {
    id: artifact.id,
    title: artifact.title,
    type: artifact.type,
    ...(artifact.mime ? { mime: artifact.mime } : {}),
  };
}

/**
 * Referenced artifacts as chips. With onRemove they are a pending selection;
 * without, each chip links to the artifact.
 */
export function ArtifactRefChips({
  refs,
  onRemove,
  className,
}: {
  refs: ArtifactRef[];
  onRemove?: (id: string) => void;
  className?: string;
}): ReactNode {
  if (!refs.length) return null;
  return (
    <ul
      className={`artifact-refs ${className ?? ""}`.trim()}
      aria-label={
        onRemove ? t("artifactPicker.refs.pending") : t("artifactPicker.refs.referenced")
      }
    >
      {refs.map((ref) => {
        const title = ref.title.trim() || t("artifactPicker.untitled");
        const label = t("artifactPicker.refLabel", { title, type: artifactTypeLabel(ref.type) });
        return (
          <li key={ref.id} className="artifact-ref" data-removable={onRemove ? "true" : undefined}>
            {onRemove ? (
              <>
                <span className="artifact-ref__body" title={label}>
                  <Icon name="artifacts" size={12} />
                  <span className="artifact-ref__title">{title}</span>
                  <span className="artifact-ref__type">{ref.type}</span>
                </span>
                <IconButton
                  label={t("artifactPicker.remove", { title })}
                  icon={<Icon name="close" size={11} />}
                  variant="ghost"
                  size="sm"
                  className="plain-button artifact-ref__remove"
                  onClick={() => onRemove(ref.id)}
                  tooltip={t("common.remove")}
                />
              </>
            ) : (
              <Link
                to={`/artifacts/${encodeURIComponent(ref.id)}`}
                className="artifact-ref__body artifact-ref__body--link"
                title={t("artifactPicker.open", { label })}
              >
                <Icon name="artifacts" size={12} />
                <span className="artifact-ref__title">{title}</span>
                <span className="artifact-ref__type">{ref.type}</span>
              </Link>
            )}
          </li>
        );
      })}
    </ul>
  );
}

/**
 * A button that opens a search over the project's artifacts. Picking one hands
 * it to onPick; the caller owns the selection and shows it as chips.
 */
export function ArtifactPicker({
  selectedIds,
  onPick,
  onDone,
  projectId,
  placement = "down",
  disabled = false,
}: {
  selectedIds: string[];
  onPick: (ref: ArtifactRef) => void;
  /** Called after a pick or a dismissal, e.g. to return focus to a textarea. */
  onDone?: () => void;
  projectId?: string;
  placement?: "up" | "down";
  disabled?: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [results, setResults] = useState<ArtifactSummary[]>([]);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const [active, setActive] = useState(0);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listId = useId();
  const full = selectedIds.length >= MAX_ARTIFACT_REFS;
  const selectedKey = selectedIds.join(",");

  const close = (returnFocus: boolean) => {
    setOpen(false);
    setQuery("");
    if (!returnFocus) return;
    if (onDone) onDone();
    else triggerRef.current?.focus();
  };

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: MouseEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) close(false);
    };
    document.addEventListener("mousedown", onPointerDown);
    const frame = window.requestAnimationFrame(() => inputRef.current?.focus());
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      window.cancelAnimationFrame(frame);
    };
    // close touches only state setters and refs, so open is the only input.
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    setLoading(true);
    const timer = window.setTimeout(() => {
      listArtifacts({ q: query, limit: 20, project_id: projectId }, controller.signal)
        .then((response) => {
          if (controller.signal.aborted) return;
          const taken = new Set(selectedKey ? selectedKey.split(",") : []);
          setResults(response.artifacts.filter((artifact) => !taken.has(artifact.id)));
          setFailed(false);
          setActive(0);
        })
        .catch(() => {
          if (controller.signal.aborted) return;
          setResults([]);
          setFailed(true);
        })
        .finally(() => {
          if (!controller.signal.aborted) setLoading(false);
        });
    }, 160);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [open, query, projectId, selectedKey]);

  const pick = (artifact: ArtifactSummary) => {
    onPick(toArtifactRef(artifact));
    close(true);
  };

  const onKeyDown = (event: ReactKeyboardEvent<HTMLInputElement>) => {
    if (event.key === "ArrowDown") {
      event.preventDefault();
      setActive((current) => (results.length ? (current + 1) % results.length : 0));
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      setActive((current) =>
        results.length ? (current - 1 + results.length) % results.length : 0,
      );
    } else if (event.key === "Enter") {
      event.preventDefault();
      const artifact = results[active];
      if (artifact) pick(artifact);
    } else if (event.key === "Escape") {
      // Keep the Escape from closing a surrounding dialog.
      event.preventDefault();
      event.stopPropagation();
      close(true);
    } else if (event.key === "Tab") {
      close(false);
    }
  };

  const activeId = results[active] ? `${listId}-${results[active].id}` : undefined;

  return (
    <div className="artifact-picker" ref={rootRef}>
      <Button
        label={t("artifactPicker.trigger")}
        variant="ghost"
        size="sm"
        icon={<Icon name="artifacts" size={13} />}
        tooltip={
          full
            ? t("artifactPicker.trigger.full", { count: MAX_ARTIFACT_REFS })
            : t("artifactPicker.trigger.tooltip")
        }
        isDisabled={disabled || full}
        className="artifact-picker__trigger"
        ref={triggerRef}
        onClick={() => (open ? close(false) : setOpen(true))}
        aria-haspopup="listbox"
        aria-expanded={open}
      />

      {open ? (
        <div className="artifact-picker__popover" data-placement={placement} data-own-escape>
          <TextInput
            ref={inputRef}
            label={t("artifactPicker.find")}
            isLabelHidden
            size="sm"
            startIcon={<Icon name="search" size={14} />}
            isLoading={loading}
            role="combobox"
            value={query}
            onChange={(value) => setQuery(value)}
            onKeyDown={onKeyDown}
            placeholder={t("artifactPicker.find.placeholder")}
            aria-expanded="true"
            aria-controls={listId}
            aria-activedescendant={activeId}
            aria-autocomplete="list"
            hasSpellCheck={false}
            autoComplete="off"
          />
          <div className="artifact-picker__menu" id={listId} role="listbox" aria-label={t("artifactPicker.list.aria")}>
            {results.length ? (
              results.map((artifact, index) => (
                <div
                  key={artifact.id}
                  id={`${listId}-${artifact.id}`}
                  role="option"
                  aria-selected={index === active}
                  className="artifact-option"
                  data-active={index === active}
                  onMouseEnter={() => setActive(index)}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => pick(artifact)}
                >
                  <span className="artifact-option__type">{artifactTypeLabel(artifact.type)}</span>
                  <span className="artifact-option__main">
                    <span className="artifact-option__title">
                      {artifact.title.trim() || t("artifactPicker.untitled")}
                    </span>
                    <span className="artifact-option__meta">
                      {t("artifactPicker.option.meta", {
                        version: artifact.version,
                        updated: formatRelative(artifact.updated_at),
                      })}
                    </span>
                  </span>
                </div>
              ))
            ) : (
              <p className="dependency-picker__empty">
                {loading
                  ? t("artifactPicker.searching")
                  : failed
                    ? t("artifactPicker.error")
                    : query.trim()
                      ? t("artifactPicker.noMatch")
                      : selectedIds.length
                        ? t("artifactPicker.allReferenced")
                        : t("artifactPicker.none")}
              </p>
            )}
          </div>
        </div>
      ) : null}
    </div>
  );
}
