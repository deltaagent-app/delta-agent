import { useEffect, useRef, useState, type ChangeEvent, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import {
  errorMessage,
  importPack,
  listPackStarters,
  previewPack,
  type PackConflictPolicy,
  type PackPreviewItem,
  type PackPreviewResponse,
  type PackStarterSummary,
} from "../lib/api";
import { t } from "../i18n";
import { useProject } from "../lib/project";
import { toast } from "../hooks/useToasts";
import { TextInput } from "../lib/astryx";
import { Dialog } from "./Dialog";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { PanelTabs, Tab } from "./PanelTabs";

type PackTab = "file" | "url" | "starters";

function kindLabel(kind: PackPreviewItem["kind"]): string {
  switch (kind) {
    case "profile":
      return t("packImportDialog.kind.profile");
    case "skill":
      return t("packImportDialog.kind.skill");
    case "rubric":
      return t("packImportDialog.kind.rubric");
    case "template":
      return t("packImportDialog.kind.template");
    case "memory":
      return t("packImportDialog.kind.memory");
  }
}

function actionLabel(action: PackPreviewItem["action"]): string {
  switch (action) {
    case "add":
      return t("packImportDialog.action.add");
    case "conflict":
      return t("packImportDialog.action.conflict");
    case "unchanged":
      return t("packImportDialog.action.unchanged");
    case "skip":
      return t("packImportDialog.action.skip");
  }
}

/**
 * Imports a portable Platform pack (YAML/JSON file, pasted content, git URL,
 * or curated starter pack) into the selected project, always showing a diff
 * preview before writing anything.
 */
export function PackImportDialog({
  open,
  onClose,
  onImported,
  initialTab = "file",
}: {
  open: boolean;
  onClose: () => void;
  onImported: () => void;
  initialTab?: PackTab;
}): ReactNode {
  const { project } = useProject();
  const [tab, setTab] = useState<PackTab>(initialTab);
  const [url, setUrl] = useState("");
  const [content, setContent] = useState("");
  const [selectedStarter, setSelectedStarter] = useState<string>("");
  const [starters, setStarters] = useState<PackStarterSummary[]>([]);
  const [startersLoading, setStartersLoading] = useState(false);

  const [previewData, setPreviewData] = useState<PackPreviewResponse | null>(null);
  const [activeRequest, setActiveRequest] = useState<{
    url?: string;
    starter?: string;
    content?: string;
  } | null>(null);
  const [onConflict, setOnConflict] = useState<PackConflictPolicy>("skip");
  const [clearUnavailableAgent, setClearUnavailableAgent] = useState(false);

  const [previewing, setPreviewing] = useState(false);
  const [importing, setImporting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (!open) {
      abortRef.current?.abort();
      return;
    }
    setTab(initialTab);
    setUrl("");
    setContent("");
    setSelectedStarter("");
    setPreviewData(null);
    setActiveRequest(null);
    setOnConflict("skip");
    setClearUnavailableAgent(false);
    setError(null);
    setPreviewing(false);
    setImporting(false);

    let cancelled = false;
    setStartersLoading(true);
    listPackStarters()
      .then((res) => {
        if (!cancelled) setStarters(res.starters);
      })
      .catch(() => {
        if (!cancelled) setStarters([]);
      })
      .finally(() => {
        if (!cancelled) setStartersLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [open, initialTab]);

  useEffect(() => () => abortRef.current?.abort(), []);

  const runPreview = async (input: { url?: string; starter?: string; content?: string }) => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    setPreviewing(true);
    setError(null);
    setPreviewData(null);
    setActiveRequest(null);
    try {
      const res = await previewPack(input, controller.signal);
      if (controller.signal.aborted) return;
      setPreviewData(res);
      setActiveRequest(input);
    } catch (err) {
      if (!controller.signal.aborted) setError(errorMessage(err));
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null;
        setPreviewing(false);
      }
    }
  };

  const onFileChange = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (!file) return;
    try {
      const text = await file.text();
      setContent(text);
      setError(null);
      void runPreview({ content: text });
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      if (fileRef.current) fileRef.current.value = "";
    }
  };

  const submitFile = (event: FormEvent) => {
    event.preventDefault();
    if (!content.trim()) {
      setError(t("packImportDialog.error.content"));
      return;
    }
    void runPreview({ content });
  };

  const submitUrl = (event: FormEvent) => {
    event.preventDefault();
    if (!url.trim()) {
      setError(t("packImportDialog.error.url"));
      return;
    }
    void runPreview({ url: url.trim() });
  };

  const runImport = async () => {
    if (!activeRequest || !previewData || importing) return;
    setImporting(true);
    setError(null);
    try {
      const res = await importPack({
        ...activeRequest,
        on_conflict: onConflict,
        clear_unavailable_agent: clearUnavailableAgent,
      });
      toast.success(
        t("packImportDialog.toast.imported", {
          name: res.name || previewData.preview.name || t("packImportDialog.defaultName"),
          created: res.created,
          updated: res.updated,
          skipped: res.skipped,
        }),
      );
      onImported();
      onClose();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setImporting(false);
    }
  };

  const busy = previewing || importing;
  const preview = previewData?.preview ?? null;
  const hasConflicts = (preview?.counts.conflict ?? 0) > 0;
  const hasWarnings = (preview?.warnings?.length ?? 0) > 0;
  const canImport =
    Boolean(preview && activeRequest) &&
    !busy &&
    (preview!.counts.add > 0 || (hasConflicts && onConflict !== "skip"));

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("packImportDialog.title")}
      description={
        project
          ? t("packImportDialog.description.project", { project: project.name })
          : t("packImportDialog.description.noProject")
      }
      width={720}
      footerNote={
        preview
          ? t("packImportDialog.note.counts", {
              add: preview.counts.add,
              conflict: preview.counts.conflict,
              unchanged: preview.counts.unchanged,
              skip: preview.counts.skip,
            })
          : t("packImportDialog.note.preview")
      }
      footer={
        <>
          <Button label={t("common.cancel")} isDisabled={importing} onClick={onClose} />
          <Button
            label={importing ? t("packImportDialog.importing") : t("packImportDialog.import")}
            variant="primary"
            isDisabled={!canImport}
            onClick={() => void runImport()}
          />
        </>
      }
    >
      <VStack gap={4}>
        <PanelTabs
          label={t("packImportDialog.tabs.label")}
          className="import-dialog__tabs"
          hasDivider
          value={tab}
          onChange={(value) => {
            const next = (value === "url" || value === "starters" ? value : "file") as PackTab;
            setTab(next);
            setError(null);
            setPreviewData(null);
            setActiveRequest(null);
          }}
        >
          <Tab value="file" id="pack-tab-file" panelId="pack-panel" label={t("packImportDialog.tab.file")} />
          <Tab value="url" id="pack-tab-url" panelId="pack-panel" label={t("packImportDialog.tab.url")} />
          <Tab value="starters" id="pack-tab-starters" panelId="pack-panel" label={t("packImportDialog.tab.starters")} />
        </PanelTabs>

        <div id="pack-panel" role="tabpanel" aria-labelledby={`pack-tab-${tab}`}>
          {tab === "file" ? (
            <form onSubmit={submitFile} noValidate>
              <VStack gap={3}>
                <div className="github-skills__row">
                  <input
                    ref={fileRef}
                    type="file"
                    aria-label={t("packImportDialog.file.choose")}
                    accept=".yaml,.yml,.json,application/json,application/yaml,text/yaml"
                    style={{ display: "none" }}
                    onChange={(e) => void onFileChange(e)}
                  />
                  <Button
                    label={t("packImportDialog.file.choose")}
                    size="sm"
                    icon={<Icon name="folder" size={13} />}
                    isDisabled={busy || !project}
                    onClick={() => fileRef.current?.click()}
                  />
                  <Button
                    label={previewing ? t("packImportDialog.previewing") : t("packImportDialog.preview")}
                    type="submit"
                    size="sm"
                    icon={<Icon name="search" size={13} />}
                    isDisabled={busy || !project || !content.trim()}
                  />
                </div>
                <TextArea
                  label={t("packImportDialog.file.label")}
                  placeholder={t("packImportDialog.file.placeholder")}
                  rows={6}
                  value={content}
                  onChange={(value) => {
                    setContent(value);
                    setError(null);
                  }}
                  isDisabled={busy || !project}
                />
              </VStack>
            </form>
          ) : null}

          {tab === "url" ? (
            <form className="github-skills__form" onSubmit={submitUrl} noValidate>
              <div className="github-skills__row">
                <TextInput
                  label={t("packImportDialog.url.label")}
                  description={t("packImportDialog.url.hint")}
                  hasAutoFocus
                  containerClassName="github-skills__url"
                  controlClassName="input--mono"
                  inputMode="url"
                  value={url}
                  onChange={(value) => {
                    setUrl(value);
                    setError(null);
                  }}
                  placeholder="https://github.com/owner/repo"
                  autoComplete="off"
                  hasSpellCheck={false}
                  isDisabled={busy || !project}
                />
                <Button
                  label={previewing ? t("packImportDialog.previewing") : t("packImportDialog.preview")}
                  type="submit"
                  icon={<Icon name="search" size={13} />}
                  isDisabled={busy || !project || !url.trim()}
                />
              </div>
            </form>
          ) : null}

          {tab === "starters" ? (
            <section className="import-group">
              {startersLoading ? (
                <p className="import-dialog__note">{t("packImportDialog.starters.loading")}</p>
              ) : starters.length === 0 ? (
                <p className="import-dialog__note">{t("packImportDialog.starters.empty")}</p>
              ) : (
                <ul className="import-group__rows">
                  {starters.map((starter) => {
                    const active = selectedStarter === starter.id;
                    return (
                      <li key={starter.id}>
                        <div className="github-skills__item" data-selected={active}>
                          <span className="import-row__text">
                            <span className="import-row__name">{starter.name}</span>
                            <span className="github-skills__description">{starter.description}</span>
                          </span>
                          <Button
                            label={t("packImportDialog.preview")}
                            size="sm"
                            variant={active ? "primary" : "ghost"}
                            isDisabled={busy || !project}
                            onClick={() => {
                              setSelectedStarter(starter.id);
                              void runPreview({ starter: starter.id });
                            }}
                          />
                        </div>
                      </li>
                    );
                  })}
                </ul>
              )}
            </section>
          ) : null}
        </div>

        {error ? (
          <p className="form-error-banner" role="alert">
            <ErrorText message={error} />
          </p>
        ) : null}

        {previewing ? (
          <p className="import-dialog__note" role="status">
            {t("packImportDialog.previewing")}
          </p>
        ) : null}

        {preview ? (
          <VStack gap={3}>
            <div className="github-skills__summary">
              <span className="github-skills__repo mono">{preview.name || t("packImportDialog.defaultName")}</span>
              <span className="tag-chip">v{preview.version}</span>
              {previewData?.source?.ref ? <span className="tag-chip">{previewData.source.ref}</span> : null}
              {previewData?.commit_sha ? (
                <span className="github-skills__commit mono" title={previewData.commit_sha}>
                  {previewData.commit_sha.slice(0, 7)}
                </span>
              ) : null}
            </div>

            <p className="inline-banner github-skills__trust">
              <Icon name="warning" size={14} />
              <span>{t("packImportDialog.trust")}</span>
            </p>

            {hasWarnings ? (
              <VStack gap={2}>
                {preview.warnings!.map((warning, i) => (
                  <p key={i} className="inline-banner inline-banner--error" role="status">
                    <Icon name="warning" size={14} />
                    <span>{warning}</span>
                  </p>
                ))}
                <CheckboxInput
                  size="sm"
                  label={t("packImportDialog.clearUnavailable")}
                  value={clearUnavailableAgent}
                  onChange={(checked) => setClearUnavailableAgent(checked)}
                />
              </VStack>
            ) : null}

            {hasConflicts ? (
              <Selector
                label={t("packImportDialog.onConflict.label")}
                value={onConflict}
                onChange={(value) =>
                  setOnConflict(
                    value === "rename" || value === "replace" ? value : "skip",
                  )
                }
                options={[
                  { value: "skip", label: t("packImportDialog.onConflict.skip") },
                  { value: "rename", label: t("packImportDialog.onConflict.rename") },
                  { value: "replace", label: t("packImportDialog.onConflict.replace") },
                ]}
              />
            ) : null}

            <section className="import-group">
              <header className="import-group__head">
                <span className="import-group__project">
                  {t("packImportDialog.items.count", { count: preview.items.length })}
                </span>
              </header>
              <ul className="import-group__rows">
                {preview.items.map((item, idx) => (
                  <li key={`${item.kind}:${item.name}:${idx}`}>
                    <div className="github-skills__item" data-loaded={item.action === "unchanged" || item.action === "skip"}>
                      <span className="import-row__text">
                        <span className="import-row__name">
                          {item.name}
                        </span>
                        <span className="import-row__meta">
                          {kindLabel(item.kind)}
                          {item.summary ? ` · ${item.summary}` : ""}
                          {item.notes?.length ? ` · ${item.notes.join(" · ")}` : ""}
                        </span>
                        {item.changes && item.changes.length > 0 ? (
                          <details className="github-skills__preview">
                            <summary>
                              {t("packImportDialog.diff.summary", { count: item.changes.length })}
                            </summary>
                            <pre>
                              {item.changes
                                .map((c) => `${c.field}:\n- ${c.before || "(empty)"}\n+ ${c.after || "(empty)"}`)
                                .join("\n\n")}
                            </pre>
                          </details>
                        ) : null}
                      </span>
                      <span className="github-skills__notes">
                        <span className="builtin-badge">{actionLabel(item.action)}</span>
                      </span>
                    </div>
                  </li>
                ))}
              </ul>
            </section>
          </VStack>
        ) : null}
      </VStack>
    </Dialog>
  );
}
