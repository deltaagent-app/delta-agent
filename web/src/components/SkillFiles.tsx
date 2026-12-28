import { PlainButton } from "../lib/astryx";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import {
  errorMessage,
  getSkillFile,
  listSkillFiles,
  type Skill,
  type SkillFileView,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { t, tRich } from "../i18n";
import { fileSize, unsupportedFileMessage } from "../lib/files";
import { FileViewer } from "./FileViewer";
import { Icon } from "./Icon";
import { ErrorText } from "./ErrorText";

/** Where a run writes the files, relative to its working directory. */
function exportFolder(skillId: string): string {
  return `.delta-agent-artifacts/skill-files/${skillId}/`;
}

/**
 * Read-only list of the supporting files loaded with a GitHub skill: path,
 * size and the executable bit. Opening a text file shows it in the file
 * viewer, so a human can check what the skill puts into a task's working
 * directory before attaching it.
 */
export function SkillFiles({ skill }: { skill: Skill }): ReactNode {
  const filesApi = useApi((signal) => listSkillFiles(skill.id, signal), [skill.id]);
  const files = filesApi.data?.files ?? null;
  const [viewer, setViewer] = useState<SkillFileView | null>(null);
  const [viewerNotice, setViewerNotice] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ text: string; tone: "info" | "error" } | null>(null);
  const [opening, setOpening] = useState<string | null>(null);
  const alive = useRef(true);

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const openFile = useCallback(
    async (path: string, from: "list" | "viewer") => {
      setOpening(path);
      if (from === "list") setNotice(null);
      try {
        const file = await getSkillFile(skill.id, path);
        if (!alive.current) return;
        if (file.text) {
          setViewer(file);
          setViewerNotice(null);
        } else if (from === "list") {
          setNotice({ text: unsupportedFileMessage(file), tone: "info" });
        } else {
          setViewerNotice(unsupportedFileMessage(file));
        }
      } catch (error) {
        if (!alive.current) return;
        const text = t("skillFiles.error.open", { path, error: errorMessage(error) });
        if (from === "list") setNotice({ text, tone: "error" });
        else setViewerNotice(text);
      } finally {
        if (alive.current) setOpening(null);
      }
    },
    [skill.id],
  );

  // A relative link in a rendered markdown file opens the linked file when
  // the skill carries it; anything else gets a notice instead of a dead end.
  const navigate = (target: string) => {
    if (files?.some((file) => file.path === target)) {
      void openFile(target, "viewer");
      return;
    }
    setViewerNotice(t("skillFiles.notSupporting", { target }));
  };

  const total = files?.reduce((sum, file) => sum + file.size, 0) ?? 0;

  return (
    <section className="form-field skill-files" aria-labelledby={`skill-files-${skill.id}`}>
      <span className="form-label" id={`skill-files-${skill.id}`}>
        {t("skillFiles.title")}
        {files ? (
          <span className="form-optional">
            {t("skillFiles.summary", { count: files.length, size: fileSize(total) })}
          </span>
        ) : null}
      </span>
      <span className="form-hint">
        {tRich("skillFiles.exportFolderNote", {
          path: () => <code className="mono">{exportFolder(skill.id)}</code>,
        })}
      </span>

      {filesApi.error && !files ? (
        <p className="inline-banner inline-banner--error skill-files__banner" role="alert">
          <Icon name="warning" size={14} />
          <span className="error-sentence">
            {tRich("skillFiles.error.load", { error: <ErrorText error={filesApi.error} /> })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={filesApi.refresh} />
        </p>
      ) : files === null ? (
        <p className="form-hint form-hint--empty" aria-busy="true">
          {t("skillFiles.loading")}
        </p>
      ) : files.length === 0 ? (
        <p className="form-hint form-hint--empty">
          {t("skillFiles.empty")}
        </p>
      ) : (
        <ul className="skill-files__list" aria-label={t("skillFiles.title")}>
          {files.map((file) => (
            <li key={file.path}>
              <PlainButton
                className="skill-files__row"
                onClick={() => void openFile(file.path, "list")}
                aria-busy={opening === file.path}
                tooltip={t("skillFiles.open.tooltip", { path: file.path })}
              >
                <Icon name="file" size={14} className="skill-files__icon" />
                <span className="skill-files__path mono">{file.path}</span>
                {file.executable ? <span className="skill-files__exec">{t("skillFiles.executable")}</span> : null}
                <span className="skill-files__size">{fileSize(file.size)}</span>
              </PlainButton>
            </li>
          ))}
        </ul>
      )}

      {notice ? (
        <p
          className={`inline-banner skill-files__banner${
            notice.tone === "error" ? " inline-banner--error" : ""
          }`}
          role="status"
        >
          <Icon name={notice.tone === "error" ? "warning" : "info"} size={14} />
          <span>{notice.text}</span>
        </p>
      ) : null}

      {viewer ? (
        <FileViewer
          file={viewer}
          notice={viewerNotice}
          busy={opening !== null}
          rootLabel={t("skillFiles.rootLabel")}
          onClose={() => {
            setViewer(null);
            setViewerNotice(null);
          }}
          onNavigate={navigate}
        />
      ) : null}
    </section>
  );
}
