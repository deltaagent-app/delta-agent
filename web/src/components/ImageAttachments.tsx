import { IconButton } from "@astryxdesign/core/IconButton";
import { useRef, useState, type ClipboardEvent, type DragEvent, type ReactNode } from "react";
import type { ImageAttachments } from "../hooks/useImageAttachments";
import { imageUrl } from "../lib/api";
import { t } from "../i18n";
import { ACCEPTED_IMAGE_TYPES, MAX_IMAGE_REFS, dragHasFiles, imageFilesFrom } from "../lib/images";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";

/** A button that opens the file picker for images. */
export function ImageAttachButton({
  attachments,
  disabled,
  onDone,
}: {
  attachments: ImageAttachments;
  disabled?: boolean;
  /** Called after the picker closes, to return focus to the text. */
  onDone?: () => void;
}): ReactNode {
  const inputRef = useRef<HTMLInputElement | null>(null);
  return (
    <>
      <Button
        label={t("imageAttachments.attach")}
        variant="ghost"
        size="sm"
        icon={<Icon name="image" size={13} />}
        tooltip={
          attachments.full
            ? t("imageAttachments.attach.full", { count: MAX_IMAGE_REFS })
            : t("imageAttachments.attach.tooltip")
        }
        isDisabled={disabled || attachments.full}
        className="image-attach__trigger"
        onClick={() => inputRef.current?.click()}
      />
      <input
        ref={inputRef}
        type="file"
        accept={ACCEPTED_IMAGE_TYPES.join(",")}
        multiple
        hidden
        tabIndex={-1}
        onChange={(event) => {
          attachments.add(Array.from(event.currentTarget.files ?? []));
          event.currentTarget.value = "";
          onDone?.();
        }}
      />
    </>
  );
}

/** Images waiting to be sent: thumbnails with their upload state. */
export function PendingImageStrip({
  attachments,
  className,
}: {
  attachments: ImageAttachments;
  className?: string;
}): ReactNode {
  const { items, notice, remove } = attachments;
  if (!items.length && !notice) return null;
  return (
    <div className={`image-strip ${className ?? ""}`.trim()}>
      {items.length ? (
        <ul className="image-strip__list" aria-label={t("imageAttachments.pending.aria")}>
          {items.map((item) => (
            <li
              key={item.key}
              className="image-thumb image-thumb--pending"
              data-status={item.status}
              title={item.error ? t("imageAttachments.itemError", { name: item.name, error: item.error }) : item.name}
            >
              <img src={item.previewUrl} alt={item.name} className="image-thumb__img" />
              {item.status !== "ready" ? (
                <span className="image-thumb__state" role="status">
                  {item.status === "uploading"
                    ? t("imageAttachments.uploading")
                    : t("imageAttachments.failed")}
                </span>
              ) : null}
              <IconButton
                label={t("imageAttachments.remove", { name: item.name })}
                icon={<Icon name="close" size={11} />}
                variant="ghost"
                size="sm"
                className="plain-button image-thumb__remove"
                onClick={() => remove(item.key)}
                tooltip={t("common.remove")}
              />
            </li>
          ))}
        </ul>
      ) : null}
      {notice ? (
        <p className="image-strip__notice" role="status">
          {notice}
        </p>
      ) : null}
      {items.some((item) => item.status === "failed") ? (
        <p className="image-strip__notice" role="status">
          {t("imageAttachments.failedNotice", {
            error: items.find((item) => item.status === "failed")?.error ?? t("imageAttachments.failedFallback"),
          })}
        </p>
      ) : null}
    </div>
  );
}

/** Sent images, each opening at full size in a new tab. */
export function ImageThumbs({
  images,
  className,
  label = t("imageAttachments.attached.aria"),
}: {
  images: { id: string; name: string }[];
  className?: string;
  label?: string;
}): ReactNode {
  if (!images.length) return null;
  return (
    <ul className={`image-thumbs ${className ?? ""}`.trim()} aria-label={label}>
      {images.map((image) => (
        <li key={image.id} className="image-thumb">
          <a
            href={imageUrl(image.id)}
            target="_blank"
            rel="noreferrer"
            className="image-thumb__link"
            title={t("imageAttachments.open", { name: image.name })}
          >
            <img
              src={imageUrl(image.id)}
              alt={image.name}
              loading="lazy"
              className="image-thumb__img"
            />
          </a>
        </li>
      ))}
    </ul>
  );
}

/**
 * Takes the images in a paste as attachments. A paste that also carries text
 * keeps the text; image-only clipboard content (a screenshot) is not typed.
 */
export function pasteImages(event: ClipboardEvent<HTMLElement>, attachments: ImageAttachments): void {
  const files = imageFilesFrom(event.clipboardData);
  if (!files.length) return;
  if (!Array.from(event.clipboardData.types).includes("text/plain")) event.preventDefault();
  attachments.add(files);
}

/**
 * Makes an element a drop target for image files. dragging is true while
 * files are held over it, so the target can light up.
 */
export function useImageDrop(
  attachments: ImageAttachments,
  enabled: boolean,
): {
  dragging: boolean;
  dropProps: {
    onDragEnter: (event: DragEvent<HTMLElement>) => void;
    onDragOver: (event: DragEvent<HTMLElement>) => void;
    onDragLeave: (event: DragEvent<HTMLElement>) => void;
    onDrop: (event: DragEvent<HTMLElement>) => void;
  };
} {
  const [dragging, setDragging] = useState(false);
  const depth = useRef(0);
  const accept = (event: DragEvent<HTMLElement>) => enabled && dragHasFiles(event.dataTransfer);
  return {
    dragging: dragging && enabled,
    dropProps: {
      onDragEnter: (event) => {
        if (!accept(event)) return;
        event.preventDefault();
        depth.current += 1;
        setDragging(true);
      },
      onDragOver: (event) => {
        if (!accept(event)) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = "copy";
      },
      onDragLeave: (event) => {
        if (!accept(event)) return;
        depth.current = Math.max(0, depth.current - 1);
        if (depth.current === 0) setDragging(false);
      },
      onDrop: (event) => {
        if (!accept(event)) return;
        event.preventDefault();
        depth.current = 0;
        setDragging(false);
        attachments.add(imageFilesFrom(event.dataTransfer));
      },
    },
  };
}
