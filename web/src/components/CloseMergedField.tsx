import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { useEffect, useState, type ReactNode } from "react";
import { t } from "../i18n";
import { errorMessage, getMergedTasks, type MergedTasks } from "../lib/api";
import { formatList } from "../lib/format";

/** How many titles the choice names before it counts the rest. */
const NAMED = 3;

/**
 * Whether Delta Agent marks a task done after its merge. Switched on, it says
 * which tasks in review are merged already and leaves it to the person whether
 * those count too.
 */
export function CloseMergedField({ projectId, wasOn, value, onChange, existing, onExisting, disabled }: {
  projectId: string;
  /** The setting is on already, so there is nothing to choose about. */
  wasOn: boolean;
  value: boolean;
  onChange: (value: boolean) => void;
  /** Includes the tasks that were merged before. */
  existing: boolean;
  onExisting: (value: boolean) => void;
  disabled: boolean;
}): ReactNode {
  const [found, setFound] = useState<MergedTasks | null>(null);
  const [error, setError] = useState("");
  const asks = value && !wasOn;

  useEffect(() => {
    setFound(null);
    setError("");
    if (!asks) return;
    const abort = new AbortController();
    getMergedTasks(projectId, abort.signal).then(
      setFound,
      (err: unknown) => {
        if (!abort.signal.aborted) setError(errorMessage(err));
      },
    );
    return () => abort.abort();
  }, [asks, projectId]);

  const count = found?.tasks.length ?? 0;
  const titles = found?.tasks.slice(0, NAMED).map(({ title }) => title) ?? [];
  if (count > NAMED) titles.push(t("closeMerged.more", { count: count - NAMED }));
  const rest = found
    ? [
        ...(count ? [] : [t("closeMerged.none")]),
        ...(found.held ? [t("closeMerged.held", { count: found.held })] : []),
        ...(found.unread ? [t("closeMerged.unread", { count: found.unread })] : []),
      ]
    : [];

  return (
    <div className="close-merged">
      <CheckboxInput
        size="sm"
        label={t("closeMerged.label")}
        description={t("closeMerged.description")}
        value={value}
        onChange={onChange}
        isDisabled={disabled}
        className="checkbox-row"
      />
      {asks ? (
        <div className="close-merged__now" aria-live="polite">
          {error ? <p>{t("closeMerged.error", { error })}</p> : null}
          {!found && !error ? <p>{t("closeMerged.looking")}</p> : null}
          {count ? (
            <CheckboxInput
              size="sm"
              label={t("closeMerged.existing", { count })}
              description={t("closeMerged.existing.description", { tasks: formatList(titles) })}
              value={existing}
              onChange={onExisting}
              isDisabled={disabled}
              className="checkbox-row"
            />
          ) : null}
          {rest.length ? <p>{rest.join(" ")}</p> : null}
        </div>
      ) : null}
    </div>
  );
}
