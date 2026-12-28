import { useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { errorMessage, getTaskWatchers, watchTask, type TaskWatchers } from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { formatList } from "../lib/format";
import { useViewer } from "../lib/viewer";
import { Icon } from "./Icon";

/** Who a task's needs-input and review alerts reach by name, as one sentence. */
function audience(data: TaskWatchers): string {
  const owner = data.owner?.name;
  const watchers = formatList(data.watchers.map((person) => person.name));
  if (owner && watchers) return t("taskWatch.reach.both", { owner, watchers });
  if (owner) return t("taskWatch.reach.owner", { owner });
  if (watchers) return t("taskWatch.reach.watchers", { watchers });
  return t("taskWatch.reach.nobody");
}

/**
 * Watch on a task's header: the signed-in person's needs-input
 * and review alerts for it, beside the person who briefed it. Hidden
 * without an account, where every alert reaches everyone.
 */
export function TaskWatch({ taskId }: { taskId: string }): ReactNode {
  const { user } = useViewer();
  const api = useApi((signal) => getTaskWatchers(taskId, signal), [taskId, user?.id], {
    enabled: Boolean(user),
  });
  const [busy, setBusy] = useState(false);
  const data = api.data;
  if (!user || !data) return null;

  const briefed = data.why === "briefed";
  const reach = audience(data);
  const hint = briefed
    ? t("taskWatch.hint.briefed", { reach })
    : data.watching
      ? t("taskWatch.hint.watching", { reach })
      : t("taskWatch.hint.watch", { reach });
  const label = data.watching ? t("taskWatch.watching") : t("taskWatch.watch");

  const toggle = async () => {
    if (busy || briefed) return;
    setBusy(true);
    try {
      const next = await watchTask(taskId, !data.watching);
      api.setData(next);
      toast.success(next.watching ? t("taskWatch.toast.on") : t("taskWatch.toast.off"));
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Button
      label={label}
      variant="ghost"
      size="sm"
      className="detail-action"
      icon={<Icon name="bell" size={14} />}
      onClick={() => void toggle()}
      isDisabled={busy || briefed}
      aria-pressed={data.watching}
      tooltip={hint}
    >
      <span className="detail-action__label">{label}</span>
    </Button>
  );
}
