import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useRef,
  useState,
  type DragEvent,
  type ReactNode,
} from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { ChatComposerDrawer, type ChatComposerStatus } from "@astryxdesign/core/Chat";
import { Table, TableBody, TableCell, TableHeader, TableHeaderCell, TableRow } from "@astryxdesign/core/Table";
import { CopyButton } from "../../components/CopyButton";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { useApi } from "../../hooks/useApi";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import {
  ApiError,
  createThread,
  deleteThread,
  deleteThreadFile,
  errorMessage,
  getThreadFile,
  listThreadFiles,
  sheetChoiceOf,
  uploadThreadFile,
  type AgentFile,
  type AgentFileColumn,
  type AgentFileLimits,
  type AgentFileProblem,
  type AgentFileSheetChoice,
} from "../../lib/api";
import { formatBytes } from "../../lib/artifacts";
import { formatDateTime, formatList, formatNumber } from "../../lib/format";
import {
  citationStart,
  defaultSheet,
  fileCitations,
  previewTsv,
  sheetAttachable,
  type FileCitation,
} from "../../lib/fileInputs";

/*
 * Private files of an Agent thread: attach (button, keyboard or drop), pick
 * the sheet of a workbook, see them as chips above the composer, inspect
 * what the server read and the problems it found, remove them. Replies show
 * the files and rows they cite.
 */

/** What the file picker offers; the server decides by content, not by these. */
const ACCEPT = [
  ".csv",
  ".tsv",
  ".txt",
  ".xlsx",
  ".xlsm",
  ".xls",
  ".ods",
  "text/csv",
  "text/plain",
  "text/tab-separated-values",
  "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
  "application/vnd.ms-excel.sheet.macroEnabled.12",
  "application/vnd.ms-excel",
  "application/vnd.oasis.opendocument.spreadsheet",
].join(",");

const DEFAULT_LIMITS: AgentFileLimits = { max_bytes: 1 << 20, max_files: 5, max_rows: 20_000, max_columns: 50 };
const PAGE = 50;

/** What a refused upload means, in words; other errors as the API says. */
export function fileErrorText(name: string, error: unknown, limits: AgentFileLimits = DEFAULT_LIMITS): string {
  const code = error instanceof ApiError ? error.code : "";
  const size = formatBytes(limits.max_bytes);
  switch (code) {
    case "file_too_large":
      return t("agentChat.files.error.tooLarge", { name, size });
    case "file_sheet_too_large":
      return t("agentChat.files.error.sheetTooLarge", { name, size });
    case "file_sheet_required":
      return t("agentChat.files.error.sheetRequired", { name });
    case "file_limit":
      return t("agentChat.files.error.limit", { count: limits.max_files });
    case "file_empty":
      return t("agentChat.files.error.empty", { name });
    case "file_not_utf8":
      return t("agentChat.files.error.notUtf8", { name });
    case "file_utf16":
      return t("agentChat.files.error.utf16", { name });
    case "file_spreadsheet":
      return t("agentChat.files.error.spreadsheet", { name });
    case "file_binary":
    case "file_pdf":
    case "file_image":
    case "file_archive":
      return t("agentChat.files.error.unsupported", { name });
    case "illegal_transition":
      return t("agentChat.files.error.archived");
    default:
      return t("agentChat.files.error.other", { name, message: errorMessage(error) });
  }
}

/** One problem the server found, as a sentence for the person. */
export function problemText(problem: AgentFileProblem): string {
  const count = problem.count ?? 0;
  switch (problem.code) {
    case "ragged_rows":
      return t("agentChat.files.problem.ragged", {
        count, row: problem.row ?? 0, line: problem.line ?? 0, expected: problem.expected ?? 0, got: problem.got ?? 0,
      });
    case "bad_quotes":
      return t("agentChat.files.problem.badQuotes", { line: problem.line ?? 0 });
    case "rows_truncated":
      return t("agentChat.files.problem.rowsTruncated", { limit: formatNumber(problem.limit ?? 0), count: formatNumber(count) });
    case "columns_truncated":
      return t("agentChat.files.problem.columnsTruncated", { limit: formatNumber(problem.limit ?? 0), count: formatNumber(count) });
    case "no_header":
      return t("agentChat.files.problem.noHeader");
    case "blank_header":
      return t("agentChat.files.problem.blankHeader", { count });
    case "duplicate_header":
      return t("agentChat.files.problem.duplicateHeader", { count });
    case "no_rows":
      return t("agentChat.files.problem.noRows");
    case "formula_cells":
      return t("agentChat.files.problem.formulaCells", { count });
    case "merged_cells":
      return t("agentChat.files.problem.mergedCells", { count, cell: problem.cell ?? "" });
    case "error_cells":
      return t("agentChat.files.problem.errorCells", { count, cell: problem.cell ?? "" });
    case "formula_no_value":
      return t("agentChat.files.problem.formulaNoValue", { count, cell: problem.cell ?? "" });
    case "control_characters":
      return t("agentChat.files.problem.controlCharacters", { count });
    case "read_as_text":
      return t("agentChat.files.problem.readAsText");
    case "read_as_table":
      return t("agentChat.files.problem.readAsTable");
    case "ambiguous_numbers": {
      const columns = problem.columns ?? [];
      return t("agentChat.files.problem.ambiguousNumbers", {
        count: columns.length || count,
        columns: formatList(columns),
      });
    }
    default:
      return t("agentChat.files.problem.other", { code: problem.code });
  }
}

function fileSummary(file: AgentFile): string {
  const p = file.profile;
  if (file.kind === "text") return t("agentChat.files.textSummary", { lines: p.lines });
  return t("agentChat.files.csvSummary", { rows: p.rows_in_file, columns: p.columns_in_file });
}

function columnType(type: AgentFileColumn["type"]): string {
  switch (type) {
    case "number":
      return t("agentChat.files.type.number");
    case "date":
      return t("agentChat.files.type.date");
    case "boolean":
      return t("agentChat.files.type.boolean");
    case "empty":
      return t("agentChat.files.type.empty");
    default:
      return t("agentChat.files.type.text");
  }
}

/** The thread's files and how to open one, for replies that cite them. */
interface ThreadFilesValue {
  files: AgentFile[];
  inspect(file: AgentFile, citation?: FileCitation): void;
}

const ThreadFilesContext = createContext<ThreadFilesValue>({ files: [], inspect: () => undefined });

export const ThreadFilesProvider = ThreadFilesContext.Provider;

/** Under a reply: the files and rows it says it relies on. */
export function FileSources({ content }: { content: string }): ReactNode {
  const { files, inspect } = useContext(ThreadFilesContext);
  const citations = useMemo(() => fileCitations(content), [content]);
  if (!citations.length) return null;
  return (
    <section className="agent-sources agent-upload-sources" aria-label={t("agentChat.files.sources")}>
      <h3 className="agent-sources__title">{t("agentChat.files.sources")}</h3>
      <ul className="agent-sources__list">
        {citations.map((citation) => {
          const file = files.find((candidate) => candidate.name === citation.name);
          const where = citationWhere(citation);
          const text = where ? `${citation.name} · ${where}` : citation.name;
          return (
            <li key={`${citation.name}:${citation.unit ?? ""}`}>
              {file ? (
                <button
                  type="button"
                  className="agent-upload-source"
                  onClick={() => inspect(file, citation)}
                  aria-label={t("agentChat.files.openCitation", { source: text })}
                >
                  <Icon name="file" size={12} />
                  <span>{text}</span>
                </button>
              ) : (
                <span className="agent-upload-source" data-gone="true">
                  <Icon name="file" size={12} />
                  <span>{text}</span>
                  <span className="agent-sources__host">{t("agentChat.files.notAttached")}</span>
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function citationWhere(citation: FileCitation): string {
  if (!citation.unit || !citation.ranges.length) return "";
  const ranges = citation.ranges
    .map(([from, to]) => (from === to ? formatNumber(from) : `${formatNumber(from)}–${formatNumber(to)}`))
    .join(", ");
  const single = citation.ranges.length === 1 && citation.ranges[0][0] === citation.ranges[0][1];
  return citation.unit === "rows"
    ? t("agentChat.files.citedRows", { count: single ? 1 : 2, ranges })
    : t("agentChat.files.citedLines", { count: single ? 1 : 2, ranges });
}

function FileChip({
  file,
  onInspect,
  onRemove,
  removing,
}: {
  file: AgentFile;
  onInspect: () => void;
  onRemove: () => void;
  removing: boolean;
}): ReactNode {
  const problems = file.profile.problems.length;
  return (
    <li className="agent-upload" data-problems={problems ? "true" : undefined}>
      <Icon name="file" size={14} />
      <span className="agent-upload__text">
        <span className="agent-upload__name" title={file.name}>{file.name}</span>
        <span className="agent-upload__meta">
          {fileSummary(file)}
          {problems ? (
            <span className="agent-upload__problems">
              <Icon name="warning" size={11} />
              {t("agentChat.files.problemCount", { count: problems })}
            </span>
          ) : null}
        </span>
      </span>
      <span className="agent-upload__actions">
        <Button label={t("agentChat.files.inspect")} size="sm" variant="ghost" onClick={onInspect} />
        <IconButton
          label={t("agentChat.files.removeNamed", { name: file.name })}
          tooltip={t("agentChat.files.remove")}
          variant="ghost"
          size="sm"
          icon={<Icon name="close" size={13} />}
          isDisabled={removing}
          onClick={onRemove}
        />
      </span>
    </li>
  );
}

function ColumnsTable({ columns }: { columns: AgentFileColumn[] }): ReactNode {
  return (
    <div className="agent-inspect__scroll" tabIndex={0} role="region" aria-label={t("agentChat.files.columns")}>
      <Table density="compact" aria-label={t("agentChat.files.columns")}>
        <TableHeader>
          <TableRow isHeaderRow>
            <TableHeaderCell scope="col">{t("agentChat.files.column.name")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("agentChat.files.column.type")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("agentChat.files.column.values")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("agentChat.files.column.missing")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("agentChat.files.column.sum")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("agentChat.files.column.range")}</TableHeaderCell>
            <TableHeaderCell scope="col">{t("agentChat.files.column.common")}</TableHeaderCell>
          </TableRow>
        </TableHeader>
        <TableBody>
          {columns.map((column, index) => (
            <TableRow key={`${index}:${column.name}`}>
              <TableCell className="agent-inspect__cell">{column.name}</TableCell>
              <TableCell>{columnType(column.type)}</TableCell>
              <TableCell className="agent-inspect__num">{formatNumber(column.count)}</TableCell>
              <TableCell className="agent-inspect__num" data-missing={column.missing ? "true" : undefined}>
                {formatNumber(column.missing)}
              </TableCell>
              <TableCell className="agent-inspect__num">{column.sum ?? ""}</TableCell>
              <TableCell className="agent-inspect__num">
                {column.min != null ? `${column.min} – ${column.max ?? ""}` : ""}
              </TableCell>
              <TableCell className="agent-inspect__cell">
                {column.top?.map((top) => t("agentChat.files.topValue", { value: top.value, count: formatNumber(top.count) })).join(", ") ?? ""}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

/** What the server read from one file: problems, columns and a page of rows. */
function InspectDialog({
  threadId,
  file,
  citation,
  onClose,
  onRemove,
}: {
  threadId: string;
  file: AgentFile;
  citation?: FileCitation;
  onClose: () => void;
  onRemove: (file: AgentFile) => void;
}): ReactNode {
  const [start, setStart] = useState(() => (citation ? citationStart(citation) : 1));
  const view = useApi((signal) => getThreadFile(threadId, file.id, { start, limit: PAGE }, signal), [threadId, file.id, start]);
  const data = view.data;
  const preview = data?.preview;
  const problems = file.profile.problems;
  const total = file.kind === "csv" ? Math.min(file.profile.rows, file.profile.rows_in_file) : file.profile.lines;
  const cited = (n: number) =>
    citation?.ranges.some(([from, to]) => n >= from && n <= to) && (citation.unit === "rows") === (file.kind === "csv");
  const last = preview?.rows.at(-1)?.n ?? start;
  const tsv = preview
    ? previewTsv(
        file.kind === "csv" ? preview.header : undefined,
        preview.rows.map((row) => (row.cells ? row.cells : [row.text ?? ""])),
      )
    : "";
  const p = file.profile;
  return (
    <Dialog
      open
      onClose={onClose}
      purpose="info"
      width={960}
      title={file.name}
      description={t("agentChat.files.inspectDescription", {
        summary: fileSummary(file),
        size: formatBytes(file.size),
        when: formatDateTime(file.created_at),
      })}
      footerNote={<span className="agent-inspect__note">{t("agentChat.files.inspectNote")}</span>}
      footer={
        <>
          <Button
            label={t("agentChat.files.remove")}
            variant="ghost"
            size="sm"
            icon={<Icon name="trash" size={13} />}
            onClick={() => onRemove(file)}
          />
          <Button label={t("common.close")} variant="secondary" size="sm" onClick={onClose} />
        </>
      }
    >
      <div className="agent-inspect">
        <section aria-labelledby="agent-inspect-problems">
          <h3 id="agent-inspect-problems" className="agent-inspect__heading">
            {t("agentChat.files.problemsHeading")}
          </h3>
          {problems.length ? (
            <ul className="agent-inspect__problems">
              {problems.map((problem, index) => (
                <li key={`${problem.code}:${index}`}>
                  <Icon name="warning" size={13} />
                  <span>{problemText(problem)}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="agent-inspect__ok">
              <Icon name="check" size={13} />
              <span>{t("agentChat.files.noProblems")}</span>
            </p>
          )}
          {p.sheet ? (
            <p className="agent-inspect__read">
              {t("agentChat.files.readFromSheet", { sheet: p.sheet, format: `.${p.workbook}` })}
            </p>
          ) : null}
          <p className="agent-inspect__read">
            {file.kind === "csv"
              ? t("agentChat.files.readAsCsv", {
                  delimiter: p.delimiter === "\t" ? t("agentChat.files.tab") : p.delimiter,
                  rows: p.rows,
                })
              : t("agentChat.files.readAsText")}
          </p>
        </section>
        {file.kind === "csv" && p.columns?.length ? (
          <section aria-labelledby="agent-inspect-columns">
            <h3 id="agent-inspect-columns" className="agent-inspect__heading">{t("agentChat.files.columns")}</h3>
            <ColumnsTable columns={p.columns} />
          </section>
        ) : null}
        <section aria-labelledby="agent-inspect-preview">
          <div className="agent-inspect__bar">
            <h3 id="agent-inspect-preview" className="agent-inspect__heading">
              {preview?.rows.length
                ? t(file.kind === "csv" ? "agentChat.files.previewRows" : "agentChat.files.previewLines", {
                    from: formatNumber(start),
                    to: formatNumber(last),
                    total: formatNumber(total),
                  })
                : t("agentChat.files.preview")}
            </h3>
            <span className="agent-inspect__pager">
              <IconButton
                label={t("agentChat.files.previous")}
                tooltip={t("agentChat.files.previous")}
                variant="ghost"
                size="sm"
                icon={<Icon name="arrow-left" size={13} />}
                isDisabled={start <= 1 || view.loading}
                onClick={() => setStart(Math.max(1, start - PAGE))}
              />
              <IconButton
                label={t("agentChat.files.next")}
                tooltip={t("agentChat.files.next")}
                variant="ghost"
                size="sm"
                icon={<Icon name="arrow-right" size={13} />}
                isDisabled={!preview?.more || view.loading}
                onClick={() => setStart(start + PAGE)}
              />
              {tsv ? <CopyButton value={tsv} label={t("agentChat.files.copyPreview")} /> : null}
            </span>
          </div>
          {view.error ? (
            <p className="agent-inspect__error" role="alert"><ErrorText error={view.error} /></p>
          ) : !preview ? (
            <p role="status">{t("common.loading")}</p>
          ) : (
            <div className="agent-inspect__scroll" tabIndex={0} role="region" aria-label={t("agentChat.files.preview")}>
              <Table density="compact" aria-label={t("agentChat.files.preview")}>
                <TableHeader>
                  <TableRow isHeaderRow>
                    <TableHeaderCell scope="col">{file.kind === "csv" ? t("agentChat.files.rowNumber") : t("agentChat.files.lineNumber")}</TableHeaderCell>
                    {file.kind === "csv" ? (
                      (preview.header ?? []).map((name, index) => (
                        <TableHeaderCell key={`${index}:${name}`} scope="col">{name}</TableHeaderCell>
                      ))
                    ) : (
                      <TableHeaderCell scope="col">{t("agentChat.files.text")}</TableHeaderCell>
                    )}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {preview.rows.map((row) => (
                    <TableRow key={row.n} className="agent-inspect__row" data-cited={cited(row.n) ? "true" : undefined}>
                      <TableCell className="agent-inspect__num">{formatNumber(row.n)}</TableCell>
                      {row.cells ? (
                        (preview.header ?? row.cells).map((_, index) => (
                          <TableCell key={index} className="agent-inspect__cell">
                            {row.cells?.[index] ?? ""}
                          </TableCell>
                        ))
                      ) : (
                        <TableCell className="agent-inspect__cell agent-inspect__line">{row.text ?? ""}</TableCell>
                      )}
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </section>
      </div>
    </Dialog>
  );
}

/** The sheets of a workbook to attach one of, refused until one is picked. */
function SheetDialog({
  name,
  choice,
  onPick,
}: {
  name: string;
  choice: AgentFileSheetChoice;
  onPick: (sheet: string | null) => void;
}): ReactNode {
  const [sheet, setSheet] = useState(() => defaultSheet(choice.sheets, choice.sheet) ?? "");
  const usable = choice.sheets.some(sheetAttachable);
  const describe = (s: AgentFileSheetChoice["sheets"][number]) => {
    const parts = [
      s.rows
        ? t("agentChat.files.sheet.size", { rows: s.rows, columns: s.columns })
        : t("agentChat.files.sheet.empty"),
    ];
    if (s.hidden) parts.push(t("agentChat.files.sheet.hidden"));
    if (s.too_large) parts.push(t("agentChat.files.sheet.tooLarge"));
    return parts.join(" · ");
  };
  return (
    <Dialog
      open
      onClose={() => onPick(null)}
      width={520}
      title={t("agentChat.files.sheet.title", { name })}
      description={t("agentChat.files.sheet.description")}
      footer={
        <>
          <Button label={t("common.cancel")} variant="secondary" size="sm" onClick={() => onPick(null)} />
          <Button
            label={t("agentChat.files.sheet.attach")}
            variant="primary"
            size="sm"
            isDisabled={!sheet}
            onClick={() => onPick(sheet)}
          />
        </>
      }
    >
      <div className="agent-sheets">
        {choice.sheet ? (
          <p className="agent-sheets__missing" role="status">
            {t("agentChat.files.sheet.missing", { sheet: choice.sheet })}
          </p>
        ) : null}
        {usable ? null : <p role="status">{t("agentChat.files.sheet.none")}</p>}
        <RadioList
          label={t("agentChat.files.sheet.label")}
          isLabelHidden
          size="sm"
          value={sheet}
          onChange={setSheet}
        >
          {choice.sheets.map((s) => (
            <RadioListItem
              key={s.name}
              value={s.name}
              label={s.name}
              description={describe(s)}
              isDisabled={!sheetAttachable(s)}
              align="first-line"
            />
          ))}
        </RadioList>
      </div>
    </Dialog>
  );
}

/**
 * Files for the composer of a thread, or of a new chat: picking a file
 * there starts the thread (named after the file) and opens it.
 */
export function useFileInputs({
  id,
  refresh,
  enabled,
  onStatus,
  agentId = "",
  onCreated,
}: {
  id?: string;
  refresh: unknown;
  enabled: boolean;
  onStatus: (status: ChatComposerStatus | null) => void;
  /** The agent a thread started by attaching a file is with. */
  agentId?: string;
  onCreated: (threadId: string) => void;
}): {
  attach: ReactNode;
  drawer: ReactNode;
  dialog: ReactNode;
  dropProps: {
    onDragOver: (event: DragEvent<HTMLElement>) => void;
    onDragLeave: (event: DragEvent<HTMLElement>) => void;
    onDrop: (event: DragEvent<HTMLElement>) => void;
    "data-dropping"?: "true";
  };
  context: ThreadFilesValue;
} {
  const list = useApi((signal) => listThreadFiles(id!, signal), [id, refresh], { enabled: Boolean(id) });
  const files = useMemo(() => (id ? list.data?.files ?? [] : []), [id, list.data]);
  const limits = list.data?.limits ?? DEFAULT_LIMITS;
  const [reading, setReading] = useState<string | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const [inspecting, setInspecting] = useState<{ file: AgentFile; citation?: FileCitation } | null>(null);
  const [dropping, setDropping] = useState(false);
  const [choosing, setChoosing] = useState<{
    name: string;
    choice: AgentFileSheetChoice;
    resolve: (sheet: string | null) => void;
  } | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const attachRef = useRef<HTMLButtonElement>(null);

  /** Asks which sheet of a workbook to attach; null when the person cancels. */
  const pickSheet = useCallback(
    (name: string, choice: AgentFileSheetChoice) =>
      new Promise<string | null>((resolve) => setChoosing({ name, choice, resolve })),
    [],
  );

  const upload = useCallback(
    async (picked: File[]) => {
      if (!picked.length || reading || !enabled) return;
      onStatus(null);
      const room = Math.max(0, limits.max_files - files.length);
      const batch = picked.slice(0, room);
      const errors: string[] = [];
      const warnings: string[] = [];
      if (picked.length > batch.length) errors.push(t("agentChat.files.error.limit", { count: limits.max_files }));
      let threadId = id;
      let created = false;
      let added = 0;
      try {
        for (const file of batch) {
          setReading(file.name);
          // A file that cannot fit is refused here, before it is sent.
          if (file.size > limits.max_bytes) {
            errors.push(fileErrorText(file.name, new ApiError(413, "file_too_large", ""), limits));
            continue;
          }
          if (!threadId) {
            const thread = await createThread(file.name.trim().slice(0, 120) || t("agentChat.untitled"), agentId);
            threadId = thread.id;
            created = true;
          }
          try {
            let stored: AgentFile;
            try {
              stored = await uploadThreadFile(threadId, file);
            } catch (error) {
              // A workbook with several sheets: the person picks one.
              const choice = sheetChoiceOf(error);
              if (!choice) throw error;
              const sheet = await pickSheet(file.name, choice);
              if (sheet === null) continue;
              setReading(`${file.name}: ${sheet}`);
              try {
                stored = await uploadThreadFile(threadId, file, { sheet });
              } catch (retry) {
                errors.push(fileErrorText(`${file.name}: ${sheet}`, retry, limits));
                continue;
              }
            }
            added++;
            const count = stored.profile.problems.length;
            if (count) warnings.push(t("agentChat.files.checkProblems", { name: stored.name, count }));
          } catch (error) {
            errors.push(fileErrorText(file.name, error, limits));
          }
        }
      } catch (error) {
        errors.push(errorMessage(error));
      } finally {
        setReading(null);
      }
      if (created && threadId && !added) {
        // Nothing was attached: the new chat it would have opened goes too.
        void deleteThread(threadId).catch(() => undefined);
      } else if (created && threadId) {
        onCreated(threadId);
      } else if (added) {
        list.refresh();
      }
      if (errors.length) onStatus({ type: "error", message: errors.join(" ") });
      else if (warnings.length) onStatus({ type: "warning", message: warnings.join(" ") });
    },
    [reading, enabled, onStatus, limits, files.length, id, agentId, onCreated, list, pickSheet],
  );

  const remove = useCallback(
    async (file: AgentFile) => {
      if (!id || removing) return;
      setRemoving(file.id);
      try {
        await deleteThreadFile(id, file.id);
        list.setData((prev) => (prev ? { ...prev, files: prev.files.filter((f) => f.id !== file.id) } : prev));
        setInspecting(null);
        onStatus(null);
        toast.success(t("agentChat.files.removed", { name: file.name }));
        // Focus stays in the composer, on the control that adds files.
        window.requestAnimationFrame(() => attachRef.current?.focus());
      } catch (error) {
        toast.error(errorMessage(error));
      } finally {
        setRemoving(null);
        list.refresh();
      }
    },
    [id, removing, list, onStatus],
  );

  const context = useMemo<ThreadFilesValue>(
    () => ({ files, inspect: (file, citation) => setInspecting({ file, citation }) }),
    [files],
  );

  const attach = enabled ? (
    <>
      <IconButton
        ref={attachRef}
        label={t("agentChat.files.attach")}
        tooltip={t("agentChat.files.attachHint", { size: formatBytes(limits.max_bytes), count: limits.max_files })}
        variant="ghost"
        size="sm"
        icon={<Icon name="paperclip" size={15} />}
        isDisabled={Boolean(reading)}
        onClick={() => inputRef.current?.click()}
      />
      <input
        ref={inputRef}
        type="file"
        className="agent-uploads__input"
        accept={ACCEPT}
        multiple
        hidden
        tabIndex={-1}
        onChange={(event) => {
          const picked = Array.from(event.target.files ?? []);
          event.target.value = "";
          void upload(picked);
        }}
      />
    </>
  ) : null;

  const drawer =
    files.length || reading ? (
      <ChatComposerDrawer className="agent-uploads__drawer">
        <ul className="agent-uploads" aria-label={t("agentChat.files.attached", { count: files.length })}>
          {files.map((file) => (
            <FileChip
              key={file.id}
              file={file}
              removing={removing === file.id}
              onInspect={() => setInspecting({ file })}
              onRemove={() => void remove(file)}
            />
          ))}
          {reading ? (
            <li className="agent-upload" data-state="reading" role="status">
              <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
              <span className="agent-upload__text">
                <span className="agent-upload__name">{reading}</span>
                <span className="agent-upload__meta">{t("agentChat.files.reading")}</span>
              </span>
            </li>
          ) : null}
        </ul>
        <p className="agent-uploads__note">
          <span className="agent-uploads__note-long">{t("agentChat.files.drawerNote")}</span>
          <span className="agent-uploads__note-short">{t("agentChat.files.drawerNoteShort")}</span>
        </p>
      </ChatComposerDrawer>
    ) : null;

  const sheetDialog = choosing ? (
    <SheetDialog
      name={choosing.name}
      choice={choosing.choice}
      onPick={(sheet) => {
        setChoosing(null);
        choosing.resolve(sheet);
      }}
    />
  ) : null;

  const inspectDialog =
    id && inspecting ? (
      <InspectDialog
        key={`${inspecting.file.id}:${inspecting.citation ? citationStart(inspecting.citation) : 0}`}
        threadId={id}
        file={inspecting.file}
        citation={inspecting.citation}
        onClose={() => setInspecting(null)}
        onRemove={(file) => void remove(file)}
      />
    ) : null;

  const hasFiles = (event: DragEvent<HTMLElement>) => Array.from(event.dataTransfer.types).includes("Files");
  const dropProps = {
    onDragOver: (event: DragEvent<HTMLElement>) => {
      if (!enabled || !hasFiles(event)) return;
      event.preventDefault();
      event.dataTransfer.dropEffect = "copy";
      setDropping(true);
    },
    onDragLeave: (event: DragEvent<HTMLElement>) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setDropping(false);
    },
    onDrop: (event: DragEvent<HTMLElement>) => {
      if (!enabled || !hasFiles(event)) return;
      event.preventDefault();
      setDropping(false);
      void upload(Array.from(event.dataTransfer.files));
    },
    ...(dropping ? { "data-dropping": "true" as const } : {}),
  };

  const dialog = (
    <>
      {sheetDialog}
      {inspectDialog}
    </>
  );

  return { attach, drawer, dialog, dropProps, context };
}
