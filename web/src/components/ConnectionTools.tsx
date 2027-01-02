import { useId, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import {
  errorMessage,
  getConnectionTools,
  refreshConnectionTools,
  setConnectionTools,
  type Connection,
  type ConnectionTool,
  type ConnectionToolList,
  type Project,
  type ToolSetting,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { shown, standing, suggested, toolCounts, toolInputs, withEdit, type ToolEdits } from "../lib/connectionTools";
import { formatList, formatRelative } from "../lib/format";
import { useServerEvents } from "../lib/serverEvents";
import { isAdmin, useViewer } from "../lib/viewer";
import { Dialog } from "./Dialog";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";

/*
 * What the sandboxed tasks of a project may do with a connection: a line on
 * its row, and a dialog with a setting per tool. What a tool is called and
 * says about itself is the MCP server's text, which nobody checked: it shows
 * as plain text in a mono face.
 */

/** From how many tools on the list gets a search field. */
const SEARCH_FROM = 8;
/** A description longer than this scrolls in its well, by keyboard too. */
const LONG_TEXT = 240;

const settingText = (setting: ToolSetting): string => {
  switch (setting) {
    case "allow": return t("connectionTools.setting.allow");
    case "ask": return t("connectionTools.setting.ask");
    case "refuse": return t("connectionTools.setting.refuse");
    case "": return t("connectionTools.setting.open");
  }
};

function unavailableText({ unavailable = "", unavailable_code }: ConnectionToolList): string {
  switch (unavailable_code) {
    case "browser_sign_in": return t("connectionTools.unavailable.browser");
    case "git_sign_in": return t("connectionTools.unavailable.git");
    case "no_memory_limit": return t("connectionTools.unavailable.memory");
  }
  return t("connectionTools.unavailable.other", { reason: unavailable });
}

function summary(list: ConnectionToolList): string {
  if (list.connection) {
    switch (standing(list.connection).setting) {
      case "allow": return t("connectionTools.summary.api.allow");
      case "ask": return t("connectionTools.summary.api.ask");
      case "refuse": return t("connectionTools.summary.api.refuse");
      case "": return t("connectionTools.summary.api.open");
    }
  }
  if (!list.tools.length) return t("connectionTools.summary.none");
  const { allow, ask, refuse, open } = toolCounts(list);
  return t("connectionTools.summary.tools", {
    parts: formatList([
      ...(allow ? [t("connectionTools.summary.allow", { count: allow })] : []),
      ...(ask ? [t("connectionTools.summary.ask", { count: ask })] : []),
      ...(refuse ? [t("connectionTools.summary.refuse", { count: refuse })] : []),
      ...(open ? [t("connectionTools.summary.open", { count: open })] : []),
    ]),
  });
}

/** On a connection's row, in a project with the sandbox on. */
export function ConnectionTools({ project, connection }: { project: Project; connection: Connection }): ReactNode {
  const api = useApi((signal) => getConnectionTools(project.id, connection.id, signal), [project.id, connection.id, connection.updated_at], {
    scope: `${project.id}/${connection.id}`,
  });
  useServerEvents((event) => {
    if (event.type === "connection.updated") api.refresh();
  });
  const [open, setOpen] = useState(false);
  const list = api.data;
  if (!list) {
    return api.error ? (
      <p className="library-row__muted">
        <ErrorText error={api.error} />{" "}
        <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
      </p>
    ) : null;
  }
  if (list.unavailable) {
    return (
      <p className="connection-tools__off">
        <Icon name="warning" size={13} />
        <span>{unavailableText(list)}</span>
      </p>
    );
  }
  return (
    <div className="library-row__muted connection-tools__line">
      <span>{summary(list)}</span>
      <Button
        label={t(list.connection ? "connectionTools.open.api" : "connectionTools.open.tools")}
        size="sm"
        variant="secondary"
        aria-label={t("connectionTools.open.label", { connection: connection.name })}
        onClick={() => setOpen(true)}
      />
      {open ? (
        <ConnectionToolsDialog
          project={project}
          connection={connection}
          list={list}
          onList={(next) => api.setData(next)}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </div>
  );
}

function ToolRow({ tool, edits, admin, onEdit }: {
  tool: ConnectionTool;
  edits: ToolEdits;
  admin: boolean;
  onEdit: (edits: ToolEdits) => void;
}): ReactNode {
  const titleId = useId();
  const pick = shown(tool, edits);
  const noMark = pick.setting === "ask" || pick.setting === "refuse" || Boolean(tool.gone);
  // A tool that is gone can only be taken back or made stricter.
  const settings: ToolSetting[] = tool.gone && tool.setting !== "allow" ? ["", "ask", "refuse"] : ["", "allow", "ask", "refuse"];
  const description = tool.description ?? "";
  return (
    <li className="tool-row" role="group" aria-labelledby={titleId} data-tool={tool.tool}>
      <div className="tool-row__main">
        <p className="tool-row__head">
          <bdi className="mono tool-row__name" id={titleId}>{tool.tool}</bdi>
          {tool.gone ? <span className="archived-badge">{t("connectionTools.gone")}</span> : null}
          {tool.changed ? <span className="tool-row__changed">{t("connectionTools.changed", { setting: settingText(tool.setting) })}</span> : null}
        </p>
        {tool.title ? <p className="tool-row__title">{tool.title}</p> : null}
        {description ? (
          <p
            className="tool-row__text"
            tabIndex={description.length > LONG_TEXT ? 0 : undefined}
            aria-label={description.length > LONG_TEXT ? t("connectionTools.description.label", { tool: tool.tool }) : undefined}
          >
            {description}
          </p>
        ) : null}
        {tool.inputs ? <p className="tool-row__note">{t("connectionTools.inputs", { names: tool.inputs })}</p> : null}
        {tool.says_reads ? <p className="tool-row__note">{t("connectionTools.saysReads")}</p> : null}
      </div>
      <div className="tool-row__side">
        <Selector
          label={t("connectionTools.setting.label", { tool: tool.tool })}
          isLabelHidden
          size="sm"
          value={pick.setting || "open"}
          isDisabled={!admin}
          onChange={(next) => {
            if (next) onEdit(withEdit(edits, tool, { ...pick, setting: next === "open" ? "" : (next as ToolSetting) }));
          }}
          options={settings.map((value) => ({ value: value || "open", label: settingText(value) }))}
        />
        <CheckboxInput
          size="sm"
          label={t("connectionTools.reads")}
          value={pick.reads}
          isDisabled={!admin || noMark}
          onChange={(reads) => onEdit(withEdit(edits, tool, { ...pick, reads }))}
        />
      </div>
    </li>
  );
}

function ConnectionToolsDialog({ project, connection, list, onList, onClose }: {
  project: Project;
  connection: Connection;
  list: ConnectionToolList;
  onList: (list: ConnectionToolList) => void;
  onClose: () => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const [edits, setEdits] = useState<ToolEdits>({});
  const [busy, setBusy] = useState<"read" | "save" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const api = list.connection;
  const inputs = toolInputs(list, edits);
  const hints = suggested(list, edits);
  const words = search.trim().toLowerCase();
  const rows = list.tools.filter((tool) => !words || `${tool.tool} ${tool.title ?? ""}`.toLowerCase().includes(words));
  const seen = list.tools.reduce((last, { seen_at = "" }) => (seen_at > last ? seen_at : last), "");

  const run = async (what: "read" | "save", call: () => Promise<ConnectionToolList>): Promise<boolean> => {
    if (busy) return false;
    setBusy(what);
    setError(null);
    try {
      onList(await call());
      return true;
    } catch (failure) {
      setError(errorMessage(failure));
      // What was listed may be stale: show what a next pick is about.
      await getConnectionTools(project.id, connection.id).then(onList, () => undefined);
      return false;
    } finally {
      setBusy(null);
    }
  };
  const save = async () => {
    if (!(await run("save", () => setConnectionTools(project.id, connection.id, inputs)))) return;
    toast.success(t("connectionTools.saved", { connection: connection.name, project: project.name }));
    onClose();
  };
  const read = () => void run("read", () => refreshConnectionTools(project.id, connection.id));

  return (
    <Dialog
      open
      onClose={() => {
        if (busy !== "save") onClose();
      }}
      title={t("connectionTools.dialog.title", { connection: connection.name })}
      description={t("connectionTools.dialog.description", { project: project.name })}
      width={860}
      footer={
        <>
          <Button label={admin ? t("common.cancel") : t("common.close")} variant="ghost" onClick={onClose} isDisabled={busy === "save"} />
          {admin ? (
            <Button
              label={busy === "save" ? t("common.saving") : t("common.save")}
              variant="primary"
              isDisabled={busy !== null || !inputs.length}
              onClick={() => void save()}
            />
          ) : null}
        </>
      }
      footerNote={inputs.length && !api ? t("connectionTools.unsaved", { count: inputs.length }) : undefined}
    >
      <VStack gap={3}>
        {error ? <div className="form-error-banner" role="alert"><ErrorText message={error} /></div> : null}
        {api ? (
          <Selector
            label={t("connectionTools.api.label")}
            description={t("connectionTools.api.description")}
            value={shown(api, edits).setting || "open"}
            isDisabled={!admin}
            onChange={(next) => {
              if (next) setEdits(withEdit(edits, api, { setting: next === "open" ? "" : (next as ToolSetting), reads: false }));
            }}
            options={(["", "allow", "ask", "refuse"] as const).map((value) => ({ value: value || "open", label: settingText(value) }))}
          />
        ) : (
          <>
            <ul className="tool-modes">
              <li>{t("connectionTools.modes.readOnly")}</li>
              <li>{t("connectionTools.modes.ask")}</li>
              <li>{t("connectionTools.modes.sandbox")}</li>
              <li>{t("connectionTools.modes.full")}</li>
            </ul>
            <div className="tool-bar">
              {admin ? (
                <Button
                  label={busy === "read" ? t("connectionTools.reading") : t(list.tools.length ? "connectionTools.readAgain" : "connectionTools.read")}
                  size="sm"
                  icon={<Icon name="retry" size={13} />}
                  isDisabled={busy !== null}
                  onClick={read}
                />
              ) : null}
              {admin && hints.length ? (
                <Button
                  label={t("connectionTools.suggest", { count: hints.length })}
                  size="sm"
                  variant="secondary"
                  isDisabled={busy !== null}
                  onClick={() => setEdits(hints.reduce((all, tool) => withEdit(all, tool, { setting: "allow", reads: true }), edits))}
                />
              ) : null}
              {seen ? <span className="tool-row__note">{t("connectionTools.seen", { when: formatRelative(seen) })}</span> : null}
            </div>
            {hints.length && admin ? <p className="tool-row__note">{t("connectionTools.suggest.note")}</p> : null}
            {list.dropped ? <p className="tool-row__note">{t("connectionTools.dropped", { count: list.dropped })}</p> : null}
            {list.tools.length >= SEARCH_FROM ? (
              <TextInput label={t("connectionTools.search")} isLabelHidden placeholder={t("connectionTools.search")} value={search} onChange={setSearch} />
            ) : null}
            {busy === "read" && !list.tools.length ? <Skeleton width="100%" height={72} /> : null}
            {rows.length ? (
              <ul className="tool-list">
                {rows.map((tool) => <ToolRow key={tool.tool} tool={tool} edits={edits} admin={admin} onEdit={setEdits} />)}
              </ul>
            ) : busy === "read" ? null : (
              <p className="library-row__muted">{words ? t("connectionTools.noMatch") : t("connectionTools.empty")}</p>
            )}
          </>
        )}
      </VStack>
    </Dialog>
  );
}
