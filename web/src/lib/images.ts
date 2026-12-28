import type { ImageRef } from "./api";

/** The server's cap on images attached to one brief or message. */
export const MAX_IMAGE_REFS = 8;

/** The server's cap on one image (internal/orchestrator/images.go). */
export const MAX_IMAGE_BYTES = 10 * 1024 * 1024;

/** The types the server accepts; it sniffs the bytes, this is a fast pre-check. */
export const ACCEPTED_IMAGE_TYPES = ["image/png", "image/jpeg", "image/gif", "image/webp"];

const EXTENSIONS: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
};

/** The file extension the server gives an accepted image type, else "img". */
export function imageExtension(mime: string | undefined): string {
  return (mime && EXTENSIONS[mime]) || "img";
}

/**
 * The list the server appends to a brief or message that carries images
 * (internal/orchestrator/images.go renderImageRefs). It always comes last:
 *
 *   ## Attached images
 *   The human attached these images. …
 *   - <name> (<mime>, id <id>) → <file>
 */
const IMAGES_HEADING = "## Attached images";
const IMAGES_INTRO =
  "The human attached these images. Delta Agent wrote each one to the file shown; open every one with your image or file-reading tool and look at it before you act.";
const IMAGE_LINE = /^- (.+) \(([^,()]+), id ([A-Za-z0-9_-]+)\) → (\S+)$/;

export interface ParsedImageRef {
  id: string;
  name: string;
  mime: string;
  file: string;
}

/**
 * Splits the image list off a user message. The list is the last "Attached
 * images" heading, at the start of the message or of a line, and every
 * bullet under it must parse; anything else leaves the text untouched.
 */
export function splitImageRefs(content: string): { text: string; images: ParsedImageRef[] } {
  const at = content.lastIndexOf(IMAGES_HEADING);
  if (at < 0 || (at > 0 && content[at - 1] !== "\n")) return { text: content, images: [] };
  const lines = content.slice(at + IMAGES_HEADING.length).split("\n");
  const images: ParsedImageRef[] = [];
  for (const raw of lines) {
    const line = raw.trimEnd();
    if (!line.startsWith("- ")) continue;
    const match = IMAGE_LINE.exec(line);
    if (!match) return { text: content, images: [] };
    images.push({ name: match[1], mime: match[2], id: match[3], file: match[4] });
  }
  if (!images.length) return { text: content, images: [] };
  return { text: content.slice(0, at).trimEnd(), images };
}

/** Renders the list the way the server does, for the mock and queued briefs. */
export function withImageRefsText(text: string, refs: ImageRef[]): string {
  if (!refs.length) return text;
  const lines = refs.map((ref) => {
    const name = ref.name.split(/\s+/).filter(Boolean).join(" ") || "image";
    const ext = imageExtension(ref.mime);
    return `- ${name} (${ref.mime}, id ${ref.id}) → .delta-agent-artifacts/images/${ref.id}.${ext}`;
  });
  const list = [IMAGES_HEADING, IMAGES_INTRO, ...lines].join("\n");
  const body = text.trimEnd();
  return body ? `${body}\n\n${list}` : list;
}

/** The image files in a paste or drop, in order. */
export function imageFilesFrom(data: DataTransfer | null): File[] {
  if (!data) return [];
  const files: File[] = [];
  if (data.items?.length) {
    for (const item of Array.from(data.items)) {
      if (item.kind !== "file" || !item.type.startsWith("image/")) continue;
      const file = item.getAsFile();
      if (file) files.push(file);
    }
    return files;
  }
  for (const file of Array.from(data.files ?? [])) {
    if (file.type.startsWith("image/")) files.push(file);
  }
  return files;
}

/** True while a drag carries files, so a drop target can light up. */
export function dragHasFiles(data: DataTransfer | null): boolean {
  return Boolean(data && Array.from(data.types ?? []).includes("Files"));
}

export { formatBytes } from "./artifacts";
