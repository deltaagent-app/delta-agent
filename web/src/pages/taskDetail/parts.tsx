import type { ReactNode } from "react";
import type { TaskSpend } from "../../lib/api";
import { useClock } from "../../hooks/useClock";
import { usePhone } from "../../hooks/usePhone";
import { formatCost } from "../../lib/format";
import { t } from "../../i18n";
import { Link } from "../../lib/router";
import { CopyButton } from "../../components/CopyButton";
import { Icon } from "../../components/Icon";
import { Skeleton } from "../../components/Skeleton";

export function MetaRow({
  label,
  value,
  copy,
  mono = true,
}: {
  label: string;
  value?: string;
  copy?: boolean;
  mono?: boolean;
}): ReactNode {
  return (
    <div className="meta-row">
      <span className="meta-row__label">{label}</span>
      <span className={`meta-row__value ${mono ? "mono" : ""}`} title={value}>
        <span className="meta-row__text">{value || "—"}</span>
        {copy && value ? <CopyButton value={value} label={t("taskDetail.meta.copy", { label })} /> : null}
      </span>
    </div>
  );
}

/**
 * A MetaRow whose value reads the clock: a relative time or a running
 * duration. Only the row renders when its text changes.
 */
export function ClockMetaRow({
  label,
  value,
  mono,
}: {
  label: string;
  value: (now: number) => string;
  mono?: boolean;
}): ReactNode {
  const text = useClock(value);
  return <MetaRow label={label} value={text} mono={mono} />;
}

/** A related task, named by its title; the id lives under Identifiers. */
export function RelationLink({
  taskId,
  label,
  title,
}: {
  taskId: string;
  label: string;
  title?: string;
}): ReactNode {
  return (
    <Link className="relation-link" to={`/tasks/${encodeURIComponent(taskId)}`}>
      <Icon name="branch" size={12} />
      <span className="relation-link__text">
        <span className="relation-link__label">{label}</span>
        <span className="relation-link__title" data-unknown={title ? undefined : "true"}>
          {title || t("taskDetail.relation.anotherTask")}
        </span>
      </span>
      <Icon name="chevron-right" size={12} />
    </Link>
  );
}

/** Why a task waits in needs_input with no dialog: it reached its task limit. */
export function SpendPausedNotice({ spend }: { spend: TaskSpend }): ReactNode {
  const spent = formatCost(spend.since_reply_usd);
  return (
    <div className="callout callout--warning spend-paused" role="status">
      <Icon name="warning" size={14} />
      <div className="callout__body">
        <p className="callout__title">{t("taskDetail.spendPaused.title")}</p>
        <p className="callout__text">
          {spend.limit_usd === null
            ? t("taskDetail.spendPaused.textNoAmount", { spent })
            : t("taskDetail.spendPaused.text", { spent, limit: formatCost(spend.limit_usd) })}
        </p>
      </div>
    </div>
  );
}

export function TaskSkeleton(): ReactNode {
  const phone = usePhone();
  return (
    <section className="page page--task" aria-busy="true">
      <div className="detail-body">
        <div className="detail-main">
          {phone ? (
            <div className="task-phone-title">
              <Skeleton width="62%" height={18} />
            </div>
          ) : (
            <div className="task-action-bar">
              <div className="task-action-bar__inner">
                <div className="task-bar__lead">
                  <Skeleton width={36} height={36} />
                </div>
                <div className="task-header__actions">
                  <Skeleton width={96} height={32} />
                  <Skeleton width={88} height={32} />
                </div>
              </div>
            </div>
          )}
          <div className="detail-scroll conversation__scroll">
            {phone ? null : (
              <header className="task-header">
                <div className="task-header__inner">
                  <Skeleton width="48%" height={26} />
                  <div className="detail-meta">
                    <Skeleton width={84} height={14} />
                    <Skeleton width={120} height={14} />
                    <Skeleton width={180} height={14} />
                  </div>
                </div>
              </header>
            )}
            <div className="conversation__inner">
              <Skeleton width="100%" height={72} />
              <Skeleton width={110} height={12} />
              <Skeleton width="76%" height={13} />
              <Skeleton width="62%" height={13} />
              <Skeleton width="88%" height={38} />
            </div>
          </div>
        </div>
      </div>
    </section>
  );
}
