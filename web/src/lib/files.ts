import type { GitFileStatus, ProjectFile, ProjectGitStatus } from "./api";
import { formatBytes } from "./artifacts";
import { t } from "../i18n";

/** Markdown files get the rendered/plain switch in the viewer. */
export function isMarkdownFile(file: Pick<ProjectFile, "name" | "media_type">): boolean {
  return (
    file.media_type === "text/markdown" ||
    /\.(md|markdown|mdown|mkd|mdx)$/i.test(file.name)
  );
}

/** The keyword the message picks its wording by. */
const FAMILY: { test: (type: string) => boolean; family: string }[] = [
  { test: (type) => type.startsWith("audio/"), family: "audio" },
  { test: (type) => type.startsWith("video/"), family: "video" },
  { test: (type) => type.startsWith("image/"), family: "image" },
  { test: (type) => type.startsWith("font/") || type.includes("font"), family: "font" },
  { test: (type) => type === "application/pdf", family: "pdf" },
  {
    test: (type) =>
      /zip|gzip|x-tar|x-7z|x-rar|x-bzip|x-xz|zstd|java-archive/.test(type),
    family: "archive",
  },
  { test: (type) => type === "application/wasm", family: "wasm" },
];

/**
 * Why the viewer will not open a file, in one sentence. The server decides
 * what is text (UTF-8, no NUL bytes); this only names the family it found.
 */
export function unsupportedFileMessage(file: Pick<ProjectFile, "name" | "media_type">): string {
  const type = file.media_type || "application/octet-stream";
  const family =
    FAMILY.find((entry) => entry.test(type))?.family ??
    (type === "application/octet-stream" ? "binary" : "other");
  return t("files.unsupported", { name: file.name, family, type });
}

/** "3.2 MiB" style size for the viewer header. */
export function fileSize(bytes: number): string {
  return formatBytes(bytes);
}

/**
 * Resolves a link inside a markdown file to another project path, or null
 * when the link leaves the project or is not a relative file link. Fragments
 * and queries are dropped; the viewer opens the file at its top.
 */
export function resolveProjectLink(fromFile: string, href: string): string | null {
  const raw = href.trim();
  if (!raw || raw.startsWith("#") || raw.startsWith("//")) return null;
  if (/^[a-z][a-z0-9+.-]*:/i.test(raw)) return null; // http:, mailto:, data: …
  const bare = raw.split(/[?#]/)[0];
  if (!bare) return null;
  let decoded: string;
  try {
    decoded = decodeURIComponent(bare);
  } catch {
    decoded = bare;
  }
  const base = decoded.startsWith("/")
    ? []
    : fromFile.split("/").slice(0, -1);
  const parts = [...base];
  for (const segment of decoded.split("/")) {
    if (!segment || segment === ".") continue;
    if (segment === "..") {
      if (parts.length === 0) return null; // above the project root
      parts.pop();
      continue;
    }
    parts.push(segment);
  }
  return parts.length ? parts.join("/") : null;
}

/** "1\n2\n3" for the gutter; a trailing newline does not add a line. */
export function lineNumbers(content: string): string {
  if (!content) return "1";
  let count = 1;
  for (let index = 0; index < content.length; index += 1) {
    if (content.charCodeAt(index) === 10) count += 1;
  }
  if (content.endsWith("\n")) count -= 1;
  const out = new Array<string>(count);
  for (let index = 0; index < count; index += 1) out[index] = String(index + 1);
  return out.join("\n");
}

/* ── Git decorations (VS Code's explorer convention) ─────────────────── */

/** Which status a folder shows when several sit below it; higher wins. */
const GIT_RANK: Record<GitFileStatus, number> = {
  ignored: 0,
  untracked: 1,
  added: 2,
  renamed: 3,
  modified: 4,
  deleted: 5,
  conflicted: 6,
};

/** The letter beside a file name. Ignored paths are dimmed, not lettered. */
export const GIT_LETTER: Record<GitFileStatus, string> = {
  modified: "M",
  added: "A",
  deleted: "D",
  renamed: "R",
  untracked: "U",
  ignored: "",
  conflicted: "!",
};

/** A project's git status indexed for lookups while the tree renders. */
export interface GitDecorations {
  /** The status git reported for a path itself. */
  own: Map<string, GitFileStatus>;
  /**
   * The strongest change anywhere below a folder. As in VS Code, ignored and
   * deleted paths do not colour their folders: neither is a row to look at.
   */
  below: Map<string, GitFileStatus>;
}

/** Indexes a status report, or null when the project is not a git checkout. */
export function gitDecorations(status: ProjectGitStatus | null): GitDecorations | null {
  if (!status?.git) return null;
  const own = new Map<string, GitFileStatus>();
  const below = new Map<string, GitFileStatus>();
  for (const { path, status: kind } of status.entries) {
    own.set(path, kind);
    if (kind === "ignored" || kind === "deleted") continue;
    for (let cut = path.lastIndexOf("/"); cut > 0; cut = path.lastIndexOf("/", cut - 1)) {
      const dir = path.slice(0, cut);
      below.set(dir, stronger(below.get(dir), kind) ?? kind);
    }
  }
  return { own, below };
}

/**
 * The status a tree row shows. A path inside an untracked or ignored folder
 * takes that folder's status; a folder also takes the strongest change below
 * it, so a clean folder holding a modified file reads as modified.
 */
export function gitStatusFor(
  decorations: GitDecorations,
  path: string,
  isDir: boolean,
): GitFileStatus | null {
  let status = decorations.own.get(path) ?? coveringStatus(decorations.own, path);
  if (isDir) status = stronger(status, decorations.below.get(path));
  return status ?? null;
}

/** The badge text: a letter for a file, a dot for a folder holding changes. */
export function gitBadge(status: GitFileStatus, isDir: boolean): string {
  if (status === "ignored") return "";
  return isDir ? "●" : GIT_LETTER[status];
}

/** Plain words for the tooltip and screen readers. */
export function gitLabel(status: GitFileStatus, isDir: boolean): string {
  if (isDir) {
    switch (status) {
      case "modified":
        return t("files.git.folder.modified");
      case "added":
        return t("files.git.folder.added");
      case "deleted":
        return t("files.git.folder.deleted");
      case "renamed":
        return t("files.git.folder.renamed");
      case "untracked":
        return t("files.git.folder.untracked");
      case "ignored":
        return t("files.git.ignored");
      case "conflicted":
        return t("files.git.folder.conflicted");
    }
  }
  switch (status) {
    case "modified":
      return t("files.git.file.modified");
    case "added":
      return t("files.git.file.added");
    case "deleted":
      return t("files.git.file.deleted");
    case "renamed":
      return t("files.git.file.renamed");
    case "untracked":
      return t("files.git.file.untracked");
    case "ignored":
      return t("files.git.ignored");
    case "conflicted":
      return t("files.git.file.conflicted");
  }
}

function coveringStatus(
  own: Map<string, GitFileStatus>,
  path: string,
): GitFileStatus | undefined {
  for (let cut = path.lastIndexOf("/"); cut > 0; cut = path.lastIndexOf("/", cut - 1)) {
    const status = own.get(path.slice(0, cut));
    if (status === "untracked" || status === "ignored") return status;
  }
  return undefined;
}

function stronger(
  a: GitFileStatus | undefined,
  b: GitFileStatus | undefined,
): GitFileStatus | undefined {
  if (!a) return b;
  if (!b) return a;
  return GIT_RANK[b] > GIT_RANK[a] ? b : a;
}
