import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  errorMessage,
  importSkillRepo,
  scanSkillRepo,
  type SkillRepoScan,
} from "../lib/api";
import { formatBytes } from "../lib/artifacts";
import { t } from "../i18n";
import { useProject } from "../lib/project";
import { toast } from "../hooks/useToasts";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { PlainButton, TextInput } from "../lib/astryx";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

/** Server caps on one skill's supporting files (skillrepo.DefaultFileLimits). */
const SKILL_FILES_MAX = 200;
const SKILL_FILES_MAX_BYTES = 4 * 1024 * 1024;

/**
 * Loads skills from a GitHub repository: the human pastes an address, the
 * server clones and scans it for SKILL.md folders, and the human picks which
 * to import. Imported skills are grouped under owner/repo in the library.
 * Folders loaded before are listed as loaded; the library's Update action
 * refreshes those.
 */
export function GitHubSkillsDialog({
  open,
  onClose,
  onImported,
  initialUrl = "",
}: {
  open: boolean;
  onClose: () => void;
  onImported: () => void;
  /** Prefills the address and scans it at once (the library's "Add skills"). */
  initialUrl?: string;
}): ReactNode {
  const { project } = useProject();
  const [url, setUrl] = useState(initialUrl);
  const [scan, setScan] = useState<SkillRepoScan | null>(null);
  const [scannedUrl, setScannedUrl] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [scanning, setScanning] = useState(false);
  const [importing, setImporting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const abortRef = useRef<AbortController | null>(null);

  const runScan = async (address: string) => {
    const trimmed = address.trim();
    if (!trimmed) {
      setError(t("gitHubSkillsDialog.error.url"));
      return;
    }
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    setScanning(true);
    setError(null);
    setScan(null);
    setSelected(new Set());
    try {
      const result = await scanSkillRepo(trimmed, controller.signal);
      if (controller.signal.aborted) return;
      setScan(result);
      setScannedUrl(trimmed);
      // Preselect everything not loaded yet: the common case is "all of it".
      setSelected(new Set(result.skills.filter((s) => !s.skill_id).map((s) => s.path)));
    } catch (err) {
      if (!controller.signal.aborted) setError(errorMessage(err));
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null;
        setScanning(false);
      }
    }
  };

  useEffect(() => {
    if (!open) {
      abortRef.current?.abort();
      return;
    }
    setUrl(initialUrl);
    setScan(null);
    setScannedUrl("");
    setSelected(new Set());
    setError(null);
    setScanning(false);
    setImporting(false);
    if (initialUrl) void runScan(initialUrl);
    // runScan only reads state setters and the argument.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, initialUrl]);

  useEffect(() => () => abortRef.current?.abort(), []);

  const selectable = useMemo(
    () => (scan ? scan.skills.filter((skill) => !skill.skill_id) : []),
    [scan],
  );
  const loadedCount = (scan?.skills.length ?? 0) - selectable.length;
  const allSelected = selectable.length > 0 && selectable.every((s) => selected.has(s.path));

  const toggle = (path: string) => {
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(path)) next.delete(path);
      else next.add(path);
      return next;
    });
  };

  const submitScan = (event: FormEvent) => {
    event.preventDefault();
    void runScan(url);
  };

  const runImport = async () => {
    if (!scan || selected.size === 0 || importing) return;
    setImporting(true);
    setError(null);
    try {
      const result = await importSkillRepo(scannedUrl, [...selected]);
      const name = `${result.source.owner}/${result.source.repo}`;
      const values = {
        count: result.created,
        name,
        updated: result.updated,
        omitted: result.omitted_files,
      };
      toast.success(
        result.updated
          ? result.omitted_files
            ? t("gitHubSkillsDialog.toast.importedRefreshedOmitted", values)
            : t("gitHubSkillsDialog.toast.importedRefreshed", values)
          : result.omitted_files
            ? t("gitHubSkillsDialog.toast.importedOmitted", values)
            : t("gitHubSkillsDialog.toast.imported", values),
      );
      onImported();
      onClose();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setImporting(false);
    }
  };

  const repoName = scan ? `${scan.repo.owner}/${scan.repo.repo}` : "";
  const busy = scanning || importing;

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("gitHubSkillsDialog.title")}
      description={
        project
          ? t("gitHubSkillsDialog.description.project", { project: project.name })
          : t("gitHubSkillsDialog.description.noProject")
      }
      width={720}
      footerNote={
        scan
          ? selected.size === 0
            ? loadedCount > 0 && selectable.length === 0
              ? t("gitHubSkillsDialog.note.allLoaded")
              : t("gitHubSkillsDialog.note.choose")
            : t("gitHubSkillsDialog.note.selected", { count: selected.size })
          : t("gitHubSkillsDialog.note.scan")
      }
      footer={
        <>
          <Button label={t("common.cancel")} isDisabled={importing} onClick={onClose} />
          <Button
            label={importing
              ? t("gitHubSkillsDialog.importing")
              : selected.size > 0
                ? t("gitHubSkillsDialog.importCount", { count: selected.size })
                : t("gitHubSkillsDialog.import")}
            variant="primary"
            isDisabled={!scan || selected.size === 0 || busy}
            onClick={() => void runImport()}
          />
        </>
      }
    >
      <VStack gap={4}>
        <form className="github-skills__form" onSubmit={submitScan} noValidate>
          <div className="github-skills__row">
            <TextInput
              label={t("gitHubSkillsDialog.repo.label")}
              description={t("gitHubSkillsDialog.repo.hint", { pattern: "/tree/<branch>/<folder>" })}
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
              label={scanning ? t("gitHubSkillsDialog.scanning") : t("gitHubSkillsDialog.scan")}
              type="submit"
              icon={<Icon name="search" size={13} />}
              isDisabled={busy || !project || !url.trim()}
            />
          </div>
        </form>

        {error ? (
          <p className="form-error-banner" role="alert">
            <ErrorText message={error} />
          </p>
        ) : null}

        {scanning ? (
          <p className="import-dialog__note" role="status">
            {t("gitHubSkillsDialog.cloning")}
          </p>
        ) : null}

        {scan ? (
          <>
            <div className="github-skills__summary">
              <span className="github-skills__repo mono">{repoName}</span>
              {scan.repo.ref ? <span className="tag-chip">{scan.repo.ref}</span> : null}
              {scan.repo.path ? (
                <span className="github-skills__path mono">/{scan.repo.path}</span>
              ) : null}
              <span className="github-skills__commit mono" title={scan.commit_sha}>
                {scan.commit_sha.slice(0, 7)}
              </span>
              <a
                className="link-button github-skills__open"
                href={scan.url}
                target="_blank"
                rel="noreferrer noopener"
              >
                {t("gitHubSkillsDialog.openOnGitHub")}
                <Icon name="external" size={12} />
              </a>
            </div>

            {scan.skills.length > 0 ? (
              <p className="inline-banner github-skills__trust">
                <Icon name="warning" size={14} />
                <span>
                  {t("gitHubSkillsDialog.trust")}
                </span>
              </p>
            ) : null}

            {scan.skills.length === 0 ? (
              <p className="import-dialog__note">
                {scan.repo.path
                  ? t("gitHubSkillsDialog.noneIn", { path: `/${scan.repo.path}` })
                  : t("gitHubSkillsDialog.none")}
              </p>
            ) : (
              <section className="import-group">
                <header className="import-group__head github-skills__head">
                  <span className="import-group__project">
                    {loadedCount > 0
                      ? t("gitHubSkillsDialog.countLoaded", { count: scan.skills.length, loaded: loadedCount })
                      : t("gitHubSkillsDialog.count", { count: scan.skills.length })}
                  </span>
                  {selectable.length > 0 ? (
                    <PlainButton
                      className="link-button"
                      onClick={() =>
                        setSelected(allSelected ? new Set() : new Set(selectable.map((s) => s.path)))
                      }
                    >
                      {allSelected ? t("gitHubSkillsDialog.selectNone") : t("gitHubSkillsDialog.selectAll")}
                    </PlainButton>
                  ) : null}
                </header>
                <ul className="import-group__rows">
                  {scan.skills.map((skill) => {
                    const loaded = Boolean(skill.skill_id);
                    return (
                      <li key={skill.path || "."}>
                        <div className="github-skills__item" data-loaded={loaded}>
                          <span className="import-row__text">
                            {/* The preview's <details> stays outside the
                                checkbox: a CheckboxListItem would toggle on
                                every click inside its row. */}
                            <CheckboxInput
                              size="sm"
                              label={skill.name}
                              description={skill.path ? `/${skill.path}` : t("gitHubSkillsDialog.rootPath")}
                              value={loaded || selected.has(skill.path)}
                              isDisabled={loaded || importing}
                              onChange={() => toggle(skill.path)}
                            />
                            {skill.description ? (
                              <span className="github-skills__description">
                                {skill.description}
                              </span>
                            ) : null}
                            {skill.preview ? (
                              <details className="github-skills__preview">
                                <summary>
                                  {t("gitHubSkillsDialog.instructions", { count: skill.instructions_chars })}
                                </summary>
                                <pre>{skill.preview}</pre>
                              </details>
                            ) : null}
                          </span>
                          <span className="github-skills__notes">
                            {loaded ? <span className="builtin-badge">{t("gitHubSkillsDialog.loadedBadge")}</span> : null}
                            {skill.files > 0 ? (
                              <span
                                className="import-row__note"
                                title={t("gitHubSkillsDialog.files.title")}
                              >
                                {skill.files > SKILL_FILES_MAX || skill.file_bytes > SKILL_FILES_MAX_BYTES
                                  ? t("gitHubSkillsDialog.filesOver", {
                                      count: skill.files,
                                      size: formatBytes(skill.file_bytes),
                                    })
                                  : t("gitHubSkillsDialog.files", {
                                      count: skill.files,
                                      size: formatBytes(skill.file_bytes),
                                    })}
                              </span>
                            ) : null}
                          </span>
                        </div>
                      </li>
                    );
                  })}
                </ul>
              </section>
            )}

            {scan.truncated || scan.skipped > 0 ? (
              <p className="import-dialog__note">
                {scan.truncated && scan.skipped > 0
                  ? t("gitHubSkillsDialog.skipped.both", { count: scan.skipped })
                  : scan.truncated
                    ? t("gitHubSkillsDialog.skipped.truncated")
                    : t("gitHubSkillsDialog.skipped.count", { count: scan.skipped })}
              </p>
            ) : null}
          </>
        ) : null}
      </VStack>
    </Dialog>
  );
}
