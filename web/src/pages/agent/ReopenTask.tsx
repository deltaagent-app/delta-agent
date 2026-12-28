import { useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Icon } from "../../components/Icon";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { errorMessage, retryTask } from "../../lib/api";
import { canOperate, useViewer } from "../../lib/viewer";

/**
 * Takes back that an agent marked a task done: the task goes on where it was,
 * as Retry on its page does. From then on only a person marks it done.
 */
export function ReopenTask({ id, isDisabled = false, onReopened }: {
  id: string;
  isDisabled?: boolean;
  onReopened: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [busy, setBusy] = useState(false);
  if (!operates) return null;
  const reopen = async () => {
    setBusy(true);
    try {
      await retryTask(id);
    } catch (failure) {
      toast.error(errorMessage(failure));
    }
    setBusy(false);
    onReopened();
  };
  return (
    <Button
      label={busy ? t("agentTask.reopen.busy") : t("agentTask.reopen")}
      tooltip={t("agentTask.reopen.hint")}
      size="sm"
      variant="secondary"
      icon={<Icon name="retry" size={13} />}
      isDisabled={busy || isDisabled}
      onClick={() => void reopen()}
    />
  );
}
