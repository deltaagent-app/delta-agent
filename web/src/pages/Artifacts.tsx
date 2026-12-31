import { useViewer, canOperate } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { useMemo, useState, type ReactNode } from "react";
import {
  artifactRawUrl,
  errorMessage,
  listArtifacts,
  type ArtifactSummary,
  type ArtifactType,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useTaskTitles } from "../hooks/useTaskTitles";
import { isArtifactEvent } from "../lib/eventRouting";
import { formatRelative } from "../lib/format";
import {
  artifactTypeLabel,
  artifactTypes,
  formatBytes,
  isImageArtifact,
} from "../lib/artifacts";
import { t, tRich } from "../i18n";
import { Link, useLocation, useNavigate } from "../lib/router";
import { ArtifactDialog } from "../components/ArtifactDialog";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { Skeleton } from "../components/Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";

function typeFrom(value: string | null): ArtifactType | "" {
  return artifactTypes().some((item) => item.value === value)
    ? (value as ArtifactType)
    : "";
}

export function Artifacts(): ReactNode {
  const operates = canOperate(useViewer().role);
  const refresh = useEventRefresh(isArtifactEvent);
  const location = useLocation();
  const navigate = useNavigate();
  const params = useMemo(() => new URLSearchParams(location.search), [location.search]);
  const query = params.get("q") ?? "";
  const type = typeFrom(params.get("type"));
  const [createOpen, setCreateOpen] = useState(false);

  const artifactsApi = useApi(
    (signal) => listArtifacts({ q: query.trim() || undefined, type }, signal),
    [refresh, query, type],
  );
  const artifacts = artifactsApi.data?.artifacts ?? [];
  const taskIds = useMemo(() => artifacts.map((artifact) => artifact.task_id), [artifacts]);
  const taskTitles = useTaskTitles(taskIds);

  const navigateWith = (patch: Record<string, string | undefined>) => {
    const next = new URLSearchParams(location.search);
    for (const [key, value] of Object.entries(patch)) {
      if (value === undefined || value === "") next.delete(key);
      else next.set(key, value);
    }
    const search = next.toString();
    navigate(`/artifacts${search ? `?${search}` : ""}`, { replace: true });
  };

  return (
    <section className="page page--artifacts">
      <header className="page__header">
        <div>
          <PageTitle topic="artifacts">{t("nav.artifacts")}</PageTitle>
          <p className="page__subtitle">
            {t("artifacts.subtitle")}
          </p>
        </div>
        <div className="page__actions">
          {operates ? (
            <Button
              label={t("artifacts.action.new")}
              variant="primary"
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => setCreateOpen(true)}
            />
          ) : null}
        </div>
      </header>

      <div className="filterbar filterbar--row library-filterbar">
        <TextInput
          label={t("artifacts.search.label")}
          isLabelHidden
          containerClassName="filter-search"
          startIcon={<Icon name="search" size={14} />}
          hasClear
          value={query}
          onChange={(value) => navigateWith({ q: value || undefined })}
          placeholder={t("artifacts.search.label")}
          hasSpellCheck={false}
        />

        <Selector
          label={t("artifacts.filter.type")}
          isLabelHidden
          containerClassName="filter-select"
          value={type || "all"}
          onChange={(value) => navigateWith({ type: value === "all" ? undefined : value })}
          options={[
            { value: "all", label: t("artifacts.filter.allTypes") },
            ...artifactTypes().map((item) => ({ value: item.value, label: item.label })),
          ]}
        />
      </div>

      {artifactsApi.error && artifactsApi.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          {tRich("artifacts.error.refresh", {
            error: <ErrorText error={artifactsApi.error} />,
          })}
          <PlainButton label={t("common.retry")} className="link-button" onClick={artifactsApi.refresh} />
        </div>
      ) : null}

      {artifactsApi.loading && !artifactsApi.data ? (
        <div className="artifact-grid artifact-grid--loading">
          {[0, 1, 2].map((item) => (
            <Skeleton key={item} width="100%" height={148} />
          ))}
        </div>
      ) : artifactsApi.error && !artifactsApi.data ? (
        <EmptyState
          title={t("artifacts.error.title")}
          body={errorMessage(artifactsApi.error)}
          action={
            <Button label={t("common.tryAgain")} size="sm" onClick={artifactsApi.refresh} />
          }
        />
      ) : artifacts.length ? (
        <ul className="artifact-grid" data-tour="artifacts">
          {artifacts.map((artifact) => (
            <ArtifactCard
              key={artifact.id}
              artifact={artifact}
              taskTitle={artifact.task_id ? taskTitles.get(artifact.task_id) : undefined}
            />
          ))}
        </ul>
      ) : (
        <EmptyState
          title={
            query || type
              ? t("artifacts.empty.filtered.title")
              : t("artifacts.empty.title")
          }
          body={
            query || type
              ? t("artifacts.empty.filtered.body")
              : t("artifacts.empty.body")
          }
          action={
            query || type ? (
              <Button
                label={t("common.clearFilters")}
                size="sm"
                onClick={() => navigateWith({ q: undefined, type: undefined })}
              />
            ) : (
              (operates ? <Button label={t("artifacts.action.new")} size="sm" onClick={() => setCreateOpen(true)} /> : null)
            )
          }
        />
      )}

      <div className="list-footnote">
        <span>{t("artifacts.count", { count: artifacts.length })}</span>
        <Link to="/library?tab=skills&q=artifact" className="section__link list-footnote__link">
          {t("artifacts.skillsLink")} <Icon name="chevron-right" size={11} />
        </Link>
      </div>

      {createOpen ? (
        <ArtifactDialog
          onClose={() => setCreateOpen(false)}
          onSaved={(artifact) => {
            setCreateOpen(false);
            navigate(`/artifacts/${encodeURIComponent(artifact.id)}`);
          }}
        />
      ) : null}
    </section>
  );
}

/**
 * The title is the card's link and stretches over the whole plate; the source
 * task is a second link layered above it, so the two never nest.
 */
function ArtifactCard({
  artifact,
  taskTitle,
}: {
  artifact: ArtifactSummary;
  taskTitle?: string;
}): ReactNode {
  return (
    <li className="artifact-card" data-type={artifact.type}>
      <div className="artifact-card__head">
        <span className="artifact-type">{artifactTypeLabel(artifact.type)}</span>
        <span className="artifact-card__version mono">v{artifact.version}</span>
      </div>
      {isImageArtifact(artifact) ? (
        <div className="artifact-card__thumb">
          <img
            src={artifactRawUrl(artifact.id, { version: artifact.version })}
            alt=""
            loading="lazy"
            decoding="async"
          />
        </div>
      ) : null}
      <h2 className="artifact-card__title">
        <Link
          to={`/artifacts/${encodeURIComponent(artifact.id)}`}
          className="artifact-card__link"
        >
          {artifact.title}
        </Link>
      </h2>
      {artifact.description ? (
        <p className="artifact-card__description">{artifact.description}</p>
      ) : (
        <p className="artifact-card__description artifact-card__description--none">
          {t("artifacts.card.noDescription")}
        </p>
      )}
      <div className="artifact-card__foot">
        <span className="artifact-card__meta">
          {artifact.task_id ? (
            <>
              <span className="artifact-card__from">{t("artifacts.card.from")}</span>
              <Link
                to={`/tasks/${encodeURIComponent(artifact.task_id)}`}
                className="artifact-card__task"
                title={artifact.task_id}
              >
                {taskTitle ?? t("artifacts.card.aTask")}
              </Link>
            </>
          ) : (
            <span className="artifact-card__from">{t("artifacts.card.createdHere")}</span>
          )}
          <span className="artifact-card__from" aria-hidden="true">·</span>
          <span className="artifact-card__from">{formatBytes(artifact.size_bytes)}</span>
        </span>
        <time
          className="artifact-card__time tabular"
          dateTime={artifact.updated_at}
          title={artifact.updated_at}
        >
          {formatRelative(artifact.updated_at)}
        </time>
      </div>
    </li>
  );
}
