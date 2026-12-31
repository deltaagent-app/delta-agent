import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { errorMessage, listBakeOffs, type BakeOffListItem } from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { isTaskListEvent } from "../lib/eventRouting";
import { formatNumber } from "../lib/format";
import { useProject } from "../lib/project";
import { canOperate, useViewer } from "../lib/viewer";
import { t, type MessageKey } from "../i18n";
import { BakeOffRow } from "../components/BakeOffRow";
import { EmptyState } from "../components/EmptyState";
import { PageTitle } from "../components/PageHelp";
import { SkeletonRows } from "../components/Skeleton";

/*
 * Every bake-off of the project: what is ready to compare, what
 * still runs, and what was kept or closed. Each row leads to its comparison.
 */

/** Bake-offs are few; this many rows reaches back far enough. */
const LIST_LIMIT = 200;

interface Group {
  id: "ready" | "running" | "decided";
  title: MessageKey;
  lamp: "review" | "running" | "stopped";
  states: BakeOffListItem["state"][];
}

const GROUPS: Group[] = [
  { id: "ready", title: "bakeOffs.group.ready", lamp: "review", states: ["ready"] },
  { id: "running", title: "bakeOffs.group.running", lamp: "running", states: ["running"] },
  { id: "decided", title: "bakeOffs.group.decided", lamp: "stopped", states: ["kept", "closed"] },
];

export function BakeOffs({
  pollMs,
  onNewTask,
}: {
  pollMs: number;
  onNewTask: () => void;
}): ReactNode {
  const { project } = useProject();
  const operates = canOperate(useViewer().role);
  const refresh = useEventRefresh(
    (event) => isTaskListEvent(event) || event.type === "bake_off.ready",
  );
  const api = useApi((signal) => listBakeOffs({ limit: LIST_LIMIT }, signal), [refresh, project?.id], {
    pollMs,
    scope: project?.id ?? "",
  });
  const list = api.data?.bake_offs;

  return (
    <section className="page page--bake-offs">
      <header className="page__header">
        <div>
          <PageTitle topic="bake-offs">{t("nav.bakeOffs")}</PageTitle>
          <p className="page__subtitle">{t("bakeOffs.subtitle")}</p>
        </div>
      </header>

      {!list && api.error ? (
        <EmptyState
          title={t("bakeOffs.error.title")}
          body={errorMessage(api.error)}
          action={<Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />}
        />
      ) : null}
      {!list && !api.error ? (
        <div className="panel" aria-busy="true">
          <SkeletonRows rows={4} height={78} />
        </div>
      ) : null}
      {list && list.length === 0 ? (
        <EmptyState
          title={t("bakeOffs.empty.title")}
          body={t("bakeOffs.empty.body")}
          action={operates ? <Button label={t("bakeOffs.empty.action")} size="sm" onClick={onNewTask} /> : undefined}
        />
      ) : null}
      {list
        ? GROUPS.map((group) => {
            const rows = list.filter((bakeOff) => group.states.includes(bakeOff.state));
            if (!rows.length) return null;
            return (
              <section key={group.id} data-tour="bake-offs" className="section board__section" aria-labelledby={`bake-offs-${group.id}`}>
                <div className="section__head">
                  <h2 className="section__title" id={`bake-offs-${group.id}`}>
                    <span
                      className="lamp section__lamp"
                      data-status={group.lamp}
                      data-lit={group.id !== "decided"}
                      aria-hidden="true"
                    />
                    {t(group.title)}
                    <span className="section__count">{formatNumber(rows.length)}</span>
                  </h2>
                </div>
                <div className="runs panel">
                  {rows.map((bakeOff) => (
                    <BakeOffRow key={bakeOff.id} bakeOff={bakeOff} />
                  ))}
                </div>
              </section>
            );
          })
        : null}
    </section>
  );
}
