import type { ReactNode } from "react";
import { stripAnsi } from "../lib/format";
import { t } from "../i18n";
import { CopyButton } from "./CopyButton";
import { Icon } from "./Icon";

const MAX_LINES = 1_500;

type DiffLineKind = "file" | "hunk" | "add" | "del" | "meta" | "context";

interface DiffLine {
  kind: DiffLineKind;
  text: string;
}

/**
 * True when the content is a unified diff: it must have at least one hunk
 * header and either a `diff --git` line or a `---`/`+++` file pair.
 */
export function isUnifiedDiff(input: string): boolean {
  if (!input) return false;
  const text = stripAnsi(input).replace(/\r\n/g, "\n");
  if (!/(^|\n)@@ .*@@/.test(text)) return false;
  const hasGitHeader = /(^|\n)diff --git /.test(text);
  const hasFileHeaders =
    /(^|\n)--- .+/.test(text) && /(^|\n)\+\+\+ .+/.test(text);
  return hasGitHeader || hasFileHeaders;
}

function classifyDiff(text: string): DiffLine[] {
  return text.split("\n").map((line) => {
    if (line.startsWith("diff --git ")) return { kind: "file", text: line };
    if (line.startsWith("--- ") || line.startsWith("+++ ")) {
      return { kind: "file", text: line };
    }
    if (line.startsWith("@@")) return { kind: "hunk", text: line };
    if (line.startsWith("+")) return { kind: "add", text: line };
    if (line.startsWith("-")) return { kind: "del", text: line };
    if (
      line.startsWith("index ") ||
      line.startsWith("new file mode ") ||
      line.startsWith("deleted file mode ") ||
      line.startsWith("old mode ") ||
      line.startsWith("new mode ") ||
      line.startsWith("similarity index ") ||
      line.startsWith("rename from ") ||
      line.startsWith("rename to ") ||
      line.startsWith("Binary files ") ||
      line.startsWith("\\ No newline")
    ) {
      return { kind: "meta", text: line };
    }
    return { kind: "context", text: line };
  });
}

function diffStats(lines: DiffLine[]): {
  added: number;
  removed: number;
  files: number;
} {
  let added = 0;
  let removed = 0;
  let gitFiles = 0;
  let newFiles = 0;
  for (const line of lines) {
    if (line.kind === "add") added += 1;
    else if (line.kind === "del") removed += 1;
    else if (line.kind === "file") {
      if (line.text.startsWith("diff --git ")) gitFiles += 1;
      else if (line.text.startsWith("+++ ") && !line.text.startsWith("+++ /dev/null")) {
        newFiles += 1;
      }
    }
  }
  return { added, removed, files: gitFiles || newFiles };
}

function DiffPre({
  lines,
  truncated,
}: {
  lines: DiffLine[];
  truncated: boolean;
}): ReactNode {
  return (
    <>
      <pre className="diff-block__code" tabIndex={0} aria-label={t("diffBlock.aria.diff")}>
        {lines.map((line, index) => (
          <span
            key={index}
            className={`diff-line diff-line--${line.kind}`}
            data-kind={line.kind}
          >
            {line.text}
            {"\n"}
          </span>
        ))}
      </pre>
      {truncated ? (
        <div className="diff-block__footer">
          {t("diffBlock.truncated", { count: MAX_LINES })}
        </div>
      ) : null}
    </>
  );
}

/**
 * Renders unified diff text with file headers, hunk headers, additions and
 * deletions. Horizontal scrolling is contained inside the block.
 *
 * `collapsed` renders the patch inside a tool-call disclosure, matching the
 * other tool payloads.
 */
export function DiffBlock({
  content,
  toolName,
  collapsed = false,
}: {
  content: string;
  toolName?: string;
  collapsed?: boolean;
}): ReactNode {
  const text = stripAnsi(content).replace(/\r\n/g, "\n");
  const allLines = classifyDiff(text);
  const truncated = allLines.length > MAX_LINES;
  const lines = truncated ? allLines.slice(0, MAX_LINES) : allLines;
  const stats = diffStats(lines);

  const statsNode = (
    <>
      <span className="diff-block__stat diff-block__stat--add" aria-label={t("diffBlock.additions", { count: stats.added })}>
        +{stats.added}
      </span>
      <span className="diff-block__stat diff-block__stat--del" aria-label={t("diffBlock.deletions", { count: stats.removed })}>
        -{stats.removed}
      </span>
      {stats.files > 0 ? (
        <span className="diff-block__files">
          {t("diffBlock.files", { count: stats.files })}
        </span>
      ) : null}
    </>
  );

  if (collapsed) {
    return (
      <details className="tool-card diff-block" data-kind="diff">
        <summary className="tool-card__summary">
          <Icon name="chevron-right" size={12} className="tool-card__chevron" />
          <span className="tool-card__kind">{t("diffBlock.kind")}</span>
          {toolName ? <span className="tool-card__name">{toolName}</span> : null}
          {statsNode}
        </summary>
        <div className="tool-card__body">
          <div className="tool-card__body-head">
            <span>{t("diffBlock.patch")}</span>
            <CopyButton value={content} label={t("diffBlock.copy")} />
          </div>
          <DiffPre lines={lines} truncated={truncated} />
        </div>
      </details>
    );
  }

  return (
    <div className="diff-block diff-block--inline" data-kind="diff">
      <div className="diff-block__head">
        <span className="tool-card__kind">{t("diffBlock.kind")}</span>
        {statsNode}
        <span className="diff-block__head-spacer" />
        <CopyButton value={content} label={t("diffBlock.copy")} />
      </div>
      <DiffPre lines={lines} truncated={truncated} />
    </div>
  );
}
