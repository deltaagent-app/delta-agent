import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../i18n";
import { formatList } from "../lib/format";
import { errorMessage, uploadImage, type UploadedImage } from "../lib/api";
import { ACCEPTED_IMAGE_TYPES, MAX_IMAGE_BYTES, MAX_IMAGE_REFS, formatBytes } from "../lib/images";

export interface PendingImage {
  /** Stable key for the strip; the server id arrives with the upload. */
  key: string;
  name: string;
  /** A local object URL, so the thumbnail shows before the upload lands. */
  previewUrl: string;
  status: "uploading" | "ready" | "failed";
  image?: UploadedImage;
  error?: string;
}

export interface ImageAttachments {
  items: PendingImage[];
  /** Server ids of the uploaded images, in the order they were added. */
  ids: string[];
  uploading: boolean;
  failed: boolean;
  full: boolean;
  /** Why the last add skipped a file, until the next add or clear. */
  notice: string | null;
  add: (files: File[]) => void;
  remove: (key: string) => void;
  clear: () => void;
}

let nextKey = 0;

/**
 * Images picked, pasted or dropped into a composer. Each one uploads at once
 * (POST /api/images) so a bad file is refused while the human is still
 * writing; the brief or message then names the uploaded ids.
 */
export function useImageAttachments(projectId?: string): ImageAttachments {
  const [items, setItems] = useState<PendingImage[]>([]);
  const [notice, setNotice] = useState<string | null>(null);
  const itemsRef = useRef(items);
  itemsRef.current = items;
  const controllers = useRef(new Map<string, AbortController>());

  const release = useCallback((item: PendingImage) => {
    controllers.current.get(item.key)?.abort();
    controllers.current.delete(item.key);
    URL.revokeObjectURL(item.previewUrl);
  }, []);

  useEffect(
    () => () => {
      for (const item of itemsRef.current) release(item);
    },
    [release],
  );

  const add = useCallback(
    (files: File[]) => {
      if (!files.length) return;
      const skipped: string[] = [];
      const accepted: PendingImage[] = [];
      let room = MAX_IMAGE_REFS - itemsRef.current.length;
      for (const file of files) {
        const name = file.name || "image";
        if (!ACCEPTED_IMAGE_TYPES.includes(file.type)) {
          skipped.push(t("useImageAttachments.skip.type", { name }));
          continue;
        }
        if (file.size > MAX_IMAGE_BYTES) {
          skipped.push(t("useImageAttachments.skip.size", {
              name,
              size: formatBytes(file.size),
              limit: formatBytes(MAX_IMAGE_BYTES),
            }));
          continue;
        }
        if (room <= 0) {
          skipped.push(t("useImageAttachments.skip.count", { count: MAX_IMAGE_REFS }));
          break;
        }
        room -= 1;
        const item: PendingImage = {
          key: `img-${++nextKey}`,
          name,
          previewUrl: URL.createObjectURL(file),
          status: "uploading",
        };
        accepted.push(item);
        const controller = new AbortController();
        controllers.current.set(item.key, controller);
        uploadImage(file, projectId, controller.signal)
          .then((image) => {
            if (controller.signal.aborted) return;
            setItems((current) =>
              current.map((entry) =>
                entry.key === item.key ? { ...entry, status: "ready", image } : entry,
              ),
            );
          })
          .catch((error: unknown) => {
            if (controller.signal.aborted) return;
            setItems((current) =>
              current.map((entry) =>
                entry.key === item.key
                  ? { ...entry, status: "failed", error: errorMessage(error) }
                  : entry,
              ),
            );
          })
          .finally(() => {
            if (controllers.current.get(item.key) === controller) controllers.current.delete(item.key);
          });
      }
      setNotice(
        skipped.length
          ? t("useImageAttachments.skipped", { list: formatList(skipped, { type: "unit" }) })
          : null,
      );
      if (accepted.length) setItems((current) => [...current, ...accepted]);
    },
    [projectId],
  );

  const remove = useCallback(
    (key: string) => {
      const item = itemsRef.current.find((entry) => entry.key === key);
      if (item) release(item);
      setItems((current) => current.filter((entry) => entry.key !== key));
      setNotice(null);
    },
    [release],
  );

  const clear = useCallback(() => {
    for (const item of itemsRef.current) release(item);
    setItems([]);
    setNotice(null);
  }, [release]);

  const ids: string[] = [];
  for (const item of items) if (item.status === "ready" && item.image) ids.push(item.image.id);

  return {
    items,
    ids,
    uploading: items.some((item) => item.status === "uploading"),
    failed: items.some((item) => item.status === "failed"),
    full: items.length >= MAX_IMAGE_REFS,
    notice,
    add,
    remove,
    clear,
  };
}
