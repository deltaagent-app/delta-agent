import { useViewer, canOperate } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import {
  artifactRawUrl,
  deleteArtifact,
  errorMessage,
  getArtifact,
  isMockMode,
  type ArtifactRef,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useTaskTitles } from "../hooks/useTaskTitles";
import { toast } from "../hooks/useToasts";
import { isArtifactFor } from "../lib/eventRouting";
import { copyText } from "../lib/clipboard";
import { formatDateTime, formatRelative } from "../lib/format";
import { artifactTypeLabel, formatBytes, isImageArtifact } from "../lib/artifacts";
import { t } from "../i18n";
import { imageExtension } from "../lib/images";
import { Link, useNavigate } from "../lib/router";
import { useProject } from "../lib/project";
import { ArtifactDialog } from "../components/ArtifactDialog";
import { ArtifactHistory } from "../components/ArtifactHistory";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { MoreMenu, type MenuAction } from "../components/SaveAsMenu";
import { PanelTabs, Tab } from "../components/PanelTabs";
import { Skeleton } from "../components/Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { PageHelp } from "../components/PageHelp";

type ArtifactTab = "preview" | "source" | "history";

function tabList(): ReadonlyArray<{ key: ArtifactTab; label: string }> {
  return [
    { key: "preview", label: t("artifactDetail.tab.preview") },
    { key: "source", label: t("artifactDetail.tab.source") },
    { key: "history", label: t("artifactDetail.tab.history") },
  ];
}

const SANDBOX = "allow-scripts allow-forms allow-modals allow-popups allow-downloads";

export function ArtifactDetail({
  id,
  onNewTask,
}: {
  id: string;
  /** Opens the new-task form with this artifact already referenced. */
  onNewTask?: (artifacts: ArtifactRef[]) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const navigate = useNavigate();
  const { project } = useProject();
  const refresh = useEventRefresh((event) => isArtifactFor(event, id));
  const api = useApi((signal) => getArtifact(id, signal), [id, refresh]);
  const artifact = api.data ?? null;
  const [tab, setTab] = useState<ArtifactTab>("preview");
  const [editOpen, setEditOpen] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const mock = useMemo(() => isMockMode(), []);
  const taskTitles = useTaskTitles([artifact?.task_id]);
  const [dimensions, setDimensions] = useState<{ id: string; width: number; height: number } | null>(
    null,
  );

  useEffect(() => {
    if (artifact) document.title = t("artifactDetail.documentTitle", { title: artifact.title });
    return () => {
      document.title = t("app.productName");
    };
  }, [artifact]);

  if (api.loading && !artifact) {
    return (
      <section className="page page--artifact">
        <header className="detail-header">
          <Skeleton width={240} height={26} />
          <Skeleton width={120} height={14} />
        </header>
        <Skeleton width="100%" height={520} />
      </section>
    );
  }

  if (!artifact) {
    return (
      <section className="page">
        <EmptyState
          title={t("artifactDetail.unavailable.title")}
          body={api.error ? errorMessage(api.error) : t("artifactDetail.unavailable.missing")}
          action={
            <div className="empty-actions">
              <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
              <Button href="/artifacts" label={t("artifactDetail.back")} variant="ghost" size="sm" />
            </div>
          }
        />
      </section>
    );
  }

  const image = isImageArtifact(artifact);
  // An image has no source to show.
  const tabs = tabList().filter((item) => !image || item.key !== "source");
  const activeTab: ArtifactTab = image && tab === "source" ? "preview" : tab;
  const size =
    dimensions && dimensions.id === artifact.id
      ? `${dimensions.width}×${dimensions.height}`
      : null;

  const copy = async () => {
    const copied = await copyText(artifact.html);
    if (copied) toast.success(t("artifactDetail.toast.copied"));
    else toast.error(t("artifactDetail.toast.clipboard"));
  };

  const download = () => {
    if (image) {
      // The server sends the bytes as an attachment; the mock has a data URL.
      const anchor = document.createElement("a");
      anchor.href = artifactRawUrl(artifact.id, { version: artifact.version, download: true });
      anchor.download = `${slug(artifact.title)}.${imageExtension(artifact.mime)}`;
      anchor.click();
      return;
    }
    const blob = new Blob([artifact.html], { type: "text/html;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = `${slug(artifact.title)}.html`;
    anchor.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  };

  const openRaw = () => {
    window.open(artifactRawUrl(artifact.id), "_blank", "noopener,noreferrer");
  };

  const moreActions: MenuAction[] = [
    ...(image
      ? []
      : [
          {
            key: "copy",
            label: t("artifactDetail.menu.copyHtml"),
            icon: "copy",
            onSelect: () => void copy(),
          } satisfies MenuAction,
        ]),
    {
      key: "download",
      label: t("artifactDetail.menu.download"),
      hint: image ? t("artifactDetail.menu.downloadImage") : t("artifactDetail.menu.downloadHtml"),
      icon: "arrow-down",
      onSelect: download,
    },
    ...(mock
      ? []
      : [
          {
            key: "open",
            label: t("artifactDetail.menu.open"),
            hint: image ? t("artifactDetail.menu.openImage") : t("artifactDetail.menu.openHtml"),
            icon: "external",
            onSelect: openRaw,
          } satisfies MenuAction,
        ]),
    ...(operates ? [{
      key: "delete",
      label: t("artifactDetail.menu.delete"),
      icon: "trash",
      tone: "danger",
      onSelect: () => {
        setDeleteError(null);
        setDeleteOpen(true);
      },
    } satisfies MenuAction] : []),
  ];

  const taskTitle = artifact.task_id ? taskTitles.get(artifact.task_id) : undefined;

  const confirmDelete = async () => {
    if (deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteArtifact(artifact.id);
      toast.success(t("artifactDetail.toast.deleted", { title: artifact.title }));
      navigate("/artifacts");
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <section className="page page--artifact">
      <header className="artifact-header">
        <div className="artifact-header__main">
          <Link to="/artifacts" className="detail-back" aria-label={t("artifactDetail.back")} title={t("artifactDetail.back")}>
            <Icon name="arrow-left" size={15} />
          </Link>
          <div>
            <div className="artifact-header__eyebrow">
              <span className="artifact-type">{artifactTypeLabel(artifact.type)}</span>
              <span className="mono">v{artifact.version}</span>
              {artifact.restored_from ? (
                <span className="mono">{t("artifactDetail.restoredFrom", { version: artifact.restored_from })}</span>
              ) : null}
              <span className="mono">{formatBytes(artifact.size_bytes || artifact.html.length)}</span>
              {size ? <span className="mono">{size}</span> : null}
            </div>
            <div className="page__title-row">
              <h1 className="artifact-header__title">{artifact.title}</h1>
              <PageHelp topic="artifact" />
            </div>
            {artifact.description ? (
              <p className="artifact-header__description">{artifact.description}</p>
            ) : null}
          </div>
        </div>

        <div className="artifact-header__actions">
          {onNewTask && operates ? (
            <Button
              label={t("artifactDetail.newTask.label")}
              variant="ghost"
              size="sm"
              icon={<Icon name="plus" size={13} />}
              tooltip={t("artifactDetail.newTask.tooltip")}
              onClick={() =>
                onNewTask([
                  {
                    id: artifact.id,
                    title: artifact.title,
                    type: artifact.type,
                    ...(artifact.mime ? { mime: artifact.mime } : {}),
                  },
                ])
              }
            />
          ) : null}
          {operates ? (
            <Button
              label={t("common.edit")}
              size="sm"
              icon={<Icon name="edit" size={13} />}
              onClick={() => setEditOpen(true)}
            />
          ) : null}
          <MoreMenu actions={moreActions} label={t("artifactDetail.menu.more")} />
        </div>
      </header>

      <div className="artifact-meta">
        <span>
          <Icon name="folder" size={12} />
          {project?.name ?? t("artifactDetail.meta.project")}
        </span>
        {artifact.task_id ? (
          <span className="artifact-meta__from">
            <Icon name="branch" size={12} />
            {t("artifactDetail.meta.from")}
            <Link
              to={`/tasks/${encodeURIComponent(artifact.task_id)}`}
              className="artifact-meta__task"
              title={artifact.task_id}
            >
              {taskTitle ?? t("artifactDetail.meta.aTask")}
            </Link>
          </span>
        ) : null}
        <span>
          <Icon name="agents" size={12} />
          {artifact.created_by === "agent"
            ? t("artifactDetail.meta.byAgent")
            : t("artifactDetail.meta.byYou")}
        </span>
        <span title={formatDateTime(artifact.updated_at)}>
          <Icon name="clock" size={12} />
          {t("artifactDetail.meta.updated", { when: formatRelative(artifact.updated_at) })}
        </span>
      </div>

      <PanelTabs
        label={t("artifactDetail.tabs.label")}
        className="artifact-tabs"
        hasDivider
        value={activeTab}
        onChange={(value) => setTab(value as ArtifactTab)}
      >
        {tabs.map((item) => (
          <Tab
            key={item.key}
            value={item.key}
            id={`artifact-tab-${item.key}`}
            panelId={`artifact-panel-${item.key}`}
            label={item.label}
            endContent={
              item.key === "source" ? (
                <span className="artifact-tab__count tabular">
                  {artifact.html.split("\n").length}
                  <span className="sr-only"> {t("artifactDetail.tab.lines")}</span>
                </span>
              ) : item.key === "history" && artifact.version > 1 ? (
                <span className="artifact-tab__count tabular">
                  v{artifact.version}
                  <span className="sr-only"> {t("artifactDetail.tab.currentVersion")}</span>
                </span>
              ) : undefined
            }
          />
        ))}
      </PanelTabs>

      {/* Every panel stays in the DOM so each tab's aria-controls resolves; the
          inactive ones are hidden and empty. */}
      <div
        id="artifact-panel-preview"
        role="tabpanel"
        aria-labelledby="artifact-tab-preview"
        hidden={activeTab !== "preview"}
      >
        {activeTab === "preview" ? (
          image ? (
            <ImageViewer
              key={`${artifact.id}:${artifact.version}`}
              src={artifactRawUrl(artifact.id, { version: artifact.version })}
              alt={artifact.description || artifact.title}
              onMeasure={(width, height) => setDimensions({ id: artifact.id, width, height })}
            />
          ) : (
            <div className="artifact-viewer">
              <iframe
                className="artifact-frame"
                title={artifact.title}
                srcDoc={artifact.html}
                sandbox={SANDBOX}
                referrerPolicy="no-referrer"
              />
              <p className="artifact-viewer__note">
                <Icon name="warning" size={12} />
                {t("artifactDetail.preview.note")}
              </p>
            </div>
          )
        ) : null}
      </div>
      {image ? null : (
        <div
          id="artifact-panel-source"
          role="tabpanel"
          aria-labelledby="artifact-tab-source"
          hidden={activeTab !== "source"}
        >
          {activeTab === "source" ? (
            <div className="artifact-source">
              <pre tabIndex={0} aria-label={t("artifactDetail.source.label")}>
                {artifact.html}
              </pre>
            </div>
          ) : null}
        </div>
      )}
      <div
        id="artifact-panel-history"
        role="tabpanel"
        aria-labelledby="artifact-tab-history"
        hidden={activeTab !== "history"}
      >
        {activeTab === "history" ? (
          <ArtifactHistory artifact={artifact} sandbox={SANDBOX} onRestored={() => api.refresh()} />
        ) : null}
      </div>

      {editOpen ? (
        <ArtifactDialog
          artifact={artifact}
          onClose={() => setEditOpen(false)}
          onSaved={() => {
            setEditOpen(false);
            api.refresh();
          }}
        />
      ) : null}

      <ConfirmDialog
        open={operates && deleteOpen}
        title={t("artifactDetail.delete.title", { title: artifact.title })}
        description={image ? t("artifactDetail.delete.descriptionImage") : t("artifactDetail.delete.descriptionHtml")}
        confirmLabel={t("artifactDetail.menu.delete")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) setDeleteOpen(false);
        }}
      />
    </section>
  );
}

function slug(value: string): string {
  const out = value
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
  return out || "artifact";
}

/**
 * An image artifact at fit-to-view size, or at its own pixels in a scrolling
 * frame. A checkerboard shows through transparent pixels.
 */
function ImageViewer({
  src,
  alt,
  onMeasure,
}: {
  src: string;
  alt: string;
  onMeasure: (width: number, height: number) => void;
}): ReactNode {
  const [actual, setActual] = useState(false);
  const [failed, setFailed] = useState(false);

  if (failed) {
    return (
      <div className="artifact-viewer">
        <EmptyState
          title={t("artifactDetail.image.failed.title")}
          body={t("artifactDetail.image.failed.body")}
        />
      </div>
    );
  }

  return (
    <div className="artifact-viewer">
      <div className="artifact-image" data-actual={actual}>
        <img
          src={src}
          alt={alt}
          decoding="async"
          onLoad={(event) =>
            onMeasure(event.currentTarget.naturalWidth, event.currentTarget.naturalHeight)
          }
          onError={() => setFailed(true)}
        />
      </div>
      <p className="artifact-viewer__note artifact-viewer__note--image">
        <PlainButton
          className="link-button"
          aria-pressed={actual}
          onClick={() => setActual((value) => !value)}
        >
          {actual ? t("artifactDetail.image.fit") : t("artifactDetail.image.actual")}
        </PlainButton>
      </p>
    </div>
  );
}
